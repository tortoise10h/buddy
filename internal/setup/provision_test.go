package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProvisionAssets_EmbeddedIdempotentAndPreservesCustomEdits(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	skillDir := filepath.Join(tmpHome, ".agents", "skills", "buddy")
	fixedNow := func() time.Time { return time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC) }

	// 1. First install creates all managed files
	rep, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.2.0",
		BuddyCtlPath:    "/usr/local/bin/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("ProvisionAssets failed: %v", err)
	}
	if rep.Mode != "embedded" {
		t.Fatalf("Mode = %q, want embedded", rep.Mode)
	}
	for _, a := range rep.Actions {
		if a.Status != "created" {
			t.Fatalf("expected created for %s, got %q", a.Path, a.Status)
		}
	}

	hooksData, err := os.ReadFile(filepath.Join(buddyDir, ".agents", "hooks.json"))
	if err != nil {
		t.Fatalf("failed to read hooks.json: %v", err)
	}
	if !strings.Contains(string(hooksData), "/usr/local/bin/buddy-ctl context-inject") {
		t.Fatalf("hooks.json missing rendered buddy-ctl path: %s", string(hooksData))
	}
	// Verify both buddy and buddy-config skills were created
	if _, err := os.Stat(filepath.Join(skillDir, "SKILL.md")); err != nil {
		t.Fatalf("expected buddy SKILL.md to exist: %v", err)
	}
	configSkillPath := filepath.Join(tmpHome, ".agents", "skills", "buddy-config", "SKILL.md")
	configSkillData, err := os.ReadFile(configSkillPath)
	if err != nil {
		t.Fatalf("expected buddy-config SKILL.md to exist: %v", err)
	}
	if !strings.Contains(string(configSkillData), "name: buddy-config") {
		t.Fatalf("buddy-config SKILL.md missing expected frontmatter")
	}

	// 2. Second run with same inputs is unchanged
	rep2, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.2.0",
		BuddyCtlPath:    "/usr/local/bin/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("second ProvisionAssets failed: %v", err)
	}
	for _, a := range rep2.Actions {
		if a.Status != "unchanged" {
			t.Fatalf("expected unchanged for %s, got %q", a.Path, a.Status)
		}
	}

	// 3. User customizes AGENTS.md -> preserved without --force
	agentsPath := filepath.Join(buddyDir, "AGENTS.md")
	customContent := []byte("# Custom User Rules\n")
	if err := os.WriteFile(agentsPath, customContent, 0644); err != nil {
		t.Fatalf("write custom AGENTS.md: %v", err)
	}

	rep3, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.2.1",
		BuddyCtlPath:    "/usr/local/bin/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("third ProvisionAssets failed: %v", err)
	}
	if rep3.Actions[0].Status != "preserved" {
		t.Fatalf("expected AGENTS.md preserved, got %q", rep3.Actions[0].Status)
	}
	gotAgents, _ := os.ReadFile(agentsPath)
	if string(gotAgents) != string(customContent) {
		t.Fatalf("custom AGENTS.md was overwritten without --force")
	}

	// 4. With --force -> backed up and overwritten
	rep4, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.2.1",
		BuddyCtlPath:    "/usr/local/bin/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
		Force:           true,
		Now:             fixedNow,
	})
	if err != nil {
		t.Fatalf("fourth ProvisionAssets failed: %v", err)
	}
	if rep4.Actions[0].Status != "backed_up" {
		t.Fatalf("expected AGENTS.md backed_up with --force, got %q", rep4.Actions[0].Status)
	}
	backupPath := agentsPath + ".bak-20261122100000"
	if _, err := os.Stat(backupPath); err != nil {
		t.Fatalf("expected backup file at %s: %v", backupPath, err)
	}
}

func TestProvisionAssets_DevLinkAndDryRun(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	skillDir := filepath.Join(tmpHome, ".agents", "skills", "buddy")

	// Create fake dev repo
	repoDir := filepath.Join(tmpHome, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, "templates"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "skills", "buddy"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "skills", "buddy-config"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "templates", "orchestrator-AGENTS.md"), []byte("# Dev Agents\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "skills", "buddy", "SKILL.md"), []byte("# Dev Skill\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "skills", "buddy-config", "SKILL.md"), []byte("# Dev Config Skill\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Dry run creates nothing
	dryRep, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		DevRepo:         repoDir,
		BuddyCtlPath:    "/tmp/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
		DryRun:          true,
	})
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if !dryRep.DryRun {
		t.Fatalf("expected DryRun=true")
	}
	if _, err := os.Stat(filepath.Join(buddyDir, "AGENTS.md")); !os.IsNotExist(err) {
		t.Fatalf("dry-run should not create AGENTS.md")
	}

	// Real dev-link creates symlinks
	rep, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		DevRepo:         repoDir,
		BuddyCtlPath:    "/tmp/buddy-ctl",
		SkillTargetDirs: []string{skillDir},
	})
	if err != nil {
		t.Fatalf("dev-link failed: %v", err)
	}
	if rep.Mode != "dev-link" {
		t.Fatalf("Mode = %q, want dev-link", rep.Mode)
	}
	target, err := os.Readlink(filepath.Join(buddyDir, "AGENTS.md"))
	if err != nil {
		t.Fatalf("expected AGENTS.md symlink: %v", err)
	}
	if target != filepath.Join(repoDir, "templates", "orchestrator-AGENTS.md") {
		t.Fatalf("AGENTS.md symlink target = %q", target)
	}
	configSkillTarget, err := os.Readlink(filepath.Join(tmpHome, ".agents", "skills", "buddy-config"))
	if err != nil {
		t.Fatalf("expected buddy-config skill symlink: %v", err)
	}
	if configSkillTarget != filepath.Join(repoDir, "skills", "buddy-config") {
		t.Fatalf("buddy-config symlink target = %q", configSkillTarget)
	}
}

