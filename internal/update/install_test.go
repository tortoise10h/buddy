package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tortoise10h/buddy/internal/config"
)

func sha256Of(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// buildFakeBuddyCtlScript returns a POSIX shell script that acts like a newly downloaded buddy-ctl
// supporting both `version` (for the pre-swap sanity probe) and `setup --upgrade --json`.
func buildFakeBuddyCtlScript(version, markerPath string) []byte {
	return []byte(fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = "version" ]; then
  echo "buddy-ctl %s (commit: abc1234, date: 2026-12-11T00:00:00Z)"
  exit 0
fi
if [ "${1:-}" = "setup" ]; then
  echo "$*" > %q
  printf '{"status":"ok","mode":"upgrade","provision":{"mode":"embedded","actions":[{"path":"/tmp/AGENTS.md","status":"updated"}]}}\n'
  exit 0
fi
exit 1
`, version, markerPath))
}

func TestRun_AtomicUpgradeAndNewBinarySetupHandoff(t *testing.T) {
	buddyDir := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	targetBin := filepath.Join(binDir, "buddy-ctl")
	targetLauncher := filepath.Join(binDir, "buddy")
	markerPath := filepath.Join(t.TempDir(), "setup-args.txt")

	// Existing old binary on disk.
	if err := os.WriteFile(targetBin, []byte("#!/usr/bin/env bash\necho old\n"), 0755); err != nil {
		t.Fatal(err)
	}

	assetName, err := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported host platform %s/%s: %v", runtime.GOOS, runtime.GOARCH, err)
	}
	newBinary := buildFakeBuddyCtlScript("v0.7.0", markerPath)
	newSum := sha256Of(newBinary)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/latest":
			w.Header().Set("ETag", `W/"v0.7.0"`)
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.7.0",
				HTMLURL: "https://github.com/tortoise10h/buddy/releases/tag/v0.7.0",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: ChecksumsAssetName, BrowserDownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", newSum, assetName)
		case "/dl/" + assetName:
			_, _ = w.Write(newBinary)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client(), DownloadClient: srv.Client()}

	// Seed an older cached update notice + notified_version to verify both clear after upgrade.
	_ = SaveCache(buddyDir, &Cache{
		SchemaVersion:   CacheSchemaVersion,
		CheckedAt:       time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		LatestVersion:   "v0.7.0",
		NotifiedVersion: "v0.7.0",
	})

	res, err := Run(context.Background(), Options{
		CurrentVersion:     "v0.6.2",
		BuddyDir:           buddyDir,
		TargetBinaryPath:   targetBin,
		TargetLauncherPath: targetLauncher,
		Client:             client,
	})
	if err != nil {
		t.Fatalf("Run upgrade failed: %v", err)
	}
	if res.Status != "updated" || !res.ChecksumVerified || res.TargetVersion != "v0.7.0" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Setup == nil || res.Setup.Mode != "upgrade" {
		t.Fatalf("expected post-upgrade setup result from new binary, got: %+v", res.Setup)
	}

	// Verify the NEW binary was invoked with setup --upgrade --buddy-ctl-path ... --buddy-bin-path ... --json.
	argsRaw, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatalf("expected new binary setup marker file: %v", err)
	}
	argsStr := string(argsRaw)
	if !strings.Contains(argsStr, "--upgrade") || !strings.Contains(argsStr, "--buddy-bin-path "+targetLauncher) {
		t.Fatalf("unexpected setup args passed to new binary: %q", argsStr)
	}

	// Verify cache updated, notified_version cleared, and StartupNotice no longer reports an update for v0.7.0.
	afterCache, _ := LoadCache(buddyDir)
	if afterCache.NotifiedVersion != "" {
		t.Fatalf("expected notified_version cleared after upgrading to latest, got %q", afterCache.NotifiedVersion)
	}
	notice, _ := StartupNotice(StartupOptions{
		CurrentVersion: "v0.7.0",
		BuddyDir:       buddyDir,
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { return nil },
	})
	if notice != "" {
		t.Fatalf("expected no startup notice after upgrading to v0.7.0, got: %q", notice)
	}
}

func TestRun_ChecksumMismatchAndProbeFailurePreserveOldBinary(t *testing.T) {
	buddyDir := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	targetBin := filepath.Join(binDir, "buddy-ctl")
	origContent := "#!/usr/bin/env bash\necho original\n"
	if err := os.WriteFile(targetBin, []byte(origContent), 0755); err != nil {
		t.Fatal(err)
	}

	assetName, err := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported host platform: %v", err)
	}

	// Case 1: SHA256 mismatch aborts before swapping.
	badPayload := []byte("#!/usr/bin/env bash\necho tampered\n")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.7.0",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: ChecksumsAssetName, BrowserDownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("a", 64), assetName)
		case "/dl/" + assetName:
			_, _ = w.Write(badPayload)
		}
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client(), DownloadClient: srv.Client()}
	if _, err := Run(context.Background(), Options{
		CurrentVersion:   "v0.6.2",
		BuddyDir:         buddyDir,
		TargetBinaryPath: targetBin,
		Client:           client,
	}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}

	got, _ := os.ReadFile(targetBin)
	if string(got) != origContent {
		t.Fatalf("original binary was modified after checksum failure")
	}

	// Case 2: Valid SHA256 but binary fails `version` sanity probe -> aborts before swap.
	brokenBinary := []byte("#!/usr/bin/env bash\necho not-buddy\nexit 1\n")
	brokenSum := sha256Of(brokenBinary)
	var srv2 *httptest.Server
	srv2 = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.7.0",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv2.URL + "/dl/" + assetName},
					{Name: ChecksumsAssetName, BrowserDownloadURL: srv2.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", brokenSum, assetName)
		case "/dl/" + assetName:
			_, _ = w.Write(brokenBinary)
		}
	}))
	defer srv2.Close()

	client2 := &Client{APIBase: srv2.URL, Repo: DefaultRepo, HTTPClient: srv2.Client(), DownloadClient: srv2.Client()}
	if _, err := Run(context.Background(), Options{
		CurrentVersion:   "v0.6.2",
		BuddyDir:         buddyDir,
		TargetBinaryPath: targetBin,
		Client:           client2,
	}); err == nil || !strings.Contains(err.Error(), "sanity check") {
		t.Fatalf("expected sanity check error, got: %v", err)
	}
	got, _ = os.ReadFile(targetBin)
	if string(got) != origContent {
		t.Fatalf("original binary was modified after probe failure")
	}
}

func TestRun_LegacyReleaseWithoutChecksumsRequiresFlag(t *testing.T) {
	buddyDir := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	targetBin := filepath.Join(binDir, "buddy-ctl")
	assetName, err := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported host platform: %v", err)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/tags/v0.6.1":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.6.1",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/dl/" + assetName},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write([]byte("#!/usr/bin/env bash\necho 'buddy-ctl v0.6.1'\n"))
		}
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client(), DownloadClient: srv.Client()}

	// Without --allow-unverified -> blocked.
	if _, err := Run(context.Background(), Options{
		CurrentVersion:   "v0.6.2",
		TargetVersion:    "v0.6.1",
		BuddyDir:         buddyDir,
		TargetBinaryPath: targetBin,
		SkipSetup:        true,
		Client:           client,
	}); err == nil || !strings.Contains(err.Error(), "--allow-unverified") {
		t.Fatalf("expected --allow-unverified error, got: %v", err)
	}

	// With --allow-unverified -> succeeds with warning.
	res, err := Run(context.Background(), Options{
		CurrentVersion:   "v0.6.2",
		TargetVersion:    "v0.6.1",
		AllowUnverified:  true,
		BuddyDir:         buddyDir,
		TargetBinaryPath: targetBin,
		SkipSetup:        true,
		Client:           client,
	})
	if err != nil {
		t.Fatalf("expected legacy install with --allow-unverified to succeed: %v", err)
	}
	if res.ChecksumVerified || res.ChecksumWarning == "" {
		t.Fatalf("expected unverified warning, got: %+v", res)
	}
}

func TestRun_CheckDryRunAndUpToDate(t *testing.T) {
	buddyDir := t.TempDir()
	binDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	assetName, err := ExpectedAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skipf("unsupported platform: %v", err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tortoise10h/buddy/releases/latest":
			_ = json.NewEncoder(w).Encode(Release{
				TagName: "v0.7.0",
				HTMLURL: "https://github.com/tortoise10h/buddy/releases/tag/v0.7.0",
				Assets: []Asset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/dl/" + assetName},
					{Name: ChecksumsAssetName, BrowserDownloadURL: srv.URL + "/dl/checksums.txt"},
				},
			})
		case "/dl/checksums.txt":
			fmt.Fprintf(w, "%s  %s\n", strings.Repeat("b", 64), assetName)
		}
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client()}

	// --check when newer exists
	checkRes, err := Run(context.Background(), Options{
		CurrentVersion: "v0.6.2",
		CheckOnly:      true,
		BuddyDir:       buddyDir,
		Client:         client,
	})
	if err != nil || checkRes.Status != "update_available" || !checkRes.UpdateAvailable {
		t.Fatalf("unexpected --check result: %+v err=%v", checkRes, err)
	}

	// --check when already up to date
	upToDate, err := Run(context.Background(), Options{
		CurrentVersion: "v0.7.0",
		CheckOnly:      true,
		BuddyDir:       buddyDir,
		Client:         client,
	})
	if err != nil || upToDate.Status != "up_to_date" || upToDate.UpdateAvailable {
		t.Fatalf("unexpected up-to-date result: %+v err=%v", upToDate, err)
	}

	// --dry-run does not create target binary
	targetBin := filepath.Join(binDir, "buddy-ctl")
	dryRes, err := Run(context.Background(), Options{
		CurrentVersion:   "v0.6.2",
		DryRun:           true,
		BuddyDir:         buddyDir,
		TargetBinaryPath: targetBin,
		Client:           client,
	})
	if err != nil || dryRes.Status != "dry_run" || !dryRes.ChecksumVerified {
		t.Fatalf("unexpected dry-run result: %+v err=%v", dryRes, err)
	}
	if _, statErr := os.Stat(targetBin); !os.IsNotExist(statErr) {
		t.Fatalf("dry-run should not write target binary")
	}
}

func TestStartupNoticeAndRefreshCache(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

	// 1. Seed fresh cache with newer release -> shows notice, does NOT spawn refresh.
	if err := SaveCache(buddyDir, &Cache{
		SchemaVersion: CacheSchemaVersion,
		CheckedAt:     now.Add(-5 * time.Minute).Format(time.RFC3339),
		LatestVersion: "v0.7.0",
	}); err != nil {
		t.Fatal(err)
	}

	spawnCount := 0
	notice, spawned := StartupNotice(StartupOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { spawnCount++; return nil },
	})
	if !strings.Contains(notice, "v0.6.2 → v0.7.0") || spawned || spawnCount != 0 {
		t.Fatalf("expected cached notice without refresh spawn, got notice=%q spawned=%v", notice, spawned)
	}

	// 2. Opt-out via BUDDY_NO_UPDATE_CHECK=1 suppresses both notice and spawn.
	notice, spawned = StartupNotice(StartupOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(time.Hour) },
		Getenv:         func(k string) string { if k == "BUDDY_NO_UPDATE_CHECK" { return "1" }; return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { spawnCount++; return nil },
	})
	if notice != "" || spawned {
		t.Fatalf("expected BUDDY_NO_UPDATE_CHECK=1 to suppress notice and spawn")
	}

	// 3. Dev build suppressed by default, shown when BUDDY_FORCE_UPDATE_CHECK=1.
	notice, spawned = StartupNotice(StartupOptions{
		CurrentVersion: "v0.1.0-dev",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { spawnCount++; return nil },
	})
	if notice != "" || spawned {
		t.Fatalf("expected dev build to skip startup check")
	}

	notice, _ = StartupNotice(StartupOptions{
		CurrentVersion: "v0.1.0-dev",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now },
		Getenv:         func(k string) string { if k == "BUDDY_FORCE_UPDATE_CHECK" { return "1" }; return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { return nil },
	})
	if !strings.Contains(notice, "v0.1.0-dev → v0.7.0") {
		t.Fatalf("expected forced dev notice, got %q", notice)
	}

	// 4. Stale cache spawns refresh.
	notice, spawned = StartupNotice(StartupOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(30 * time.Minute) },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		SpawnRefresh:   func() error { spawnCount++; return nil },
	})
	if !spawned || spawnCount != 1 || notice == "" {
		t.Fatalf("expected stale cache to show notice and spawn refresh: notice=%q spawned=%v count=%d", notice, spawned, spawnCount)
	}

	// 5. RefreshCache updates cache on 200 and preserves prior LatestVersion on offline error.
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			w.Header().Set("ETag", `W/"v0.8.0"`)
			fmt.Fprint(w, `{"tag_name":"v0.8.0","html_url":"https://github.com/tortoise10h/buddy/releases/tag/v0.8.0"}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client()}
	var notifyCalls []string
	mockNotify := func(title, subtitle, message, sound string) bool {
		if sound != "" {
			t.Errorf("expected silent desktop notification (empty sound), got %q", sound)
		}
		notifyCalls = append(notifyCalls, title+"|"+subtitle+"|"+message)
		return true
	}

	if err := RefreshCache(context.Background(), RefreshOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(30 * time.Minute) },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		Client:         client,
		NotifyFn:       mockNotify,
	}); err != nil {
		t.Fatalf("RefreshCache 200 failed: %v", err)
	}
	c, _ := LoadCache(buddyDir)
	if c.LatestVersion != "v0.8.0" || c.ETag != `W/"v0.8.0"` || c.NotifiedVersion != "v0.8.0" {
		t.Fatalf("expected refreshed v0.8.0 cache with NotifiedVersion=v0.8.0, got %+v", c)
	}
	if len(notifyCalls) != 1 || !strings.Contains(notifyCalls[0], "v0.6.2 → v0.8.0") {
		t.Fatalf("expected 1 silent desktop notification for v0.8.0, got %v", notifyCalls)
	}

	// Trigger offline/500 failure after cooldown -> preserves LatestVersion v0.8.0 and NotifiedVersion, sets LastErrorAt.
	if err := RefreshCache(context.Background(), RefreshOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(2 * time.Hour) },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		Client:         client,
		NotifyFn:       mockNotify,
	}); err != nil {
		t.Fatalf("RefreshCache error should be swallowed offline-safely, got: %v", err)
	}
	c2, _ := LoadCache(buddyDir)
	if c2.LatestVersion != "v0.8.0" || c2.NotifiedVersion != "v0.8.0" || c2.LastErrorAt == "" {
		t.Fatalf("expected prior LatestVersion and NotifiedVersion preserved with LastErrorAt recorded, got %+v", c2)
	}
	if len(notifyCalls) != 1 {
		t.Fatalf("expected no duplicate notification on error, got %d calls", len(notifyCalls))
	}
}

