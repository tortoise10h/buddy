package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuddyLauncher_RunsInCurrentTabRegardlessOfSessionName(t *testing.T) {
	buddyScript, err := filepath.Abs(filepath.Join("..", "..", "bin", "buddy"))
	if err != nil {
		t.Fatalf("failed to resolve bin/buddy path: %v", err)
	}

	tmpHome := t.TempDir()
	tmpBuddyDir := filepath.Join(tmpHome, ".buddy")
	tmpBin := t.TempDir()
	if err := os.MkdirAll(tmpBuddyDir, 0755); err != nil {
		t.Fatalf("failed to create tmpBuddyDir: %v", err)
	}

	// Write a self-contained config.json in tmpBuddyDir so the test never depends on developer machine config
	testConfigJSON := `{
  "version": 2,
  "default_engine": "rex",
  "engines": {
    "rex": {
      "orchestrator_agent": "opencode",
      "worker_agent": "agy"
    }
  },
  "agents": {
    "opencode": {
      "command": ["opencode", "--flag"],
      "submit_delay_ms": 1500,
      "submit_key": "enter"
    }
  }
}`
	if err := os.WriteFile(filepath.Join(tmpBuddyDir, "config.json"), []byte(testConfigJSON), 0644); err != nil {
		t.Fatalf("failed to write temp config.json: %v", err)
	}

	// Mock buddy-ctl to handle init and config get without needing a built binary
	mockBuddyCtl := filepath.Join(tmpBin, "buddy-ctl")
	buddyCtlScript := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  init)
    mkdir -p "$BUDDY_DIR"
    echo '{"status":"ok"}'
    ;;
  config)
    if [ "${2:-}" = "get" ] && [ "${3:-}" = "engines.rex.orchestrator_agent" ]; then
      echo '{"value":"opencode"}'
    elif [ "${2:-}" = "get" ] && [ "${3:-}" = "agents.opencode.command" ]; then
      echo '{"value":["opencode","--flag"]}'
    else
      echo '{"value":null}'
    fi
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(mockBuddyCtl, []byte(buddyCtlScript), 0755); err != nil {
		t.Fatalf("failed to write mock buddy-ctl: %v", err)
	}

	// Mock rex that fails if invoked, proving bin/buddy does not query or switch Rex sessions
	mockRex := filepath.Join(tmpBin, "rex")
	if err := os.WriteFile(mockRex, []byte("#!/usr/bin/env bash\necho 'rex should not be called' >&2\nexit 99\n"), 0755); err != nil {
		t.Fatalf("failed to write mock rex: %v", err)
	}

	// Mock opencode agent that records its cwd and arguments
	mockAgent := filepath.Join(tmpBin, "opencode")
	agentScript := `#!/usr/bin/env bash
echo "CWD=$(pwd -P)"
echo "ARGS=$*"
`
	if err := os.WriteFile(mockAgent, []byte(agentScript), 0755); err != nil {
		t.Fatalf("failed to write mock agent: %v", err)
	}

	cmd := exec.Command(buddyScript, "--", "--model", "pro")
	cmd.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"REX_SESSION=session:arbitrary-custom-name",
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy failed: %v\noutput: %s", err, string(out))
	}

	output := string(out)
	resolvedBuddyDir, err := filepath.EvalSymlinks(tmpBuddyDir)
	if err != nil {
		resolvedBuddyDir = tmpBuddyDir
	}
	if !strings.Contains(output, "CWD="+resolvedBuddyDir) {
		t.Errorf("expected agent cwd to be %q, got output:\n%s", resolvedBuddyDir, output)
	}
	if !strings.Contains(output, "ARGS=--flag --model pro") {
		t.Errorf("expected agent args '--flag --model pro', got output:\n%s", output)
	}
}

