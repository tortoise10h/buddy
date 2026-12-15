package worktree

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// SetupManifest represents the parsed subset of `<repo>/.wt/setup.toml`.
type SetupManifest struct {
	Version int
	Env     struct {
		Copy         []string
		Ignore       []string
		RequiredKeys []string
	}
	Ports struct {
		Vars []string
		Base int
		Step int
	}
	Clone struct {
		Paths           []string
		ValidateAgainst []string
	}
	Install struct {
		Command string
	}
	Prepare struct {
		Commands []string
	}
	Hooks struct {
		OnCreate string
		OnReady  string
		OnRemove string
	}
}

// ParseSetupManifest parses the supported TOML subset in `<repo>/.wt/setup.toml`
// without external dependencies.
func ParseSetupManifest(path string) (*SetupManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := &SetupManifest{}
	section := ""
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		line := stripTOMLComment(lines[i])
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)

		// Support multi-line string arrays `[ ... ]`.
		for strings.HasPrefix(val, "[") && !strings.HasSuffix(val, "]") && i+1 < len(lines) {
			i++
			next := strings.TrimSpace(stripTOMLComment(lines[i]))
			if next != "" {
				val += " " + next
			}
		}

		switch section {
		case "":
			if key == "version" {
				if n, err := strconv.Atoi(val); err == nil {
					m.Version = n
				}
			}
		case "env":
			switch key {
			case "copy":
				m.Env.Copy = parseTOMLStringArray(val)
			case "ignore":
				m.Env.Ignore = parseTOMLStringArray(val)
			case "required_keys":
				m.Env.RequiredKeys = parseTOMLStringArray(val)
			}
		case "ports":
			switch key {
			case "vars":
				m.Ports.Vars = parseTOMLStringArray(val)
			case "base":
				if n, err := strconv.Atoi(val); err == nil {
					m.Ports.Base = n
				}
			case "step":
				if n, err := strconv.Atoi(val); err == nil {
					m.Ports.Step = n
				}
			}
		case "clone":
			switch key {
			case "paths":
				m.Clone.Paths = parseTOMLStringArray(val)
			case "validate_against":
				m.Clone.ValidateAgainst = parseTOMLStringArray(val)
			}
		case "install":
			if key == "command" {
				m.Install.Command = parseTOMLString(val)
			}
		case "prepare":
			if key == "commands" {
				m.Prepare.Commands = parseTOMLStringArray(val)
			}
		case "hooks":
			switch key {
			case "on_create":
				m.Hooks.OnCreate = parseTOMLString(val)
			case "on_ready":
				m.Hooks.OnReady = parseTOMLString(val)
			case "on_remove":
				m.Hooks.OnRemove = parseTOMLString(val)
			}
		}
	}
	return m, nil
}

func stripTOMLComment(line string) string {
	inQuotes := false
	var quoteChar byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inQuotes {
			if c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == quoteChar {
				inQuotes = false
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuotes = true
			quoteChar = c
		} else if c == '#' {
			return line[:i]
		}
	}
	return line
}

func parseTOMLString(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && ((raw[0] == '"' && raw[len(raw)-1] == '"') || (raw[0] == '\'' && raw[len(raw)-1] == '\'')) {
		return raw[1 : len(raw)-1]
	}
	return raw
}

func parseTOMLStringArray(raw string) []string {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		if s := parseTOMLString(raw); s != "" {
			return []string{s}
		}
		return nil
	}
	inner := strings.TrimSpace(raw[1 : len(raw)-1])
	if inner == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	inQuotes := false
	var quoteChar byte
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if inQuotes {
			if c == '\\' && i+1 < len(inner) {
				i++
				cur.WriteByte(inner[i])
				continue
			}
			if c == quoteChar {
				inQuotes = false
				continue
			}
			cur.WriteByte(c)
			continue
		}
		if c == '"' || c == '\'' {
			inQuotes = true
			quoteChar = c
		} else if c == ',' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
		} else if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			cur.WriteByte(c)
		}
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// SetupOptions configures the layered worktree setup engine.
type SetupOptions struct {
	MainRepoPath      string
	WorktreePath      string
	TaskSlug          string
	CopyEnv           []string
	IgnoreEnv         []string
	Ports             map[string]int
	EnableAPFSClone   bool
	SkipDepInstall    bool // True when engine-native setup already ran (e.g. OpenCode)
	RunInstallCommand bool // Run package manager install if APFS clone didn't apply
}

