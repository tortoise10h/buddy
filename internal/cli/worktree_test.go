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

	// 1. Dirty worktree -> task clean --remove-worktree MUST fail and leave task in state!
	dirtyFile := filepath.Join(created.Path, "wip.txt")
	if err := os.WriteFile(dirtyFile, []byte("uncommitted\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cmd1 := newTaskCleanCmd()
	cmd1.SetArgs([]string{"-p", "myapp", "-t", "feat-clean", "--remove-worktree"})
	if err := cmd1.Execute(); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("expected dirty refusal on clean --remove-worktree, got: %v", err)
	}
	st, _ := state.LoadStateForEngine("rex")
	projAfter := st.Projects["myapp"]
	if _, err := projAfter.FindTask("feat-clean"); err != nil {
		t.Fatalf("task should remain in state after refused worktree removal: %v", err)
	}

	// 2. Clean worktree -> task clean --remove-worktree removes worktree AND cleans state!
	_ = os.Remove(dirtyFile)
	var out bytes.Buffer
	cmd2 := newTaskCleanCmd()
	cmd2.SetOut(&out)
	cmd2.SetErr(&out)
	cmd2.SetArgs([]string{"-p", "myapp", "-t", "feat-clean", "--remove-worktree", "--reason", "merged"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("clean --remove-worktree on clean wt failed: %v", err)
	}
	if _, err := os.Stat(created.Path); !os.IsNotExist(err) {
		t.Fatalf("expected worktree directory %q to be removed", created.Path)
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