func TestRefreshCache_DesktopNotificationDedupAndGates(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

	currentTag := "v0.7.0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", fmt.Sprintf(`W/"%s"`, currentTag))
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://github.com/tortoise10h/buddy/releases/tag/%s"}`, currentTag, currentTag)
	}))
	defer srv.Close()

	client := &Client{APIBase: srv.URL, Repo: DefaultRepo, HTTPClient: srv.Client()}

	notifyCount := 0
	var lastSubtitle, lastSound string
	mockNotify := func(title, subtitle, message, sound string) bool {
		notifyCount++
		lastSubtitle = subtitle
		lastSound = sound
		return true
	}

	// 1. First discovery of v0.7.0 triggers one silent desktop notification even when
	// notifications.desktop_enabled is false in config.json (only update.check gates it).
	defCfg := config.DefaultConfig()
	if defCfg.DesktopNotificationsEnabled() {
		t.Fatalf("expected DefaultConfig DesktopNotificationsEnabled() == false")
	}
	if err := config.SaveConfig(defCfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	if err := RefreshCache(context.Background(), RefreshOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now },
		Getenv:         func(string) string { return "" },
		Client:         client,
		NotifyFn:       mockNotify,
	}); err != nil {
		t.Fatalf("RefreshCache 1 failed: %v", err)
	}
	if notifyCount != 1 || lastSubtitle != "v0.6.2 → v0.7.0" || lastSound != "" {
		t.Fatalf("unexpected first notification: count=%d subtitle=%q sound=%q", notifyCount, lastSubtitle, lastSound)
	}

	// 2. Subsequent refresh past cooldown with same v0.7.0 deduplicates via notified_version.
	if err := RefreshCache(context.Background(), RefreshOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(time.Hour) },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		Client:         client,
		NotifyFn:       mockNotify,
	}); err != nil {
		t.Fatalf("RefreshCache 2 failed: %v", err)
	}
	if notifyCount != 1 {
		t.Fatalf("expected deduplication for v0.7.0, got notifyCount=%d", notifyCount)
	}

	// 3. New release v0.8.0 triggers notification again.
	currentTag = "v0.8.0"
	if err := RefreshCache(context.Background(), RefreshOptions{
		CurrentVersion: "v0.6.2",
		BuddyDir:       buddyDir,
		Now:            func() time.Time { return now.Add(2 * time.Hour) },
		Getenv:         func(string) string { return "" },
		ConfigEnabled:  boolPtr(true),
		Client:         client,
		NotifyFn:       mockNotify,
	}); err != nil {
		t.Fatalf("RefreshCache 3 failed: %v", err)
	}
	if notifyCount != 2 || lastSubtitle != "v0.6.2 → v0.8.0" {
		t.Fatalf("expected second notification for v0.8.0, got count=%d subtitle=%q", notifyCount, lastSubtitle)
	}

	// 4. Opt-outs (BUDDY_NO_UPDATE_CHECK, CI, ConfigEnabled=false, dev build) suppress notifications.
	currentTag = "v0.9.0"
	cases := []struct {
		name          string
		ver           string
		env           map[string]string
		configEnabled *bool
	}{
		{"env_opt_out", "v0.6.2", map[string]string{"BUDDY_NO_UPDATE_CHECK": "1"}, boolPtr(true)},
		{"ci_env", "v0.6.2", map[string]string{"CI": "true"}, boolPtr(true)},
		{"config_disabled", "v0.6.2", nil, boolPtr(false)},
		{"dev_build", "v0.1.0-dev", nil, boolPtr(true)},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := notifyCount
			if err := RefreshCache(context.Background(), RefreshOptions{
				CurrentVersion: tc.ver,
				BuddyDir:       buddyDir,
				Now:            func() time.Time { return now.Add(time.Duration(3+i) * time.Hour) },
				Getenv:         func(k string) string { return tc.env[k] },
				ConfigEnabled:  tc.configEnabled,
				Client:         client,
				NotifyFn:       mockNotify,
			}); err != nil {
				t.Fatalf("RefreshCache (%s) failed: %v", tc.name, err)
			}
			if notifyCount != before {
				t.Fatalf("expected notification suppressed for %s", tc.name)
			}
		})
	}
}

