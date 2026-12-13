package worktree

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnvSeeding_ParameterizesPortsAndHidesSecrets(t *testing.T) {
	mainDir := t.TempDir()
	wtDir := t.TempDir()

	secretVal := "super-secret-api-key-99999"
	envContent := "PORT=3000\nVITE_PORT=3000\nCOMPOSE_PROJECT_NAME=docnotate\nAPI_SECRET=" + secretVal + "\n"
	if err := os.WriteFile(filepath.Join(mainDir, ".env"), []byte(envContent), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mainDir, ".env.production"), []byte("PROD_SECRET=must-not-copy\n"), 0600); err != nil {
		t.Fatal(err)
	}

	res := RunSetup(context.Background(), SetupOptions{
		MainRepoPath:    mainDir,
		WorktreePath:    wtDir,
		TaskSlug:        "auth-fix",
		CopyEnv:         []string{".env", ".env.local", ".env.production"},
		IgnoreEnv:       []string{".env.production", ".env.prod"},
		Ports:           map[string]int{"PORT": 3010, "VITE_PORT": 3010},
		EnableAPFSClone: false,
	})

	if res.Status != "success" {
		t.Fatalf("expected setup success, got %+v", res)
	}
	if len(res.CopiedEnv) != 1 || res.CopiedEnv[0] != ".env" {
		t.Fatalf("CopiedEnv = %v, want [.env]", res.CopiedEnv)
	}
	if _, err := os.Stat(filepath.Join(wtDir, ".env.production")); !os.IsNotExist(err) {
		t.Fatalf("expected .env.production to be ignored and not copied")
	}

	gotBytes, err := os.ReadFile(filepath.Join(wtDir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	gotEnv := string(gotBytes)
	for _, want := range []string{"PORT=3010", "VITE_PORT=3010", "COMPOSE_PROJECT_NAME=docnotate_auth_fix", "API_SECRET=" + secretVal} {
		if !strings.Contains(gotEnv, want) {
			t.Errorf("expected parameterized .env to contain %q, got:\n%s", want, gotEnv)
		}
	}

	// Setup log MUST NOT contain any secret value.
	logBytes, err := os.ReadFile(res.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logBytes), secretVal) {
		t.Fatalf("SECURITY FAILURE: setup log leaked secret value!")
	}
}

