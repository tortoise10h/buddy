package worktree

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func TestDecideRoute_AllowDirtyMain_IdleUsesMain_BusyOrGitOpStillIsolates(t *testing.T) {
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "notes.org"), []byte("* todo\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Idle dirty main + AllowDirtyMain=true -> runs on main with DirtyFiles reported.
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:           ModeAuto,
		State:          &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:    "myapp",
		MainRepoPath:   repo,
		AllowDirtyMain: true,
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if dec.UseWorktree || dec.Target != "main" || dec.Reason != "main_idle_dirty_allowed" {
		t.Fatalf("got %+v, want main/main_idle_dirty_allowed", dec)
	}
	if len(dec.DirtyFiles) != 1 || dec.DirtyFiles[0] != "notes.org" {
		t.Fatalf("DirtyFiles = %v, want [notes.org]", dec.DirtyFiles)
	}

	// 2. Active task on main + AllowDirtyMain=true -> STILL forces worktree.
	busyState := &state.State{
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
	decBusy, err := DecideRoute(context.Background(), RouteInput{
		Mode:           ModeAuto,
		State:          busyState,
		ProjectName:    "myapp",
		MainRepoPath:   repo,
		AllowDirtyMain: true,
	})
	if err != nil {
		t.Fatalf("DecideRoute busy failed: %v", err)
	}
	if !decBusy.UseWorktree || decBusy.Target != "worktree" || decBusy.Reason != "main_active_task" {
		t.Fatalf("expected active task to override AllowDirtyMain and isolate in worktree, got %+v", decBusy)
	}

	// 3. Active untracked tab on main + AllowDirtyMain=true -> STILL forces worktree.
	untrackedState := &state.State{
		Projects: map[string]state.ProjectState{
			"myapp": {
				Name:        "myapp",
				ProjectPath: repo,
				UntrackedWindows: []state.UntrackedWindow{
					{WindowID: "win-1", Label: "manual", Cwd: repo, DetectedStatus: "running"},
				},
			},
		},
	}
	decUntracked, err := DecideRoute(context.Background(), RouteInput{
		Mode:           ModeAuto,
		State:          untrackedState,
		ProjectName:    "myapp",
		MainRepoPath:   repo,
		AllowDirtyMain: true,
	})
	if err != nil {
		t.Fatalf("DecideRoute untracked failed: %v", err)
	}
	if !decUntracked.UseWorktree || decUntracked.Reason != "main_untracked_active" {
		t.Fatalf("expected active untracked tab to override AllowDirtyMain, got %+v", decUntracked)
	}

	// 4. In-progress rebase + AllowDirtyMain=true -> STILL forces worktree.
	if err := os.WriteFile(filepath.Join(repo, ".git", "REBASE_HEAD"), []byte("abc\n"), 0644); err != nil {
		t.Fatal(err)
	}
	decGitOp, err := DecideRoute(context.Background(), RouteInput{
		Mode:           ModeAuto,
		State:          &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:    "myapp",
		MainRepoPath:   repo,
		AllowDirtyMain: true,
	})
	if err != nil {
		t.Fatalf("DecideRoute git-op failed: %v", err)
	}
	if !decGitOp.UseWorktree || decGitOp.Reason != "main_git_op_in_progress" {
		t.Fatalf("expected in-progress git op to override AllowDirtyMain, got %+v", decGitOp)
	}
}

func TestDecideRoute_DirtyIgnorePatterns(t *testing.T) {
	// 1. All dirty files ignored -> routes to main with main_idle_dirty_ignored.
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: "/repo",
		DirtyIgnore:  []string{"plans/**", "*.org", "docs/**/*.md"},
		RepoInfo: &RepoInspection{
			IsGitRepo:     true,
			IsDirty:       true,
			DirtyFiles:    []string{"plans/", "plans/roadmap.md", "notes.org", "docs/sub/guide.md", "plans/old.md -> plans/new.md"},
			CurrentBranch: "main",
		},
	})
	if err != nil {
		t.Fatalf("DecideRoute failed: %v", err)
	}
	if dec.UseWorktree || dec.Target != "main" || dec.Reason != "main_idle_dirty_ignored" {
		t.Fatalf("got %+v, want main/main_idle_dirty_ignored", dec)
	}
	if len(dec.DirtyFiles) != 0 || len(dec.IgnoredDirtyFiles) != 5 {
		t.Fatalf("unexpected dirty/ignored split: dirty=%v ignored=%v", dec.DirtyFiles, dec.IgnoredDirtyFiles)
	}

	// 2. Mix of ignored and non-ignored files (including rename crossing out of ignored dir & untracked dir vs *.md).
	decMix, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: "/repo",
		DirtyIgnore:  []string{"plans/**", "*.md"},
		RepoInfo: &RepoInspection{
			IsGitRepo:     true,
			IsDirty:       true,
			DirtyFiles:    []string{"plans/spec.md", "internal/app.go", "scratch/", "plans/a.md -> internal/a.go"},
			CurrentBranch: "main",
		},
	})
	if err != nil {
		t.Fatalf("DecideRoute mix failed: %v", err)
	}
	if !decMix.UseWorktree || decMix.Reason != "main_dirty" {
		t.Fatalf("got %+v, want worktree/main_dirty", decMix)
	}
	if len(decMix.IgnoredDirtyFiles) != 1 || decMix.IgnoredDirtyFiles[0] != "plans/spec.md" {
		t.Fatalf("IgnoredDirtyFiles = %v, want [plans/spec.md]", decMix.IgnoredDirtyFiles)
	}
	if len(decMix.DirtyFiles) != 3 {
		t.Fatalf("DirtyFiles = %v, want 3 blocking files", decMix.DirtyFiles)
	}

	// 3. Synthetic IsDirty=true with empty DirtyFiles must NOT be silently treated as ignored.
	decSynth, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeAuto,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: "/repo",
		DirtyIgnore:  []string{"plans/**"},
		RepoInfo: &RepoInspection{
			IsGitRepo: true,
			IsDirty:   true,
		},
	})
	if err != nil {
		t.Fatalf("DecideRoute synthetic failed: %v", err)
	}
	if !decSynth.UseWorktree || decSynth.Reason != "main_dirty" {
		t.Fatalf("expected synthetic dirty repo to stay worktree/main_dirty, got %+v", decSynth)
	}
}

func TestDecideRoute_ModeNever_AllowsIdleDirtyRefusesOccupiedMain(t *testing.T) {
	repo := initTestGitRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("dirty\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Idle dirty main -> ModeNever succeeds and reports dirty files.
	dec, err := DecideRoute(context.Background(), RouteInput{
		Mode:         ModeNever,
		State:        &state.State{Projects: map[string]state.ProjectState{}},
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err != nil {
		t.Fatalf("ModeNever on idle dirty main failed: %v", err)
	}
	if dec.UseWorktree || dec.Target != "main" || dec.Reason != "flag_never" || len(dec.DirtyFiles) != 1 {
		t.Fatalf("unexpected ModeNever decision: %+v", dec)
	}

	// Occupied main -> ModeNever MUST refuse concurrent writers on main.
	busyState := &state.State{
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
	_, err = DecideRoute(context.Background(), RouteInput{
		Mode:         ModeNever,
		State:        busyState,
		ProjectName:  "myapp",
		MainRepoPath: repo,
	})
	if err == nil || !strings.Contains(err.Error(), "occupied by active task") {
		t.Fatalf("expected ModeNever on occupied main to fail with occupancy error, got: %v", err)
	}
}
