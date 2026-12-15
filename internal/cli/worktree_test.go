package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tortoise10h/buddy/internal/backend"
	"github.com/tortoise10h/buddy/internal/backend/opencode"
	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/engine"
	"github.com/tortoise10h/buddy/internal/state"
	"github.com/tortoise10h/buddy/internal/worktree"
)

type recordingTerminalBackend struct {
	mockTerminalBackend
	sessionCwds []string
	windowCwds  []string
	devSplitCwd string
	devSplitCmd string
	winSeq      int
}

func (r *recordingTerminalBackend) EnsureSession(ctx context.Context, name string, cwd string) (backend.SessionInfo, error) {
	r.sessionCwds = append(r.sessionCwds, cwd)
	return backend.SessionInfo{SessionID: "sess_rec_1", Name: name, Path: cwd}, nil
}

func (r *recordingTerminalBackend) CreateTaskWindow(ctx context.Context, sessionID, taskSlug, cwd string, agentCmd []string) (string, string, error) {
	r.winSeq++
	r.dispatched = true
	r.windowCwds = append(r.windowCwds, cwd)
	r.lastAgentCmd = append([]string(nil), agentCmd...)
	return "win_rec_" + taskSlug, "blk_rec_" + taskSlug, nil
}

func (r *recordingTerminalBackend) OpenDevSplit(ctx context.Context, sessionID, blockID, cwd, cmd string) (string, error) {
	r.devSplitCwd = cwd
	r.devSplitCmd = cmd
	return "dev_blk_1", nil
}

func initCLIGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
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
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# app\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run("add", ".")
	run("commit", "-m", "initial")
}

func TestDispatch_AutoRoutesSecondConcurrentTaskToWorktree(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "docnotate")
	initCLIGitRepo(t, repoDir)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	cfg.Worktree.PortBase = 43100
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec, engine.WithReadinessTimeout(200*time.Millisecond)))
	defaultRegistry = reg

	// 1st task on clean idle main -> routes to MAIN repo.
	var buf1 bytes.Buffer
	cmd1 := newDispatchCmd()
	cmd1.SetOut(&buf1)
	cmd1.SetErr(&buf1)
	cmd1.SetArgs([]string{"-p", "docnotate", "-t", "auth-flow", "-m", "implement OAuth login"})
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("first dispatch failed: %v", err)
	}
	var resp1 map[string]any
	if err := json.Unmarshal(buf1.Bytes(), &resp1); err != nil {
		t.Fatalf("invalid json resp1: %v\n%s", err, buf1.String())
	}
	if !worktree.SamePath(resp1["cwd"].(string), repoDir) {
		t.Fatalf("task 1 cwd = %q, want main repo %q", resp1["cwd"], repoDir)
	}
	if _, hasWT := resp1["worktree_path"]; hasWT {
		t.Fatalf("expected task 1 to run on main without worktree_path, got %v", resp1["worktree_path"])
	}

	// 2nd unrelated task while task 1 occupies main -> auto-routes to ~/.buddy/docnotate/billing-ui!
	var buf2 bytes.Buffer
	cmd2 := newDispatchCmd()
	cmd2.SetOut(&buf2)
	cmd2.SetErr(&buf2)
	cmd2.SetArgs([]string{"-p", "docnotate", "-t", "billing-ui", "-m", "build billing settings page"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("second dispatch failed: %v", err)
	}
	var resp2 map[string]any
	if err := json.Unmarshal(buf2.Bytes(), &resp2); err != nil {
		t.Fatalf("invalid json resp2: %v\n%s", err, buf2.String())
	}

	wantWT := filepath.Join(buddyDir, "worktree", "docnotate", "billing-ui")
	gotWT, _ := resp2["worktree_path"].(string)
	if !worktree.SamePath(gotWT, wantWT) {
		t.Fatalf("task 2 worktree_path = %q, want %q", gotWT, wantWT)
	}
	if resp2["branch"] != "buddy/billing-ui" {
		t.Fatalf("task 2 branch = %v, want buddy/billing-ui", resp2["branch"])
	}
	if resp2["worktree_owner"] != "buddy" {
		t.Fatalf("task 2 worktree_owner = %v, want buddy", resp2["worktree_owner"])
	}
	routing, _ := resp2["routing"].(map[string]any)
	if routing["reason"] != "main_active_task" {
		t.Fatalf("routing.reason = %v, want main_active_task", routing["reason"])
	}

	// Verify EnsureSession stayed on main repo while CreateTaskWindow got worktree cwd.
	if len(rec.sessionCwds) != 2 || !worktree.SamePath(rec.sessionCwds[1], repoDir) {
		t.Errorf("EnsureSession cwds = %v, want main repo %q", rec.sessionCwds, repoDir)
	}
	if len(rec.windowCwds) != 2 || !worktree.SamePath(rec.windowCwds[1], wantWT) {
		t.Errorf("CreateTaskWindow cwds = %v, want worktree %q", rec.windowCwds, wantWT)
	}

	// Verify buddy-ctl worktree list sees the new worktree.
	var listBuf bytes.Buffer
	listCmd := newWorktreeListCmd()
	listCmd.SetOut(&listBuf)
	listCmd.SetErr(&listBuf)
	listCmd.SetArgs([]string{"-p", "docnotate"})
	if err := listCmd.Execute(); err != nil {
		t.Fatalf("worktree list failed: %v", err)
	}
	if !strings.Contains(listBuf.String(), "billing-ui") || !strings.Contains(listBuf.String(), "buddy/billing-ui") {
		t.Errorf("unexpected worktree list output:\n%s", listBuf.String())
	}
}

