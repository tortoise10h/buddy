package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/tortoise10h/buddy/internal/state"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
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
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".env\nnode_modules/\n"), 0644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	run("add", ".")
	run("commit", "-m", "initial commit")
	return dir
}

func TestInspectMainRepo_CleanAndDirtyAndIgnored(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)

	info := InspectMainRepo(ctx, repo)
	if !info.IsGitRepo {
		t.Fatalf("expected IsGitRepo=true")
	}
	if info.IsDirty {
		t.Fatalf("expected clean repo, got dirty: %v", info.DirtyFiles)
	}
	if info.CurrentBranch != "main" {
		t.Errorf("CurrentBranch = %q, want main", info.CurrentBranch)
	}

	// Gitignored file must NOT mark repo as dirty.
	if err := os.WriteFile(filepath.Join(repo, ".env"), []byte("SECRET=1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info = InspectMainRepo(ctx, repo)
	if info.IsDirty {
		t.Fatalf("gitignored .env must not mark repo dirty, got: %v", info.DirtyFiles)
	}

	// Untracked non-ignored file marks repo dirty.
	if err := os.WriteFile(filepath.Join(repo, "scratch.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	info = InspectMainRepo(ctx, repo)
	if !info.IsDirty || len(info.DirtyFiles) == 0 {
		t.Fatalf("expected dirty repo for untracked file, got %+v", info)
	}
}

func TestInspectMainRepo_InProgressGitOp(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)

	// Simulate an in-progress merge marker.
	mergeHead := filepath.Join(repo, ".git", "MERGE_HEAD")
	if err := os.WriteFile(mergeHead, []byte("deadbeef\n"), 0644); err != nil {
		t.Fatal(err)
	}

	info := InspectMainRepo(ctx, repo)
	if info.InProgressOp != "merge" {
		t.Fatalf("InProgressOp = %q, want merge", info.InProgressOp)
	}
}

func TestInspectMainRepo_NonGitDir(t *testing.T) {
	info := InspectMainRepo(context.Background(), t.TempDir())
	if info.IsGitRepo {
		t.Fatalf("expected IsGitRepo=false for non-git dir")
	}
}

func TestFindActiveMainRepoTasks(t *testing.T) {
	mainPath := t.TempDir()
	wtPath := filepath.Join(t.TempDir(), "wt-a")

	st := &state.State{
		Projects: map[string]state.ProjectState{
			"buddy": {
				Name:        "buddy",
				ProjectPath: mainPath,
				Tasks: map[string]state.TaskState{
					"active-main": {
						TaskSlug: "active-main",
						Cwd:      mainPath,
						Status:   "running",
					},
					"active-wt": {
						TaskSlug:     "active-wt",
						Cwd:          wtPath,
						WorktreePath: &wtPath,
						Status:       "running",
					},
					"closed-main": {
						TaskSlug: "closed-main",
						Cwd:      mainPath,
						Status:   "closed",
					},
				},
			},
		},
	}

	occ := FindActiveMainRepoTasks(st, "buddy", mainPath)
	if len(occ.BlockingTasks) != 1 || occ.BlockingTasks[0] != "buddy/active-main" {
		t.Fatalf("BlockingTasks = %v, want [buddy/active-main]", occ.BlockingTasks)
	}
}
