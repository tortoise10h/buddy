package worktree

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ReservedBuddyTopLevel lists top-level names inside ~/.buddy that must never
// be used directly as a <project> worktree parent directory (matched case-insensitively
// for macOS APFS/HFS+ safety).
var ReservedBuddyTopLevel = map[string]bool{
	"state":             true,
	"briefs":            true,
	"history":           true,
	"engine":            true,
	"engines":           true,
	"config":            true,
	"config.json":       true,
	"agents.md":         true,
	"claude.md":         true,
	"logs":              true,
	"cache":             true,
	"tmp":               true,
	"worktree":          true,
	"worktrees":         true,
	"t3_mcp_oauth.json": true,
}

var unsafeSegmentRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// WorktreeEntry represents a single entry parsed from `git worktree list --porcelain`.
type WorktreeEntry struct {
	Path     string `json:"path"`
	Head     string `json:"head,omitempty"`
	Branch   string `json:"branch,omitempty"` // short branch name without refs/heads/
	Bare     bool   `json:"bare,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
	Prunable bool   `json:"prunable,omitempty"`
}

// ExpandHome replaces a leading "~/" with the user's home directory.
func ExpandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return p
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// CanonicalPath normalizes a filesystem path, resolving symlinks on the deepest
// existing ancestor so macOS /var vs /private/var comparisons are exact even for
// not-yet-created nested worktree paths.
func CanonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = ExpandHome(p)
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}

	cur := p
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return p
}

// SamePath reports whether two filesystem paths refer to the same location.
func SamePath(a, b string) bool {
	ca := CanonicalPath(a)
	cb := CanonicalPath(b)
	return ca != "" && ca == cb
}

// IsStrictSubdir reports whether child is strictly inside parent (not equal to parent
// and not outside parent).
func IsStrictSubdir(child, parent string) bool {
	cc := CanonicalPath(child)
	cp := CanonicalPath(parent)
	if cc == "" || cp == "" || cc == cp {
		return false
	}
	rel, err := filepath.Rel(cp, cc)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func sanitizePathSegment(raw, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%s cannot be empty", label)
	}
	if strings.Contains(trimmed, "/") || strings.Contains(trimmed, "\\") || strings.Contains(trimmed, "..") {
		return "", fmt.Errorf("invalid %s %q: path traversal or separators are not allowed", label, raw)
	}
	if trimmed == "." || trimmed == ".." || strings.HasPrefix(trimmed, ".") {
		return "", fmt.Errorf("invalid %s %q: hidden or dot-prefixed names are not allowed", label, raw)
	}
	cleaned := unsafeSegmentRe.ReplaceAllString(trimmed, "-")
	cleaned = strings.Trim(cleaned, ".-")
	if cleaned == "" || cleaned == "." || cleaned == ".." {
		return "", fmt.Errorf("invalid %s %q after sanitization", label, raw)
	}
	return cleaned, nil
}

// ResolveWorktreeRoot returns the effective root directory for Buddy-managed worktrees.
// When worktreeRoot is empty, it defaults to <buddyDir>/worktree (~/.buddy/worktree).
func ResolveWorktreeRoot(buddyDir, worktreeRoot string) (string, error) {
	root := strings.TrimSpace(worktreeRoot)
	if root == "" {
		if strings.TrimSpace(buddyDir) == "" {
			return "", fmt.Errorf("worktree root cannot be empty")
		}
		root = filepath.Join(strings.TrimSpace(buddyDir), "worktree")
	}
	root = ExpandHome(root)
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve worktree root %q: %w", root, err)
	}
	return filepath.Clean(abs), nil
}

// ResolveWorktreePath computes the canonical Buddy-managed worktree path:
// <root>/<project>/<worktree> (defaulting to ~/.buddy/worktree/<project>/<worktree>).
//
// If worktreeRoot is explicitly overridden to buddyDir itself (~/.buddy) and <project>
// collides with a reserved ~/.buddy entry (e.g. "state", "briefs", "history", "config.json")
// or an existing non-directory file, the project directory segment is safely redirected to
// "proj-<project>" and redirected=true.
func ResolveWorktreePath(buddyDir, worktreeRoot, projectName, taskSlug string) (fullPath string, redirected bool, err error) {
	root, err := ResolveWorktreeRoot(buddyDir, worktreeRoot)
	if err != nil {
		return "", false, err
	}

	projSeg, err := sanitizePathSegment(projectName, "project name")
	if err != nil {
		return "", false, err
	}
	wtSeg, err := sanitizePathSegment(taskSlug, "worktree slug")
	if err != nil {
		return "", false, err
	}

	usingBuddyDir := buddyDir != "" && SamePath(root, buddyDir)
	if usingBuddyDir {
		candidateParent := filepath.Join(root, projSeg)
		needsRedirect := ReservedBuddyTopLevel[strings.ToLower(projSeg)]
		if !needsRedirect {
			if fi, statErr := os.Stat(candidateParent); statErr == nil && !fi.IsDir() {
				needsRedirect = true
			}
		}
		if needsRedirect {
			projSeg = "proj-" + projSeg
			redirected = true
		}
	}

	target := filepath.Clean(filepath.Join(root, projSeg, wtSeg))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("resolved worktree path %q escapes root %q", target, root)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) != 2 {
		return "", false, fmt.Errorf("resolved worktree path %q has unexpected depth relative to %q", target, root)
	}
	return target, redirected, nil
}

// RepoLockPath returns the advisory flock path for serializing routing and
// worktree creation on a repository.
func RepoLockPath(buddyDir, mainRepoPath string) string {
	canonical := CanonicalPath(mainRepoPath)
	sum := sha256.Sum256([]byte(canonical))
	short := hex.EncodeToString(sum[:])[:12]
	return filepath.Join(buddyDir, "state", ".repo-"+short+".lock")
}

// ParseWorktreeListPorcelain parses output from `git worktree list --porcelain`.
func ParseWorktreeListPorcelain(raw string) []WorktreeEntry {
	var entries []WorktreeEntry
	var cur *WorktreeEntry

	flush := func() {
		if cur != nil && cur.Path != "" {
			entries = append(entries, *cur)
		}
		cur = nil
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur = &WorktreeEntry{
				Path: strings.TrimSpace(strings.TrimPrefix(line, "worktree ")),
			}
		case cur == nil:
			continue
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare":
			cur.Bare = true
		case line == "detached":
			cur.Detached = true
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.Locked = true
		case line == "prunable" || strings.HasPrefix(line, "prunable "):
			cur.Prunable = true
		}
	}
	flush()
	return entries
}

// ListGitWorktrees returns all git worktrees registered for repoPath.
func ListGitWorktrees(ctx context.Context, repoPath string) ([]WorktreeEntry, error) {
	out, err := runGit(ctx, repoPath, "--no-optional-locks", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return ParseWorktreeListPorcelain(out), nil
}

// FindWorktreeByBranch locates a registered git worktree checked out to branch.
func FindWorktreeByBranch(ctx context.Context, repoPath, branch string) (*WorktreeEntry, error) {
	want := strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if want == "" {
		return nil, nil
	}
	entries, err := ListGitWorktrees(ctx, repoPath)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].Branch == want {
			e := entries[i]
			return &e, nil
		}
	}
	return nil, nil
}

// FindWorktreeByPath locates a registered git worktree matching targetPath.
func FindWorktreeByPath(ctx context.Context, repoPath, targetPath string) (*WorktreeEntry, error) {
	if strings.TrimSpace(targetPath) == "" {
		return nil, nil
	}
	entries, err := ListGitWorktrees(ctx, repoPath)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if SamePath(entries[i].Path, targetPath) {
			e := entries[i]
			return &e, nil
		}
	}
	return nil, nil
}