func TestBatch_SameProject_FirstMainSecondWorktree(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "myapp")
	initCLIGitRepo(t, repoDir)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	cfg.Worktree.PortBase = 43200
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec, engine.WithReadinessTimeout(200*time.Millisecond)))
	defaultRegistry = reg

	batchPayload := `[
		{"project": "myapp", "task": "search-api", "prompt": "build search API"},
		{"project": "myapp", "task": "dark-theme", "prompt": "add dark theme toggle"}
	]`

	var buf bytes.Buffer
	cmd := newBatchCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--json", batchPayload})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("batch failed: %v", err)
	}

	var resp struct {
		DispatchedCount int               `json:"dispatched_count"`
		Results         []BatchTaskResult `json:"results"`
	}
	if err := json.Unmarshal(buf.Bytes(), &resp); err != nil {
		t.Fatalf("decode batch output: %v\n%s", err, buf.String())
	}
	if resp.DispatchedCount != 2 || len(resp.Results) != 2 {
		t.Fatalf("expected 2 dispatched results, got %+v", resp)
	}
	if resp.Results[0].WorktreePath != "" || !worktree.SamePath(resp.Results[0].Cwd, repoDir) {
		t.Errorf("batch item 0 should run on main repo, got %+v", resp.Results[0])
	}
	wantWT := filepath.Join(buddyDir, "worktree", "myapp", "dark-theme")
	if !worktree.SamePath(resp.Results[1].WorktreePath, wantWT) {
		t.Errorf("batch item 1 worktree_path = %q, want %q", resp.Results[1].WorktreePath, wantWT)
	}
}

func TestContextInject_SkipsWorktreeSubdirectoryOfBuddyDir(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	wtDir := filepath.Join(buddyDir, "worktree", "docnotate", "feat-auth")
	if err := os.MkdirAll(wtDir, 0755); err != nil {
		t.Fatal(err)
	}

	_ = state.MutateStateForEngine("rex", func(s *state.State) error {
		s.RecordTask("docnotate", "/repos/docnotate", "sess_1", "docnotate", state.TaskState{
			TaskSlug:    "feat-auth",
			Status:      "running",
			LastSummary: "working",
		})
		return nil
	})

	// Case 1: stdin hook payload specifies cwd inside ~/.buddy/docnotate/feat-auth -> must output {}.
	var out1 bytes.Buffer
	cmd1 := newContextInjectCmd()
	cmd1.SetIn(strings.NewReader(`{"cwd":"` + wtDir + `"}`))
	cmd1.SetOut(&out1)
	cmd1.SetErr(&out1)
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("context-inject failed: %v", err)
	}
	if strings.TrimSpace(out1.String()) != "{}" {
		t.Fatalf("expected '{}' for worktree subdir payload, got: %s", out1.String())
	}

	// Case 2: empty stdin, process cwd is inside ~/.buddy/docnotate/feat-auth -> must output {}.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(wtDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	var out2 bytes.Buffer
	cmd2 := newContextInjectCmd()
	cmd2.SetIn(strings.NewReader(""))
	cmd2.SetOut(&out2)
	cmd2.SetErr(&out2)
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("context-inject failed: %v", err)
	}
	if strings.TrimSpace(out2.String()) != "{}" {
		t.Fatalf("expected '{}' when process cwd is worktree subdir of BUDDY_DIR, got: %s", out2.String())
	}
}

