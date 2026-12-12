package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/notify"
	"github.com/tortoise10h/buddy/internal/setup"
	"github.com/tortoise10h/buddy/internal/state"
)

// Options controls `buddy-ctl update`.
type Options struct {
	CurrentVersion     string
	TargetVersion      string
	CheckOnly          bool
	DryRun             bool
	SkipSetup          bool
	AllowUnverified    bool
	BuddyDir           string
	TargetBinaryPath   string
	TargetLauncherPath string
	GOOS               string
	GOARCH             string
	Client             *Client
	Now                func() time.Time
	Getenv             func(string) string
	LookPath           func(string) (string, error)
	ProbeFn            func(context.Context, string) (string, error)
	SetupRunner        func(ctx context.Context, buddyCtlPath, buddyBinPath string) (*setup.Result, error)
	ProgressOut        io.Writer
}

// Result describes the outcome of `buddy-ctl update` (also serialized for `--json`).
type Result struct {
	Status           string        `json:"status"` // "up_to_date", "update_available", "updated", "dry_run", "dev_build"
	CurrentVersion   string        `json:"current_version"`
	TargetVersion    string        `json:"target_version,omitempty"`
	LatestVersion    string        `json:"latest_version,omitempty"`
	UpdateAvailable  bool          `json:"update_available"`
	AssetName        string        `json:"asset_name,omitempty"`
	DownloadURL      string        `json:"download_url,omitempty"`
	BinaryPath       string        `json:"binary_path,omitempty"`
	LauncherPath     string        `json:"launcher_path,omitempty"`
	ReleaseURL       string        `json:"release_url,omitempty"`
	ChecksumVerified bool          `json:"checksum_verified"`
	ChecksumWarning  string        `json:"checksum_warning,omitempty"`
	DryRun           bool          `json:"dry_run,omitempty"`
	Setup            *setup.Result `json:"setup,omitempty"`
}