func TestRunNewBinarySetupUpgrade_FallbackOnLegacyBinaryWithoutBuddyBinPath(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "buddy-ctl")
	logPath := filepath.Join(dir, "invocations.log")

	// Simulate a legacy <= v0.6.2 buddy-ctl that rejects --buddy-bin-path and succeeds without it.
	script := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
echo "$*" >> %q
for arg in "$@"; do
  if [ "$arg" = "--buddy-bin-path" ]; then
    echo "Error: unknown flag: --buddy-bin-path" >&2
    exit 1
  fi
done
printf '{"status":"ok","mode":"upgrade","provision":{"mode":"embedded","actions":[{"path":"/tmp/AGENTS.md","status":"updated"}]}}\n'
`, logPath)
	if err := os.WriteFile(fakeBin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	res, err := RunNewBinarySetupUpgrade(context.Background(), fakeBin, filepath.Join(dir, "buddy"))
	if err != nil {
		t.Fatalf("expected fallback retry to succeed on legacy binary, got: %v", err)
	}
	if res == nil || res.Status != "ok" || res.Mode != "upgrade" {
		t.Fatalf("unexpected setup result: %+v", res)
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("failed to read invocation log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(logBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 invocations (first with --buddy-bin-path, retry without), got %d:\n%s", len(lines), string(logBytes))
	}
	if !strings.Contains(lines[0], "--buddy-bin-path") || strings.Contains(lines[1], "--buddy-bin-path") {
		t.Fatalf("unexpected retry sequence:\n1: %s\n2: %s", lines[0], lines[1])
	}
}

func boolPtr(v bool) *bool { return &v }