func TestDemo_PassesTaskWorktreeCwdToOpenDevSplit(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	wtDir := filepath.Join(buddyDir, "worktree", "docnotate", "feat-demo")
	_ = state.MutateStateForEngine("rex", func(s *state.State) error {
		s.RecordTask("docnotate", "/repos/docnotate", "sess_1", "docnotate", state.TaskState{
			TaskSlug:     "feat-demo",
			Engine:       "rex",
			WindowID:     "win_1",
			AgentBlockID: "blk_1",
			Cwd:          wtDir,
			WorktreePath: &wtDir,
			Ports:        map[string]int{"PORT": 3010, "VITE_PORT": 3010},
			Status:       "ready_for_demo",
		})
		return nil
	})

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec))
	defaultRegistry = reg

	var out bytes.Buffer
	cmd := newDemoCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"-p", "docnotate", "-t", "feat-demo", "--cmd", "npm run dev"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("demo failed: %v", err)
	}

	if rec.devSplitCwd != wtDir {
		t.Fatalf("OpenDevSplit cwd = %q, want %q", rec.devSplitCwd, wtDir)
	}
	if !strings.Contains(rec.devSplitCmd, "PORT=3010") || !strings.Contains(rec.devSplitCmd, "VITE_PORT=3010") || !strings.HasSuffix(rec.devSplitCmd, "npm run dev") {
		t.Fatalf("OpenDevSplit cmd = %q, want PORT/VITE_PORT prefix + npm run dev", rec.devSplitCmd)
	}
}

