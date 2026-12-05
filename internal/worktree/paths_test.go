package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveWorktreePath_DefaultUnderBuddyDir(t *testing.T) {
	buddyDir := t.TempDir()
	got, redirected, err := ResolveWorktreePath(buddyDir, "", "docnotate", "feat-auth")
	if err != nil {
		t.Fatalf("ResolveWorktreePath failed: %v", err)
	}
	if redirected {
		t.Errorf("expected redirected=false for normal project name")
	}
	want := filepath.Join(buddyDir, "worktree", "docnotate", "feat-auth")
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Under the default ~/.buddy/worktree root, a project named "state" does NOT collide with ~/.buddy/state.
	gotState, redirectedState, err := ResolveWorktreePath(buddyDir, "", "state", "fix-lock")
	if err != nil || redirectedState || gotState != filepath.Join(buddyDir, "worktree", "state", "fix-lock") {
		t.Errorf("state project under default worktree root: got=(%q, %v, %v)", gotState, redirectedState, err)
	}
}

func TestResolveWorktreePath_ReservedNameRedirect(t *testing.T) {
	buddyDir := t.TempDir()
	// When worktreeRoot is explicitly overridden to buddyDir itself (~/.buddy), reserved names redirect safely.
	for _, reserved := range []string{"state", "State", "briefs", "history", "config.json", "AGENTS.md", "engine", "worktree"} {
		got, redirected, err := ResolveWorktreePath(buddyDir, buddyDir, reserved, "fix-bug")
		if err != nil {
			t.Fatalf("ResolveWorktreePath(%q) failed: %v", reserved, err)
		}
		if !redirected {
			t.Errorf("expected redirected=true for reserved name %q", reserved)
		}
		want := filepath.Join(buddyDir, "proj-"+reserved, "fix-bug")
		if got != want {
			t.Errorf("for %q got %q, want %q", reserved, got, want)
		}
	}

	// Regular file at ~/.buddy/myproj should also trigger redirect when root == buddyDir.
	if err := os.WriteFile(filepath.Join(buddyDir, "myproj"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	got, redirected, err := ResolveWorktreePath(buddyDir, buddyDir, "myproj", "task-1")
	if err != nil || !redirected || got != filepath.Join(buddyDir, "proj-myproj", "task-1") {
		t.Errorf("file collision redirect failed: got=(%q, %v, %v)", got, redirected, err)
	}

	// Custom worktreeRoot outside buddyDir does NOT redirect "state".
	customRoot := t.TempDir()
	got, redirected, err = ResolveWorktreePath(buddyDir, customRoot, "state", "task-1")
	if err != nil || redirected || got != filepath.Join(customRoot, "state", "task-1") {
		t.Errorf("custom root unexpected redirect: got=(%q, %v, %v)", got, redirected, err)
	}
}

func TestResolveWorktreePath_RejectsPathTraversal(t *testing.T) {
	buddyDir := t.TempDir()
	for _, bad := range []string{"../escape", "a/b", `a\b`, "..", ".", ".hidden", ""} {
		if _, _, err := ResolveWorktreePath(buddyDir, "", bad, "ok"); err == nil {
			t.Errorf("expected error for bad project name %q", bad)
		}
		if _, _, err := ResolveWorktreePath(buddyDir, "", "ok", bad); err == nil {
			t.Errorf("expected error for bad worktree slug %q", bad)
		}
	}
}

func TestIsStrictSubdir(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "proj", "wt")
	sibling := t.TempDir()

	if IsStrictSubdir(parent, parent) {
		t.Errorf("parent must not be a strict subdir of itself")
	}
	if !IsStrictSubdir(child, parent) {
		t.Errorf("expected %q to be strict subdir of %q", child, parent)
	}
	if IsStrictSubdir(sibling, parent) {
		t.Errorf("sibling must not be strict subdir of parent")
	}
}

func TestParseWorktreeListPorcelain(t *testing.T) {
	raw := `worktree /repo/main
HEAD 1111111111111111111111111111111111111111
branch refs/heads/main

worktree /Users/me/.buddy/repo/feat-auth
HEAD 2222222222222222222222222222222222222222
branch refs/heads/buddy/feat-auth
locked
`
	entries := ParseWorktreeListPorcelain(raw)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	if entries[0].Branch != "main" || entries[1].Branch != "buddy/feat-auth" || !entries[1].Locked {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}
