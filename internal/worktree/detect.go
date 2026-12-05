package worktree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tortoise10h/buddy/internal/state"
)

const defaultGitInspectTimeout = 2 * time.Second

// RepoInspection summarizes git cleanliness and state for a repository checkout.
type RepoInspection struct {
	IsGitRepo     bool     `json:"is_git_repo"`
	IsDirty       bool     `json:"is_dirty"`
	DirtyFiles    []string `json:"dirty_files,omitempty"`
	InProgressOp  string   `json:"in_progress_op,omitempty"`
	CurrentBranch string   `json:"current_branch,omitempty"`
}

// MainRepoOccupancy reports active tasks and untracked tabs currently occupying the main checkout.
type MainRepoOccupancy struct {
	BlockingTasks     []string `json:"blocking_tasks,omitempty"`
	BlockingUntracked []string `json:"blocking_untracked,omitempty"`
}

// Occupied reports whether any active tracked task or active untracked tab occupies the main repo.
func (o MainRepoOccupancy) Occupied() bool {
	return len(o.BlockingTasks) > 0 || len(o.BlockingUntracked) > 0
}

// AllBlockers returns a combined sorted list of blocking task/tab identifiers.
func (o MainRepoOccupancy) AllBlockers() []string {
	out := make([]string, 0, len(o.BlockingTasks)+len(o.BlockingUntracked))
	out = append(out, o.BlockingTasks...)
	out = append(out, o.BlockingUntracked...)
	sort.Strings(out)
	return out
}

func runGit(ctx context.Context, repoPath string, args ...string) (string, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	fullArgs := make([]string, 0, len(args)+2)
	if strings.TrimSpace(repoPath) != "" {
		fullArgs = append(fullArgs, "-C", repoPath)
	}
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return stdout.String(), fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return stdout.String(), nil
}

// InspectMainRepo performs fast, read-only git checks (using --no-optional-locks)
// on repoPath to determine whether it is a git repository, has uncommitted changes,
// or has an in-progress git operation (merge/rebase/cherry-pick/revert/bisect).
func InspectMainRepo(ctx context.Context, repoPath string) RepoInspection {
	if strings.TrimSpace(repoPath) == "" {
		return RepoInspection{}
	}
	inspectCtx, cancel := context.WithTimeout(ctx, defaultGitInspectTimeout)
	defer cancel()

	out, err := runGit(inspectCtx, repoPath, "--no-optional-locks", "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return RepoInspection{IsGitRepo: false}
	}

	info := RepoInspection{IsGitRepo: true}

	if branchOut, bErr := runGit(inspectCtx, repoPath, "--no-optional-locks", "symbolic-ref", "--short", "HEAD"); bErr == nil {
		info.CurrentBranch = strings.TrimSpace(branchOut)
	}

	if statusOut, sErr := runGit(inspectCtx, repoPath, "--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=normal"); sErr == nil {
		dirty := parsePorcelainFiles(statusOut)
		if len(dirty) > 0 {
			info.IsDirty = true
			info.DirtyFiles = dirty
		}
	}

	if gitDirOut, gErr := runGit(inspectCtx, repoPath, "--no-optional-locks", "rev-parse", "--git-dir"); gErr == nil {
		gitDir := strings.TrimSpace(gitDirOut)
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(repoPath, gitDir)
		}
		info.InProgressOp = detectInProgressGitOp(gitDir)
	}

	return info
}

func parsePorcelainFiles(raw string) []string {
	var files []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) >= 3 {
			files = append(files, strings.TrimSpace(line[3:]))
		} else {
			files = append(files, strings.TrimSpace(line))
		}
	}
	return files
}

func detectInProgressGitOp(gitDir string) string {
	checks := []struct {
		marker string
		op     string
	}{
		{"MERGE_HEAD", "merge"},
		{"REBASE_HEAD", "rebase"},
		{"rebase-merge", "rebase"},
		{"rebase-apply", "rebase"},
		{"CHERRY_PICK_HEAD", "cherry-pick"},
		{"REVERT_HEAD", "revert"},
		{"BISECT_LOG", "bisect"},
	}
	for _, c := range checks {
		if _, err := os.Stat(filepath.Join(gitDir, c.marker)); err == nil {
			return c.op
		}
	}
	return ""
}

func isLiveOpenStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "starting", "running", "planning", "waiting_for_input", "ready_for_demo", "error":
		return true
	default:
		return false
	}
}

func isActiveUntrackedStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "planning":
		return true
	default:
		return false
	}
}

// FindActiveMainRepoTasks inspects the active engine's state to determine whether
// any live tracked task or active untracked tab currently occupies mainRepoPath.
// Tasks isolated in a git worktree do NOT mark the main repo as occupied.
func FindActiveMainRepoTasks(st *state.State, projectName, mainRepoPath string) MainRepoOccupancy {
	var occ MainRepoOccupancy
	if st == nil || len(st.Projects) == 0 {
		return occ
	}

	normProj := strings.ToLower(strings.TrimSpace(projectName))
	for pName, pData := range st.Projects {
		matchesProject := (normProj != "" && strings.EqualFold(pName, normProj)) ||
			(mainRepoPath != "" && pData.ProjectPath != "" && SamePath(pData.ProjectPath, mainRepoPath))
		if !matchesProject {
			continue
		}

		for slug, t := range pData.Tasks {
			if !isLiveOpenStatus(t.Status) {
				continue
			}
			// Tasks explicitly running in a worktree do not occupy the main checkout.
			if t.WorktreePath != nil && strings.TrimSpace(*t.WorktreePath) != "" {
				continue
			}
			if t.Cwd != "" && mainRepoPath != "" && !SamePath(t.Cwd, mainRepoPath) {
				continue
			}
			occ.BlockingTasks = append(occ.BlockingTasks, fmt.Sprintf("%s/%s", pName, slug))
		}

		for _, uw := range pData.UntrackedWindows {
			if !isActiveUntrackedStatus(uw.DetectedStatus) {
				continue
			}
			if uw.Cwd != "" && mainRepoPath != "" && !SamePath(uw.Cwd, mainRepoPath) {
				continue
			}
			label := uw.Label
			if label == "" {
				label = uw.WindowID
			}
			occ.BlockingUntracked = append(occ.BlockingUntracked, fmt.Sprintf("%s/%s (untracked)", pName, label))
		}
	}

	sort.Strings(occ.BlockingTasks)
	sort.Strings(occ.BlockingUntracked)
	return occ
}
