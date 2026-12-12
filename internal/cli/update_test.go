package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/update"
)

func TestUpdateCmd_CheckJSONAndUpgradeAlias(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/tortoise10h/buddy/releases/latest" {
			fmt.Fprint(w, `{"tag_name":"v0.7.0","html_url":"https://github.com/tortoise10h/buddy/releases/tag/v0.7.0","assets":[]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("BUDDY_UPDATE_API_BASE", srv.URL)

	origVersion := Version
	Version = "v0.6.2"
	defer func() { Version = origVersion }()

	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs([]string{"upgrade", "--check", "--json"})
	defer func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	}()

	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("upgrade --check --json failed: %v\noutput: %s", err, out.String())
	}

	var res update.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("invalid JSON output: %v\nraw: %s", err, out.String())
	}
	if res.Status != "update_available" || res.CurrentVersion != "v0.6.2" || res.LatestVersion != "v0.7.0" {
		t.Fatalf("unexpected update result: %+v", res)
	}
}

func TestUpdateCmd_StartupNoticeRespectsCacheAndConfigOptOut(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_NO_UPDATE_CHECK", "")
	t.Setenv("CI", "")

	origVersion := Version
	Version = "v0.6.2"
	defer func() { Version = origVersion }()

	// Seed fresh cache so no background refresh spawns during test.
	if err := update.SaveCache(buddyDir, &update.Cache{
		SchemaVersion: update.CacheSchemaVersion,
		CheckedAt:     time.Now().UTC().Format(time.RFC3339),
		LatestVersion: "v0.7.0",
	}); err != nil {
		t.Fatal(err)
	}

	cmd := newUpdateCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--startup-notice"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("--startup-notice failed: %v", err)
	}
	if !strings.Contains(out.String(), "Update available: v0.6.2 → v0.7.0") {
		t.Fatalf("expected startup notice output, got: %q", out.String())
	}

	// Opt out via config.json update.check = false.
	cfg := config.DefaultConfig()
	if err := cfg.SetPath("update.check", false); err != nil {
		t.Fatalf("SetPath update.check=false failed: %v", err)
	}

	cmd2 := newUpdateCmd()
	var out2 bytes.Buffer
	cmd2.SetOut(&out2)
	cmd2.SetErr(&out2)
	cmd2.SetArgs([]string{"--startup-notice"})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("--startup-notice with config opt-out failed: %v", err)
	}
	if out2.Len() != 0 {
		t.Fatalf("expected empty output when update.check=false, got: %q", out2.String())
	}
}

func TestUpdateCmd_RefreshCacheOfflineSafe(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	t.Setenv("BUDDY_UPDATE_API_BASE", "http://127.0.0.1:1") // unreachable port

	cmd := newUpdateCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--refresh-cache"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("--refresh-cache must fail silently when offline, got: %v", err)
	}
}

func TestUpdateCmd_NoForceFlag(t *testing.T) {
	cmd := newUpdateCmd()
	if f := cmd.Flags().Lookup("force"); f != nil {
		t.Fatalf("expected --force flag to be removed from buddy-ctl update")
	}
}