func TestAPFSClone_SkipsOnLockfileMismatchAndSkipsVenv(t *testing.T) {
	mainDir := t.TempDir()
	wtDir := t.TempDir()

	// Create main node_modules and .venv plus pnpm-lock.yaml.
	_ = os.MkdirAll(filepath.Join(mainDir, "node_modules", "pkg"), 0755)
	_ = os.WriteFile(filepath.Join(mainDir, "node_modules", "pkg", "index.js"), []byte("module.exports = 1;\n"), 0644)
	_ = os.MkdirAll(filepath.Join(mainDir, ".venv", "bin"), 0755)
	_ = os.WriteFile(filepath.Join(mainDir, ".venv", "bin", "activate"), []byte("VIRTUAL_ENV="+mainDir+"/.venv\n"), 0644)
	_ = os.WriteFile(filepath.Join(mainDir, "pnpm-lock.yaml"), []byte("lockfileVersion: 9\n"), 0644)

	// Case 1: Lockfile mismatch -> node_modules must NOT be cloned.
	_ = os.WriteFile(filepath.Join(wtDir, "pnpm-lock.yaml"), []byte("lockfileVersion: 9\n# changed\n"), 0644)
	resMismatch := RunSetup(context.Background(), SetupOptions{
		MainRepoPath:    mainDir,
		WorktreePath:    wtDir,
		TaskSlug:        "mismatch",
		EnableAPFSClone: true,
	})
	if len(resMismatch.ClonedPaths) != 0 {
		t.Fatalf("expected no clones on lockfile mismatch, got %v", resMismatch.ClonedPaths)
	}
	if _, err := os.Stat(filepath.Join(wtDir, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("node_modules should not exist when lockfile mismatched")
	}

	// Case 2: Manifest requests .venv + node_modules with matching lockfile -> .venv skipped, node_modules cloned on darwin.
	_ = os.MkdirAll(filepath.Join(mainDir, ".wt"), 0755)
	manifestTOML := `
version = 1
[clone]
paths = [".venv", "node_modules"]
validate_against = ["pnpm-lock.yaml"]
`
	_ = os.WriteFile(filepath.Join(mainDir, ".wt", "setup.toml"), []byte(manifestTOML), 0644)
	_ = os.WriteFile(filepath.Join(wtDir, "pnpm-lock.yaml"), []byte("lockfileVersion: 9\n"), 0644)

	resMatch := RunSetup(context.Background(), SetupOptions{
		MainRepoPath:    mainDir,
		WorktreePath:    wtDir,
		TaskSlug:        "match",
		EnableAPFSClone: true,
	})
	if _, err := os.Stat(filepath.Join(wtDir, ".venv")); !os.IsNotExist(err) {
		t.Fatalf(".venv must NEVER be APFS-cloned")
	}
	if runtime.GOOS == "darwin" {
		if len(resMatch.ClonedPaths) != 1 || resMatch.ClonedPaths[0] != "node_modules" {
			t.Fatalf("expected node_modules APFS clone on darwin, got %+v", resMatch)
		}
		if _, err := os.Stat(filepath.Join(wtDir, "node_modules", "pkg", "index.js")); err != nil {
			t.Fatalf("expected cloned node_modules file to exist: %v", err)
		}
	}
}

func TestParseSetupManifest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "setup.toml")
	raw := `
version = 1

[env]
copy = [".env", ".env.local"]
ignore = [".env.production"]
required_keys = ["DATABASE_URL"]

[ports]
vars = ["PORT", "VITE_PORT"]
base = 4000
step = 20

[install]
command = "pnpm install --frozen-lockfile"

[prepare]
commands = [
  "pnpm exec prisma generate"
]
`
	if err := os.WriteFile(path, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	m, err := ParseSetupManifest(path)
	if err != nil {
		t.Fatalf("ParseSetupManifest failed: %v", err)
	}
	if m.Version != 1 || m.Ports.Base != 4000 || m.Ports.Step != 20 {
		t.Fatalf("unexpected manifest numbers: %+v", m)
	}
	if len(m.Env.Copy) != 2 || m.Install.Command != "pnpm install --frozen-lockfile" || len(m.Prepare.Commands) != 1 {
		t.Fatalf("unexpected manifest fields: %+v", m)
	}
}

func TestParseSetupManifest_SampleTemplate(t *testing.T) {
	templatePath := filepath.Join("..", "..", "templates", "wt-setup.toml")
	m, err := ParseSetupManifest(templatePath)
	if err != nil {
		t.Fatalf("ParseSetupManifest(%s) failed: %v", templatePath, err)
	}
	if m.Version != 1 {
		t.Errorf("Version = %d, want 1", m.Version)
	}
	if len(m.Env.Copy) != 2 || m.Env.Copy[0] != ".env" || m.Env.Copy[1] != ".env.local" {
		t.Errorf("Env.Copy = %v, want [.env .env.local]", m.Env.Copy)
	}
	if len(m.Env.Ignore) != 2 || m.Env.Ignore[0] != ".env.production" || m.Env.Ignore[1] != ".env.prod" {
		t.Errorf("Env.Ignore = %v, want [.env.production .env.prod]", m.Env.Ignore)
	}
	if len(m.Ports.Vars) != 2 || m.Ports.Base != 3010 || m.Ports.Step != 10 {
		t.Errorf("Ports = %+v, want vars=[PORT VITE_PORT] base=3010 step=10", m.Ports)
	}
	if len(m.Clone.Paths) != 1 || m.Clone.Paths[0] != "node_modules" {
		t.Errorf("Clone.Paths = %v, want [node_modules]", m.Clone.Paths)
	}
	if len(m.Clone.ValidateAgainst) != 4 {
		t.Errorf("Clone.ValidateAgainst = %v, want 4 lockfiles", m.Clone.ValidateAgainst)
	}
}
