package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/setup"
)

func isolateConfigTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("BUDDY_DIR", t.TempDir())
	t.Setenv("BUDDY_ENGINE", "")
	t.Setenv("REX_SESSION_ID", "")
	t.Setenv("REX_WINDOW_ID", "")
	t.Setenv("REX_BLOCK_ID", "")
	t.Setenv("HC_TERMINAL_ID", "")
	t.Setenv("HC_SESSION", "")
	t.Setenv("HC_SOCKET", "")
	t.Setenv("OPENCODE_SESSION_ID", "")
	t.Setenv("__CFBundleIdentifier", "")
	t.Setenv("T3_THREAD_ID", "")
	t.Setenv("T3_PROJECT_ID", "")
}

func runConfigCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newConfigCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestConfigCmd_HelpIncludesExamples(t *testing.T) {
	isolateConfigTestEnv(t)

	out, err := runConfigCmd(t, "--help")
	if err != nil {
		t.Fatalf("config --help failed: %v", err)
	}
	for _, want := range []string{"tui", "keys", "agents", "engines.rex.worker_agent", "notifications.desktop_enabled"} {
		if !strings.Contains(out, want) {
			t.Errorf("config --help missing %q:\n%s", want, out)
		}
	}

	setHelp, err := runConfigCmd(t, "set", "--help")
	if err != nil {
		t.Fatalf("config set --help failed: %v", err)
	}
	for _, want := range []string{
		"engines.rex.orchestrator_agent",
		"engines.rex.worker_agent",
		"engines.herdr.worker_agent",
		"engines.t3.provider",
		"engines.t3.model",
		"notifications.desktop_enabled",
		"worktree.mode",
	} {
		if !strings.Contains(setHelp, want) {
			t.Errorf("config set --help missing %q:\n%s", want, setHelp)
		}
	}
}

func TestConfigCmd_ShowGetSet(t *testing.T) {
	isolateConfigTestEnv(t)

	// Set string, bool, int, and JSON array values
	if _, err := runConfigCmd(t, "set", "engines.rex.worker_agent", "pi"); err != nil {
		t.Fatalf("set worker_agent failed: %v", err)
	}
	if _, err := runConfigCmd(t, "set", "notifications.desktop_enabled", "true"); err != nil {
		t.Fatalf("set desktop_enabled failed: %v", err)
	}
	if _, err := runConfigCmd(t, "set", "notifications.poll_interval_seconds", "10"); err != nil {
		t.Fatalf("set poll_interval_seconds failed: %v", err)
	}
	if _, err := runConfigCmd(t, "set", "agents.agy.command", `["agy","--model","hydrogen"]`); err != nil {
		t.Fatalf("set agents.agy.command failed: %v", err)
	}

	// Verify via get
	getOut, err := runConfigCmd(t, "get", "engines.rex.worker_agent")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	var gotResp map[string]any
	if err := json.Unmarshal([]byte(getOut), &gotResp); err != nil {
		t.Fatalf("unmarshal get output: %v", err)
	}
	if gotResp["value"] != "pi" {
		t.Fatalf("expected value=pi, got %v", gotResp["value"])
	}

	// Verify persisted config directly
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if !cfg.DesktopNotificationsEnabled() {
		t.Fatalf("expected desktop_enabled=true")
	}
	if got := cfg.Agents["agy"].Command; len(got) != 3 || got[2] != "hydrogen" {
		t.Fatalf("expected agents.agy.command=[agy --model hydrogen], got %v", got)
	}

	// Verify show outputs valid JSON
	showOut, err := runConfigCmd(t, "show")
	if err != nil {
		t.Fatalf("show failed: %v", err)
	}
	var parsed config.Config
	if err := json.Unmarshal([]byte(showOut), &parsed); err != nil {
		t.Fatalf("unmarshal show output: %v", err)
	}
	if parsed.Engines["rex"].WorkerAgent != "pi" {
		t.Fatalf("expected rex worker_agent=pi in show, got %q", parsed.Engines["rex"].WorkerAgent)
	}
}

