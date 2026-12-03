package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tortoise10h/buddy/internal/backend"
	"github.com/tortoise10h/buddy/internal/backend/herdr"
	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/engine"
	"github.com/tortoise10h/buddy/internal/state"
)

type mockHerdrBackend struct {
	available       bool
	sessions        []backend.SessionInfo
	windowsBySess   map[string][]backend.WindowInfo
	capturesByBlock map[string]string
	statusByBlock   map[string][]backend.ProgramStatusRecord
	sentInputs      []backend.Input
	closedTargets   []string
	focusErr        error
	devSplitErr     error
	createdCounter  int
}

func (m *mockHerdrBackend) Name() string                         { return "herdr" }
func (m *mockHerdrBackend) IsAvailable(ctx context.Context) bool { return m.available }
func (m *mockHerdrBackend) EnsureSession(ctx context.Context, name, cwd string) (backend.SessionInfo, error) {
	return backend.SessionInfo{
		SessionID: "hc:" + name,
		Name:      name,
		Path:      cwd,
	}, nil
}
func (m *mockHerdrBackend) ListSessions(ctx context.Context) ([]backend.SessionInfo, error) {
	return m.sessions, nil
}
func (m *mockHerdrBackend) ListWindows(ctx context.Context, sessionID string) ([]backend.WindowInfo, error) {
	if m.windowsBySess != nil {
		return m.windowsBySess[sessionID], nil
	}
	return nil, nil
}
func (m *mockHerdrBackend) InspectWindow(ctx context.Context, sessionID, windowID string) (backend.WindowInfo, error) {
	for _, wins := range m.windowsBySess {
		for _, w := range wins {
			if w.WindowID == windowID {
				return w, nil
			}
		}
	}
	return backend.WindowInfo{}, fmt.Errorf("window %q not found", windowID)
}
func (m *mockHerdrBackend) CreateTaskWindow(ctx context.Context, sessionID, taskSlug, cwd string, agentCmd []string) (string, string, error) {
	m.createdCounter++
	id := fmt.Sprintf("t%d", m.createdCounter)
	return id, id, nil
}
func (m *mockHerdrBackend) Close(ctx context.Context, sessionID, windowID string) error {
	m.closedTargets = append(m.closedTargets, sessionID+":"+windowID)
	return nil
}
func (m *mockHerdrBackend) Focus(ctx context.Context, sessionID, windowID string) error {
	return m.focusErr
}
func (m *mockHerdrBackend) Capture(ctx context.Context, sessionID, blockID string, lines int) (string, error) {
	if m.capturesByBlock != nil {
		if out, ok := m.capturesByBlock[blockID]; ok {
			return out, nil
		}
	}
	return "", nil
}
func (m *mockHerdrBackend) Send(ctx context.Context, sessionID, blockID string, input backend.Input) error {
	m.sentInputs = append(m.sentInputs, input)
	return nil
}
func (m *mockHerdrBackend) OpenDevSplit(ctx context.Context, sessionID, blockID, cwd, cmd string) (string, error) {
	if m.devSplitErr != nil {
		return "", m.devSplitErr
	}
	return "", fmt.Errorf("herdr open dev split unsupported")
}
func (m *mockHerdrBackend) IsBlockAlive(ctx context.Context, sessionID, blockID string) (bool, error) {
	return true, nil
}
func (m *mockHerdrBackend) GetProgramStatus(ctx context.Context, sessionID, blockID string) ([]backend.ProgramStatusRecord, error) {
	if m.statusByBlock != nil {
		return m.statusByBlock[blockID], nil
	}
	return nil, nil
}

func withMockHerdr(t *testing.T, mb *mockHerdrBackend) {
	t.Helper()
	origBackend := defaultHerdrBackend
	defaultHerdrBackend = func() backend.TerminalBackend { return mb }
	t.Cleanup(func() { defaultHerdrBackend = origBackend })

	origReg := defaultRegistry
	reg := engine.NewRegistry("herdr")
	reg.Register("herdr", engine.NewTerminalEngine(mb))
	defaultRegistry = reg
	t.Cleanup(func() { defaultRegistry = origReg })
}

