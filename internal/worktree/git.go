package worktree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolveBaseRef determines the base branch/tag/commit for creating a new worktree.
// Precedence: explicit override > origin/HEAD > origin/main > origin/master > main > master > develop > HEAD.
func ResolveBaseRef(ctx context.Context, repoPath, override string) (string, error) {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		if refExists(ctx, repoPath, trimmed) {
			return trimmed, nil
		}
		return "", fmt.Errorf("base ref %q not found in repository %q", trimmed, repoPath)
	}

	if out, err := runGit(ctx, repoPath, "--no-optional-locks", "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if ref := strings.TrimSpace(out); ref != "" && refExists(ctx, repoPath, ref) {
			return ref, nil
		}
	}

	candidates := []string{"origin/main", "origin/master", "main", "master", "develop", "HEAD"}
	for _, ref := range candidates {
		if refExists(ctx, repoPath, ref) {
			return ref, nil
		}
	}
	return "", fmt.Errorf("could not resolve base ref in repository %q (no commits?)", repoPath)
}

func refExists(ctx context.Context, repoPath, ref string) bool {
	_, err := runGit(ctx, repoPath, "--no-optional-locks", "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

func localBranchExists(ctx context.Context, repoPath, branch string) bool {
	_, err := runGit(ctx, repoPath, "--no-optional-locks", "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// DeriveBranchName returns the branch name for a worktree task.
func DeriveBranchName(prefix, taskSlug, explicitBranch string) string {
	if b := strings.TrimSpace(explicitBranch); b != "" {
		return strings.TrimPrefix(b, "refs/heads/")
	}
	p := strings.TrimSpace(prefix)
	if p == "" {
		p = "buddy/"
	}
	slug := strings.TrimSpace(taskSlug)
	if slug == "" {
		slug = "task-" + randomHex4()
	}
	return p + slug
}

func randomHex4() string {
	var b [2]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// CreateOptions configures Buddy-managed git worktree creation.
type CreateOptions struct {
	MainRepoPath        string
	TargetPath          string
	Branch              string
	ExplicitBranch      bool
	BaseRef             string
	ActiveWorktreePaths map[string]bool
}

// CreateResult describes the created (or reused) git worktree.
type CreateResult struct {
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	BaseRef string `json:"base_ref"`
	Reused  bool   `json:"reused,omitempty"`
	Warning string `json:"warning,omitempty"`
}

// Create creates (or safely reuses/disambiguates) a git worktree for MainRepoPath.
func Create(ctx context.Context, opts CreateOptions) (*CreateResult, error) {
	if strings.TrimSpace(opts.MainRepoPath) == "" {
		return nil, fmt.Errorf("main repo path is required")
	}
	if strings.TrimSpace(opts.TargetPath) == "" {
		return nil, fmt.Errorf("target worktree path is required")
	}

	baseRef, err := ResolveBaseRef(ctx, opts.MainRepoPath, opts.BaseRef)
	if err != nil {
		return nil, err
	}

	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = DeriveBranchName("buddy/", filepath.Base(opts.TargetPath), "")
	}

	entries, _ := ListGitWorktrees(ctx, opts.MainRepoPath)
	entryByPath := make(map[string]WorktreeEntry, len(entries))
	branchCheckedOut := make(map[string]string, len(entries))
	for _, e := range entries {
		entryByPath[CanonicalPath(e.Path)] = e
		if e.Branch != "" {
			branchCheckedOut[e.Branch] = e.Path
		}
	}

	isActivePath := func(p string) bool {
		cp := CanonicalPath(p)
		for activeP := range opts.ActiveWorktreePaths {
			if CanonicalPath(activeP) == cp {
				return true
			}
		}
		return false
	}

	targetPath := filepath.Clean(opts.TargetPath)
	var warning string

	if _, statErr := os.Stat(targetPath); statErr == nil {
		if existing, isWT := entryByPath[CanonicalPath(targetPath)]; isWT {
			if !isActivePath(targetPath) {
				info := InspectMainRepo(ctx, targetPath)
				realDirty, _ := FilterInternalArtifacts(info.DirtyEntries)
				if len(realDirty) == 0 && info.InProgressOp == "" {
					resolvedBranch := existing.Branch
					if resolvedBranch == "" {
						resolvedBranch = branch
					}
					return &CreateResult{
						Path:    targetPath,
						Branch:  resolvedBranch,
						BaseRef: baseRef,
						Reused:  true,
					}, nil
				}
			}
			// Path is active or dirty; pick a fresh non-colliding sibling directory.
			newPath := nextAvailablePath(targetPath)
			warning = fmt.Sprintf("worktree path %q occupied; using %q", targetPath, newPath)
			targetPath = newPath
		} else {
			// Unrelated directory on disk: never overwrite.
			newPath := nextAvailablePath(targetPath)
			warning = fmt.Sprintf("non-worktree path %q already exists; using %q", targetPath, newPath)
			targetPath = newPath
		}
	}

	// Ensure branch name is safe to create/checkout.
	checkoutExisting := false
	if localBranchExists(ctx, opts.MainRepoPath, branch) {
		if opts.ExplicitBranch {
			if wtPath, inUse := branchCheckedOut[branch]; inUse {
				return nil, fmt.Errorf("branch %q is already checked out in worktree %q", branch, wtPath)
			}
			checkoutExisting = true
		} else {
			branch = nextAvailableBranch(ctx, opts.MainRepoPath, branch)
		}
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return nil, fmt.Errorf("create worktree parent dir: %w", err)
	}

	if checkoutExisting {
		if _, err := runGit(ctx, opts.MainRepoPath, "worktree", "add", targetPath, branch); err != nil {
			return nil, fmt.Errorf("git worktree add (existing branch %s): %w", branch, err)
		}
	} else {
		if _, err := runGit(ctx, opts.MainRepoPath, "worktree", "add", "-b", branch, targetPath, baseRef); err != nil {
			return nil, fmt.Errorf("git worktree add -b %s: %w", branch, err)
		}
	}

	return &CreateResult{
		Path:    targetPath,
		Branch:  branch,
		BaseRef: baseRef,
		Reused:  false,
		Warning: warning,
	}, nil
}

func nextAvailablePath(base string) string {
	for i := 2; i <= 9; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%s", base, randomHex4())
}

func nextAvailableBranch(ctx context.Context, repoPath, base string) string {
	for i := 2; i <= 9; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !localBranchExists(ctx, repoPath, cand) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%s", base, randomHex4())
}

// RemoveOptions configures safe git worktree removal.
type RemoveOptions struct {
	MainRepoPath string
	WorktreePath string
	Branch       string
	BaseRef      string
	DeleteBranch bool
	Force        bool
	DryRun       bool
}

// RemoveResult summarizes a worktree removal operation.
type RemoveResult struct {
	Removed       bool     `json:"removed"`
	BranchDeleted bool     `json:"branch_deleted"`
	Pruned        bool     `json:"pruned"`
	DirtyFiles    []string `json:"dirty_files,omitempty"`
}

// IsBranchMerged reports whether branch is an ancestor of baseRef (or HEAD if baseRef is empty).
func IsBranchMerged(ctx context.Context, repoPath, branch, baseRef string) bool {
	if strings.TrimSpace(branch) == "" {
		return false
	}
	target := strings.TrimSpace(baseRef)
	if target == "" {
		if resolved, err := ResolveBaseRef(ctx, repoPath, ""); err == nil {
			target = resolved
		} else {
			target = "HEAD"
		}
	}
	_, err := runGit(ctx, repoPath, "--no-optional-locks", "merge-base", "--is-ancestor", "refs/heads/"+branch, target)
	return err == nil
}

// internalArtifactFiles lists untracked files generated by Buddy itself inside a worktree
// (such as the setup log) that must not be treated as user uncommitted changes.
var internalArtifactFiles = map[string]bool{
	SetupLogFile: true,
}

// IsInternalArtifact reports whether relPath matches a Buddy-managed internal artifact file.
func IsInternalArtifact(relPath string) bool {
	norm := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "./"))
	return internalArtifactFiles[norm]
}

// FilterInternalArtifacts splits git status entries into genuine uncommitted changes
// and untracked Buddy internal artifacts (e.g., .buddy-setup.log).
func FilterInternalArtifacts(entries []DirtyEntry) (dirty []DirtyEntry, artifacts []string) {
	for _, e := range entries {
		if e.Untracked && IsInternalArtifact(e.Path) {
			artifacts = append(artifacts, e.Path)
			continue
		}
		dirty = append(dirty, e)
	}
	return dirty, artifacts
}

// Remove safely removes a git worktree using `git worktree remove` (never rm -rf),
// enforcing dirty and unmerged-branch safety rules while ignoring Buddy internal
// artifacts (e.g., .buddy-setup.log).
func Remove(ctx context.Context, opts RemoveOptions) (*RemoveResult, error) {
	if strings.TrimSpace(opts.MainRepoPath) == "" {
		return nil, fmt.Errorf("main repo path is required")
	}
	if strings.TrimSpace(opts.WorktreePath) == "" {
		return nil, fmt.Errorf("worktree path is required")
	}
	if SamePath(opts.MainRepoPath, opts.WorktreePath) {
		return nil, fmt.Errorf("refusing to remove main repository checkout %q", opts.WorktreePath)
	}

	res := &RemoveResult{}
	pathExists := true
	if _, err := os.Stat(opts.WorktreePath); os.IsNotExist(err) {
		pathExists = false
	}

	var internalArtifacts []string
	if pathExists {
		wtInfo := InspectMainRepo(ctx, opts.WorktreePath)
		realDirty, artifacts := FilterInternalArtifacts(wtInfo.DirtyEntries)
		internalArtifacts = artifacts
		realDirtyFiles := extractDirtyPaths(realDirty)
		if len(realDirtyFiles) > 0 || wtInfo.InProgressOp != "" {
			res.DirtyFiles = realDirtyFiles
			if !opts.Force {
				preview := strings.Join(realDirtyFiles, ", ")
				if preview == "" && wtInfo.InProgressOp != "" {
					preview = "in-progress " + wtInfo.InProgressOp
				}
				if len(preview) > 200 {
					preview = preview[:197] + "..."
				}
				return res, fmt.Errorf("worktree %q has uncommitted changes (%s); commit/stash them or re-run with --force", opts.WorktreePath, preview)
			}
		}
	}

	branch := strings.TrimSpace(opts.Branch)
	if opts.DeleteBranch && branch != "" && localBranchExists(ctx, opts.MainRepoPath, branch) {
		if !opts.Force && !IsBranchMerged(ctx, opts.MainRepoPath, branch, opts.BaseRef) {
			return res, fmt.Errorf("branch %q is not merged into %q; re-run with --delete-branch --force to force delete", branch, opts.BaseRef)
		}
	}

	if opts.DryRun {
		res.Removed = pathExists
		res.BranchDeleted = opts.DeleteBranch && branch != "" && localBranchExists(ctx, opts.MainRepoPath, branch)
		res.Pruned = true
		return res, nil
	}

	if pathExists {
		// Clean up untracked Buddy internal artifacts (e.g., .buddy-setup.log) before
		// running `git worktree remove` so git succeeds cleanly without --force.
		for _, relPath := range internalArtifacts {
			_ = os.Remove(filepath.Join(opts.WorktreePath, filepath.FromSlash(relPath)))
		}
		args := []string{"worktree", "remove"}
		if opts.Force {
			args = append(args, "--force")
		}
		args = append(args, opts.WorktreePath)
		if _, err := runGit(ctx, opts.MainRepoPath, args...); err != nil {
			return res, fmt.Errorf("git worktree remove failed: %w", err)
		}
		res.Removed = true
	}

	if _, err := runGit(ctx, opts.MainRepoPath, "worktree", "prune"); err == nil {
		res.Pruned = true
	}

	if opts.DeleteBranch && branch != "" && localBranchExists(ctx, opts.MainRepoPath, branch) {
		flag := "-d"
		if opts.Force {
			flag = "-D"
		}
		if _, err := runGit(ctx, opts.MainRepoPath, "branch", flag, branch); err != nil {
			return res, fmt.Errorf("worktree removed, but failed to delete branch %q: %w", branch, err)
		}
		res.BranchDeleted = true
	}

	return res, nil
}

// Prune runs `git worktree prune` on mainRepoPath and removes empty project worktree
// parent directory if it resides under worktreeRoot and has no remaining entries.
func Prune(ctx context.Context, mainRepoPath, projectWorktreeParent string, dryRun bool) (bool, error) {
	if strings.TrimSpace(mainRepoPath) != "" && !dryRun {
		if _, err := runGit(ctx, mainRepoPath, "worktree", "prune"); err != nil {
			return false, err
		}
	}
	if strings.TrimSpace(projectWorktreeParent) == "" {
		return false, nil
	}
	entries, err := os.ReadDir(projectWorktreeParent)
	if err != nil {
		return false, nil
	}
	if len(entries) == 0 {
		if !dryRun {
			_ = os.Remove(projectWorktreeParent)
		}
		return true, nil
	}
	return false, nil
}
