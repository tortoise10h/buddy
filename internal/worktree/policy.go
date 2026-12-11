package worktree

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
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
	Mode           RouteMode
	State          *state.State
	ProjectName    string
	MainRepoPath   string
	AllowDirtyMain bool     // In auto mode, proceed on main despite dirty files if no active task or in-progress git op blocks main.
	DirtyIgnore    []string // Optional glob patterns ignored when evaluating dirty main-repo files in auto mode.
	// RepoInfo optionally overrides live git inspection (useful in tests).
	RepoInfo *RepoInspection
}

// RouteDecision describes the outcome of main-vs-worktree routing.
type RouteDecision struct {
	Target            string            `json:"target"` // "main" or "worktree"
	UseWorktree       bool              `json:"use_worktree"`
	Mode              RouteMode         `json:"mode"`
	Reason            string            `json:"reason"`
	BlockingTasks     []string          `json:"blocking_tasks,omitempty"`
	DirtyFiles        []string          `json:"dirty_files,omitempty"`
	IgnoredDirtyFiles []string          `json:"ignored_dirty_files,omitempty"`
	InProgressOp      string            `json:"in_progress_op,omitempty"`
	CurrentBranch     string            `json:"current_branch,omitempty"`
	DirtySummary      *DirtyDiffSummary `json:"dirty_summary,omitempty"`
}

// DecideRoute applies Buddy's main-repo vs. worktree routing rule:
//   - mode=never: run on main repo (still refuses if another active task occupies main on a git repo)
//   - mode=always: require git repo and run in a new worktree
//   - mode=auto:
//     - if not a git repo -> main (not_git_repo)
//     - if active main-repo task / active untracked tab / in-progress git op -> worktree
//     - if NO uncommitted changes -> main (main_clean_idle)
//     - if all uncommitted changes match DirtyIgnore -> main (main_idle_dirty_ignored)
//     - if AllowDirtyMain is set -> main (main_idle_dirty_allowed)
//     - otherwise -> worktree (main_dirty)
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
		if repo.IsGitRepo {
			occ := FindActiveMainRepoTasks(in.State, in.ProjectName, in.MainRepoPath)
			if occ.Occupied() {
				return RouteDecision{}, fmt.Errorf(
					"cannot run on main repo with --worktree=never/--no-worktree: main checkout is occupied by active task(s) [%s]; omit --no-worktree to isolate in a worktree",
					strings.Join(occ.AllBlockers(), ", "),
				)
			}
		}
		return RouteDecision{
			Target:        "main",
			UseWorktree:   false,
			Mode:          mode,
			Reason:        "flag_never",
			DirtyFiles:    repo.DirtyFiles,
			InProgressOp:  repo.InProgressOp,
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
		hasGitOp := repo.InProgressOp != ""

		blockingDirty, ignoredDirty := partitionDirtyFiles(repo.DirtyFiles, in.DirtyIgnore)
		hasBlockingDirty := len(blockingDirty) > 0 || (repo.IsDirty && len(repo.DirtyFiles) == 0)

		if !hasActiveTask && !hasActiveUntracked && !hasGitOp {
			if !repo.IsDirty {
				return RouteDecision{
					Target:        "main",
					UseWorktree:   false,
					Mode:          mode,
					Reason:        "main_clean_idle",
					CurrentBranch: repo.CurrentBranch,
				}, nil
			}
			if !hasBlockingDirty {
				return RouteDecision{
					Target:            "main",
					UseWorktree:       false,
					Mode:              mode,
					Reason:            "main_idle_dirty_ignored",
					IgnoredDirtyFiles: ignoredDirty,
					CurrentBranch:     repo.CurrentBranch,
				}, nil
			}
			if in.AllowDirtyMain {
				return RouteDecision{
					Target:            "main",
					UseWorktree:       false,
					Mode:              mode,
					Reason:            "main_idle_dirty_allowed",
					DirtyFiles:        blockingDirty,
					IgnoredDirtyFiles: ignoredDirty,
					CurrentBranch:     repo.CurrentBranch,
				}, nil
			}
		}

		reason := deriveWorktreeReason(hasActiveTask, hasActiveUntracked, hasBlockingDirty && !in.AllowDirtyMain, hasGitOp)
		return RouteDecision{
			Target:            "worktree",
			UseWorktree:       true,
			Mode:              mode,
			Reason:            reason,
			BlockingTasks:     occ.AllBlockers(),
			DirtyFiles:        blockingDirty,
			IgnoredDirtyFiles: ignoredDirty,
			InProgressOp:      repo.InProgressOp,
			CurrentBranch:     repo.CurrentBranch,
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

func partitionDirtyFiles(files []string, patterns []string) (blocking []string, ignored []string) {
	if len(files) == 0 {
		return nil, nil
	}
	if len(patterns) == 0 {
		out := make([]string, len(files))
		copy(out, files)
		return out, nil
	}
	for _, f := range files {
		if matchesAnyDirtyIgnore(f, patterns) {
			ignored = append(ignored, f)
		} else {
			blocking = append(blocking, f)
		}
	}
	return blocking, ignored
}

func matchesAnyDirtyIgnore(dirtyPath string, patterns []string) bool {
	if strings.Contains(dirtyPath, " -> ") {
		parts := strings.SplitN(dirtyPath, " -> ", 2)
		return matchesSinglePath(parts[0], patterns) && matchesSinglePath(parts[1], patterns)
	}
	return matchesSinglePath(dirtyPath, patterns)
}

func matchesSinglePath(rawPath string, patterns []string) bool {
	clean := strings.TrimSpace(rawPath)
	if len(clean) >= 2 && clean[0] == '"' && clean[len(clean)-1] == '"' {
		clean = clean[1 : len(clean)-1]
	}
	clean = filepath.ToSlash(clean)
	clean = strings.TrimPrefix(clean, "./")
	isDir := strings.HasSuffix(clean, "/")
	trimmed := strings.TrimSuffix(clean, "/")
	if trimmed == "" {
		return false
	}

	for _, rawPat := range patterns {
		pat := strings.TrimSpace(rawPat)
		if pat == "" {
			continue
		}
		pat = filepath.ToSlash(pat)
		pat = strings.TrimPrefix(pat, "./")

		if strings.HasSuffix(pat, "/") {
			dirPrefix := strings.TrimSuffix(pat, "/")
			if dirPrefix != "" && (trimmed == dirPrefix || strings.HasPrefix(trimmed, dirPrefix+"/")) {
				return true
			}
			continue
		}
		if strings.HasSuffix(pat, "/**") {
			dirPrefix := strings.TrimSuffix(pat, "/**")
			if dirPrefix == "" || trimmed == dirPrefix || strings.HasPrefix(trimmed, dirPrefix+"/") {
				return true
			}
			continue
		}

		if !strings.Contains(pat, "/") {
			if isDir {
				if pat == trimmed {
					return true
				}
				continue
			}
			if ok, _ := path.Match(pat, trimmed); ok {
				return true
			}
			if ok, _ := path.Match(pat, path.Base(trimmed)); ok {
				return true
			}
			continue
		}

		if matchPathSegments(strings.Split(pat, "/"), strings.Split(trimmed, "/")) {
			return true
		}
	}
	return false
}

func matchPathSegments(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		// Match zero segments or consume one segment and keep **.
		if matchPathSegments(patSegs[1:], pathSegs) {
			return true
		}
		if len(pathSegs) > 0 {
			return matchPathSegments(patSegs, pathSegs[1:])
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := path.Match(patSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchPathSegments(patSegs[1:], pathSegs[1:])
}
