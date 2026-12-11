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

const (
	defaultGitInspectTimeout = 2 * time.Second
	defaultMaxDiffBytes      = 4096
)

// DirtyEntry represents a single pending file from `git status --porcelain=v1`.
type DirtyEntry struct {
	Status    string `json:"status"`
	Path      string `json:"path"`
	Untracked bool   `json:"untracked,omitempty"`
	Staged    bool   `json:"staged,omitempty"`
	Unstaged  bool   `json:"unstaged,omitempty"`
}

// DirtyDiffSummary captures bounded read-only status and diff context for evaluating
// whether pending changes in the main repo are related to a new task.
type DirtyDiffSummary struct {
	StatusShort string       `json:"status_short,omitempty"`
	Entries     []DirtyEntry `json:"entries,omitempty"`
	DiffStat    string       `json:"diff_stat,omitempty"`
	DiffExcerpt string       `json:"diff_excerpt,omitempty"`
	Truncated   bool         `json:"truncated,omitempty"`
}

// RepoInspection summarizes git cleanliness and state for a repository checkout.
type RepoInspection struct {
	IsGitRepo     bool         `json:"is_git_repo"`
	IsDirty       bool         `json:"is_dirty"`
	DirtyFiles    []string     `json:"dirty_files,omitempty"`
	DirtyEntries  []DirtyEntry `json:"dirty_entries,omitempty"`
	InProgressOp  string       `json:"in_progress_op,omitempty"`
	CurrentBranch string       `json:"current_branch,omitempty"`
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

	if statusOut, sErr := runGit(inspectCtx, repoPath, "-c", "core.quotePath=false", "--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=normal"); sErr == nil {
		entries := parsePorcelainEntries(statusOut)
		if len(entries) > 0 {
			info.IsDirty = true
			info.DirtyEntries = entries
			info.DirtyFiles = extractDirtyPaths(entries)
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

// InspectDirtyDiff gathers bounded, read-only status and tracked diff details for repoPath.
// Untracked file contents are intentionally not read; only their paths/status appear in Entries/StatusShort.
func InspectDirtyDiff(ctx context.Context, repoPath string, maxDiffBytes int) DirtyDiffSummary {
	if strings.TrimSpace(repoPath) == "" {
		return DirtyDiffSummary{}
	}
	if maxDiffBytes <= 0 {
		maxDiffBytes = defaultMaxDiffBytes
	}
	inspectCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var summary DirtyDiffSummary
	statusOut, sErr := runGit(inspectCtx, repoPath, "-c", "core.quotePath=false", "--no-optional-locks", "status", "--porcelain=v1", "--untracked-files=normal")
	if sErr != nil {
		return summary
	}
	summary.StatusShort = strings.TrimRight(statusOut, "\r\n")
	summary.Entries = parsePorcelainEntries(statusOut)
	if len(summary.Entries) == 0 {
		return summary
	}

	var hasUnstaged, hasStaged bool
	for _, e := range summary.Entries {
		if e.Unstaged {
			hasUnstaged = true
		}
		if e.Staged {
			hasStaged = true
		}
	}

	var statParts []string
	if hasUnstaged {
		if out, err := runGit(inspectCtx, repoPath, "--no-optional-locks", "diff", "--no-color", "--stat"); err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				if hasStaged {
					statParts = append(statParts, "[unstaged]\n"+trimmed)
				} else {
					statParts = append(statParts, trimmed)
				}
			}
		}
	}
	if hasStaged {
		if out, err := runGit(inspectCtx, repoPath, "--no-optional-locks", "diff", "--cached", "--no-color", "--stat"); err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				if hasUnstaged {
					statParts = append(statParts, "[staged]\n"+trimmed)
				} else {
					statParts = append(statParts, trimmed)
				}
			}
		}
	}
	summary.DiffStat = strings.Join(statParts, "\n\n")

	var diffParts []string
	if hasUnstaged {
		if out, err := runGit(inspectCtx, repoPath, "--no-optional-locks", "diff", "--no-color", "--unified=3"); err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				if hasStaged {
					diffParts = append(diffParts, "# unstaged diff\n"+trimmed)
				} else {
					diffParts = append(diffParts, trimmed)
				}
			}
		}
	}
	if hasStaged {
		if out, err := runGit(inspectCtx, repoPath, "--no-optional-locks", "diff", "--cached", "--no-color", "--unified=3"); err == nil {
			if trimmed := strings.TrimSpace(out); trimmed != "" {
				if hasUnstaged {
					diffParts = append(diffParts, "# staged diff\n"+trimmed)
				} else {
					diffParts = append(diffParts, trimmed)
				}
			}
		}
	}

	combinedDiff := strings.Join(diffParts, "\n\n")
	if len(combinedDiff) > maxDiffBytes {
		summary.DiffExcerpt = combinedDiff[:maxDiffBytes]
		summary.Truncated = true
	} else {
		summary.DiffExcerpt = combinedDiff
	}

	return summary
}

func parsePorcelainEntries(raw string) []DirtyEntry {
	var entries []DirtyEntry
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) >= 3 {
			xy := line[:2]
			path := strings.TrimSpace(line[3:])
			if path == "" {
				continue
			}
			x, y := xy[0], xy[1]
			untracked := xy == "??"
			staged := !untracked && x != ' ' && x != '?' && x != '!'
			unstaged := !untracked && y != ' ' && y != '?' && y != '!'
			entries = append(entries, DirtyEntry{
				Status:    xy,
				Path:      path,
				Untracked: untracked,
				Staged:    staged,
				Unstaged:  unstaged,
			})
		} else {
			entries = append(entries, DirtyEntry{
				Status: "??",
				Path:   strings.TrimSpace(line),
			})
		}
	}
	return entries
}

func extractDirtyPaths(entries []DirtyEntry) []string {
	if len(entries) == 0 {
		return nil
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		files = append(files, e.Path)
	}
	return files
}

func parsePorcelainFiles(raw string) []string {
	return extractDirtyPaths(parsePorcelainEntries(raw))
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
