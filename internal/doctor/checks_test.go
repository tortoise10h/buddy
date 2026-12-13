package doctor

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/update"
)

func TestDoctor_DetectAndFix(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	// Create a valid project root with 1 repo
	projRoot := filepath.Join(tmpHome, "Projects")
	_ = os.MkdirAll(filepath.Join(projRoot, "demo-app"), 0755)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projRoot}
	cfg.DefaultEngine = "rex"
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	// Create a fake executable for buddy-ctl
	fakeBin := filepath.Join(tmpHome, ".local", "bin")
	_ = os.MkdirAll(fakeBin, 0755)
	fakeBuddyCtl := filepath.Join(fakeBin, "buddy-ctl")
	_ = os.WriteFile(fakeBuddyCtl, []byte("#!/bin/sh\n"), 0755)

	// Create a broken AGENTS.md symlink and stale hooks.json
	_ = os.Symlink("/nonexistent/repo/AGENTS.md", filepath.Join(buddyDir, "AGENTS.md"))
	_ = os.MkdirAll(filepath.Join(buddyDir, ".agents"), 0755)
	_ = os.WriteFile(filepath.Join(buddyDir, ".agents", "hooks.json"), []byte(`{"buddy-state-reminder":{"PreInvocation":[{"type":"command","command":"/missing/buddy-ctl context-inject"}]}}`), 0644)

	lookPath := func(name string) (string, error) {
		switch name {
		case "buddy-ctl":
			return fakeBuddyCtl, nil
		case "buddy", "rex", "agy":
			return filepath.Join(fakeBin, name), nil
		default:
			return "", os.ErrNotExist
		}
	}

	// 1. Read-only doctor detects failures (broken AGENTS.md, stale hooks.json, missing skill)
	rep := Run(context.Background(), Options{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Version:  "v0.2.0",
		Getenv:   func(string) string { return "" },
		LookPath: lookPath,
	})
	if rep.Summary.Fail < 3 {
		t.Fatalf("expected >=3 failures before --fix, got %+v", rep.Summary)
	}

	// 2. doctor --fix repairs AGENTS.md, hooks.json, and universal skill
	fixedRep := Run(context.Background(), Options{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Version:  "v0.2.0",
		Fix:      true,
		Getenv:   func(string) string { return "" },
		LookPath: lookPath,
	})
	if fixedRep.Summary.Fail != 0 {
		var buf bytes.Buffer
		FormatHuman(&buf, fixedRep)
		t.Fatalf("expected 0 failures after --fix, got:\n%s", buf.String())
	}

	// Verify FormatHuman produces readable output
	var buf bytes.Buffer
	FormatHuman(&buf, fixedRep)
	if !strings.Contains(buf.String(), "[fixed]") {
		t.Fatalf("expected [fixed] markers in FormatHuman output:\n%s", buf.String())
	}
}

func TestDoctor_HerdrEngineAndHarnessChecks(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	projRoot := filepath.Join(tmpHome, "Projects")
	_ = os.MkdirAll(filepath.Join(projRoot, "demo-app"), 0755)

	cfg := config.DefaultConfig()
	cfg.ProjectsRoots = []string{projRoot}
	cfg.DefaultEngine = "herdr"
	herdrCfg := cfg.Engines["herdr"]
	herdrCfg.WorkerAgent = "pi"
	cfg.Engines["herdr"] = herdrCfg
	if err := config.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	fakeBin := filepath.Join(tmpHome, ".local", "bin")
	_ = os.MkdirAll(fakeBin, 0755)

	// Case 1: hc and pi are installed -> herdr (default) passes, worker (pi) passes.
	rep := Run(context.Background(), Options{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Fix:      true,
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			switch name {
			case "buddy-ctl", "buddy", "hc", "agy", "pi":
				return filepath.Join(fakeBin, name), nil
			default:
				return "", os.ErrNotExist
			}
		},
	})

	findCheck := func(checks []CheckResult, name string) (CheckResult, bool) {
		for _, c := range checks {
			if c.Name == name {
				return c, true
			}
		}
		return CheckResult{}, false
	}

	herdrCheck, ok := findCheck(rep.Checks, "herdr (default)")
	if !ok {
		t.Fatalf("expected 'herdr (default)' check in report: %+v", rep.Checks)
	}
	if herdrCheck.Status != StatusPass {
		t.Fatalf("expected herdr (default) pass, got %+v", herdrCheck)
	}
	workerCheck, ok := findCheck(rep.Checks, "worker (pi)")
	if !ok || workerCheck.Status != StatusPass {
		t.Fatalf("expected worker (pi) pass for herdr config, got %+v (found=%v)", workerCheck, ok)
	}
	if rep.Summary.Fail != 0 {
		var buf bytes.Buffer
		FormatHuman(&buf, rep)
		t.Fatalf("expected 0 failures when hc is installed:\n%s", buf.String())
	}

	// Case 2: hc is missing while default_engine == "herdr" -> herdr (default) fails.
	missingRep := Run(context.Background(), Options{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			switch name {
			case "buddy-ctl", "buddy", "agy", "pi":
				return filepath.Join(fakeBin, name), nil
			default:
				return "", os.ErrNotExist
			}
		},
	})
	missingCheck, ok := findCheck(missingRep.Checks, "herdr (default)")
	if !ok || missingCheck.Status != StatusFail {
		t.Fatalf("expected herdr (default) fail when hc missing, got %+v (found=%v)", missingCheck, ok)
	}
}

func TestDoctor_VersionInfoCacheOnly(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	t.Setenv("HOME", tmpHome)
	t.Setenv("BUDDY_DIR", buddyDir)

	if err := update.SaveCache(buddyDir, &update.Cache{
		SchemaVersion: update.CacheSchemaVersion,
		LatestVersion: "v0.7.0",
	}); err != nil {
		t.Fatal(err)
	}

	rep := Run(context.Background(), Options{
		HomeDir:  tmpHome,
		BuddyDir: buddyDir,
		Version:  "v0.6.2",
		Getenv:   func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	})

	var found *CheckResult
	for i := range rep.Checks {
		if rep.Checks[i].Name == "buddy version" {
			found = &rep.Checks[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected 'buddy version' check in doctor report")
	}
	if found.Status != StatusInfo {
		t.Fatalf("expected StatusInfo for version check, got %q", found.Status)
	}
	if !strings.Contains(found.Message, "v0.6.2") || !strings.Contains(found.Message, "v0.7.0") {
		t.Fatalf("expected cached update hint in version check, got: %q", found.Message)
	}
}