// SetupResult summarizes the outcome of worktree setup (never contains secret values).
type SetupResult struct {
	Status      string   `json:"status"` // "success", "skipped", "failed"
	Strategy    string   `json:"strategy,omitempty"`
	CopiedEnv   []string `json:"copied_env,omitempty"`
	ClonedPaths []string `json:"cloned_paths,omitempty"`
	LogPath     string   `json:"log_path,omitempty"`
	DurationSec float64  `json:"duration_sec"`
	Error       string   `json:"error,omitempty"`
}

// SetupLogFile is the filename written inside a worktree by RunSetup.
const SetupLogFile = ".buddy-setup.log"

// RunSetup executes the layered worktree setup pipeline and writes a secret-safe
// log to `<worktree>/.buddy-setup.log`.
func RunSetup(ctx context.Context, opts SetupOptions) *SetupResult {
	start := time.Now()
	res := &SetupResult{
		Status:  "success",
		LogPath: filepath.Join(opts.WorktreePath, SetupLogFile),
	}

	var logBuf strings.Builder
	logf := func(format string, args ...any) {
		fmt.Fprintf(&logBuf, "[%s] %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
	defer func() {
		res.DurationSec = time.Since(start).Seconds()
		if opts.WorktreePath != "" {
			_ = os.WriteFile(res.LogPath, []byte(logBuf.String()), 0644)
		}
	}()

	// Layer 1: Optional repository manifest (.wt/setup.toml).
	var manifest *SetupManifest
	manifestPath := filepath.Join(opts.MainRepoPath, ".wt", "setup.toml")
	if m, err := ParseSetupManifest(manifestPath); err == nil {
		manifest = m
		logf("loaded manifest %s", manifestPath)
	}

	// Layer 2: Secret-safe .env seeding & parameterization.
	copyPatterns := opts.CopyEnv
	ignorePatterns := opts.IgnoreEnv
	if manifest != nil && len(manifest.Env.Copy) > 0 {
		copyPatterns = manifest.Env.Copy
	}
	if manifest != nil && len(manifest.Env.Ignore) > 0 {
		ignorePatterns = manifest.Env.Ignore
	}
	if len(copyPatterns) == 0 {
		copyPatterns = []string{".env", ".env.local"}
	}
	if len(ignorePatterns) == 0 {
		ignorePatterns = []string{".env.production", ".env.prod"}
	}

	copied, envErr := CopyAndParameterizeEnv(opts.MainRepoPath, opts.WorktreePath, copyPatterns, ignorePatterns, opts.Ports, opts.TaskSlug)
	if envErr != nil {
		logf("env seeding warning: %v", envErr)
	}
	res.CopiedEnv = copied
	if len(copied) > 0 {
		logf("seeded env files (values redacted): %s", strings.Join(copied, ", "))
	}

	if opts.SkipDepInstall {
		res.Strategy = "engine_native_with_env_overlay"
		logf("skipping dependency install (handled natively by engine)")
		return res
	}

	// Layer 3: Fast APFS clonefile seeding (macOS) for eligible dependency dirs.
	clonePaths := []string{"node_modules"}
	lockfiles := []string{"pnpm-lock.yaml", "package-lock.json", "yarn.lock", "bun.lockb"}
	if manifest != nil {
		if len(manifest.Clone.Paths) > 0 {
			clonePaths = manifest.Clone.Paths
		}
		if len(manifest.Clone.ValidateAgainst) > 0 {
			lockfiles = manifest.Clone.ValidateAgainst
		}
	}

	clonedAny := false
	if opts.EnableAPFSClone && runtime.GOOS == "darwin" {
		for _, relPath := range clonePaths {
			if isUnsafeClonePath(relPath) {
				logf("skipping APFS clone for unsafe path %q (embedded interpreter paths)", relPath)
				continue
			}
			srcDir := filepath.Join(opts.MainRepoPath, relPath)
			dstDir := filepath.Join(opts.WorktreePath, relPath)
			fi, err := os.Stat(srcDir)
			if err != nil || !fi.IsDir() {
				continue
			}
			if !lockfilesMatch(opts.MainRepoPath, opts.WorktreePath, lockfiles) {
				logf("skipping APFS clone for %q: lockfile checksum mismatch between main and worktree", relPath)
				continue
			}
			if _, dstErr := os.Stat(dstDir); dstErr == nil {
				continue
			}
			if err := cloneDirAPFS(ctx, srcDir, dstDir); err != nil {
				logf("APFS clone failed for %q (will fall back): %v", relPath, err)
				continue
			}
			clonedAny = true
			res.ClonedPaths = append(res.ClonedPaths, relPath)
			res.Strategy = "apfs_clone"
			logf("APFS cloned %s", relPath)
		}
	}

	// Layer 4: Explicit manifest install / prepare / hooks (when enabled).
	if manifest != nil {
		if !clonedAny && opts.RunInstallCommand && strings.TrimSpace(manifest.Install.Command) != "" {
			logf("running manifest install: %s", manifest.Install.Command)
			if out, err := runSetupShellCmd(ctx, opts.WorktreePath, manifest.Install.Command); err != nil {
				logf("install failed: %v\n%s", err, out)
				res.Status = "failed"
				res.Error = fmt.Sprintf("install command failed: %v", err)
				return res
			}
			res.Strategy = "manifest_install"
		}
		for _, prepCmd := range manifest.Prepare.Commands {
			if strings.TrimSpace(prepCmd) == "" {
				continue
			}
			logf("running prepare: %s", prepCmd)
			if out, err := runSetupShellCmd(ctx, opts.WorktreePath, prepCmd); err != nil {
				logf("prepare failed: %v\n%s", err, out)
				res.Status = "failed"
				res.Error = fmt.Sprintf("prepare command failed: %v", err)
				return res
			}
		}
		if strings.TrimSpace(manifest.Hooks.OnCreate) != "" {
			logf("running hook on_create: %s", manifest.Hooks.OnCreate)
			if out, err := runSetupShellCmd(ctx, opts.WorktreePath, manifest.Hooks.OnCreate); err != nil {
				logf("hook on_create failed: %v\n%s", err, out)
				res.Status = "failed"
				res.Error = fmt.Sprintf("on_create hook failed: %v", err)
				return res
			}
		}
	}

	if res.Strategy == "" {
		if len(res.CopiedEnv) > 0 {
			res.Strategy = "env_only"
		} else {
			res.Strategy = "noop"
		}
	}
	return res
}

// isUnsafeClonePath rejects Python virtual environments whose scripts embed absolute paths.
func isUnsafeClonePath(relPath string) bool {
	base := strings.ToLower(filepath.Base(filepath.Clean(relPath)))
	return base == ".venv" || base == "venv" || base == "virtualenv"
}

func lockfilesMatch(mainRepo, wtDir string, lockfiles []string) bool {
	matchedAny := false
	for _, lf := range lockfiles {
		src := filepath.Join(mainRepo, lf)
		dst := filepath.Join(wtDir, lf)
		srcHash, sErr := fileSHA256(src)
		dstHash, dErr := fileSHA256(dst)
		if os.IsNotExist(sErr) && os.IsNotExist(dErr) {
			continue
		}
		if sErr != nil || dErr != nil {
			return false
		}
		if srcHash != dstHash {
			return false
		}
		matchedAny = true
	}
	// If no known lockfiles exist at all, allow cloning only when none diverged.
	return matchedAny || len(lockfiles) == 0
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cloneDirAPFS(ctx context.Context, src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "cp", "-R", "-c", src, dst)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp -R -c: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runSetupShellCmd(ctx context.Context, cwd, shellCmd string) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-lc", shellCmd)
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// CopyAndParameterizeEnv copies allowlisted env files from srcRoot to dstRoot,
// rewriting configured port variables and COMPOSE_PROJECT_NAME without ever logging values.
func CopyAndParameterizeEnv(srcRoot, dstRoot string, copyPatterns, ignorePatterns []string, ports map[string]int, taskSlug string) ([]string, error) {
	if strings.TrimSpace(srcRoot) == "" || strings.TrimSpace(dstRoot) == "" {
		return nil, nil
	}

	ignoreSet := make(map[string]bool, len(ignorePatterns))
	for _, pat := range ignorePatterns {
		ignoreSet[strings.ToLower(strings.TrimSpace(pat))] = true
	}

	seen := make(map[string]bool)
	var copied []string

	for _, pat := range copyPatterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		matches, err := filepath.Glob(filepath.Join(srcRoot, pat))
		if err != nil {
			continue
		}
		for _, absSrc := range matches {
			rel, rErr := filepath.Rel(srcRoot, absSrc)
			if rErr != nil || strings.HasPrefix(rel, "..") {
				continue
			}
			if seen[rel] || ignoreSet[strings.ToLower(rel)] || ignoreSet[strings.ToLower(filepath.Base(rel))] {
				continue
			}
			fi, statErr := os.Stat(absSrc)
			if statErr != nil || fi.IsDir() {
				continue
			}
			raw, readErr := os.ReadFile(absSrc)
			if readErr != nil {
				return copied, readErr
			}

			updated := parameterizeEnvContent(string(raw), ports, taskSlug)
			dstPath := filepath.Join(dstRoot, rel)
			if err := os.MkdirAll(filepath.Dir(dstPath), 0755); err != nil {
				return copied, err
			}
			if err := os.WriteFile(dstPath, []byte(updated), fi.Mode().Perm()); err != nil {
				return copied, err
			}
			seen[rel] = true
			copied = append(copied, rel)
		}
	}
	return copied, nil
}

var envAssignRe = regexp.MustCompile(`^(\s*(?:export\s+)?)([A-Za-z_][A-Za-z0-9_]*)(\s*=\s*)(.*)$`)

func parameterizeEnvContent(content string, ports map[string]int, taskSlug string) string {
	var out strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(content))
	first := true
	safeSlug := strings.ReplaceAll(strings.TrimSpace(taskSlug), "-", "_")

	for scanner.Scan() {
		if !first {
			out.WriteByte('\n')
		}
		first = false

		line := scanner.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out.WriteString(line)
			continue
		}

		m := envAssignRe.FindStringSubmatch(line)
		if len(m) != 5 {
			out.WriteString(line)
			continue
		}
		prefix, key, eq, val := m[1], m[2], m[3], m[4]

		if port, ok := ports[key]; ok && port > 0 {
			out.WriteString(fmt.Sprintf("%s%s%s%d", prefix, key, eq, port))
			continue
		}
		if key == "COMPOSE_PROJECT_NAME" && safeSlug != "" {
			cleanVal := strings.Trim(strings.TrimSpace(val), `"'`)
			if cleanVal != "" && !strings.HasSuffix(cleanVal, "_"+safeSlug) {
				out.WriteString(fmt.Sprintf("%s%s%s%s_%s", prefix, key, eq, cleanVal, safeSlug))
				continue
			}
		}
		out.WriteString(line)
	}
	if strings.HasSuffix(content, "\n") {
		out.WriteByte('\n')
	}
	return out.String()
}