func TestBuddyLauncher_HelpText(t *testing.T) {
	buddyScript, err := filepath.Abs(filepath.Join("..", "..", "bin", "buddy"))
	if err != nil {
		t.Fatalf("failed to resolve bin/buddy path: %v", err)
	}

	cmd := exec.Command(buddyScript, "--help")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy --help failed: %v\noutput: %s", err, string(out))
	}

	output := string(out)
	if !strings.Contains(output, "current tab") {
		t.Errorf("expected help text to mention launching in the current tab, got:\n%s", output)
	}
	if strings.Contains(output, "Launch or switch to") {
		t.Errorf("expected old 'Launch or switch to' text to be removed from help, got:\n%s", output)
	}
}

func TestBuddyLauncher_HerdrOrchestratorAgent(t *testing.T) {
	buddyScript, err := filepath.Abs(filepath.Join("..", "..", "bin", "buddy"))
	if err != nil {
		t.Fatalf("failed to resolve bin/buddy path: %v", err)
	}

	tmpHome := t.TempDir()
	tmpBuddyDir := filepath.Join(tmpHome, ".buddy")
	tmpBin := t.TempDir()
	if err := os.MkdirAll(tmpBuddyDir, 0755); err != nil {
		t.Fatalf("failed to create tmpBuddyDir: %v", err)
	}

	mockBuddyCtl := filepath.Join(tmpBin, "buddy-ctl")
	buddyCtlScript := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  init)
    mkdir -p "$BUDDY_DIR"
    echo '{"status":"ok"}'
    ;;
  engine)
    echo '{"detected_host":"herdr","engine":"herdr","source":"host_detection"}'
    ;;
  config)
    if [ "${2:-}" = "get" ] && [ "${3:-}" = "engines.herdr.orchestrator_agent" ]; then
      echo '{"value":"pi"}'
    elif [ "${2:-}" = "get" ] && [ "${3:-}" = "engines.rex.orchestrator_agent" ]; then
      echo '{"value":"agy"}'
    elif [ "${2:-}" = "get" ] && [ "${3:-}" = "agents.pi.command" ]; then
      echo '{"value":["pi","--herdr-mode"]}'
    else
      echo '{"value":null}'
    fi
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(mockBuddyCtl, []byte(buddyCtlScript), 0755); err != nil {
		t.Fatalf("failed to write mock buddy-ctl: %v", err)
	}

	mockPi := filepath.Join(tmpBin, "pi")
	piScript := `#!/usr/bin/env bash
echo "HERDR_ORCH_ARGS=$*"
`
	if err := os.WriteFile(mockPi, []byte(piScript), 0755); err != nil {
		t.Fatalf("failed to write mock pi: %v", err)
	}

	cmd := exec.Command(buddyScript, "--", "--model", "sonnet")
	cmd.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"HC_TERMINAL_ID=t7",
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy failed: %v\noutput: %s", err, string(out))
	}

	output := string(out)
	if !strings.Contains(output, "HERDR_ORCH_ARGS=--herdr-mode --model sonnet") {
		t.Errorf("expected pi launched with herdr orchestrator config, got:\n%s", output)
	}
}

func TestBuddyLauncher_DelegatesUpdateSubcommand(t *testing.T) {
	buddyScript, err := filepath.Abs(filepath.Join("..", "..", "bin", "buddy"))
	if err != nil {
		t.Fatalf("failed to resolve bin/buddy path: %v", err)
	}

	tmpHome := t.TempDir()
	tmpBuddyDir := filepath.Join(tmpHome, ".buddy")
	tmpBin := t.TempDir()

	// Mock buddy-ctl that fails if init/status is called, and echoes update args.
	mockBuddyCtl := filepath.Join(tmpBin, "buddy-ctl")
	buddyCtlScript := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  update)
    shift
    echo "DELEGATED_UPDATE:$*"
    ;;
  *)
    echo "UNEXPECTED_CMD:$*" >&2
    exit 99
    ;;