// Run executes `buddy-ctl update` (check, dry-run, or full binary + asset upgrade).
func Run(ctx context.Context, opts Options) (*Result, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	buddyDir := opts.BuddyDir
	if strings.TrimSpace(buddyDir) == "" {
		buddyDir = state.GetBuddyDir()
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	client := opts.Client
	if client == nil {
		client = NewClient(opts.CurrentVersion, getenv)
	}
	setupRunner := opts.SetupRunner
	if setupRunner == nil {
		setupRunner = RunNewBinarySetupUpgrade
	}

	progressf := func(format string, args ...any) {
		if opts.ProgressOut != nil {
			fmt.Fprintf(opts.ProgressOut, format, args...)
		}
	}

	// 1. Query GitHub Releases.
	var rel *Release
	var respETag string
	var err error
	if strings.TrimSpace(opts.TargetVersion) != "" {
		progressf("Looking up release %s for %s...\n", NormalizeTag(opts.TargetVersion), client.repoName())
		rel, err = client.FetchReleaseByTag(ctx, opts.TargetVersion)
	} else {
		progressf("Checking latest release for %s...\n", client.repoName())
		rel, respETag, err = client.FetchLatestRelease(ctx, "")
	}
	if err != nil {
		return nil, err
	}

	targetTag := NormalizeTag(rel.TagName)
	currentTag := strings.TrimSpace(opts.CurrentVersion)
	isDev := IsDevVersion(currentTag)

	// Keep cache fresh whenever we queried /releases/latest (preserving prior NotifiedVersion).
	if strings.TrimSpace(opts.TargetVersion) == "" {
		prevCache, _ := LoadCache(buddyDir)
		prevNotified := ""
		if prevCache != nil {
			prevNotified = prevCache.NotifiedVersion
		}
		_ = SaveCache(buddyDir, &Cache{
			SchemaVersion:   CacheSchemaVersion,
			CheckedAt:       nowFn().UTC().Format(time.RFC3339),
			LatestVersion:   targetTag,
			NotifiedVersion: prevNotified,
			ReleaseURL:      rel.HTMLURL,
			ETag:            respETag,
		})
	}

	updateAvailable := false
	if !isDev {
		if newer, cmpErr := IsNewer(targetTag, currentTag); cmpErr == nil {
			updateAvailable = newer
		}
	}

	res := &Result{
		CurrentVersion:  currentTag,
		TargetVersion:   targetTag,
		LatestVersion:   targetTag,
		UpdateAvailable: updateAvailable,
		ReleaseURL:      rel.HTMLURL,
		DryRun:          opts.DryRun,
	}

	// 2. Check-only mode exits early without touching disk binaries.
	if opts.CheckOnly {
		switch {
		case isDev:
			res.Status = "dev_build"
		case updateAvailable:
			res.Status = "update_available"
		default:
			res.Status = "up_to_date"
		}
		return res, nil
	}

	// 3. Skip install if already on target version.
	if strings.TrimSpace(opts.TargetVersion) != "" {
		if NormalizeTag(currentTag) == targetTag {
			res.Status = "up_to_date"
			return res, nil
		}
	} else if !isDev {
		if cmp, cmpErr := CompareSemver(targetTag, currentTag); cmpErr == nil && cmp <= 0 {
			res.Status = "up_to_date"
			return res, nil
		}
	}

	// 4. Resolve platform asset and target paths.
	assetName, err := ExpectedAssetName(goos, goarch)
	if err != nil {
		return nil, err
	}
	asset, ok := rel.FindAsset(assetName)
	if !ok || strings.TrimSpace(asset.BrowserDownloadURL) == "" {
		return nil, fmt.Errorf("release %s does not contain binary asset %q", targetTag, assetName)
	}
	res.AssetName = assetName
	res.DownloadURL = asset.BrowserDownloadURL

	binPath, launcherPath, err := ResolveTargetPaths(opts.TargetBinaryPath, opts.TargetLauncherPath, opts.LookPath)
	if err != nil {
		return nil, err
	}
	res.BinaryPath = binPath
	res.LauncherPath = launcherPath

	// 5. Resolve checksums.txt verification requirement.
	var expectedSHA string
	if csAsset, hasCS := rel.FindAsset(ChecksumsAssetName); hasCS && strings.TrimSpace(csAsset.BrowserDownloadURL) != "" {
		sums, csErr := client.FetchChecksums(ctx, csAsset.BrowserDownloadURL)
		if csErr != nil {
			return nil, fmt.Errorf("failed to fetch %s for %s: %w", ChecksumsAssetName, targetTag, csErr)
		}
		sum, found := sums[assetName]
		if !found {
			return nil, fmt.Errorf("%s for %s does not contain an entry for %q", ChecksumsAssetName, targetTag, assetName)
		}
		expectedSHA = sum
		res.ChecksumVerified = true
	} else {
		if !opts.AllowUnverified {
			return nil, fmt.Errorf("release %s does not include %s; re-run with --allow-unverified to install this legacy release", targetTag, ChecksumsAssetName)
		}
		res.ChecksumWarning = fmt.Sprintf("release %s has no %s; installed without SHA256 verification (--allow-unverified)", targetTag, ChecksumsAssetName)
	}

	// 6. Dry-run returns planned actions without modifying any files.
	if opts.DryRun {
		res.Status = "dry_run"
		return res, nil
	}

	// 7. Apply atomic binary swap under exclusive lock.
	applyLock := GetApplyLockPath(buddyDir)
	err = state.WithLockFile(applyLock, func() error {
		progressf("Downloading %s (%s)...\n", targetTag, assetName)
		if _, repErr := ReplaceBinaryAtomic(ctx, client, asset.BrowserDownloadURL, expectedSHA, binPath, opts.ProbeFn); repErr != nil {
			return repErr
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 8. Refresh managed assets by invoking the newly installed binary.
	if !opts.SkipSetup {
		setupRes, setupErr := setupRunner(ctx, binPath, launcherPath)
		if setupErr != nil {
			return nil, fmt.Errorf("upgraded binary to %s, but %w (re-run 'buddy-ctl setup --upgrade' or 'buddy-ctl doctor --fix')", targetTag, setupErr)
		}
		res.Setup = setupRes
	}

	// 9. Update cache so any stale startup notice disappears immediately and notified_version advances/clears.
	existingCache, _ := LoadCache(buddyDir)
	cachedLatest := targetTag
	cachedURL := rel.HTMLURL
	notifiedVer := ""
	if existingCache != nil && existingCache.LatestVersion != "" && strings.TrimSpace(opts.TargetVersion) != "" {
		if newer, cmpErr := IsNewer(existingCache.LatestVersion, targetTag); cmpErr == nil && newer {
			cachedLatest = existingCache.LatestVersion
			if existingCache.ReleaseURL != "" {
				cachedURL = existingCache.ReleaseURL
			}
			notifiedVer = existingCache.NotifiedVersion
		}
	}
	_ = SaveCache(buddyDir, &Cache{
		SchemaVersion:   CacheSchemaVersion,
		CheckedAt:       nowFn().UTC().Format(time.RFC3339),
		LatestVersion:   cachedLatest,
		NotifiedVersion: notifiedVer,
		ReleaseURL:      cachedURL,
		ETag:            respETag,
	})

	res.Status = "updated"
	return res, nil
}

// StartupOptions controls the zero-latency startup notice check invoked by bin/buddy.
type StartupOptions struct {
	CurrentVersion string
	BuddyDir       string
	Cooldown       time.Duration
	ErrorBackoff   time.Duration
	Now            func() time.Time
	Getenv         func(string) string
	ConfigEnabled  *bool // optional override for tests; nil loads ~/.buddy/config.json
	SpawnRefresh   func() error
}

// FormatNotice formats the concise two-line startup notice.
func FormatNotice(currentVersion, latestVersion string) string {
	return fmt.Sprintf("Update available: %s → %s\nRun 'buddy update' to upgrade.\n", currentVersion, NormalizeTag(latestVersion))
}

// StartupNotice checks opt-outs, reads ~/.buddy/cache/update-check.json (<1ms, zero network),
// returns the notice text if a newer version is cached, and triggers a detached background
// refresh if the cache is missing or past the cooldown.
func StartupNotice(opts StartupOptions) (string, bool) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	if !isUpdateCheckAllowed(opts.CurrentVersion, getenv, opts.ConfigEnabled) {
		return "", false
	}

	buddyDir := opts.BuddyDir
	if strings.TrimSpace(buddyDir) == "" {
		buddyDir = state.GetBuddyDir()
	}

	cache, err := LoadCache(buddyDir)
	if err != nil {
		cache = &Cache{SchemaVersion: CacheSchemaVersion}
	}

	var notice string
	if cache.LatestVersion != "" {
		if IsDevVersion(opts.CurrentVersion) {
			// Only reached when BUDDY_FORCE_UPDATE_CHECK=1 is explicitly set for local testing.
			notice = FormatNotice(opts.CurrentVersion, cache.LatestVersion)
		} else if newer, cmpErr := IsNewer(cache.LatestVersion, opts.CurrentVersion); cmpErr == nil && newer {
			notice = FormatNotice(opts.CurrentVersion, cache.LatestVersion)
		}
	}

	spawned := false
	if cache.ShouldRefresh(nowFn(), opts.Cooldown, opts.ErrorBackoff) {
		spawnFn := opts.SpawnRefresh
		if spawnFn == nil {
			spawnFn = spawnDetachedRefresh
		}
		if err := spawnFn(); err == nil {
			spawned = true
		}
	}

	return notice, spawned
}

func spawnDetachedRefresh() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "update", "--refresh-cache")
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

// RefreshOptions controls the background cache refresh worker.
type RefreshOptions struct {
	CurrentVersion string
	BuddyDir       string
	Cooldown       time.Duration
	ErrorBackoff   time.Duration
	Timeout        time.Duration
	Client         *Client
	Now            func() time.Time
	Getenv         func(string) string
	ConfigEnabled  *bool // optional override for tests; nil loads ~/.buddy/config.json
	NotifyFn       func(title, subtitle, message, sound string) bool
}

// RefreshCache acquires a non-blocking lock, fetches /releases/latest with a short timeout
// and ETag, and atomically updates ~/.buddy/cache/update-check.json. When a newer release is
// discovered (and update checks are enabled), it sends a silent macOS desktop notification
// once per release (deduplicated via notified_version). Network errors are recorded for
// backoff and swallowed so background refreshes stay offline-safe.
func RefreshCache(ctx context.Context, opts RefreshOptions) error {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	buddyDir := opts.BuddyDir
	if strings.TrimSpace(buddyDir) == "" {
		buddyDir = state.GetBuddyDir()
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	client := opts.Client
	if client == nil {
		client = NewClient(opts.CurrentVersion, getenv)
	}
	notifyFn := opts.NotifyFn
	if notifyFn == nil {
		notifyFn = func(title, subtitle, message, sound string) bool {
			return notify.SendDesktopNotification(title, subtitle, message, sound, true)
		}
	}

	lockPath := GetRefreshLockPath(buddyDir)
	_, err := TryWithNonBlockingLock(lockPath, func() error {
		cache, err := LoadCache(buddyDir)
		if err != nil {
			cache = &Cache{SchemaVersion: CacheSchemaVersion}
		}
		now := nowFn().UTC()
		if !cache.ShouldRefresh(now, opts.Cooldown, opts.ErrorBackoff) {
			return nil
		}

		fetchCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		rel, respETag, fetchErr := client.FetchLatestRelease(fetchCtx, cache.ETag)
		switch {
		case fetchErr == nil:
			cache.CheckedAt = now.Format(time.RFC3339)
			cache.LatestVersion = NormalizeTag(rel.TagName)
			cache.ReleaseURL = rel.HTMLURL
			if respETag != "" {
				cache.ETag = respETag
			}
			cache.LastError = ""
			cache.LastErrorAt = ""
			maybeNotifyUpdate(cache, opts.CurrentVersion, getenv, opts.ConfigEnabled, notifyFn)
			return SaveCache(buddyDir, cache)

		case errors.Is(fetchErr, ErrNotModified):
			cache.CheckedAt = now.Format(time.RFC3339)
			if respETag != "" {
				cache.ETag = respETag
			}
			cache.LastError = ""
			cache.LastErrorAt = ""
			maybeNotifyUpdate(cache, opts.CurrentVersion, getenv, opts.ConfigEnabled, notifyFn)
			return SaveCache(buddyDir, cache)

		default:
			// Preserve prior LatestVersion / ReleaseURL / ETag / NotifiedVersion; record backoff timestamp.
			cache.LastError = fetchErr.Error()
			cache.LastErrorAt = now.Format(time.RFC3339)
			_ = SaveCache(buddyDir, cache)
			return nil
		}
	})
	return err
}

func isUpdateCheckAllowed(currentVersion string, getenv func(string) string, configEnabled *bool) bool {
	if isEnvTrue(getenv("BUDDY_NO_UPDATE_CHECK")) {
		return false
	}
	if isEnvTrue(getenv("CI")) {
		return false
	}
	if configEnabled != nil {
		if !*configEnabled {
			return false
		}
	} else {
		if cfg, err := config.LoadConfig(); err == nil && !cfg.UpdateCheckEnabled() {
			return false
		}
	}
	if IsDevVersion(currentVersion) && !isEnvTrue(getenv("BUDDY_FORCE_UPDATE_CHECK")) {
		return false
	}
	return true
}

func maybeNotifyUpdate(cache *Cache, currentVersion string, getenv func(string) string, configEnabled *bool, notifyFn func(title, subtitle, message, sound string) bool) {
	if cache == nil || cache.LatestVersion == "" || notifyFn == nil {
		return
	}
	if !isUpdateCheckAllowed(currentVersion, getenv, configEnabled) {
		return
	}
	latestTag := NormalizeTag(cache.LatestVersion)
	if !IsDevVersion(currentVersion) {
		newer, cmpErr := IsNewer(latestTag, currentVersion)
		if cmpErr != nil || !newer {
			return
		}
	}
	if NormalizeTag(cache.NotifiedVersion) == latestTag {
		return
	}

	title := "Buddy Update Available"
	subtitle := fmt.Sprintf("%s → %s", strings.TrimSpace(currentVersion), latestTag)
	message := "Run 'buddy update' to upgrade."
	if notifyFn(title, subtitle, message, "") {
		cache.NotifiedVersion = latestTag
	}
}

func isEnvTrue(raw string) bool {
	v := strings.TrimSpace(raw)
	return v == "1" || strings.EqualFold(v, "true")
}
