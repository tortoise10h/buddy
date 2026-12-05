package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tortoise10h/buddy/internal/state"
)

func TestDecideRoute_CleanIdleMain_UsesMain(t *testing.T) {
	repo := initTestGitRepo(t)
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if dec.UseWorktree || dec.Target != "main" || dec.Reason != "main_clean_idle" {
		t.Fatalf("got %+v, want main/main_clean_idle", dec)
	}
}

func TestDecideRoute_ActiveMainTask_UsesWorktree(t *testing.T) {
	repo := initTestGitRepo(t)
	st := &state.State{
		Projects: map[string]state.ProjectState{
			"myapp": {
				Name:        "myapp",
				ProjectPath: repo,
				Tasks: map[string]state.TaskState{
					"auth": {TaskSlug: "auth", Cwd: repo, Status: "running"},
				},
			},
		},
	}
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        st,
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if !dec.UseWorktree || dec.Target != "worktree" || dec.Reason != "main_active_task" {
		t.Fatalf("got %+v, want worktree/main_active_task", dec)
	}
	if len(dec.BlockingTasks) != 1 || dec.BlockingTasks[0] != "myapp/auth" {
		t.Fatalf("BlockingTasks = %v, want [myapp/auth]", dec.BlockingTasks)
	}
}

func TestDecideRoute_DirtyMainRepo_UsesWorktree(t *testing.T) {
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("modified\n"), 0644); err != nil {
		t.Fatal(err)
	}

	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if !dec.UseWorktree || dec.Reason != "main_dirty" {
		t.Fatalf("got %+v, want worktree/main_dirty", dec)
	}
}

func TestDecideRoute_InProgressRebaseOrMerge_UsesWorktree(t *testing.T) {
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".git", "REBASE_HEAD"), []byte("abc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if !dec.UseWorktree || dec.Reason != "main_git_op_in_progress" {
		t.Fatalf("got %+v, want worktree/main_git_op_in_progress", dec)
	}
}

func TestDecideRoute_ActiveWorktreeTaskAndCleanIdleMain_UsesMain(t *testing.T) {
	repo := initTestGitRepo(t)
	wtPath := filepath.Join(t.TempDir(), "myapp", "feat-a")
	st := &state.State{
		Projects: map[string]state.ProjectState{
			"myapp": {
				Name:        "myapp",
				ProjectPath: repo,
				Tasks: map[string]state.TaskState{
					"feat-a": {
						TaskSlug:     "feat-a",
						Cwd:          wtPath,
						WorktreePath: &wtPath,
						Status:       "running",
					},
				},
			},
		},
	}

	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        st,
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if dec.UseWorktree || dec.Target != "main" || dec.Reason != "main_clean_idle" {
		t.Fatalf("expected clean idle main repo to be used when active task is in worktree, got %+v", dec)
	}
}

func TestDecideRoute_NonGitRepo_AutoUsesMain_AlwaysErrors(t *testing.T) {
	nonGit := t.TempDir()

	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		ProjectName:  "plain",
		MainRepoPath: nonGit,
	})
	if err != nil {
		t.Fatalf("auto mode on non-git dir should not error: %v", err)
	}
	if dec.UseWorktree || dec.Reason != "not_git_repo" {
		t.Fatalf("got %+v, want main/not_git_repo", dec)
	}

	_, err = DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAlways,
		ProjectName:  "plain",
		MainRepoPath: nonGit,
	})
	if err == nil {
		t.Fatalf("expected error for ModeAlways on non-git dir")
	}
}

func TestDecideRoute_FlagOverridesConfig(t *testing.T) {
	mode, err := ParseRouteMode("always", false, "never", false)
	if err != nil || mode != ModeAlways {
		t.Fatalf("ParseRouteMode(always) = %q, %v", mode, err)
	}

	mode, err = ParseRouteMode("", true, "always", true)
	if err != nil || mode != ModeNever {
		t.Fatalf("ParseRouteMode(noWorktree=true) = %q, %v", mode, err)
	}

	mode, err = ParseRouteMode("", false, "auto", true)
	if err != nil || mode != ModeAlways {
		t.Fatalf("ParseRouteMode(legacy=true) = %q, %v", mode, err)
	}

	if _, err := ParseRouteMode("always", true, "auto", false); err == nil {
		t.Fatalf("expected conflict error when both --worktree=always and --no-worktree")
	}
}
