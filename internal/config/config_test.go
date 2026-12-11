package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfig_DefaultsAndDotNotation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.GetEffectiveWorkerAgent("rex") != "agy" {
		t.Errorf("expected default rex worker agent agy, got %s", cfg.GetEffectiveWorkerAgent("rex"))
	}
	if cfg.GetEffectiveOrchestratorAgent("t3") != "" {
		t.Errorf("expected empty orchestrator agent for t3, got %s", cfg.GetEffectiveOrchestratorAgent("t3"))
	}

	p, m := cfg.GetT3ProviderModel()
	if p != "" || m != "" {
		t.Errorf("expected empty default t3 provider/model, got %q/%q", p, m)
	}

	// Test SetPath and GetPath with per-engine config
	if err := cfg.SetPath("engines.rex.worker_agent", "pi"); err != nil {
		t.Fatalf("SetPath failed: %v", err)
	}

	val, err := cfg.GetPath("engines.rex.worker_agent")
	if err != nil {
		t.Fatalf("GetPath failed: %v", err)
	}
	if val != "pi" {
		t.Errorf("expected engines.rex.worker_agent pi, got %v", val)
	}

	if err := cfg.SetPath("engines.t3.provider", "antigravity"); err != nil {
		t.Fatalf("SetPath t3 provider failed: %v", err)
	}
	if err := cfg.SetPath("engines.t3.model", "gemini-3.8-flash-medium"); err != nil {
		t.Fatalf("SetPath t3 model failed: %v", err)
	}

	p, m = cfg.GetT3ProviderModel()
	if p != "antigravity" || m != "gemini-3.8-flash-medium" {
		t.Errorf("expected antigravity/gemini-3.8-flash-medium, got %q/%q", p, m)
	}

	// Verify file was saved in tmpDir
	savedData, err := os.ReadFile(filepath.Join(tmpDir, "config.json"))
	if err != nil {
		t.Fatalf("failed to read saved config file: %v", err)
	}
	if len(savedData) == 0 {
		t.Fatalf("saved config file is empty")
	}
}

func TestBuildAgentCommand_ModelInjectionAndDefaults(t *testing.T) {
	cfg := DefaultConfig()

	// 1. Empty model returns verbatim command and does not share backing array.
	cmd, _, _, err := cfg.BuildAgentCommand("agy", "")
	if err != nil {
		t.Fatalf("BuildAgentCommand(agy, empty) failed: %v", err)
	}
	if len(cmd) != 1 || cmd[0] != "agy" {
		t.Fatalf("expected [agy], got %v", cmd)
	}
	cmd[0] = "mutated"
	if cfg.Agents["agy"].Command[0] != "agy" {
		t.Fatalf("expected DefaultConfig Command slice to remain immutable")
	}

	// 2. agy and pi inject --model <id>.
	agyCmd, _, _, err := cfg.BuildAgentCommand("agy", "gemini-4-neon-high")
	if err != nil {
		t.Fatalf("BuildAgentCommand(agy, model) failed: %v", err)
	}
	if got := agyCmd; len(got) != 3 || got[0] != "agy" || got[1] != "--model" || got[2] != "gemini-4-neon-high" {
		t.Fatalf("unexpected agy model cmd: %v", got)
	}

	piCmd, _, _, err := cfg.BuildAgentCommand("pi", "opencode-go/deepseek-v4-pro")
	if err != nil {
		t.Fatalf("BuildAgentCommand(pi, model) failed: %v", err)
	}
	if got := piCmd; len(got) != 3 || got[0] != "pi" || got[1] != "--model" || got[2] != "opencode-go/deepseek-v4-pro" {
		t.Fatalf("unexpected pi model cmd: %v", got)
	}

	claudeCmd, _, _, err := cfg.BuildAgentCommand("claude", "opus")
	if err != nil {
		t.Fatalf("BuildAgentCommand(claude, model) failed: %v", err)
	}
	if len(claudeCmd) != 3 || claudeCmd[0] != "claude" || claudeCmd[1] != "--model" || claudeCmd[2] != "opus" {
		t.Fatalf("unexpected claude model cmd: %v", claudeCmd)
	}

	codexCmd, _, _, err := cfg.BuildAgentCommand("codex", "gpt-5-codex")
	if err != nil {
		t.Fatalf("BuildAgentCommand(codex, model) failed: %v", err)
	}
	if len(codexCmd) != 3 || codexCmd[0] != "codex" || codexCmd[1] != "--model" || codexCmd[2] != "gpt-5-codex" {
		t.Fatalf("unexpected codex model cmd: %v", codexCmd)
	}

	// 3. opencode uses ModelCommand when --model is set, and verbatim ["opencode"] when empty.
	ocDefault, _, _, err := cfg.BuildAgentCommand("opencode", "")
	if err != nil {
		t.Fatalf("BuildAgentCommand(opencode, empty) failed: %v", err)
	}
	if len(ocDefault) != 1 || ocDefault[0] != "opencode" {
		t.Fatalf("expected [opencode] when model empty, got %v", ocDefault)
	}
	ocModel, _, _, err := cfg.BuildAgentCommand("opencode", "openai/gpt-5.6-cyber")
	if err != nil {
		t.Fatalf("BuildAgentCommand(opencode, model) failed: %v", err)
	}
	if len(ocModel) != 4 || ocModel[0] != "opencode" || ocModel[1] != "mini" || ocModel[2] != "--model" || ocModel[3] != "openai/gpt-5.6-cyber" {
		t.Fatalf("unexpected opencode model cmd: %v", ocModel)
	}

	// 4. Pre-pinned variant replaces existing --model / --model= rather than duplicating.
	cfg.Agents["agy-flash"] = AgentConfig{
		Command: []string{"agy", "--model", "gemini-3.8-flash-medium"},
	}
	replaced, _, _, err := cfg.BuildAgentCommand("agy-flash", "gemini-4-neon-high")
	if err != nil {
		t.Fatalf("BuildAgentCommand(agy-flash, override) failed: %v", err)
	}
	if len(replaced) != 3 || replaced[0] != "agy" || replaced[1] != "--model" || replaced[2] != "gemini-4-neon-high" {
		t.Fatalf("expected replaced --model flag, got %v", replaced)
	}

	cfg.Agents["agy-eq"] = AgentConfig{
		Command: []string{"agy", "--model=gemini-3.8-flash-medium"},
	}
	replacedEq, _, _, err := cfg.BuildAgentCommand("agy-eq", "gemini-4-neon-high")
	if err != nil {
		t.Fatalf("BuildAgentCommand(agy-eq, override) failed: %v", err)
	}
	if len(replacedEq) != 2 || replacedEq[0] != "agy" || replacedEq[1] != "--model=gemini-4-neon-high" {
		t.Fatalf("expected replaced --model= flag, got %v", replacedEq)
	}
}