func TestConfigCmd_Keys(t *testing.T) {
	isolateConfigTestEnv(t)

	// Default table output
	tableOut, err := runConfigCmd(t, "keys")
	if err != nil {
		t.Fatalf("config keys failed: %v", err)
	}
	for _, want := range []string{
		"Active engine: rex",
		"KEY",
		"default_engine",
		"engines.rex.orchestrator_agent",
		"engines.rex.worker_agent",
		"notifications.desktop_enabled",
		"agents.<agent>.command",
	} {
		if !strings.Contains(tableOut, want) {
			t.Errorf("config keys table missing %q:\n%s", want, tableOut)
		}
	}

	// JSON output with --engine herdr
	jsonOut, err := runConfigCmd(t, "keys", "--engine", "herdr", "--json")
	if err != nil {
		t.Fatalf("config keys --engine herdr --json failed: %v", err)
	}
	var payload struct {
		Engine string          `json:"engine"`
		Keys   []ConfigKeyInfo `json:"keys"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &payload); err != nil {
		t.Fatalf("unmarshal keys JSON: %v", err)
	}
	if payload.Engine != "herdr" {
		t.Fatalf("expected engine=herdr, got %q", payload.Engine)
	}
	foundHerdrWorker := false
	for _, k := range payload.Keys {
		if k.Key == "engines.herdr.worker_agent" {
			foundHerdrWorker = true
			if k.Current != "agy" {
				t.Errorf("expected engines.herdr.worker_agent current=agy, got %v", k.Current)
			}
		}
	}
	if !foundHerdrWorker {
		t.Fatalf("expected engines.herdr.worker_agent in keys output")
	}

	// Invalid engine error
	if _, err := runConfigCmd(t, "keys", "--engine", "invalid-eng"); err == nil {
		t.Fatalf("expected error for invalid --engine")
	}

	// Invalid format error
	if _, err := runConfigCmd(t, "keys", "--format", "xml"); err == nil {
		t.Fatalf("expected error for invalid --format")
	}
}

func TestConfigCmd_Agents(t *testing.T) {
	isolateConfigTestEnv(t)

	// 1. Inspect mode
	inspectOut, err := runConfigCmd(t, "agents")
	if err != nil {
		t.Fatalf("config agents inspect failed: %v", err)
	}
	var inspectResp map[string]any
	if err := json.Unmarshal([]byte(inspectOut), &inspectResp); err != nil {
		t.Fatalf("unmarshal agents inspect: %v", err)
	}
	if inspectResp["engine"] != "rex" || inspectResp["worker_agent"] != "agy" {
		t.Fatalf("unexpected inspect response: %+v", inspectResp)
	}

	// 2. Update worker on active engine (rex)
	updateOut, err := runConfigCmd(t, "agents", "--worker", "opencode")
	if err != nil {
		t.Fatalf("config agents --worker failed: %v", err)
	}
	var updateResp map[string]any
	if err := json.Unmarshal([]byte(updateOut), &updateResp); err != nil {
		t.Fatalf("unmarshal update output: %v", err)
	}
	if updateResp["engine"] != "rex" || updateResp["worker_agent"] != "opencode" || updateResp["orchestrator_agent"] != "agy" {
		t.Fatalf("unexpected update response: %+v", updateResp)
	}

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.GetEffectiveWorkerAgent("rex") != "opencode" {
		t.Fatalf("expected persisted rex worker_agent=opencode, got %q", cfg.GetEffectiveWorkerAgent("rex"))
	}
	// herdr should remain unchanged
	if cfg.GetEffectiveWorkerAgent("herdr") != "agy" {
		t.Fatalf("expected herdr worker_agent unchanged (agy), got %q", cfg.GetEffectiveWorkerAgent("herdr"))
	}

	// 3. Update specific engine (--engine herdr)
	if _, err := runConfigCmd(t, "agents", "--engine", "herdr", "--orchestrator", "claude", "--worker", "pi"); err != nil {
		t.Fatalf("config agents --engine herdr failed: %v", err)
	}
	cfg, _ = config.LoadConfig()
	if cfg.GetEffectiveOrchestratorAgent("herdr") != "claude" || cfg.GetEffectiveWorkerAgent("herdr") != "pi" {
		t.Fatalf("expected herdr claude/pi, got %q/%q", cfg.GetEffectiveOrchestratorAgent("herdr"), cfg.GetEffectiveWorkerAgent("herdr"))
	}

	// 4. Update all terminal engines (--all-engines)
	if _, err := runConfigCmd(t, "agents", "--all-engines", "--orchestrator", "agy", "--worker", "agy"); err != nil {
		t.Fatalf("config agents --all-engines failed: %v", err)
	}
	cfg, _ = config.LoadConfig()
	for _, eng := range []string{"rex", "herdr", "wezterm"} {
		if cfg.GetEffectiveOrchestratorAgent(eng) != "agy" || cfg.GetEffectiveWorkerAgent(eng) != "agy" {
			t.Fatalf("expected %s agy/agy after --all-engines, got %q/%q", eng, cfg.GetEffectiveOrchestratorAgent(eng), cfg.GetEffectiveWorkerAgent(eng))
		}
	}

	// 5. Reject mutating non-terminal engine
	if _, err := runConfigCmd(t, "agents", "--engine", "t3", "--worker", "agy"); err == nil {
		t.Fatalf("expected error when mutating non-terminal engine t3")
	}
	if _, err := runConfigCmd(t, "agents", "--engine", "opencode", "--worker", "agy"); err == nil {
		t.Fatalf("expected error when mutating non-terminal engine opencode")
	}
}

func TestConfigCmd_Tui_NonTTYRejected(t *testing.T) {
	isolateConfigTestEnv(t)

	origTTY := configTuiIsTTY
	origRun := configTuiRunFn
	t.Cleanup(func() {
		configTuiIsTTY = origTTY
		configTuiRunFn = origRun
	})

	configTuiIsTTY = func() bool { return false }
	called := false
	configTuiRunFn = func(_ context.Context, _ setup.Options) (*setup.Result, error) {
		called = true
		return &setup.Result{}, nil
	}

	_, err := runConfigCmd(t, "tui")
	if err == nil {
		t.Fatalf("expected error when stdin/stdout is not a TTY")
	}
	if !strings.Contains(err.Error(), "requires an interactive terminal") {
		t.Fatalf("unexpected non-TTY error: %v", err)
	}
	if called {
		t.Fatalf("setup.Run should not be invoked when not a TTY")
	}
}

func TestConfigCmd_Tui_DefaultsOnlyFlagsAndAbort(t *testing.T) {
	isolateConfigTestEnv(t)

	origTTY := configTuiIsTTY
	origRun := configTuiRunFn
	t.Cleanup(func() {
		configTuiIsTTY = origTTY
		configTuiRunFn = origRun
	})
	configTuiIsTTY = func() bool { return true }

	// 1. Default invocation scopes to engines & agents without touching skills/hooks
	var captured setup.Options
	configTuiRunFn = func(_ context.Context, opts setup.Options) (*setup.Result, error) {
		captured = opts
		return &setup.Result{
			Status:            "ok",
			DefaultEngine:     "rex",
			SelectedEngines:   []string{"rex"},
			OrchestratorAgent: "agy",
			WorkerAgent:       "pi",
			ConfigPath:        "/tmp/buddy/config.json",
		}, nil
	}

	out, err := runConfigCmd(t, "tui")
	if err != nil {
		t.Fatalf("config tui failed: %v", err)
	}
	if !reflect.DeepEqual(captured.Only, []string{"engines", "agents"}) {
		t.Fatalf("default Only = %v, want [engines agents]", captured.Only)
	}
	if !captured.SkipSkills || !captured.SkipHooks {
		t.Fatalf("expected SkipSkills=true and SkipHooks=true by default, got SkipSkills=%v SkipHooks=%v", captured.SkipSkills, captured.SkipHooks)
	}
	if !strings.Contains(out, "Buddy configuration updated!") || !strings.Contains(out, "Worker agent:       pi") {
		t.Fatalf("unexpected config tui summary:\n%s", out)
	}

	// 2. Custom --only projects,engines,agents
	_, err = runConfigCmd(t, "tui", "--only", "projects,engines,agents")
	if err != nil {
		t.Fatalf("config tui --only failed: %v", err)
	}
	if !reflect.DeepEqual(captured.Only, []string{"projects", "engines", "agents"}) {
		t.Fatalf("custom Only = %v, want [projects engines agents]", captured.Only)
	}
	if !captured.SkipSkills || !captured.SkipHooks {
		t.Fatalf("expected SkipSkills=true and SkipHooks=true for projects,engines,agents")
	}

	// 3. User abort exits cleanly without error
	configTuiRunFn = func(_ context.Context, _ setup.Options) (*setup.Result, error) {
		return nil, setup.ErrAborted
	}
	abortOut, err := runConfigCmd(t, "tui")
	if err != nil {
		t.Fatalf("expected nil error on ErrAborted, got: %v", err)
	}
	if !strings.Contains(abortOut, "Configuration cancelled") {
		t.Fatalf("expected cancellation message, got:\n%s", abortOut)
	}
}