func TestTaskClean_RemoveWorktreeFlag_RespectsDirtyGuard(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "myapp")
	initCLIGitRepo(t, repoDir)

	wtPath, _, err := worktree.ResolveWorktreePath(buddyDir, "", "myapp", "feat-clean")
	if err != nil {
		t.Fatal(err)
	}
	created, err := worktree.Create(context.Background(), worktree.CreateOptions{
		MainRepoPath: repoDir,
		TargetPath:   wtPath,
		Branch:       "buddy/feat-clean",
	})
	if err != nil {
		t.Fatal(err)
	}

	_ = state.MutateStateForEngine("rex", func(s *state.State) error {
		b := created.Branch
		p := created.Path
		s.RecordTask("myapp", repoDir, "sess_1", "myapp", state.TaskState{
			TaskSlug:      "feat-clean",
			Engine:        "rex",
			WindowID:      "win_1",
			AgentBlockID:  "blk_1",
			Cwd:           p,
			WorktreePath:  &p,
			Branch:        &b,
			WorktreeOwner: "buddy",
			BaseRef:       created.BaseRef,
			Status:        "closed",
		})
		return nil
	})

	// 1. Dirty worktree -> default task clean MUST fail and leave task in state!
	dirtyFile := filepath.Join(created.Path, "wip.txt")
	if err := os.WriteFile(dirtyFile, []byte("uncommitted\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd1 := newTaskCleanCmd()
	cmd1.SetArgs([]string{"-p", "myapp", "-t", "feat-clean"})
	if err := cmd1.Execute(); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("expected dirty refusal on default clean, got: %v", err)
	}
	st, _ := state.LoadStateForEngine("rex")
	projAfter := st.Projects["myapp"]
	if _, err := projAfter.FindTask("feat-clean"); err != nil {
		t.Fatalf("task should remain in state after refused worktree removal: %v", err)
	}

	// 2. Clean worktree (with only .buddy-setup.log) -> default task clean removes worktree AND cleans state!
	_ = os.Remove(dirtyFile)
	if err := os.WriteFile(filepath.Join(created.Path, worktree.SetupLogFile), []byte("[setup] ok\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd2 := newTaskCleanCmd()
	cmd2.SetOut(&out)
	cmd2.SetErr(&out)
	cmd2.SetArgs([]string{"-p", "myapp", "-t", "feat-clean", "--reason", "merged"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("default clean on worktree with only %s failed: %v", worktree.SetupLogFile, err)
	}
	if _, err := os.Stat(created.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory %q to be removed by default", created.Path)
	}
	if !strings.Contains(out.String(), `"worktree_removed": true`) {
		t.Errorf("expected worktree_removed=true in JSON output:\n%s", out.String())
	}
}

func TestSyncOpenCode_DiscoversSessionsInWorktreeByProjectID(t *testing.T) {
	t.Setenv("BUDDY_DIR", t.TempDir())

	fixedNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	origNow := nowFn
	nowFn = func() time.Time { return fixedNow }
	t.Cleanup(func() { nowFn = origNow })

	projDir := t.TempDir()
	wtDir := filepath.Join(t.TempDir(), "myapp", "feat-wt")

	_ = state.MutateStateForEngine("opencode", func(s *state.State) error {
		s.Projects["myapp"] = state.ProjectState{
			Name:         "myapp",
			ProjectPath:  projDir,
			RexSessionID: "proj_oc_42",
			Tasks:        map[string]state.TaskState{},
		}
		return nil
	})

	var gotProjectQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/session/active":
			_, _ = w.Write([]byte(`{"data":{"ses_wt_oob":{"type":"running"}}}`))
		case "/api/session":
			gotProjectQuery = r.URL.Query().Get("project")
			resp := map[string]any{
				"data": []opencode.SessionInfo{
					{
						ID:        "ses_wt_oob",
						ProjectID: "proj_oc_42",
						Title:     "Worktree OOB session",
						Location:  &opencode.SessionLocation{Directory: wtDir},
						Time:      opencode.SessionTime{Updated: fixedNow.UnixMilli()},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	eng := engine.NewOpenCodeEngine(
		[]opencode.ClientOption{opencode.WithEndpoint(opencode.EndpointConfig{URL: srv.URL})},
		engine.OpenCodeEngineOptions{},
	)
	if err := reconcileOpenCodeWithEngine(context.Background(), eng); err != nil {
		t.Fatalf("reconcileOpenCodeWithEngine failed: %v", err)
	}
	if gotProjectQuery != "proj_oc_42" {
		t.Fatalf("expected /api/session?project=proj_oc_42, got project=%q", gotProjectQuery)
	}

	st, _ := state.LoadStateForEngine("opencode")
	uws := st.Projects["myapp"].UntrackedWindows
	if len(uws) != 1 || uws[0].WindowID != "ses_wt_oob" || uws[0].Cwd != wtDir {
		t.Fatalf("expected untracked worktree session with Cwd=%q, got %+v", wtDir, uws)
	}
}

func TestDispatch_DryRun_DoesNotCreateWorktreeOrMutateState(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "myapp")
	initCLIGitRepo(t, repoDir)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec))
	defaultRegistry = reg

	var out bytes.Buffer
	cmd := newDispatchCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"-p", "myapp", "-t", "dry-feat", "-m", "test dry run", "--worktree", "--dry-run"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dispatch --dry-run failed: %v", err)
	}

	if rec.dispatched {
		t.Fatalf("expected dry-run not to dispatch to backend")
	}
	wantWT := filepath.Join(buddyDir, "worktree", "myapp", "dry-feat")
	if _, err := os.Stat(wantWT); !os.IsNotExist(err) {
		t.Fatalf("expected dry-run not to create worktree %q", wantWT)
	}
	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if resp["status"] != "dry_run" || resp["branch"] != "buddy/dry-feat" {
		t.Fatalf("unexpected dry-run payload: %+v", resp)
	}
}

func TestDispatch_LongScoutBrief_NoFalseCollisionWithDistinctWorktreeTask(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "lzdockel")
	initCLIGitRepo(t, repoDir)

	// Make main repo dirty (simulating uncommitted work on feat/custom-image-registry).
	if err := os.WriteFile(filepath.Join(repoDir, "registry.go"), []byte("package main\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	cfg.Worktree.PortBase = 43300
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Existing running task in a worktree whose summary mentions repo-wide vocabulary ("dashboard", "container", "stats").
	existingWT := filepath.Join(buddyDir, "worktree", "lzdockel", "container-stats-chart")
	existingBranch := "buddy/container-stats-chart"
	_ = state.MutateStateForEngine("rex", func(s *state.State) error {
		s.RecordTask("lzdockel", repoDir, "sess_lz", "lzdockel", state.TaskState{
			TaskSlug:     "container-stats-chart",
			Engine:       "rex",
			WindowID:     "win_stats",
			AgentBlockID: "blk_stats",
			Cwd:          existingWT,
			WorktreePath: &existingWT,
			Branch:       &existingBranch,
			Status:       "running",
			LastSummary:  "Add container stats chart widget to the dashboard panel",
		})
		return nil
	})

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec, engine.WithReadinessTimeout(200*time.Millisecond)))
	defaultRegistry = reg

	// Long multi-section Scout brief for a distinct feature mentioning "container" and "panel" in its body.
	longBrief := `# Objective
Add configurable auto-refresh polling interval to the main dashboard view.

## Context & Files
- Inspect internal/ui/dashboard.go, internal/ui/panel.go, and internal/docker/container.go.
- Existing container stats chart widget must remain unaffected.

## Verification
- Run go test ./... and verify refresh timer stops cleanly on exit.`

	var out bytes.Buffer
	cmd := newDispatchCmd()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{
		"-p", "lzdockel",
		"-t", "dashboard-auto-refresh",
		"-m", longBrief,
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("distinct task with long Scout brief should NOT trigger false collision, got: %v", err)
	}

	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	wantWT := filepath.Join(buddyDir, "worktree", "lzdockel", "dashboard-auto-refresh")
	gotWT, _ := resp["worktree_path"].(string)
	if !worktree.SamePath(gotWT, wantWT) {
		t.Fatalf("worktree_path = %q, want %q", gotWT, wantWT)
	}
	if resp["branch"] != "buddy/dashboard-auto-refresh" {
		t.Fatalf("branch = %v, want buddy/dashboard-auto-refresh", resp["branch"])
	}

	// Meanwhile, a prompt whose leading objective directly targets the existing slug tokens MUST still be caught.
	cmdDup := newDispatchCmd()
	cmdDup.SetArgs([]string{
		"-p", "lzdockel",
		"-t", "fix-metrics-ui",
		"-m", "Fix container stats chart rendering flicker",
	})
	if err := cmdDup.Execute(); err == nil || !strings.Contains(err.Error(), "container-stats-chart") {
		t.Fatalf("expected true same-feature lead overlap to trigger candidate collision, got: %v", err)
	}
}

func TestWorktreeCheck_CleanDirtyIgnoredAndBusy(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "docnotate")
	initCLIGitRepo(t, repoDir)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	runCheck := func() map[string]any {
		t.Helper()
		var out bytes.Buffer
		cmd := newWorktreeCheckCmd()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"-p", "docnotate", "--no-sync"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("worktree check failed: %v", err)
		}
		var resp map[string]any
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("invalid json: %v\n%s", err, out.String())
		}
		return resp
	}

	// 1. Clean idle repo.
	resp1 := runCheck()
	if resp1["can_allow_dirty_main"] != false {
		t.Fatalf("expected can_allow_dirty_main=false on clean repo, got %v", resp1["can_allow_dirty_main"])
	}
	routing1 := resp1["routing"].(map[string]any)
	if routing1["target"] != "main" || routing1["reason"] != "main_clean_idle" {
		t.Fatalf("unexpected clean routing: %+v", routing1)
	}

	// 2. Dirty idle repo (tracked README edit + untracked plans/spec.org).
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# app\nunrelated note\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "plans"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "plans", "spec.org"), []byte("* draft\n"), 0644); err != nil {
		t.Fatal(err)
	}

	resp2 := runCheck()
	if resp2["can_allow_dirty_main"] != true {
		t.Fatalf("expected can_allow_dirty_main=true on idle dirty repo, got %v", resp2["can_allow_dirty_main"])
	}
	routing2 := resp2["routing"].(map[string]any)
	if routing2["reason"] != "main_dirty" {
		t.Fatalf("routing.reason = %v, want main_dirty", routing2["reason"])
	}
	summary2, ok := routing2["dirty_summary"].(map[string]any)
	if !ok {
		t.Fatalf("expected dirty_summary in routing, got %+v", routing2)
	}
	if !strings.Contains(summary2["status_short"].(string), "README.md") ||
		!strings.Contains(summary2["diff_excerpt"].(string), "unrelated note") {
		t.Fatalf("dirty_summary missing status or diff excerpt: %+v", summary2)
	}

	// 3. Configure worktree.dirty_ignore to cover both README.md and plans/** -> routes directly to main.
	cfg.Worktree.DirtyIgnore = []string{"README.md", "plans/**"}
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	resp3 := runCheck()
	if resp3["can_allow_dirty_main"] != false {
		t.Fatalf("expected can_allow_dirty_main=false when all dirty files already ignored, got %v", resp3["can_allow_dirty_main"])
	}
	routing3 := resp3["routing"].(map[string]any)
	if routing3["target"] != "main" || routing3["reason"] != "main_idle_dirty_ignored" {
		t.Fatalf("unexpected dirty_ignore routing: %+v", routing3)
	}

	// 4. Reset dirty_ignore and add an active main task -> can_allow_dirty_main must be false.
	cfg.Worktree.DirtyIgnore = nil
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	_ = state.MutateStateForEngine("rex", func(s *state.State) error {
		s.RecordTask("docnotate", repoDir, "sess_1", "docnotate", state.TaskState{
			TaskSlug: "active-work",
			Cwd:      repoDir,
			Status:   "running",
		})
		return nil
	})
	resp4 := runCheck()
	if resp4["can_allow_dirty_main"] != false {
		t.Fatalf("expected can_allow_dirty_main=false when main is occupied, got %v", resp4["can_allow_dirty_main"])
	}
	routing4 := resp4["routing"].(map[string]any)
	if routing4["reason"] != "main_active_and_dirty" {
		t.Fatalf("routing.reason = %v, want main_active_and_dirty", routing4["reason"])
	}
}