func TestReconcileTerminalBackend_Herdr(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	projDir := filepath.Join(tmpDir, "myproj")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}

	mb := &mockHerdrBackend{
		available: true,
		sessions: []backend.SessionInfo{
			{SessionID: "hc:myproj", Name: "myproj", Path: projDir},
		},
		windowsBySess: map[string][]backend.WindowInfo{
			"hc:myproj": {
				{WindowID: "t1", Label: "feat-reconcile", SessionID: "hc:myproj", BlockIDs: []string{"t1"}},
				{WindowID: "t2", Label: "manual-fix", SessionID: "hc:myproj", BlockIDs: []string{"t2"}},
			},
		},
		statusByBlock: map[string][]backend.ProgramStatusRecord{
			"t1": {{State: "done", Msg: "Implemented feature"}},
		},
		capturesByBlock: map[string]string{
			"t2": "Should I proceed with this change?\n> \n? for shortcuts",
		},
	}

	if err := state.MutateStateForEngine("herdr", func(s *state.State) error {
		s.RecordTask("myproj", projDir, "hc:myproj", "myproj", state.TaskState{
			TaskSlug:     "feat-reconcile",
			Engine:       "herdr",
			WindowID:     "t1",
			WindowLabel:  "feat-reconcile",
			AgentBlockID: "t1",
			Status:       "missing",
			LastSummary:  "Window closed in Herdr",
		})
		s.RecordTask("myproj", projDir, "hc:myproj", "myproj", state.TaskState{
			TaskSlug:     "feat-vanished",
			Engine:       "herdr",
			WindowID:     "t99",
			WindowLabel:  "feat-vanished",
			AgentBlockID: "t99",
			Status:       "running",
			LastSummary:  "Working",
		})
		return nil
	}); err != nil {
		t.Fatalf("seed herdr state failed: %v", err)
	}

	if err := reconcileTerminalBackend(context.Background(), "herdr", mb); err != nil {
		t.Fatalf("reconcileTerminalBackend(herdr) failed: %v", err)
	}

	st, err := state.LoadStateForEngine("herdr")
	if err != nil {
		t.Fatalf("LoadStateForEngine(herdr) failed: %v", err)
	}
	proj := st.Projects["myproj"]

	t1 := proj.Tasks["feat-reconcile"]
	if t1.Status != "ready_for_demo" || t1.LastSummary != "Implemented feature" {
		t.Errorf("feat-reconcile = %+v, want ready_for_demo / 'Implemented feature'", t1)
	}

	tGone := proj.Tasks["feat-vanished"]
	if tGone.Status != "missing" || tGone.LastSummary != "Window closed in Herdr" {
		t.Errorf("feat-vanished = %+v, want missing / 'Window closed in Herdr'", tGone)
	}

	if len(proj.UntrackedWindows) != 1 || proj.UntrackedWindows[0].WindowID != "t2" || proj.UntrackedWindows[0].DetectedStatus != "waiting_for_input" {
		t.Errorf("unexpected untracked windows: %+v", proj.UntrackedWindows)
	}
}

