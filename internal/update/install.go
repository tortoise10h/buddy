package update

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tortoise10h/buddy/internal/setup"
)

// ResolveTargetPaths resolves the buddy-ctl binary path to replace and the companion buddy launcher path.
func ResolveTargetPaths(exePath, launcherPath string, lookPath func(string) (string, error)) (string, string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	targetBin := strings.TrimSpace(exePath)
	if targetBin == "" {
		var err error
		targetBin, err = os.Executable()
		if err != nil {
			return "", "", fmt.Errorf("failed to resolve current buddy-ctl executable: %w", err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(targetBin); err == nil {
		targetBin = resolved
	}
	if abs, err := filepath.Abs(targetBin); err == nil {
		targetBin = abs
	}

	targetLauncher := strings.TrimSpace(launcherPath)
	if targetLauncher == "" {
		sibling := filepath.Join(filepath.Dir(targetBin), "buddy")
		if _, err := os.Lstat(sibling); err == nil {
			targetLauncher = sibling
		} else if found, err := lookPath("buddy"); err == nil && found != "" {
			targetLauncher = found
		} else {
			targetLauncher = sibling
		}
	}
	if abs, err := filepath.Abs(targetLauncher); err == nil {
		targetLauncher = abs
	}

	return targetBin, targetLauncher, nil
}

// CheckDirWritable verifies the process can create and remove a file inside dir.
func CheckDirWritable(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return fmt.Errorf("target directory is empty")
	}
	f, err := os.CreateTemp(dir, ".buddy-write-check-*")
	if err != nil {
		return fmt.Errorf("target directory %s is not writable: %w", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// ProbeBinaryVersion executes `<binPath> version` with a 5-second timeout to verify the binary runs cleanly.
func ProbeBinaryVersion(ctx context.Context, binPath string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(probeCtx, binPath, "version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("downloaded binary failed version sanity check: %w (output: %s)", err, strings.TrimSpace(string(out)))
	}
	trimmed := strings.TrimSpace(string(out))
	if !strings.HasPrefix(trimmed, "buddy-ctl ") {
		return "", fmt.Errorf("downloaded binary returned unexpected version output: %q", trimmed)
	}
	return trimmed, nil
}

// ReplaceBinaryAtomic downloads a new binary into the same directory as targetPath, verifies its
// SHA256 checksum (when expectedSHA256 is non-empty), runs a pre-swap sanity probe, and atomically renames it.
func ReplaceBinaryAtomic(
	ctx context.Context,
	client *Client,
	downloadURL string,
	expectedSHA256 string,
	targetPath string,
	probeFn func(context.Context, string) (string, error),
) (string, error) {
	dir := filepath.Dir(targetPath)
	if err := CheckDirWritable(dir); err != nil {
		return "", err
	}
	if probeFn == nil {
		probeFn = ProbeBinaryVersion
	}

	tmp, err := os.CreateTemp(dir, ".buddy-ctl-update-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	actualSHA, _, err := client.DownloadToFile(ctx, downloadURL, tmp, MaxBinaryBytes)
	if err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("failed to sync downloaded binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("failed to close downloaded binary: %w", err)
	}

	if strings.TrimSpace(expectedSHA256) != "" && !strings.EqualFold(actualSHA, strings.TrimSpace(expectedSHA256)) {
		return actualSHA, fmt.Errorf("SHA256 checksum mismatch: expected %s, got %s", strings.ToLower(expectedSHA256), actualSHA)
	}

	if err := os.Chmod(tmpPath, 0755); err != nil {
		return actualSHA, fmt.Errorf("failed to mark downloaded binary executable: %w", err)
	}

	if _, err := probeFn(ctx, tmpPath); err != nil {
		return actualSHA, err
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		return actualSHA, fmt.Errorf("failed to atomically replace %s: %w", targetPath, err)
	}
	tmpPath = ""
	return actualSHA, nil
}

// RunNewBinarySetupUpgrade invokes the newly installed buddy-ctl binary to refresh managed assets silently.
// When rolling back to a legacy release (<= v0.6.2) that does not support --buddy-bin-path, it retries without that flag.
func RunNewBinarySetupUpgrade(ctx context.Context, buddyCtlPath, buddyBinPath string) (*setup.Result, error) {
	baseArgs := []string{
		"setup",
		"--upgrade",
		"--buddy-ctl-path", buddyCtlPath,
		"--json",
	}
	hasBinPath := strings.TrimSpace(buddyBinPath) != ""
	args := append([]string(nil), baseArgs...)
	if hasBinPath {
		args = append(args, "--buddy-bin-path", buddyBinPath)
	}

	stdout, detail, err := execSetupUpgrade(ctx, buddyCtlPath, args)
	if err != nil && hasBinPath && strings.Contains(detail, "unknown flag: --buddy-bin-path") {
		stdout, detail, err = execSetupUpgrade(ctx, buddyCtlPath, baseArgs)
	}
	if err != nil {
		return nil, fmt.Errorf("post-upgrade asset refresh failed: %w (%s)", err, detail)
	}

	var res setup.Result
	if err := json.Unmarshal(stdout, &res); err != nil {
		return nil, fmt.Errorf("failed to parse setup --upgrade JSON output: %w", err)
	}
	return &res, nil
}

func execSetupUpgrade(ctx context.Context, buddyCtlPath string, args []string) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, buddyCtlPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return nil, detail, err
	}
	return stdout.Bytes(), "", nil
}
