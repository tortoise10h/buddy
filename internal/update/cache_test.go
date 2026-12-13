package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tortoise10h/buddy/internal/state"
)

func TestCache_SaveLoadAndStateIsolation(t *testing.T) {
	buddyDir := t.TempDir()
	t.Setenv("BUDDY_DIR", buddyDir)

	// Missing cache returns empty schema v1 cache without error.
	c, err := LoadCache(buddyDir)
	if err != nil {
		t.Fatalf("LoadCache missing failed: %v", err)
	}
	if c.SchemaVersion != CacheSchemaVersion || c.LatestVersion != "" {
		t.Fatalf("unexpected empty cache: %+v", c)
	}

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	saved := &Cache{
		SchemaVersion: CacheSchemaVersion,
		CheckedAt:     now.Format(time.RFC3339),
		LatestVersion: "v0.7.0",
		ReleaseURL:    "https://github.com/tortoise10h/buddy/releases/tag/v0.7.0",
		ETag:          `W/"abc123"`,
	}
	if err := SaveCache(buddyDir, saved); err != nil {
		t.Fatalf("SaveCache failed: %v", err)
	}

	// Verify file lives under ~/.buddy/cache/update-check.json and never touches ~/.buddy/state/.
	cachePath := GetCachePath(buddyDir)
	if filepath.Dir(cachePath) != filepath.Join(buddyDir, "cache") {
		t.Fatalf("unexpected cache path: %s", cachePath)
	}
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected cache file at %s: %v", cachePath, err)
	}
	if _, err := os.Stat(state.GetStateDir()); !os.IsNotExist(err) {
		t.Fatalf("expected ~/.buddy/state/ not to be created by update cache")
	}
	engines, err := state.ListStateEngines()
	if err != nil {
		t.Fatalf("ListStateEngines failed: %v", err)
	}
	if len(engines) != 0 {
		t.Fatalf("expected 0 engines in state dir, got %v", engines)
	}

	loaded, err := LoadCache(buddyDir)
	if err != nil {
		t.Fatalf("LoadCache failed: %v", err)
	}
	if loaded.LatestVersion != "v0.7.0" || loaded.ETag != `W/"abc123"` {
		t.Fatalf("loaded cache mismatch: %+v", loaded)
	}
}

func TestCache_CorruptFallback(t *testing.T) {
	buddyDir := t.TempDir()
	path := GetCachePath(buddyDir)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0644); err != nil {
		t.Fatal(err)
	}

	c, err := LoadCache(buddyDir)
	if err != nil {
		t.Fatalf("expected graceful fallback on corrupt cache, got: %v", err)
	}
	if c.LatestVersion != "" {
		t.Fatalf("expected empty cache after corrupt JSON, got %+v", c)
	}
}

func TestCache_ShouldRefresh(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	// Empty cache needs refresh.
	empty := &Cache{}
	if !empty.ShouldRefresh(now, DefaultCheckCooldown, DefaultErrorBackoff) {
		t.Fatalf("expected empty cache to refresh")
	}

	// Within 15-minute cooldown -> no refresh.
	fresh := &Cache{CheckedAt: now.Add(-5 * time.Minute).Format(time.RFC3339)}
	if fresh.ShouldRefresh(now, DefaultCheckCooldown, DefaultErrorBackoff) {
		t.Fatalf("expected fresh cache within cooldown not to refresh")
	}

	// Past 15-minute cooldown -> refresh.
	stale := &Cache{CheckedAt: now.Add(-16 * time.Minute).Format(time.RFC3339)}
	if !stale.ShouldRefresh(now, DefaultCheckCooldown, DefaultErrorBackoff) {
		t.Fatalf("expected stale cache past cooldown to refresh")
	}

	// Within error backoff -> no refresh even if CheckedAt is stale.
	errBackoff := &Cache{
		CheckedAt:   now.Add(-2 * time.Hour).Format(time.RFC3339),
		LastErrorAt: now.Add(-5 * time.Minute).Format(time.RFC3339),
	}
	if errBackoff.ShouldRefresh(now, DefaultCheckCooldown, DefaultErrorBackoff) {
		t.Fatalf("expected error backoff to suppress refresh")
	}

	// Past error backoff -> refresh.
	errExpired := &Cache{
		CheckedAt:   now.Add(-2 * time.Hour).Format(time.RFC3339),
		LastErrorAt: now.Add(-20 * time.Minute).Format(time.RFC3339),
	}
	if !errExpired.ShouldRefresh(now, DefaultCheckCooldown, DefaultErrorBackoff) {
		t.Fatalf("expected refresh after error backoff expires")
	}
}
