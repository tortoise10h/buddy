package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/tortoise10h/buddy/internal/state"
)

const (
	CacheSchemaVersion   = 1
	DefaultCheckCooldown = 15 * time.Minute
	DefaultErrorBackoff  = 15 * time.Minute
)

// Cache stores the latest known GitHub release check result under ~/.buddy/cache/update-check.json.
type Cache struct {
	SchemaVersion   int    `json:"schema_version"`
	CheckedAt       string `json:"checked_at,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	NotifiedVersion string `json:"notified_version,omitempty"`
	ReleaseURL      string `json:"release_url,omitempty"`
	ETag            string `json:"etag,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	LastErrorAt     string `json:"last_error_at,omitempty"`
}

// GetCacheDir returns ~/.buddy/cache (honoring BUDDY_DIR when buddyDir is empty).
func GetCacheDir(buddyDir string) string {
	if strings.TrimSpace(buddyDir) == "" {
		buddyDir = state.GetBuddyDir()
	}
	return filepath.Join(buddyDir, "cache")
}

// GetCachePath returns ~/.buddy/cache/update-check.json.
func GetCachePath(buddyDir string) string {
	return filepath.Join(GetCacheDir(buddyDir), "update-check.json")
}

// GetRefreshLockPath returns ~/.buddy/cache/.update-check.lock.
func GetRefreshLockPath(buddyDir string) string {
	return filepath.Join(GetCacheDir(buddyDir), ".update-check.lock")
}

// GetApplyLockPath returns ~/.buddy/cache/.update-apply.lock.
func GetApplyLockPath(buddyDir string) string {
	return filepath.Join(GetCacheDir(buddyDir), ".update-apply.lock")
}

// LoadCache reads update-check.json if present. Missing or corrupt cache files return an empty Cache.
func LoadCache(buddyDir string) (*Cache, error) {
	path := GetCachePath(buddyDir)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &Cache{SchemaVersion: CacheSchemaVersion}, nil
		}
		return nil, err
	}
	var c Cache
	if err := json.Unmarshal(data, &c); err != nil {
		return &Cache{SchemaVersion: CacheSchemaVersion}, nil
	}
	if c.SchemaVersion == 0 {
		c.SchemaVersion = CacheSchemaVersion
	}
	return &c, nil
}

// SaveCache atomically persists update-check.json into ~/.buddy/cache/.
func SaveCache(buddyDir string, c *Cache) error {
	if c == nil {
		return fmt.Errorf("cache is nil")
	}
	dir := GetCacheDir(buddyDir)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if c.SchemaVersion == 0 {
		c.SchemaVersion = CacheSchemaVersion
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".update-check-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, GetCachePath(buddyDir)); err != nil {
		return err
	}
	tmpPath = ""
	return nil
}

// ShouldRefresh reports whether a background release check should run at now.
func (c *Cache) ShouldRefresh(now time.Time, cooldown, errorBackoff time.Duration) bool {
	if cooldown <= 0 {
		cooldown = DefaultCheckCooldown
	}
	if errorBackoff <= 0 {
		errorBackoff = DefaultErrorBackoff
	}
	if c == nil {
		return true
	}

	if errTime, ok := parseCacheTime(c.LastErrorAt); ok {
		if now.Sub(errTime) < errorBackoff {
			return false
		}
	}

	checkedTime, ok := parseCacheTime(c.CheckedAt)
	if !ok {
		return true
	}
	return now.Sub(checkedTime) >= cooldown
}

func parseCacheTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, false
		}
	}
	return t, true
}

// TryWithNonBlockingLock attempts to acquire an exclusive non-blocking flock on lockPath.
// Returns acquired=false, err=nil if another process already holds the lock.
func TryWithNonBlockingLock(lockPath string, fn func() error) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		return false, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return false, err
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return false, nil
		}
		return false, err
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	return true, fn()
}
