package worktree

import (
	"context"
	"fmt"
	"strings"

	"github.com/tortoise10h/buddy/internal/state"
)

// RouteMode governs whether a dispatch runs on the main repo or in a git worktree.
type RouteMode string

const (
	ModeAuto   RouteMode = "auto"
	ModeAlways RouteMode = "always"
	ModeNever  RouteMode = "never"
)

// ParseRouteMode resolves worktree routing mode from CLI flags and config.
// Precedence: --no-worktree / --worktree flag > config worktree.mode > legacy use_worktree_by_default > "auto".
func ParseRouteMode(flagVal string, noWorktree bool, cfgMode string, legacyUseWorktree bool) (RouteMode, error) {
	rawFlag := strings.ToLower(strings.TrimSpace(flagVal))
	if noWorktree && rawFlag != "" && rawFlag != "never" {
		return "", fmt.Errorf("conflicting flags: --no-worktree cannot be combined with --worktree=%s", flagVal)
	}
	if noWorktree {
		return ModeNever, nil
	}
	if rawFlag != "" {
		return normalizeMode(rawFlag)
	}

	rawCfg := strings.ToLower(strings.TrimSpace(cfgMode))
	if rawCfg == "" {
		if legacyUseWorktree {
			return ModeAlways, nil
		}
		return ModeAuto, nil
	}
	mode, err := normalizeMode(rawCfg)
	if err != nil {
		return "", err
	}
	if mode == ModeAuto && legacyUseWorktree {
		return ModeAlways, nil
	}
	return mode, nil
}

func normalizeMode(raw string) (RouteMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return ModeAuto, nil
	case "always", "true", "yes", "1", "on":
		return ModeAlways, nil
	case "never", "false", "no", "0", "off":
		return ModeNever, nil
	default:
		return "", fmt.Errorf("invalid worktree mode %q: expected auto, always, or never", raw)
	}
}

// RouteInput provides the context required to decide between main repo and worktree execution.
type RouteInput struct {
	Mode         RouteMode
	State        *state.State
	ProjectName  string
	MainRepoPath string
	// RepoInfo optionally overrides live git inspection (useful in tests).
	RepoInfo *RepoInspection
}

// RouteDecision describes the outcome of main-vs-worktree routing.
type RouteDecision struct {
	Target        string    `json:"target"` // "main" or "worktree"
	UseWorktree   bool      `json:"use_worktree"`
	Mode          RouteMode `json:"mode"`
	Reason        string    `json:"reason"`
	BlockingTasks []string  `json:"blocking_tasks,omitempty"`
	DirtyFiles    []string  `json:"dirty_files,omitempty"`
	InProgressOp  string    `json:"in_progress_op,omitempty"`
	CurrentBranch string    `json:"current_branch,omitempty"`
}

// DecideRoute applies Buddy's main-repo vs. worktree routing rule:
//   - mode=never: always run on main repo
//   - mode=always: require git repo and run in a new worktree
//   - mode=auto:
//     - if not a git repo -> main (not_git_repo)
//     - if NO active main-repo task AND NO uncommitted changes / in-progress git op -> main (main_clean_idle)
//     - otherwise -> worktree (main_active_task, main_untracked_active, main_dirty, main_git_op_in_progress, or main_active_and_dirty)
func DecideRoute(ctx context.Context, in RouteInput) (RouteDecision, error) {
	mode := in.Mode
	if mode == "" {
		mode = ModeAuto
	}

	var repo RepoInspection
	if in.RepoInfo != nil {
		repo = *in.RepoInfo
	} else {
		repo = InspectMainRepo(ctx, in.MainRepoPath)
	}

	switch mode {
	case ModeNever:
		return RouteDecision{
			Target:        "main",
			UseWorktree:   false,
			Mode:          mode,
			Reason:        "flag_never",
			CurrentBranch: repo.CurrentBranch,
		}, nil

	case ModeAlways:
		if !repo.IsGitRepo {
			return RouteDecision{}, fmt.Errorf("cannot create worktree: %q is not a git repository", in.MainRepoPath)
		}
		return RouteDecision{
			Target:        "worktree",
			UseWorktree:   true,
			Mode:          mode,
			Reason:        "forced_always",
			CurrentBranch: repo.CurrentBranch,
		}, nil

	case ModeAuto:
		if !repo.IsGitRepo {
			return RouteDecision{
				Target:      "main",
				UseWorktree: false,
				Mode:        mode,
				Reason:      "not_git_repo",
			}, nil
		}

		occ := FindActiveMainRepoTasks(in.State, in.ProjectName, in.MainRepoPath)
		hasActiveTask := len(occ.BlockingTasks) > 0
		hasActiveUntracked := len(occ.BlockingUntracked) > 0
		hasDirty := repo.IsDirty
		hasGitOp := repo.InProgressOp != ""

		if !hasActiveTask && !hasActiveUntracked && !hasDirty && !hasGitOp {
			return RouteDecision{
				Target:        "main",
				UseWorktree:   false,
				Mode:          mode,
				Reason:        "main_clean_idle",
				CurrentBranch: repo.CurrentBranch,
			}, nil
		}

		reason := deriveWorktreeReason(hasActiveTask, hasActiveUntracked, hasDirty, hasGitOp)
		return RouteDecision{
			Target:        "worktree",
			UseWorktree:   true,
			Mode:          mode,
			Reason:        reason,
			BlockingTasks: occ.AllBlockers(),
			DirtyFiles:    repo.DirtyFiles,
			InProgressOp:  repo.InProgressOp,
			CurrentBranch: repo.CurrentBranch,
		}, nil

	default:
		return RouteDecision{}, fmt.Errorf("unsupported worktree mode %q", mode)
	}
}

func deriveWorktreeReason(hasActiveTask, hasActiveUntracked, hasDirty, hasGitOp bool) string {
	busy := hasActiveTask || hasActiveUntracked
	pending := hasDirty || hasGitOp
	switch {
	case busy && pending:
		return "main_active_and_dirty"
	case hasActiveTask:
		return "main_active_task"
	case hasActiveUntracked:
		return "main_untracked_active"
	case hasGitOp:
		return "main_git_op_in_progress"
	default:
		return "main_dirty"
	}
}