func TestLoadConfig_BackfillsBuiltInModelMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	legacyJSON := `{
  "version": 2,
  "default_engine": "rex",
  "agents": {
    "agy": {"command": ["agy"], "submit_delay_ms": 1500, "submit_key": "enter"},
    "opencode": {"command": ["opencode"], "submit_delay_ms": 1500, "submit_key": "enter"}
  }
}`
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(legacyJSON), 0644); err != nil {
		t.Fatalf("failed to write legacy config: %v", err)
	}

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.Agents["agy"].ModelsCmd) == 0 || cfg.Agents["agy"].ModelsCmd[0] != "agy" {
		t.Fatalf("expected agy models_cmd to be backfilled, got %+v", cfg.Agents["agy"])
	}
	if len(cfg.Agents["opencode"].ModelCommand) != 4 || cfg.Agents["opencode"].ModelCommand[1] != "mini" {
		t.Fatalf("expected opencode model_command to be backfilled, got %+v", cfg.Agents["opencode"])
	}
}

func TestConfig_DesktopNotificationsDefaultOffAndOverrides(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	// Fresh default config disables desktop notifications.
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.DesktopNotificationsEnabled() {
		t.Fatalf("expected DesktopNotificationsEnabled()=false by default")
	}
	if got := cfg.NotificationSound(); got != "Glass" {
		t.Fatalf("NotificationSound() = %q, want Glass", got)
	}

	// Explicit opt-in via SetPath persists and enables desktop notifications.
	if err := cfg.SetPath("notifications.desktop_enabled", true); err != nil {
		t.Fatalf("SetPath desktop_enabled failed: %v", err)
	}
	if err := cfg.SetPath("notifications.sound", ""); err != nil {
		t.Fatalf("SetPath sound failed: %v", err)
	}

	reloaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("reloaded LoadConfig failed: %v", err)
	}
	if !reloaded.DesktopNotificationsEnabled() {
		t.Fatalf("expected DesktopNotificationsEnabled()=true after opting in")
	}
	if got := reloaded.NotificationSound(); got != "" {
		t.Fatalf("NotificationSound() = %q, want empty string when explicitly silenced", got)
	}

	// Missing notifications block in config.json still defaults to disabled.
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(`{"version": 2}`), 0644); err != nil {
		t.Fatalf("write minimal config failed: %v", err)
	}
	minimal, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig minimal failed: %v", err)
	}
	if minimal.DesktopNotificationsEnabled() {
		t.Fatalf("expected minimal config without notifications to default to disabled")
	}
}

