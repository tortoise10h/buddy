package worktree

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestInspectDirtyDiff_StatusEntriesTrackedDiffAndTruncation(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)

	// Clean repo returns empty summary.
	clean := InspectDirtyDiff(ctx, repo, 4096)
	if clean.StatusShort != "" || len(clean.Entries) != 0 || clean.DiffStat != "" || clean.DiffExcerpt != "" {
		t.Fatalf("expected empty summary on clean repo, got %+v", clean)
	}

	// Create an untracked note + unstaged tracked edit + staged tracked addition.
	if err := os.WriteFile(filepath.Join(repo, "notes.org"), []byte("* private untracked note\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# test\nupdated readme line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged content line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", repo, "add", "staged.txt")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add failed: %v\n%s", err, string(out))
	}

	info := InspectMainRepo(ctx, repo)
	if !info.IsDirty || len(info.DirtyEntries) != 3 || len(info.DirtyFiles) != 3 {
		t.Fatalf("expected 3 dirty entries, got %+v", info)
	}

	byPath := map[string]DirtyEntry{}
	for _, e := range info.DirtyEntries {
		byPath[e.Path] = e
	}
	if !byPath["notes.org"].Untracked || byPath["notes.org"].Staged || byPath["notes.org"].Unstaged {
		t.Errorf("unexpected notes.org entry: %+v", byPath["notes.org"])
	}
	if !byPath["README.md"].Unstaged || byPath["README.md"].Untracked {
		t.Errorf("unexpected README.md entry: %+v", byPath["README.md"])
	}
	if !byPath["staged.txt"].Staged || byPath["staged.txt"].Untracked {
		t.Errorf("unexpected staged.txt entry: %+v", byPath["staged.txt"])
	}

	summary := InspectDirtyDiff(ctx, repo, 4096)
	if !strings.Contains(summary.StatusShort, "notes.org") || !strings.Contains(summary.StatusShort, "README.md") {
		t.Errorf("StatusShort missing expected paths: %q", summary.StatusShort)
	}
	if !strings.Contains(summary.DiffStat, "README.md") || !strings.Contains(summary.DiffStat, "staged.txt") {
		t.Errorf("DiffStat missing tracked files: %q", summary.DiffStat)
	}
	if !strings.Contains(summary.DiffExcerpt, "updated readme line") || !strings.Contains(summary.DiffExcerpt, "staged content line") {
		t.Errorf("DiffExcerpt missing tracked diffs: %q", summary.DiffExcerpt)
	}
	if strings.Contains(summary.DiffExcerpt, "private untracked note") {
		t.Errorf("DiffExcerpt must not leak untracked file contents: %q", summary.DiffExcerpt)
	}
	if summary.Truncated {
		t.Errorf("expected Truncated=false for small diff")
	}

	// Verify truncation bound.
	small := InspectDirtyDiff(ctx, repo, 40)
	if !small.Truncated || len(small.DiffExcerpt) != 40 {
		t.Fatalf("expected truncated diff of length 40, got truncated=%v len=%d", small.Truncated, len(small.DiffExcerpt))
	}
}