func TestProvisionAssets_RoundTripEmbeddedDevLinkEmbedded(t *testing.T) {
	tmpHome := t.TempDir()
	buddyDir := filepath.Join(tmpHome, ".buddy")
	skillDir := filepath.Join(tmpHome, ".agents", "skills", "buddy")
	launcherPath := filepath.Join(tmpHome, ".local", "bin", "buddy")

	// Create fake dev repo with templates, skill, and bin/buddy.
	repoDir := filepath.Join(tmpHome, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, "templates"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "skills", "buddy"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "skills", "buddy-config"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "templates", "orchestrator-AGENTS.md"), []byte("# Dev Agents\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "skills", "buddy", "SKILL.md"), []byte("# Dev Skill\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "skills", "buddy-config", "SKILL.md"), []byte("# Dev Config Skill\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "bin", "buddy"), []byte("#!/usr/bin/env bash\necho dev\n"), 0755); err != nil {
		t.Fatal(err)
	}

	assertLauncherActionOnce := func(step string, rep *ProvisionReport) {
		t.Helper()
		count := 0
		for _, a := range rep.Actions {
			if a.Path == launcherPath {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("%s: expected launcherPath %s once in report.Actions, got %d (actions=%+v)", step, launcherPath, count, rep.Actions)
		}
	}

	// Step 1: embedded install creates real files (no symlinks).
	rep1, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.6.2",
		BuddyCtlPath:    filepath.Join(tmpHome, ".local", "bin", "buddy-ctl"),
		BuddyBinPath:    launcherPath,
		SkillTargetDirs: []string{skillDir},
	})
	if err != nil {
		t.Fatalf("step 1 embedded ProvisionAssets failed: %v", err)
	}
	assertLauncherActionOnce("step 1", rep1)
	for _, p := range []string{filepath.Join(buddyDir, "AGENTS.md"), filepath.Join(skillDir, "SKILL.md"), launcherPath} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("expected file %s: %v", p, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected real file at %s, got symlink", p)
		}
	}
	launcherInfo, _ := os.Stat(launcherPath)
	if launcherInfo.Mode().Perm()&0111 == 0 {
		t.Fatalf("expected executable permissions on %s, got %v", launcherPath, launcherInfo.Mode().Perm())
	}

	// Step 2: dev-link install switches unmodified managed files to repo symlinks without --force.
	rep2, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.1.0-dev",
		BuddyCtlPath:    filepath.Join(tmpHome, ".local", "bin", "buddy-ctl"),
		BuddyBinPath:    launcherPath,
		DevRepo:         repoDir,
		SkillTargetDirs: []string{skillDir},
	})
	if err != nil {
		t.Fatalf("step 2 dev-link ProvisionAssets failed: %v", err)
	}
	assertLauncherActionOnce("step 2", rep2)
	configSkillDir := filepath.Join(tmpHome, ".agents", "skills", "buddy-config")
	for dest, wantTarget := range map[string]string{
		filepath.Join(buddyDir, "AGENTS.md"): filepath.Join(repoDir, "templates", "orchestrator-AGENTS.md"),
		skillDir:                             filepath.Join(repoDir, "skills", "buddy"),
		configSkillDir:                       filepath.Join(repoDir, "skills", "buddy-config"),
		launcherPath:                         filepath.Join(repoDir, "bin", "buddy"),
	} {
		gotTarget, err := os.Readlink(dest)
		if err != nil {
			t.Fatalf("expected symlink at %s: %v", dest, err)
		}
		if gotTarget != wantTarget {
			t.Fatalf("symlink %s -> %q, want %q", dest, gotTarget, wantTarget)
		}
	}

	// Step 3: embedded upgrade (buddy update) switches symlinks back to real files without --force.
	rep3, err := ProvisionAssets(ProvisionOptions{
		BuddyDir:        buddyDir,
		HomeDir:         tmpHome,
		Version:         "v0.7.0",
		BuddyCtlPath:    filepath.Join(tmpHome, ".local", "bin", "buddy-ctl"),
		BuddyBinPath:    launcherPath,
		SkillTargetDirs: []string{skillDir},
	})
	if err != nil {
		t.Fatalf("step 3 embedded ProvisionAssets failed: %v", err)
	}
	assertLauncherActionOnce("step 3", rep3)
	for _, p := range []string{filepath.Join(buddyDir, "AGENTS.md"), skillDir, configSkillDir, launcherPath} {
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatalf("expected path %s after step 3: %v", p, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected non-symlink at %s after step 3", p)
		}
	}
}
