package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"github.com/tortoise10h/buddy/internal/config"
)

func TestRun_InteractiveWizardAddDirLoopAndPerEngineConfig(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	// Existing root with 2 repos + a second dir to add via "+ Add directory..." loop
	rootA := filepath.Join(tmpHome, "Dev", "Personal", "Projects")
	rootB := filepath.Join(tmpHome, "WorkRepos")
	_ = os.MkdirAll(filepath.Join(rootA, "docnotate"), 0755)
	_ = os.MkdirAll(filepath.Join(rootA, "buddy"), 0755)
	_ = os.MkdirAll(filepath.Join(rootB, "api-srv"), 0755)

	mock := &MockPrompter{
		Interactive: true,
		// Iteration 1: user has rootA checked and presses '+' (AddRequested: true)
		// Iteration 2: user confirms both rootA and newly added rootB with Enter
		DirPickerResp: []DirPickerResp{
			{Selected: []string{rootA}, AddRequested: true},
			{Selected: []string{rootA, rootB}, AddRequested: false},
		},
		InputResp: []string{rootB},
		ConfigFormFn: func(st *ConfigFormState) error {
			// Step 2: user chooses rex + t3 (NOT opencode)
			st.SelectedEngines = []string{"rex", "t3"}
			// Step 3: rex custom orchestrator + agy worker + t3 model
			st.OrchestratorAgent = CustomSentinel
			st.OrchestratorCustom = "my-orch"
			st.WorkerAgent = "agy"
			st.T3ModelSpec = "antigravity/gemini-3.8-flash-medium"
			// Step 4: skip advanced (ConfigureAdvanced stays false -> notifications disabled)
			return nil
		},
	}

	lookPath := func(name string) (string, error) {
		switch name {
		case "rex", "t3", "agy", "buddy-ctl", "buddy":
			return "/usr/local/bin/" + name, nil
		default:
			return "", os.ErrNotExist
		}
	}

	var out bytes.Buffer
	res, err := Run(context.Background(), Options{
		Version:  "v0.2.0",
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Getenv:   func(string) string { return "" },
		LookPath: lookPath,
		Out:      &out,
		Prompter: mock,
	})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}

	if mock.DirPickerCalls != 2 {
		t.Fatalf("expected 2 PickDirectories calls for '+' add-dir loop, got %d", mock.DirPickerCalls)
	}
	// Ensure no '+ Add directory...' checkbox option was injected into the list
	for _, req := range mock.DirPickerReqs {
		for _, opt := range req.Options {
			if opt.Label == "+ Add directory..." {
				t.Fatalf("'+ Add directory...' must not appear as a checkbox option")
			}
		}
	}
	// Ensure the second PickDirectories call shows rootB pre-selected
	if len(mock.DirPickerReqs) >= 2 {
		foundB := false
		for _, opt := range mock.DirPickerReqs[1].Options {
			if opt.Value == rootB && opt.Selected {
				foundB = true
			}
		}
		if !foundB {
			t.Fatalf("expected newly added %q to be pre-selected on return to directory list: %+v", rootB, mock.DirPickerReqs[1].Options)
		}
	}
	if mock.InputCalls != 1 {
		t.Fatalf("expected 1 Input call for add-dir, got %d", mock.InputCalls)
	}
	if !reflect.DeepEqual(res.ProjectsRoots, []string{rootA, rootB}) {
		t.Fatalf("ProjectsRoots = %v, want [%s %s]", res.ProjectsRoots, rootA, rootB)
	}
	if res.DiscoveredRepos != 3 {
		t.Fatalf("DiscoveredRepos = %d, want 3", res.DiscoveredRepos)
	}
	if res.DefaultEngine != "rex" {
		t.Fatalf("DefaultEngine = %q, want rex", res.DefaultEngine)
	}
	if res.OrchestratorAgent != "my-orch" || res.WorkerAgent != "agy" {
		t.Fatalf("agents = %q/%q, want my-orch/agy", res.OrchestratorAgent, res.WorkerAgent)
	}
	if res.T3Provider != "antigravity" || res.T3Model != "gemini-3.8-flash-medium" {
		t.Fatalf("T3 = %q/%q, want antigravity/gemini-3.8-flash-medium", res.T3Provider, res.T3Model)
	}
	if res.NotificationsEnabled {
		t.Fatalf("expected NotificationsEnabled=false when Step 4 advanced skipped")
	}
	if res.ConfigPath != filepath.Join(buddyDir, "config.json") {
		t.Fatalf("ConfigPath = %q", res.ConfigPath)
	}

	// Verify persisted config & assets
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.GetEffectiveOrchestratorAgent("rex") != "my-orch" {
		t.Fatalf("saved orchestrator = %q, want my-orch", cfg.GetEffectiveOrchestratorAgent("rex"))
	}
	if v, _ := cfg.Notifications["desktop_enabled"].(bool); v {
		t.Fatalf("expected saved notifications.desktop_enabled=false")
	}
	if _, err := os.Stat(filepath.Join(buddyDir, "AGENTS.md")); err != nil {
		t.Fatalf("AGENTS.md not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(buddyDir, ".agents", "hooks.json")); err != nil {
		t.Fatalf("hooks.json not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpHome, ".agents", "skills", "buddy", "SKILL.md")); err != nil {
		t.Fatalf("universal SKILL.md not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmpHome, ".agents", "skills", "buddy-config", "SKILL.md")); err != nil {
		t.Fatalf("universal buddy-config SKILL.md not created: %v", err)
	}
}

func TestDeriveDefaultEngine_PrefersHostThenFirstInstalled(t *testing.T) {
	st := &ConfigFormState{
		Probe: &ProbeResult{
			DetectedHost: "opencode",
			HasRex:       true,
			HasOpenCode:  true,
			HasT3:        false,
		},
		SelectedEngines: []string{"rex", "opencode"},
	}
	if got := st.DeriveDefaultEngine(); got != "opencode" {
		t.Fatalf("DeriveDefaultEngine (host selected) = %q, want opencode", got)
	}

	st.Probe.DetectedHost = "unknown"
	st.SelectedEngines = []string{"t3", "opencode"}
	if got := st.DeriveDefaultEngine(); got != "opencode" {
		t.Fatalf("DeriveDefaultEngine (first installed) = %q, want opencode", got)
	}
}

func TestBuildPlatformOptions_ExcludesWezTermAndMarksCurrent(t *testing.T) {
	opts := buildPlatformOptions(&ProbeResult{HasRex: true, HasHerdr: true, HasWezTerm: true, HasOpenCode: true}, []string{"rex", "herdr"}, "herdr", true)
	if len(opts) != 4 {
		t.Fatalf("expected 4 platform options (rex, herdr, opencode, t3), got %d", len(opts))
	}
	hasHerdrCurrent := false
	for _, o := range opts {
		if o.Value == "wezterm" {
			t.Fatalf("wezterm must not appear in Step 2 platform options")
		}
		if o.Value == "herdr" {
			if strings.Contains(o.Key, "[current]") && strings.Contains(o.Key, "\x1b[1m") {
				hasHerdrCurrent = true
			}
		} else if strings.Contains(o.Key, "[current]") {
			t.Fatalf("non-current platform %q should not be marked [current]: %q", o.Value, o.Key)
		}
	}
	if !hasHerdrCurrent {
		t.Fatalf("expected herdr platform option to include bold [current] marker")
	}

	// Accessible (plain) mode renders [current] without ANSI escapes
	plainOpts := buildPlatformOptions(&ProbeResult{HasRex: true, HasHerdr: true}, []string{"herdr"}, "herdr", false)
	for _, o := range plainOpts {
		if o.Value == "herdr" {
			if !strings.Contains(o.Key, "[current]") || strings.Contains(o.Key, "\x1b[") {
				t.Fatalf("expected plain [current] without ANSI escapes, got %q", o.Key)
			}
		}
	}
}

func TestBuildHarnessOptions_MarksCurrentChoice(t *testing.T) {
	probe := &ProbeResult{
		HomeDir:            "/Users/test",
		InstalledHarnesses: []string{"agy", "opencode", "pi"},
		HarnessPaths: map[string]string{
			"agy":      "/usr/local/bin/agy",
			"opencode": "/usr/local/bin/opencode",
			"pi":       "/usr/local/bin/pi",
		},
	}

	opts := buildHarnessOptions(probe, "opencode", "opencode", true)
	foundCurrent := false
	for _, o := range opts {
		if o.Value == "opencode" {
			if !strings.Contains(o.Key, "[current]") || !strings.Contains(o.Key, "\x1b[1m") {
				t.Fatalf("expected opencode option to have bold [current] marker, got %q", o.Key)
			}
			// Verify huh '/' filter substring matching still matches both harness name and current
			if !strings.Contains(strings.ToLower(o.Key), "opencode") || !strings.Contains(strings.ToLower(o.Key), "current") {
				t.Fatalf("expected opencode option key to remain filterable, got %q", o.Key)
			}
			foundCurrent = true
		} else if strings.Contains(o.Key, "[current]") {
			t.Fatalf("unexpected [current] marker on %q: %q", o.Value, o.Key)
		}
	}
	if !foundCurrent {
		t.Fatalf("expected opencode option in harness list")
	}

	// Custom configured harness not on PATH also gets [current]
	customOpts := buildHarnessOptions(probe, "my-agent", "my-agent", false)
	foundCustom := false
	for _, o := range customOpts {
		if o.Value == "my-agent" && strings.Contains(o.Key, "[current]") && !strings.Contains(o.Key, "\x1b[") {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom configured harness to be marked plain [current]")
	}

	// Fresh install (configured == "") marks nothing as [current]
	freshOpts := buildHarnessOptions(probe, "agy", "", true)
	for _, o := range freshOpts {
		if strings.Contains(o.Key, "[current]") {
			t.Fatalf("fresh install should not mark %q as [current]: %q", o.Value, o.Key)
		}
	}
}

func TestComputeFormSteps_AccurateSubsetNumbering(t *testing.T) {
	// Full setup -> 5 steps
	total, plat, cfg, adv := computeFormSteps(&ConfigFormState{
		ShowProjects: true,
		ShowEngines:  true,
		ShowAgents:   true,
		ShowAdvanced: true,
	})
	if total != 5 || plat != 2 || cfg != 3 || adv != 4 {
		t.Fatalf("full setup steps = (%d,%d,%d,%d), want (5,2,3,4)", total, plat, cfg, adv)
	}

	// config tui default (engines + agents) -> 2 steps
	total, plat, cfg, _ = computeFormSteps(&ConfigFormState{
		ShowEngines: true,
		ShowAgents:  true,
	})
	if total != 2 || plat != 1 || cfg != 2 {
		t.Fatalf("engines+agents steps = (%d,%d,%d), want (2,1,2)", total, plat, cfg)
	}
	if got := stepTitle(plat, total, "Platforms"); got != "Step 1/2 · Platforms" {
		t.Fatalf("stepTitle = %q, want Step 1/2 · Platforms", got)
	}

	// agents only -> 1 step (no Step 1/1 prefix)
	total, _, cfg, _ = computeFormSteps(&ConfigFormState{ShowAgents: true})
	if total != 1 || cfg != 1 {
		t.Fatalf("agents-only steps = (%d,%d), want (1,1)", total, cfg)
	}
	if got := stepTitle(cfg, total, "Terminal worker agent"); got != "Terminal worker agent" {
		t.Fatalf("single-step title = %q, want Terminal worker agent", got)
	}
}

func TestMultiSelectHeight_AccountsForHeaderOffset(t *testing.T) {
	if got := multiSelectHeight(3, true); got != 5 {
		t.Fatalf("multiSelectHeight(3, true) = %d, want 5 (3 options + 2 header lines)", got)
	}
	if got := multiSelectHeight(3, false); got != 4 {
		t.Fatalf("multiSelectHeight(3, false) = %d, want 4 (3 options + 1 title line)", got)
	}
	if got := multiSelectHeight(20, true); got != 14 {
		t.Fatalf("multiSelectHeight(20, true) = %d, want 14 (capped at 12 + 2)", got)
	}
}

func TestDirPickerModel_InterceptsPlusAndA(t *testing.T) {
	for _, keyStr := range []string{"+", "a"} {
		var vals []string
		ms := huh.NewMultiSelect[string]().
			Title("Step 1/5 · Project directories").
			Options(huh.NewOption("~/Dev", "/tmp/dev").Selected(true)).
			Filterable(false).
			Value(&vals)
		form := huh.NewForm(huh.NewGroup(ms))
		m := &dirPickerModel{form: form, ms: ms}

		updated, cmd := m.Update(tea.KeyPressMsg{Code: rune(keyStr[0]), Text: keyStr})
		dm := updated.(*dirPickerModel)
		if !dm.addRequested {
			t.Fatalf("pressing %q should set addRequested=true", keyStr)
		}
		if cmd == nil {
			t.Fatalf("pressing %q should return tea.Quit cmd", keyStr)
		}
	}
}

func TestRun_AbortLeavesZeroMutations(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	rootA := filepath.Join(tmpHome, "Projects")
	_ = os.MkdirAll(filepath.Join(rootA, "app1"), 0755)

	mock := &MockPrompter{
		Interactive:   true,
		DirPickerResp: []DirPickerResp{{Selected: []string{rootA}}},
		AbortAtStep:   "configform",
	}

	_, err := Run(context.Background(), Options{
		Version:  "v0.2.0",
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Out:      &bytes.Buffer{},
		Prompter: mock,
	})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("expected ErrAborted, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(buddyDir, "config.json")); !os.IsNotExist(statErr) {
		t.Fatalf("aborted setup must not write config.json")
	}
	if _, statErr := os.Stat(filepath.Join(buddyDir, "AGENTS.md")); !os.IsNotExist(statErr) {
		t.Fatalf("aborted setup must not write AGENTS.md")
	}
}

func TestRun_NonInteractiveEnvAndUpgradePreservesChoices(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	envMap := map[string]string{
		"BUDDY_PROJECTS_ROOTS":     filepath.Join(tmpHome, "r1") + ":" + filepath.Join(tmpHome, "r2"),
		"BUDDY_DEFAULT_ENGINE":     "opencode",
		"BUDDY_ORCHESTRATOR_AGENT": "opencode",
		"BUDDY_WORKER_AGENT":       "pi",
		"BUDDY_T3_MODEL":           "anthropic/claude-sonnet-4",
	}
	getenv := func(k string) string { return envMap[k] }

	res, err := Run(context.Background(), Options{
		Version:        "v0.2.0",
		NonInteractive: true,
		HomeDir:        tmpHome,
		BuddyDir:       buddyDir,
		Getenv:         getenv,
		LookPath:       func(string) (string, error) { return "", os.ErrNotExist },
		Out:            &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("non-interactive Run failed: %v", err)
	}
	if res.DefaultEngine != "opencode" || res.OrchestratorAgent != "opencode" || res.WorkerAgent != "pi" {
		t.Fatalf("unexpected non-interactive result: %+v", res)
	}
	if res.T3Provider != "anthropic" || res.T3Model != "claude-sonnet-4" {
		t.Fatalf("unexpected T3: %q/%q", res.T3Provider, res.T3Model)
	}

	// Now run --upgrade with empty env: must preserve all previous choices!
	upRes, err := Run(context.Background(), Options{
		Version:  "v0.2.1",
		Upgrade:  true,
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Out:      &bytes.Buffer{},
	})
	if err != nil {
		t.Fatalf("upgrade Run failed: %v", err)
	}
	if upRes.Mode != "upgrade" {
		t.Fatalf("Mode = %q, want upgrade", upRes.Mode)
	}
	if upRes.DefaultEngine != "opencode" || upRes.WorkerAgent != "pi" {
		t.Fatalf("upgrade altered user choices: %+v", upRes)
	}
}

func TestProbeAndDeriveDefaultEngine_Herdr(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")

	probe := Probe(context.Background(), ProbeOptions{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Getenv: func(k string) string {
			if k == "HC_TERMINAL_ID" {
				return "t7"
			}
			return ""
		},
		LookPath: func(name string) (string, error) {
			if name == "hc" {
				return "/Users/sunday/.local/bin/hc", nil
			}
			return "", os.ErrNotExist
		},
	})
	if !probe.HasHerdr || probe.HerdrPath != "/Users/sunday/.local/bin/hc" {
		t.Fatalf("expected HasHerdr=true with hc path, got HasHerdr=%v Path=%q", probe.HasHerdr, probe.HerdrPath)
	}
	if probe.DetectedHost != "herdr" {
		t.Fatalf("DetectedHost = %q, want herdr", probe.DetectedHost)
	}
	if got := probe.RecommendedEngine(""); got != "herdr" {
		t.Fatalf("RecommendedEngine = %q, want herdr", got)
	}

	// Host unknown with only hc installed -> RecommendedEngine returns herdr.
	probeOnlyHC := &ProbeResult{HasHerdr: true, DetectedHost: "unknown"}
	if got := probeOnlyHC.RecommendedEngine(""); got != "herdr" {
		t.Fatalf("RecommendedEngine(only hc) = %q, want herdr", got)
	}

	st := &ConfigFormState{
		Probe: &ProbeResult{
			DetectedHost: "unknown",
			HasHerdr:     true,
		},
		SelectedEngines: []string{"t3", "herdr"},
	}
	if got := st.DeriveDefaultEngine(); got != "herdr" {
		t.Fatalf("DeriveDefaultEngine(herdr installed) = %q, want herdr", got)
	}

	stHost := &ConfigFormState{
		Probe: &ProbeResult{
			DetectedHost: "herdr",
			HasRex:       true,
			HasHerdr:     true,
		},
		SelectedEngines: []string{"rex", "herdr"},
	}
	if got := stHost.DeriveDefaultEngine(); got != "herdr" {
		t.Fatalf("DeriveDefaultEngine(herdr host selected) = %q, want herdr", got)
	}
}

func TestRun_HerdrInteractiveAndNonInteractive(t *testing.T) {
	t.Run("interactive herdr-only selection persists agents and state", func(t *testing.T) {
		tmpHome := t.TempDir()
		buddyDir := filepath.Join(tmpHome, ".buddy")
		t.Setenv("HOME", tmpHome)
		t.Setenv("BUDDY_DIR", buddyDir)

		rootA := filepath.Join(tmpHome, "Projects")
		_ = os.MkdirAll(filepath.Join(rootA, "demo"), 0755)

		mock := &MockPrompter{
			Interactive:   true,
			DirPickerResp: []DirPickerResp{{Selected: []string{rootA}}},
			ConfigFormFn: func(st *ConfigFormState) error {
				st.SelectedEngines = []string{"herdr"}
				st.OrchestratorAgent = "claude"
				st.WorkerAgent = "pi"
				return nil
			},
		}

		res, err := Run(context.Background(), Options{
			Version:  "v0.4.3",
			HomeDir:  tmpHome,
			BuddyDir: buddyDir,
			Getenv:   func(string) string { return "" },
			LookPath: func(name string) (string, error) {
				if name == "hc" || name == "buddy-ctl" || name == "buddy" {
					return "/usr/local/bin/" + name, nil
				}
				return "", os.ErrNotExist
			},
			Out:      &bytes.Buffer{},
			Prompter: mock,
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if res.DefaultEngine != "herdr" {
			t.Fatalf("DefaultEngine = %q, want herdr", res.DefaultEngine)
		}
		if res.OrchestratorAgent != "claude" || res.WorkerAgent != "pi" {
			t.Fatalf("agents = %q/%q, want claude/pi", res.OrchestratorAgent, res.WorkerAgent)
		}
		cfg, err := config.LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig failed: %v", err)
		}
		if cfg.GetEffectiveOrchestratorAgent("herdr") != "claude" || cfg.GetEffectiveWorkerAgent("herdr") != "pi" {
			t.Fatalf("saved herdr agents = %q/%q, want claude/pi",
				cfg.GetEffectiveOrchestratorAgent("herdr"), cfg.GetEffectiveWorkerAgent("herdr"))
		}
		if _, err := os.Stat(filepath.Join(buddyDir, "state", "herdr.json")); err != nil {
			t.Fatalf("expected state/herdr.json to exist: %v", err)
		}
	})

	t.Run("non-interactive auto-detects herdr host and hc binary", func(t *testing.T) {
		tmpHome := t.TempDir()
		buddyDir := filepath.Join(tmpHome, ".buddy")
		t.Setenv("HOME", tmpHome)
		t.Setenv("BUDDY_DIR", buddyDir)

		envMap := map[string]string{
			"BUDDY_PROJECTS_ROOTS": filepath.Join(tmpHome, "Projects"),
			"HC_TERMINAL_ID":       "t4",
			"BUDDY_WORKER_AGENT":   "codex",
		}
		res, err := Run(context.Background(), Options{
			Version:        "v0.4.3",
			NonInteractive: true,
			HomeDir:        tmpHome,
			BuddyDir:       buddyDir,
			Getenv:         func(k string) string { return envMap[k] },
			LookPath: func(name string) (string, error) {
				if name == "hc" {
					return "/usr/local/bin/hc", nil
				}
				return "", os.ErrNotExist
			},
			Out: &bytes.Buffer{},
		})
		if err != nil {
			t.Fatalf("non-interactive Run failed: %v", err)
		}
		if res.DefaultEngine != "herdr" {
			t.Fatalf("DefaultEngine = %q, want herdr", res.DefaultEngine)
		}
		if res.WorkerAgent != "codex" {
			t.Fatalf("WorkerAgent = %q, want codex", res.WorkerAgent)
		}
		if _, err := os.Stat(filepath.Join(buddyDir, "state", "herdr.json")); err != nil {
			t.Fatalf("expected state/herdr.json to exist: %v", err)
		}
	})
}