func TestDispatch_AllowDirtyMain_RunsOnMainWhenIdleAndIsolatesWhenBusy(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "docnotate")
	initCLIGitRepo(t, repoDir)

	// Unrelated uncommitted plan file in main repo.
	if err := os.WriteFile(filepath.Join(repoDir, "notes.org"), []byte("* scratch notes\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projectsRoot}
	cfg.Worktree.PortBase = 43400
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	rec := &recordingTerminalBackend{}
	origReg := defaultRegistry
	t.Cleanup(func() { defaultRegistry = origReg })
	reg := engine.NewRegistry("rex")
	reg.Register("rex", engine.NewTerminalEngine(rec, engine.WithReadinessTimeout(200*time.Millisecond)))
	defaultRegistry = reg

	// 0. Dry-run without --allow-dirty-main reports main_dirty + can_allow_dirty_main=true + dirty_summary.
	var dryBuf bytes.Buffer
	dryCmd := newDispatchCmd()
	dryCmd.SetOut(&dryBuf)
	dryCmd.SetErr(&dryBuf)
	dryCmd.SetArgs([]string{"-p", "docnotate", "-t", "fix-nav", "-m", "fix navbar layout", "--dry-run"})
	if err := dryCmd.Execute(); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	var dryResp map[string]any
	if err := json.Unmarshal(dryBuf.Bytes(), &dryResp); err != nil {
		t.Fatalf("invalid dry-run json: %v\n%s", err, dryBuf.String())
	}
	if dryResp["can_allow_dirty_main"] != true {
		t.Fatalf("expected dry-run can_allow_dirty_main=true, got %v", dryResp["can_allow_dirty_main"])
	}
	dryRouting := dryResp["routing"].(map[string]any)
	if dryRouting["reason"] != "main_dirty" || dryRouting["dirty_summary"] == nil {
		t.Fatalf("expected main_dirty with dirty_summary, got %+v", dryRouting)
	}

	// 1. Conflicting --worktree=always + --allow-dirty-main returns error.
	conflictCmd := newDispatchCmd()
	conflictCmd.SetArgs([]string{"-p", "docnotate", "-t", "fix-nav", "-m", "fix navbar", "--worktree=always", "--allow-dirty-main"})
	if err := conflictCmd.Execute(); err == nil || !strings.Contains(err.Error(), "conflicting flags") {
		t.Fatalf("expected conflicting flags error, got: %v", err)
	}

	// 2. First dispatch with --allow-dirty-main on idle dirty main -> lands on MAIN repo.
	var buf1 bytes.Buffer
	cmd1 := newDispatchCmd()
	cmd1.SetOut(&buf1)
	cmd1.SetErr(&buf1)
	cmd1.SetArgs([]string{"-p", "docnotate", "-t", "fix-nav", "-m", "fix navbar layout", "--allow-dirty-main"})
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("first dispatch --allow-dirty-main failed: %v", err)
	}
	var resp1 map[string]any
	if err := json.Unmarshal(buf1.Bytes(), &resp1); err != nil {
		t.Fatalf("invalid json resp1: %v\n%s", err, buf1.String())
	}
	if !worktree.SamePath(resp1["cwd"].(string), repoDir) {
		t.Fatalf("task 1 cwd = %q, want main repo %q", resp1["cwd"], repoDir)
	}
	if _, hasWT := resp1["worktree_path"]; hasWT {
		t.Fatalf("expected task 1 to run on main without worktree_path, got %v", resp1["worktree_path"])
	}
	routing1 := resp1["routing"].(map[string]any)
	if routing1["reason"] != "main_idle_dirty_allowed" {
		t.Fatalf("task 1 routing.reason = %v, want main_idle_dirty_allowed", routing1["reason"])
	}

	// 3. Second concurrent dispatch ALSO passing --allow-dirty-main -> MUST still isolate into a worktree!
	var buf2 bytes.Buffer
	cmd2 := newDispatchCmd()
	cmd2.SetOut(&buf2)
	cmd2.SetErr(&buf2)
	cmd2.SetArgs([]string{"-p", "docnotate", "-t", "billing-ui", "-m", "build billing settings page", "--allow-dirty-main"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("second dispatch --allow-dirty-main failed: %v", err)
	}
	var resp2 map[string]any
	if err := json.Unmarshal(buf2.Bytes(), &resp2); err != nil {
		t.Fatalf("invalid json resp2: %v\n%s", err, buf2.String())
	}
	wantWT := filepath.Join(buddyDir, "worktree", "docnotate", "billing-ui")
	gotWT, _ := resp2["worktree_path"].(string)
	if !worktree.SamePath(gotWT, wantWT) {
		t.Fatalf("task 2 worktree_path = %q, want %q", gotWT, wantWT)
	}
	routing2 := resp2["routing"].(map[string]any)
	if routing2["reason"] != "main_active_task" {
		t.Fatalf("task 2 routing.reason = %v, want main_active_task", routing2["reason"])
	}

	// 4. --no-worktree while task 1 occupies main MUST fail rather than allowing two writers on main.
	cmd3 := newDispatchCmd()
	cmd3.SetArgs([]string{"-p", "docnotate", "-t", "search-box", "-m", "add search box", "--no-worktree"})
	if err := cmd3.Execute(); err == nil || !strings.Contains(err.Error(), "occupied by active task") {
		t.Fatalf("expected --no-worktree on occupied main to fail, got: %v", err)
	}
}

func TestTaskClean_KeepWorktreeAndFlagCompat(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "myapp")
	initCLIGitRepo(t, repoDir)

	seedWT := func(slug string) *worktree.CreateResult {
		t.Helper()
		wtPath, _, err := worktree.ResolveWorktreePath(buddyDir, "", "myapp", slug)
		if err != nil {
			t.Fatal(err)
		}
		created, err := worktree.Create(context.Background(), worktree.CreateOptions{
			MainRepoPath: repoDir,
			TargetPath:   wtPath,
			Branch:       "buddy/" + slug,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = state.MutateStateForEngine("rex", func(s *state.State) error {
			b := created.Branch
			p := created.Path
			s.RecordTask("myapp", repoDir, "sess_1", "myapp", state.TaskState{
				TaskSlug:      slug,
				Engine:        "rex",
				WindowID:      "win_" + slug,
				AgentBlockID:  "blk_" + slug,
				Cwd:           p,
				WorktreePath:  &p,
				Branch:        &b,
				WorktreeOwner: "buddy",
				BaseRef:       created.BaseRef,
				Status:        "closed",
			})
			return nil
		})
		return created
	}

	// 1. Conflicting --keep-worktree and --remove-worktree=true must return error.
	wt1 := seedWT("keep-one")
	conflictCmd := newTaskCleanCmd()
	conflictCmd.SetArgs([]string{"-p", "myapp", "-t", "keep-one", "--keep-worktree", "--remove-worktree"})
	if err := conflictCmd.Execute(); err == nil || !strings.Contains(err.Error(), "conflicting flags") {
		t.Fatalf("expected conflicting flags error, got: %v", err)
	}

	// 2. Dry-run with --keep-worktree reports would_remove_worktree=false; default dry-run reports true.
	var dryKeepOut bytes.Buffer
	dryKeepCmd := newTaskCleanCmd()
	dryKeepCmd.SetOut(&dryKeepOut)
	dryKeepCmd.SetArgs([]string{"-p", "myapp", "-t", "keep-one", "--keep-worktree", "--dry-run"})
	if err := dryKeepCmd.Execute(); err != nil {
		t.Fatalf("dry-run --keep-worktree failed: %v", err)
	}
	var dryKeepResp map[string]any
	_ = json.Unmarshal(dryKeepOut.Bytes(), &dryKeepResp)
	if dryKeepResp["would_remove_worktree"] != false {
		t.Errorf("dry-run --keep-worktree would_remove_worktree = %v, want false", dryKeepResp["would_remove_worktree"])
	}

	var dryDefOut bytes.Buffer
	dryDefCmd := newTaskCleanCmd()
	dryDefCmd.SetOut(&dryDefOut)
	dryDefCmd.SetArgs([]string{"-p", "myapp", "-t", "keep-one", "--dry-run"})
	if err := dryDefCmd.Execute(); err != nil {
		t.Fatalf("default dry-run failed: %v", err)
	}
	var dryDefResp map[string]any
	_ = json.Unmarshal(dryDefOut.Bytes(), &dryDefResp)
	if dryDefResp["would_remove_worktree"] != true {
		t.Errorf("default dry-run would_remove_worktree = %v, want true", dryDefResp["would_remove_worktree"])
	}

	// 3. --keep-worktree preserves worktree on disk while cleaning state.
	var out1 bytes.Buffer
	cmd1 := newTaskCleanCmd()
	cmd1.SetOut(&out1)
	cmd1.SetArgs([]string{"-p", "myapp", "-t", "keep-one", "--keep-worktree", "--reason", "keep checkout"})
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("clean --keep-worktree failed: %v", err)
	}
	if _, err := os.Stat(wt1.Path); err != nil {
		t.Fatalf("expected worktree %q to be preserved with --keep-worktree: %v", wt1.Path, err)
	}
	st, _ := state.LoadStateForEngine("rex")
	if _, ok := st.Projects["myapp"].Tasks["keep-one"]; ok {
		t.Errorf("expected keep-one to be removed from state")
	}

	// 4. --remove-worktree=false also preserves worktree on disk.
	wt2 := seedWT("keep-two")
	var out2 bytes.Buffer
	cmd2 := newTaskCleanCmd()
	cmd2.SetOut(&out2)
	cmd2.SetArgs([]string{"-p", "myapp", "-t", "keep-two", "--remove-worktree=false"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("clean --remove-worktree=false failed: %v", err)
	}
	if _, err := os.Stat(wt2.Path); err != nil {
		t.Fatalf("expected worktree %q to be preserved with --remove-worktree=false: %v", wt2.Path, err)
	}

	// 5. Explicit --remove-worktree remains compatible and removes worktree.
	wt3 := seedWT("compat-rm")
	var out3 bytes.Buffer
	cmd3 := newTaskCleanCmd()
	cmd3.SetOut(&out3)
	cmd3.SetArgs([]string{"-p", "myapp", "-t", "compat-rm", "--remove-worktree"})
	if err := cmd3.Execute(); err != nil {
		t.Fatalf("clean --remove-worktree failed: %v", err)
	}
	if _, err := os.Stat(wt3.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree %q to be removed", wt3.Path)
	}
}

func TestTaskClean_AllClosed_DefaultRemovesWorktreesAndSkipsDirty(t *testing.T) {
	clearAllHostSignals(t)
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_ENGINE", "rex")

	projectsRoot := t.TempDir()
	repoDir := filepath.Join(projectsRoot, "myapp")
	initCLIGitRepo(t, repoDir)

	makeWT := func(slug string) *worktree.CreateResult {
		t.Helper()
		wtPath, _, err := worktree.ResolveWorktreePath(buddyDir, "", "myapp", slug)
		if err != nil {
			t.Fatal(err)
		}
		created, err := worktree.Create(context.Background(), worktree.CreateOptions{
			MainRepoPath: repoDir,
			TargetPath:   wtPath,
			Branch:       "buddy/" + slug,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = state.MutateStateForEngine("rex", func(s *state.State) error {
			b := created.Branch
			p := created.Path
			s.RecordTask("myapp", repoDir, "sess_1", "myapp", state.TaskState{
				TaskSlug:      slug,
				Engine:        "rex",
				WindowID:      "win_" + slug,
				AgentBlockID:  "blk_" + slug,
				Cwd:           p,
				WorktreePath:  &p,
				Branch:        &b,
				WorktreeOwner: "buddy",
				BaseRef:       created.BaseRef,
				Status:        "closed",
			})
			return nil
		})
		return created
	}

	wtClean := makeWT("wt-clean")
	// Add .buddy-setup.log to wtClean — must still be treated as clean and removed.
	if err := os.WriteFile(filepath.Join(wtClean.Path, worktree.SetupLogFile), []byte("log\n"), 0644); err != nil {
		t.Fatal(err)
	}

	wtDirty := makeWT("wt-dirty")
	if err := os.WriteFile(filepath.Join(wtDirty.Path, "uncommitted.go"), []byte("package x\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run should preview cleaning wt-clean and skipping wt-dirty without touching disk.
	var dryOut bytes.Buffer
	dryCmd := newTaskCleanCmd()
	dryCmd.SetOut(&dryOut)
	dryCmd.SetArgs([]string{"--all-closed", "--dry-run"})
	if err := dryCmd.Execute(); err != nil {
		t.Fatalf("all-closed dry-run failed: %v", err)
	}
	var dryResp map[string]any
	_ = json.Unmarshal(dryOut.Bytes(), &dryResp)
	if dryResp["count"] != float64(1) || dryResp["skipped_count"] != float64(1) {
		t.Fatalf("expected dry-run count=1 skipped_count=1, got: %s", dryOut.String())
	}
	if _, err := os.Stat(wtClean.Path); err != nil {
		t.Fatalf("dry-run must not remove %q", wtClean.Path)
	}

	// 2. Real --all-closed removes wt-clean (and its worktree), skips wt-dirty (keeping state + worktree).
	var out bytes.Buffer
	cmd := newTaskCleanCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--all-closed", "--reason", "eod"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("all-closed failed: %v", err)
	}
	var resp map[string]any
	_ = json.Unmarshal(out.Bytes(), &resp)
	if resp["count"] != float64(1) || resp["skipped_count"] != float64(1) {
		t.Fatalf("expected count=1 skipped_count=1, got: %s", out.String())
	}
	if _, err := os.Stat(wtClean.Path); !os.IsNotExist(err) {
		t.Fatalf("expected wt-clean directory %q to be removed", wtClean.Path)
	}
	if _, err := os.Stat(wtDirty.Path); err != nil {
		t.Fatalf("expected wt-dirty directory %q to remain on disk", wtDirty.Path)
	}

	st, _ := state.LoadStateForEngine("rex")
	if _, ok := st.Projects["myapp"].Tasks["wt-clean"]; ok {
		t.Errorf("wt-clean should be removed from state")
	}
	if _, ok := st.Projects["myapp"].Tasks["wt-dirty"]; !ok {
		t.Errorf("wt-dirty should remain in state when skipped for dirty worktree")
	}

	// 3. --all-closed --keep-worktree cleans wt-dirty from state while preserving its dirty worktree.
	var keepOut bytes.Buffer
	keepCmd := newTaskCleanCmd()
	keepCmd.SetOut(&keepOut)
	keepCmd.SetArgs([]string{"--all-closed", "--keep-worktree"})
	if err := keepCmd.Execute(); err != nil {
		t.Fatalf("all-closed --keep-worktree failed: %v", err)
	}
	if _, err := os.Stat(wtDirty.Path); err != nil {
		t.Fatalf("expected wt-dirty directory %q to remain with --keep-worktree", wtDirty.Path)
	}
	st2, _ := state.LoadStateForEngine("rex")
	if _, ok := st2.Projects["myapp"].Tasks["wt-dirty"]; ok {
		t.Errorf("wt-dirty should be cleaned from state with --keep-worktree")
	}
}