func TestConfig_HerdrParityWithRex(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if IsNonTerminalEngine("herdr") {
		t.Fatalf("expected IsNonTerminalEngine(herdr) == false")
	}
	if got := cfg.GetSessionName("herdr"); got != "Buddy" {
		t.Errorf("GetSessionName(herdr) = %q, want Buddy", got)
	}
	if got := cfg.GetCaptureLines("herdr"); got != 120 {
		t.Errorf("GetCaptureLines(herdr) = %d, want 120", got)
	}
	if got := cfg.GetEffectiveOrchestratorAgent("herdr"); got != "agy" {
		t.Errorf("GetEffectiveOrchestratorAgent(herdr) = %q, want agy", got)
	}
	if got := cfg.GetEffectiveWorkerAgent("herdr"); got != "agy" {
		t.Errorf("GetEffectiveWorkerAgent(herdr) = %q, want agy", got)
	}

	// SetTerminalAgents updates herdr alongside rex and wezterm.
	cfg.SetTerminalAgents("claude", "pi")
	for _, eng := range []string{"rex", "herdr", "wezterm"} {
		if got := cfg.GetEffectiveOrchestratorAgent(eng); got != "claude" {
			t.Errorf("%s orchestrator = %q, want claude", eng, got)
		}
		if got := cfg.GetEffectiveWorkerAgent(eng); got != "pi" {
			t.Errorf("%s worker = %q, want pi", eng, got)
		}
	}

	// Dot-notation SetPath/GetPath on engines.herdr.* persists cleanly.
	if err := cfg.SetPath("engines.herdr.worker_agent", "codex"); err != nil {
		t.Fatalf("SetPath engines.herdr.worker_agent failed: %v", err)
	}
	if err := cfg.SetPath("engines.herdr.session_name", "CustomHerdr"); err != nil {
		t.Fatalf("SetPath engines.herdr.session_name failed: %v", err)
	}
	reloaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("reloaded LoadConfig failed: %v", err)
	}
	if got := reloaded.GetEffectiveWorkerAgent("herdr"); got != "codex" {
		t.Errorf("reloaded herdr worker = %q, want codex", got)
	}
	if got := reloaded.GetSessionName("herdr"); got != "CustomHerdr" {
		t.Errorf("reloaded herdr session_name = %q, want CustomHerdr", got)
	}

	// Legacy config.json without engines.herdr still inherits herdr defaults on LoadConfig.
	legacyJSON := `{
  "version": 2,
  "default_engine": "rex",
  "engines": {
    "rex": {"session_name": "Buddy", "capture_lines": 120, "orchestrator_agent": "agy", "worker_agent": "agy"}
  }
}`
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(legacyJSON), 0644); err != nil {
		t.Fatalf("write legacy config failed: %v", err)
	}
	fromLegacy, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig legacy failed: %v", err)
	}
	if got := fromLegacy.GetSessionName("herdr"); got != "Buddy" {
		t.Errorf("legacy GetSessionName(herdr) = %q, want Buddy", got)
	}
	if got := fromLegacy.GetCaptureLines("herdr"); got != 120 {
		t.Errorf("legacy GetCaptureLines(herdr) = %d, want 120", got)
	}
	if got := fromLegacy.GetEffectiveWorkerAgent("herdr"); got != "agy" {
		t.Errorf("legacy GetEffectiveWorkerAgent(herdr) = %q, want agy", got)
	}
}

func TestConfig_WorktreeDirtyIgnorePersistence(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if len(cfg.GetWorktreeConfig().DirtyIgnore) != 0 {
		t.Fatalf("expected empty default dirty_ignore, got %v", cfg.GetWorktreeConfig().DirtyIgnore)
	}

	if err := cfg.SetPath("worktree.dirty_ignore", []string{"plans/**", "*.org"}); err != nil {
		t.Fatalf("SetPath worktree.dirty_ignore failed: %v", err)
	}

	reloaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("reloaded LoadConfig failed: %v", err)
	}
	wtCfg := reloaded.GetWorktreeConfig()
	if len(wtCfg.DirtyIgnore) != 2 || wtCfg.DirtyIgnore[0] != "plans/**" || wtCfg.DirtyIgnore[1] != "*.org" {
		t.Fatalf("reloaded DirtyIgnore = %v, want [plans/** *.org]", wtCfg.DirtyIgnore)
	}

	// Ensure defensive clone from GetWorktreeConfig.
	wtCfg.DirtyIgnore[0] = "mutated"
	if reloaded.Worktree.DirtyIgnore[0] != "plans/**" {
		t.Fatalf("GetWorktreeConfig returned shared slice backing array")
	}
}

func TestConfig_UpdateCheckEnabled(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("BUDDY_DIR", tmpDir)

	cfg, err := LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if !cfg.UpdateCheckEnabled() {
		t.Fatalf("expected UpdateCheckEnabled default true")
	}

	if err := cfg.SetPath("update.check", false); err != nil {
		t.Fatalf("SetPath update.check failed: %v", err)
	}

	reloaded, err := LoadConfig()
	if err != nil {
		t.Fatalf("reloaded LoadConfig failed: %v", err)
	}
	if reloaded.UpdateCheckEnabled() {
		t.Fatalf("expected UpdateCheckEnabled false after SetPath")
	}
}