esac
`
	if err := os.WriteFile(mockBuddyCtl, []byte(buddyCtlScript), 0755); err != nil {
		t.Fatal(err)
	}

	// 1. Bare `buddy update` (verifies Bash 3.2 set -u safety with empty $@).
	cmd := exec.Command(buddyScript, "update")
	cmd.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy update failed: %v\noutput: %s", err, string(out))
	}
	if strings.TrimSpace(string(out)) != "DELEGATED_UPDATE:" {
		t.Fatalf("unexpected bare update output: %q", string(out))
	}

	// 2. `buddy update --check --json` forwards flags cleanly.
	cmd2 := exec.Command(buddyScript, "update", "--check", "--json")
	cmd2.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out2, err := cmd2.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy update --check --json failed: %v\noutput: %s", err, string(out2))
	}
	if strings.TrimSpace(string(out2)) != "DELEGATED_UPDATE:--check --json" {
		t.Fatalf("unexpected update flags output: %q", string(out2))
	}
}

func TestBuddyLauncher_ShowsStartupUpdateNoticeAndRespectsOptOut(t *testing.T) {
	buddyScript, err := filepath.Abs(filepath.Join("..", "..", "bin", "buddy"))
	if err != nil {
		t.Fatalf("failed to resolve bin/buddy path: %v", err)
	}

	tmpHome := t.TempDir()
	tmpBuddyDir := filepath.Join(tmpHome, ".buddy")
	tmpBin := t.TempDir()
	if err := os.MkdirAll(tmpBuddyDir, 0755); err != nil {
		t.Fatal(err)
	}

	mockBuddyCtl := filepath.Join(tmpBin, "buddy-ctl")
	buddyCtlScript := `#!/usr/bin/env bash
set -euo pipefail
case "${1:-}" in
  init)
    echo '{"status":"ok"}'
    ;;
  update)
    if [ "${2:-}" = "--startup-notice" ]; then
      printf 'Update available: v0.6.2 → v0.7.0\nRun '\''buddy update'\'' to upgrade.\n'
    fi
    ;;
  config)
    if [ "${2:-}" = "get" ] && [ "${3:-}" = "engines.rex.orchestrator_agent" ]; then
      echo '{"value":"agy"}'
    elif [ "${2:-}" = "get" ] && [ "${3:-}" = "agents.agy.command" ]; then
      echo '{"value":["agy"]}'
    else
      echo '{"value":null}'
    fi
    ;;
  *)
    exit 0
    ;;
esac
`
	if err := os.WriteFile(mockBuddyCtl, []byte(buddyCtlScript), 0755); err != nil {
		t.Fatal(err)
	}

	mockAgy := filepath.Join(tmpBin, "agy")
	if err := os.WriteFile(mockAgy, []byte("#!/usr/bin/env bash\necho AGENT_LAUNCHED\n"), 0755); err != nil {
		t.Fatal(err)
	}

	// 1. With BUDDY_FORCE_UPDATE_CHECK=1 -> prints update notice and launches agent.
	cmd := exec.Command(buddyScript)
	cmd.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"BUDDY_FORCE_UPDATE_CHECK=1",
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy failed: %v\noutput: %s", err, string(out))
	}
	output := string(out)
	if !strings.Contains(output, "Update available: v0.6.2 → v0.7.0") || !strings.Contains(output, "AGENT_LAUNCHED") {
		t.Fatalf("expected startup notice + agent launch, got:\n%s", output)
	}

	// 2. With BUDDY_NO_UPDATE_CHECK=1 -> suppresses startup notice.
	cmd2 := exec.Command(buddyScript)
	cmd2.Env = []string{
		"HOME=" + tmpHome,
		"BUDDY_DIR=" + tmpBuddyDir,
		"BUDDY_FORCE_UPDATE_CHECK=1",
		"BUDDY_NO_UPDATE_CHECK=1",
		"PATH=" + tmpBin + ":" + os.Getenv("PATH"),
	}
	out2, err := cmd2.CombinedOutput()
	if err != nil {
		t.Fatalf("bin/buddy with opt-out failed: %v\noutput: %s", err, string(out2))
	}
	if strings.Contains(string(out2), "Update available") {
		t.Fatalf("expected BUDDY_NO_UPDATE_CHECK=1 to suppress notice, got:\n%s", string(out2))
	}
}