func TestStatusCmd_HerdrSessionLabelAndAllEngines(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	cfg := config.DefaultConfig()
	_ = config.SaveConfig(cfg)

	if err := state.MutateStateForEngine("herdr", func(s *state.State) error {
		s.Projects["empty-herdr"] = state.ProjectState{
			Name:         "empty-herdr",
			ProjectPath:  "/tmp/empty-herdr",
			RexSessionID: "hc:empty-herdr",
			Tasks:        map[string]state.TaskState{},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	cmdTable := newStatusCmd()
	cmdTable.SetArgs([]string{"--no-sync", "--engine", "herdr", "--format", "table"})
	outTable, _, err := captureOutput(t, func() error { return cmdTable.Execute() })
	if err != nil {
		t.Fatalf("status table failed: %v", err)
	}
	if !strings.Contains(outTable, "Herdr session: hc:empty-herdr") {
		t.Errorf("expected 'Herdr session: hc:empty-herdr' in table output, got:\n%s", outTable)
	}

	// Also verify --all-engines prints Herdr session for empty-herdr even when active engine is rex
	cmdAll := newStatusCmd()
	cmdAll.SetArgs([]string{"--no-sync", "--all-engines", "--engine", "rex", "--format", "table"})
	outAll, _, err := captureOutput(t, func() error { return cmdAll.Execute() })
	if err != nil {
		t.Fatalf("status --all-engines table failed: %v", err)
	}
	if !strings.Contains(outAll, "Herdr session: hc:empty-herdr") {
		t.Errorf("expected 'Herdr session: hc:empty-herdr' in --all-engines output, got:\n%s", outAll)
	}
}

func TestEnsureSessionCmd_Herdr(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	projDir := filepath.Join(tmpDir, "projects", "demo-app")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{filepath.Join(tmpDir, "projects")}
	_ = config.SaveConfig(cfg)

	mb := &mockHerdrBackend{available: true}
	withMockHerdr(t, mb)

	cmd := newEnsureSessionCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"-p", "demo-app", "--engine", "herdr"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("ensure-session --engine herdr failed: %v", err)
	}

	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid json: %v (%s)", err, out.String())
	}
	if resp["engine"] != "herdr" || resp["session_id"] != "hc:demo-app" || resp["rex_session_id"] != "hc:demo-app" {
		t.Errorf("unexpected ensure-session response: %+v", resp)
	}

	st, err := state.LoadStateForEngine("herdr")
	if err != nil {
		t.Fatal(err)
	}
	if st.Projects["demo-app"].RexSessionID != "hc:demo-app" {
		t.Errorf("expected RexSessionID=hc:demo-app, got %q", st.Projects["demo-app"].RexSessionID)
	}

	// Non-terminal engine should return a clear error
	cmdT3 := newEnsureSessionCmd()
	var errOut bytes.Buffer
	cmdT3.SetOut(&errOut)
	cmdT3.SetErr(&errOut)
	cmdT3.SetArgs([]string{"-p", "demo-app", "--engine", "t3"})
	if err := cmdT3.Execute(); err == nil || !strings.Contains(err.Error(), "does not support terminal sessions") {
		t.Errorf("expected non-terminal error for ensure-session --engine t3, got %v", err)
	}
}

func TestTaskAdoptAndLifecycle_Herdr(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	projDir := filepath.Join(tmpDir, "projects", "web")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{filepath.Join(tmpDir, "projects")}
	_ = config.SaveConfig(cfg)

	mb := &mockHerdrBackend{
		available: true,
		sessions: []backend.SessionInfo{
			{SessionID: "hc:web", Name: "web", Path: projDir},
		},
		windowsBySess: map[string][]backend.WindowInfo{
			"hc:web": {
				{WindowID: "t5", Label: "manual-hc-tab", SessionID: "hc:web", BlockIDs: []string{"t5"}},
			},
		},
		capturesByBlock: map[string]string{
			"t5": "Tests passed!\n> \n? for shortcuts",
		},
	}
	withMockHerdr(t, mb)

	// 1. Adopt window t5 under herdr
	adoptCmd := newTaskAdoptCmd()
	var adoptOut bytes.Buffer
	adoptCmd.SetOut(&adoptOut)
	adoptCmd.SetArgs([]string{"-p", "web", "-w", "t5", "-t", "hc-adopt", "--engine", "herdr"})
	if err := adoptCmd.Execute(); err != nil {
		t.Fatalf("task adopt --engine herdr failed: %v", err)
	}

	st, err := state.LoadStateForEngine("herdr")
	if err != nil {
		t.Fatal(err)
	}
	webProj := st.Projects["web"]
	adopted, err := webProj.FindTask("hc-adopt")
	if err != nil {
		t.Fatalf("adopted task missing from herdr state: %v", err)
	}
	if adopted.Engine != "herdr" || adopted.WindowID != "t5" || adopted.AgentBlockID != "t5" {
		t.Errorf("unexpected adopted herdr task: %+v", adopted)
	}

	// 2. Focus (no-op stub) succeeds cleanly
	focusCmd := newFocusCmd()
	var focusOut bytes.Buffer
	focusCmd.SetOut(&focusOut)
	focusCmd.SetArgs([]string{"-p", "web", "-t", "hc-adopt", "--engine", "herdr"})
	if err := focusCmd.Execute(); err != nil {
		t.Fatalf("focus --engine herdr failed: %v", err)
	}

	// 3. Send updates task status back to running
	sendCmd := newSendCmd()
	var sendOut bytes.Buffer
	sendCmd.SetOut(&sendOut)
	sendCmd.SetArgs([]string{"-p", "web", "-t", "hc-adopt", "--text", "run lint", "--engine", "herdr"})
	if err := sendCmd.Execute(); err != nil {
		t.Fatalf("send --engine herdr failed: %v", err)
	}
	if len(mb.sentInputs) != 1 || mb.sentInputs[0].Text != "run lint" {
		t.Errorf("expected sent input 'run lint', got %+v", mb.sentInputs)
	}

	// 4. Close calls Close("hc:web", "t5") and persists closed state
	closeCmd := newTaskCloseCmd()
	var closeOut bytes.Buffer
	closeCmd.SetOut(&closeOut)
	closeCmd.SetArgs([]string{"-p", "web", "-t", "hc-adopt", "--engine", "herdr"})
	if err := closeCmd.Execute(); err != nil {
		t.Fatalf("task close --engine herdr failed: %v", err)
	}
	if len(mb.closedTargets) != 1 || mb.closedTargets[0] != "hc:web:t5" {
		t.Errorf("expected Close(hc:web, t5), got %v", mb.closedTargets)
	}
}

func TestWatchCmd_HerdrUsesSyncHerdrFn(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	mb := &mockHerdrBackend{
		available: true,
		sessions: []backend.SessionInfo{
			{SessionID: "hc:proj-w", Name: "proj-w", Path: filepath.Join(tmpDir, "proj-w")},
		},
		windowsBySess: map[string][]backend.WindowInfo{
			"hc:proj-w": {
				{WindowID: "t1", Label: "watch-hc", SessionID: "hc:proj-w", BlockIDs: []string{"t1"}},
			},
		},
		statusByBlock: map[string][]backend.ProgramStatusRecord{
			"t1": {{State: "done", Msg: "All tests green"}},
		},
	}
	withMockHerdr(t, mb)

	origSyncHerdr := syncHerdrFn
	syncCalled := false
	syncHerdrFn = func(ctx context.Context) error {
		syncCalled = true
		return reconcileTerminalBackend(ctx, "herdr", mb)
	}
	t.Cleanup(func() { syncHerdrFn = origSyncHerdr })

	if err := state.MutateStateForEngine("herdr", func(s *state.State) error {
		s.RecordTask("proj-w", filepath.Join(tmpDir, "proj-w"), "hc:proj-w", "proj-w", state.TaskState{
			TaskSlug:     "watch-hc",
			Engine:       "herdr",
			WindowID:     "t1",
			WindowLabel:  "watch-hc",
			AgentBlockID: "t1",
			Status:       "running",
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	watchCmd := newWatchCmd()
	var out bytes.Buffer
	watchCmd.SetOut(&out)
	watchCmd.SetArgs([]string{"-p", "proj-w", "-t", "watch-hc", "--engine", "herdr", "--debounce", "1", "--interval", "0", "--timeout", "5"})
	if err := watchCmd.Execute(); err != nil {
		t.Fatalf("watch --engine herdr failed: %v", err)
	}
	if !syncCalled {
		t.Errorf("expected syncHerdrFn to be called during watch --engine herdr")
	}

	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("invalid watch JSON: %v (%s)", err, out.String())
	}
	if resp["event"] != "ready_for_demo" || resp["summary"] != "All tests green" {
		t.Errorf("unexpected watch event: %+v", resp)
	}
}

func TestRegistry_RegistersHerdrBackend(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_HERDR_APP_BIN", filepath.Join(tmpDir, "missing-herdr-app"))
	t.Setenv("BUDDY_HC_BIN", filepath.Join(tmpDir, "missing-hc"))
	t.Setenv("HC_SOCKET", filepath.Join(tmpDir, "missing.sock"))

	origReg := defaultRegistry
	defaultRegistry = nil
	t.Cleanup(func() { defaultRegistry = origReg })

	eng, err := getEngine("herdr")
	if err != nil {
		t.Fatalf("getEngine(herdr) failed: %v", err)
	}
	if eng.Name() != "herdr" {
		t.Errorf("eng.Name() = %q, want herdr", eng.Name())
	}
	if _, splitErr := eng.OpenDevSplit(context.Background(), "hc:p", "t1", "", "npm run dev"); !errors.Is(splitErr, errors.ErrUnsupported) {
		t.Errorf("expected ErrUnsupported from real HerdrBackend.OpenDevSplit, got: %v", splitErr)
	}
}

func TestDispatchCaptureDiagnoseDemo_RealHerdrBackendAdapter(t *testing.T) {
	clearAllHostSignals(t)
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)
	t.Setenv("BUDDY_ENGINE", "herdr")

	projDir := filepath.Join(tmpDir, "projects", "api")
	if err := os.MkdirAll(projDir, 0755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{filepath.Join(tmpDir, "projects")}
	_ = config.SaveConfig(cfg)

	hb := herdr.NewHerdrBackend(herdr.WithRunner(func(ctx context.Context, name string, args ...string) (string, error) {
		if len(args) == 0 {
			return "", fmt.Errorf("empty args")
		}
		switch args[0] {
		case "server":
			return `{"live":1}`, nil
		case "run":
			return `{"address":"t11","pid":1234,"state":"live"}`, nil
		case "send":
			return `{"turn":1,"started":true}`, nil
		case "read":
			return `{"text":"panic: failed to connect\n> Fix the DB config\n? for shortcuts","complete":true}`, nil
		case "get":
			return `{"address":"t11","state":"live","cwd":"` + projDir + `","labels":{"buddy.project":"api","buddy.task":"db-fix"},"status":{"state":"working","app":"agy"}}`, nil
		default:
			return `{}`, nil
		}
	}))

	origBackend := defaultHerdrBackend
	defaultHerdrBackend = func() backend.TerminalBackend { return hb }
	t.Cleanup(func() { defaultHerdrBackend = origBackend })

	origReg := defaultRegistry
	reg := engine.NewRegistry("herdr")
	reg.Register("herdr", engine.NewTerminalEngine(hb))
	defaultRegistry = reg
	t.Cleanup(func() { defaultRegistry = origReg })

	// 1. Dispatch via real HerdrBackend
	dispCmd := newDispatchCmd()
	var dispOut bytes.Buffer
	dispCmd.SetOut(&dispOut)
	dispCmd.SetArgs([]string{"-p", "api", "-t", "db-fix", "-m", "Fix the DB config", "--engine", "herdr"})
	if err := dispCmd.Execute(); err != nil {
		t.Fatalf("dispatch --engine herdr failed: %v", err)
	}
	var dispResp map[string]any
	if err := json.Unmarshal(dispOut.Bytes(), &dispResp); err != nil {
		t.Fatalf("invalid dispatch JSON: %v (%s)", err, dispOut.String())
	}
	if dispResp["status"] != "dispatched" || dispResp["window_id"] != "t11" || dispResp["agent_block_id"] != "t11" || dispResp["picked_up"] != true {
		t.Errorf("unexpected dispatch response: %+v", dispResp)
	}

	// 2. Capture works using stored hc:api session + t11 block
	capCmd := newCaptureCmd()
	capCmd.SetArgs([]string{"-p", "api", "-t", "db-fix", "--engine", "herdr"})
	capOut, _, err := captureOutput(t, func() error { return capCmd.Execute() })
	if err != nil {
		t.Fatalf("capture --engine herdr failed: %v", err)
	}
	if !strings.Contains(capOut, "panic: failed to connect") {
		t.Errorf("expected captured text in output, got: %s", capOut)
	}

	// 3. Diagnose extracts error snippet
	diagCmd := newDiagnoseCmd()
	var diagOut bytes.Buffer
	diagCmd.SetOut(&diagOut)
	diagCmd.SetArgs([]string{"-p", "api", "-t", "db-fix", "--engine", "herdr"})
	if err := diagCmd.Execute(); err != nil {
		t.Fatalf("diagnose --engine herdr failed: %v", err)
	}
	var diagResp map[string]any
	if err := json.Unmarshal(diagOut.Bytes(), &diagResp); err != nil {
		t.Fatalf("invalid diagnose JSON: %v", err)
	}
	if diagResp["snippets_found"] != float64(1) {
		t.Errorf("expected 1 snippet found, got %v", diagResp["snippets_found"])
	}

	// 4. Demo --focus-only succeeds cleanly (Focus is a no-op stub), while --cmd returns unsupported error cleanly
	demoFocus := newDemoCmd()
	var demoOut bytes.Buffer
	demoFocus.SetOut(&demoOut)
	demoFocus.SetArgs([]string{"-p", "api", "-t", "db-fix", "--focus-only", "--engine", "herdr"})
	if err := demoFocus.Execute(); err != nil {
		t.Fatalf("demo --focus-only --engine herdr failed: %v", err)
	}

	demoSplit := newDemoCmd()
	var splitErrBuf bytes.Buffer
	demoSplit.SetOut(&splitErrBuf)
	demoSplit.SetErr(&splitErrBuf)
	demoSplit.SetArgs([]string{"-p", "api", "-t", "db-fix", "--cmd", "npm run dev", "--engine", "herdr"})
	if err := demoSplit.Execute(); err == nil || !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("expected ErrUnsupported from demo --cmd on herdr, got: %v", err)
	}
}
