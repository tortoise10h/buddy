package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateAndRemoveWorktree_SafetyMatrix(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	buddyDir := t.TempDir()

	wtPath, _, err := ResolveWorktreePath(buddyDir, "", "myapp", "feat-a")
	if err != nil {
		t.Fatal(err)
	}

	created, err := Create(ctx, CreateOptions{
		MainRepoPath: repo,
		TargetPath:   wtPath,
		Branch:       "buddy/feat-a",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if created.Path != wtPath || created.Branch != "buddy/feat-a" || created.Reused {
		t.Fatalf("unexpected CreateResult: %+v", created)
	}

	// Verify FindWorktreeByBranch discovers it.
	found, err := FindWorktreeByBranch(ctx, repo, "buddy/feat-a")
	if err != nil || found == nil || !SamePath(found.Path, wtPath) {
		t.Fatalf("FindWorktreeByBranch failed: found=%+v err=%v", found, err)
	}

	// 1. Dirty worktree removal MUST fail without --force.
	if err := os.WriteFile(filepath.Join(wtPath, "dirty.txt"), []byte("wip\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: wtPath,
		Branch:       "buddy/feat-a",
		Force:        false,
	}); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("expected dirty refusal error, got: %v", err)
	}

	// 2. Commit change so worktree is clean but branch is UNMERGED.
	gitRun := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	gitRun(wtPath, "add", "dirty.txt")
	gitRun(wtPath, "commit", "-m", "unmerged feature commit")

	// 3. Clean + unmerged + --delete-branch without --force MUST refuse.
	if _, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: wtPath,
		Branch:       "buddy/feat-a",
		BaseRef:      "main",
		DeleteBranch: true,
		Force:        false,
	}); err == nil || !strings.Contains(err.Error(), "not merged") {
		t.Fatalf("expected unmerged branch refusal, got: %v", err)
	}

	// 4. Clean + unmerged WITHOUT --delete-branch succeeds and preserves branch.
	res, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: wtPath,
		Branch:       "buddy/feat-a",
		BaseRef:      "main",
		DeleteBranch: false,
		Force:        false,
	})
	if err != nil {
		t.Fatalf("clean remove failed: %v", err)
	}
	if !res.Removed || res.BranchDeleted {
		t.Fatalf("expected Removed=true, BranchDeleted=false, got %+v", res)
	}
	if !localBranchExists(ctx, repo, "buddy/feat-a") {
		t.Fatalf("expected branch buddy/feat-a to be preserved")
	}

	// 5. Re-create a second worktree, make it dirty, and force-remove + force-delete branch.
	wtPath2, _, _ := ResolveWorktreePath(buddyDir, "", "myapp", "feat-b")
	created2, err := Create(ctx, CreateOptions{
		MainRepoPath: repo,
		TargetPath:   wtPath2,
		Branch:       "buddy/feat-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(created2.Path, "uncommitted.txt"), []byte("x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	res2, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: created2.Path,
		Branch:       created2.Branch,
		BaseRef:      "main",
		DeleteBranch: true,
		Force:        true,
	})
	if err != nil {
		t.Fatalf("force remove failed: %v", err)
	}
	if !res2.Removed || !res2.BranchDeleted {
		t.Fatalf("expected Removed=true, BranchDeleted=true, got %+v", res2)
	}
	if localBranchExists(ctx, repo, "buddy/feat-b") {
		t.Fatalf("expected branch buddy/feat-b to be deleted")
	}
}

func TestRemoveWorktree_IgnoresInternalSetupLog(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	buddyDir := t.TempDir()

	// 1. Worktree with ONLY .buddy-setup.log (written by RunSetup) succeeds without --force.
	wtPath, _, err := ResolveWorktreePath(buddyDir, "", "myapp", "feat-setup-log")
	if err != nil {
		t.Fatal(err)
	}
	created, err := Create(ctx, CreateOptions{
		MainRepoPath: repo,
		TargetPath:   wtPath,
		Branch:       "buddy/feat-setup-log",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	setupRes := RunSetup(ctx, SetupOptions{
		MainRepoPath: repo,
		WorktreePath: created.Path,
		TaskSlug:     "feat-setup-log",
	})
	if setupRes.Status != "success" {
		t.Fatalf("RunSetup failed: %+v", setupRes)
	}
	if _, err := os.Stat(filepath.Join(created.Path, SetupLogFile)); err != nil {
		t.Fatalf("expected %s to exist after RunSetup: %v", SetupLogFile, err)
	}

	// Dry-run must succeed AND leave .buddy-setup.log intact on disk.
	dryRes, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: created.Path,
		Branch:       created.Branch,
		Force:        false,
		DryRun:       true,
	})
	if err != nil {
		t.Fatalf("dry-run Remove with only %s failed: %v", SetupLogFile, err)
	}
	if !dryRes.Removed {
		t.Fatalf("expected dry-run Removed=true, got %+v", dryRes)
	}
	if _, err := os.Stat(filepath.Join(created.Path, SetupLogFile)); err != nil {
		t.Fatalf("dry-run must not delete %s: %v", SetupLogFile, err)
	}

	// Real remove without --force must clean up .buddy-setup.log and remove the worktree cleanly.
	res, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: created.Path,
		Branch:       created.Branch,
		Force:        false,
	})
	if err != nil {
		t.Fatalf("Remove with only %s should succeed without --force, got: %v", SetupLogFile, err)
	}
	if !res.Removed {
		t.Fatalf("expected Removed=true, got %+v", res)
	}
	if _, err := os.Stat(created.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %q to be removed", created.Path)
	}

	// 2. Worktree with BOTH .buddy-setup.log AND real uncommitted changes MUST still refuse without --force,
	// report only the real dirty file, and leave both files untouched.
	wtPath2, _, err := ResolveWorktreePath(buddyDir, "", "myapp", "feat-real-dirty")
	if err != nil {
		t.Fatal(err)
	}
	created2, err := Create(ctx, CreateOptions{
		MainRepoPath: repo,
		TargetPath:   wtPath2,
		Branch:       "buddy/feat-real-dirty",
	})
	if err != nil {
		t.Fatalf("Create 2 failed: %v", err)
	}
	_ = RunSetup(ctx, SetupOptions{
		MainRepoPath: repo,
		WorktreePath: created2.Path,
		TaskSlug:     "feat-real-dirty",
	})
	if err := os.WriteFile(filepath.Join(created2.Path, "real-edit.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	res2, err := Remove(ctx, RemoveOptions{
		MainRepoPath: repo,
		WorktreePath: created2.Path,
		Branch:       created2.Branch,
		Force:        false,
	})
	if err == nil || !strings.Contains(err.Error(), "real-edit.go") {
		t.Fatalf("expected dirty refusal mentioning real-edit.go, got: %v", err)
	}
	if strings.Contains(err.Error(), SetupLogFile) {
		t.Errorf("error message should not list internal artifact %s: %v", SetupLogFile, err)
	}
	if len(res2.DirtyFiles) != 1 || res2.DirtyFiles[0] != "real-edit.go" {
		t.Errorf("DirtyFiles = %v, want [real-edit.go]", res2.DirtyFiles)
	}
	if _, err := os.Stat(filepath.Join(created2.Path, SetupLogFile)); err != nil {
		t.Errorf("refused removal must not delete %s: %v", SetupLogFile, err)
	}
	if _, err := os.Stat(filepath.Join(created2.Path, "real-edit.go")); err != nil {
		t.Errorf("refused removal must not delete real-edit.go: %v", err)
	}
}
