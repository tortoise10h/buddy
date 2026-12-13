package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tortoise10h/buddy/internal/backend"
)

const (
	sessionPrefix       = "hc:"
	labelBuddyProject   = "buddy.project"
	labelBuddyTask      = "buddy.task"
	labelWhere          = "where"
	maxTerminalNameLen  = 32
)

// Runner executes an hc CLI command and returns stdout or an error.
type Runner func(ctx context.Context, name string, args ...string) (string, error)

// Option configures a HerdrBackend instance.
type Option func(*HerdrBackend)

// HerdrBackend implements backend.TerminalBackend and backend.ProgramStatusProvider
// on top of herdr-core (hc), preferring Unix socket JSON-RPC 2.0 with CLI fallback.
type HerdrBackend struct {
	binPath    string
	appBinPath string
	socketPath string
	callerID   string

	runner    Runner
	appRunner Runner
	rpcClient RPCClient

	hasCustomRunner    bool
	hasCustomAppRunner bool
	hasCustomRPC       bool
	hasCustomSocket    bool
}

var (
	_ backend.TerminalBackend       = (*HerdrBackend)(nil)
	_ backend.ProgramStatusProvider = (*HerdrBackend)(nil)
)

// NewHerdrBackend creates a HerdrBackend configured with the provided options.
// With no options, it uses the default Unix socket JSON-RPC client and falls back
// to the hc CLI binary when the socket is unreachable.
func NewHerdrBackend(opts ...Option) *HerdrBackend {
	b := &HerdrBackend{}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}

	if b.hasCustomSocket && !b.hasCustomRPC {
		b.rpcClient = NewUnixRPCClient(b.socketPath)
	}

	// Keep unit tests strictly isolated: injecting a custom runner disables the
	// live Unix socket and live herdr-app unless explicitly set; injecting a
	// custom RPC/socket disables live CLI runners unless explicitly set; injecting
	// only WithAppRunner disables live hc CLI/socket unless explicitly set.
	hasAnyHC := b.hasCustomRunner || b.hasCustomRPC || b.hasCustomSocket
	if !hasAnyHC && !b.hasCustomAppRunner {
		b.runner = defaultRunner
		b.appRunner = defaultRunner
		if sock := ResolveSocketPath(); sock != "" {
			b.rpcClient = NewUnixRPCClient(sock)
		}
	} else {
		if hasAnyHC {
			if !b.hasCustomRunner && (b.hasCustomRPC || b.hasCustomSocket) {
				// Leave b.runner nil so mocked RPC tests never invoke a live hc binary.
			} else if b.hasCustomRunner && !b.hasCustomRPC && !b.hasCustomSocket {
				b.rpcClient = nil
			}
		}
		if !b.hasCustomAppRunner {
			// Leave b.appRunner nil so hc-only mocked tests never invoke a live herdr-app binary.
		}
	}

	return b
}

// WithRunner overrides the CLI command runner (intended for tests).
func WithRunner(r Runner) Option {
	return func(b *HerdrBackend) {
		b.runner = r
		b.hasCustomRunner = true
	}
}

// WithBinPath overrides the path to the hc CLI binary.
func WithBinPath(p string) Option {
	return func(b *HerdrBackend) {
		b.binPath = p
	}
}

// WithRPCClient overrides the JSON-RPC 2.0 client (intended for tests).
func WithRPCClient(c RPCClient) Option {
	return func(b *HerdrBackend) {
		b.rpcClient = c
		b.hasCustomRPC = true
	}
}

// WithSocketPath overrides the Unix domain socket path for JSON-RPC calls.
func WithSocketPath(p string) Option {
	return func(b *HerdrBackend) {
		b.socketPath = p
		b.hasCustomSocket = true
	}
}

// WithCallerID overrides the HC_TERMINAL_ID caller passed in RPC calls.
func WithCallerID(id string) Option {
	return func(b *HerdrBackend) {
		b.callerID = id
	}
}

func defaultRunner(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		exitCode := 1
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitCode = exitErr.ExitCode()
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = strings.TrimSpace(stdout.String())
		}
		return stdout.String(), fmt.Errorf("%s command failed (exit %d): %s %v: %s", filepath.Base(name), exitCode, name, args, errMsg)
	}
	return stdout.String(), nil
}

func (b *HerdrBackend) getHcBin() string {
	if b.binPath != "" {
		return b.binPath
	}
	if envBin := strings.TrimSpace(os.Getenv("BUDDY_HC_BIN")); envBin != "" {
		return envBin
	}
	if path, err := exec.LookPath("hc"); err == nil {
		return path
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		standardPath := filepath.Join(home, ".local", "bin", "hc")
		if fi, err := os.Stat(standardPath); err == nil && !fi.IsDir() && fi.Mode().Perm()&0111 != 0 {
			return standardPath
		}
	}
	return "hc"
}

func (b *HerdrBackend) hasHC() bool {
	return b.rpcClient != nil || b.runner != nil
}

func (b *HerdrBackend) runCLI(ctx context.Context, args ...string) (string, error) {
	if b.runner == nil {
		return "", fmt.Errorf("herdr cli runner is not configured")
	}
	return b.runner(ctx, b.getHcBin(), args...)
}

func (b *HerdrBackend) effectiveCallerID() *string {
	caller := strings.TrimSpace(b.callerID)
	if caller == "" {
		caller = strings.TrimSpace(os.Getenv("HC_TERMINAL_ID"))
	}
	if caller == "" {
		return nil
	}
	return &caller
}

func (b *HerdrBackend) canFallbackToCLI(ctx context.Context, rpcErr error) bool {
	if b.runner == nil || ctx.Err() != nil {
		return false
	}
	return !isRPCProtocolError(rpcErr)
}

func (b *HerdrBackend) Name() string {
	return "herdr"
}

func (b *HerdrBackend) IsAvailable(ctx context.Context) bool {
	if b.rpcClient != nil {
		var status map[string]any
		err := b.rpcClient.Call(ctx, "server.status", map[string]any{}, &status)
		if err == nil {
			return true
		}
		if !b.canFallbackToCLI(ctx, err) {
			return false
		}
	}
	if b.runner != nil {
		_, err := b.runCLI(ctx, "server", "status", "--json")
		return err == nil
	}
	return false
}

type hcStatus struct {
	App      string `json:"app,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Msg      string `json:"msg,omitempty"`
	Progress *int   `json:"progress,omitempty"`
	State    string `json:"state"`
	Title    string `json:"title,omitempty"`
}

type hcForeground struct {
	Argv []string `json:"argv"`
	Cwd  string   `json:"cwd"`
	Name string   `json:"name"`
	Pid  int      `json:"pid"`
}

type hcTerminal struct {
	Address    string              `json:"address"`
	Argv       []string            `json:"argv"`
	Cwd        string              `json:"cwd"`
	Foreground *hcForeground       `json:"foreground,omitempty"`
	Labels     map[string]string   `json:"labels"`
	Name       *string             `json:"name,omitempty"`
	Records    map[string]hcStatus `json:"records,omitempty"`
	State      string              `json:"state"`
	Status     *hcStatus           `json:"status,omitempty"`
	StatusMs   *uint64             `json:"status_ms,omitempty"`
	Title      string              `json:"title,omitempty"`
	Turn       uint64              `json:"turn"`
}

type hcListResult struct {
	Terminals []hcTerminal `json:"terminals"`
}

type hcLsItem struct {
	Address string            `json:"address"`
	Agent   string            `json:"agent,omitempty"`
	Cwd     string            `json:"cwd"`
	Labels  map[string]string `json:"labels,omitempty"`
	Name    *string           `json:"name,omitempty"`
	State   string            `json:"state"`
	Title   string            `json:"title,omitempty"`
	Where   string            `json:"where,omitempty"`
}

type hcLsOutput struct {
	Terminals []hcLsItem `json:"terminals"`
}

type hcReadResult struct {
	Text     string  `json:"text"`
	Complete bool    `json:"complete"`
	How      string  `json:"how"`
	Why      *string `json:"why,omitempty"`
}

// EnsureSession resolves or creates a herdr-app Space (1 project = 1 Space)
// when herdr-app is running, falling back to a synthetic hc:<project> session
// when headless.
func (b *HerdrBackend) EnsureSession(ctx context.Context, name string, cwd string) (backend.SessionInfo, error) {
	if strings.TrimSpace(name) == "" {
		return backend.SessionInfo{}, fmt.Errorf("herdr ensure session: project name is required")
	}
	if b.isAppRunning(ctx) {
		return b.ensureSpace(ctx, name, cwd)
	}
	return backend.SessionInfo{
		SessionID: sessionPrefix + name,
		Name:      name,
		Path:      cwd,
	}, nil
}

func (b *HerdrBackend) listLiveTerminals(ctx context.Context) ([]hcTerminal, error) {
	if b.rpcClient != nil {
		var res hcListResult
		err := b.rpcClient.Call(ctx, "terminal.list", map[string]any{"all": false}, &res)
		if err == nil {
			live := make([]hcTerminal, 0, len(res.Terminals))
			for _, t := range res.Terminals {
				if t.State == "" || t.State == "live" {
					live = append(live, t)
				}
			}
			return live, nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return nil, err
		}
	}

	out, err := b.runCLI(ctx, "ls", "--json")
	if err != nil {
		return nil, err
	}

	var lsData hcLsOutput
	if err := json.Unmarshal([]byte(out), &lsData); err != nil {
		return nil, fmt.Errorf("failed to parse hc ls JSON: %w", err)
	}

	terminals := make([]hcTerminal, 0, len(lsData.Terminals))
	for _, item := range lsData.Terminals {
		if item.State != "" && item.State != "live" {
			continue
		}
		// hc ls --json omits labels; enrich via hc get when labels are absent.
		if item.Labels == nil && item.Address != "" {
			if full, getErr := b.getTerminalCLI(ctx, item.Address); getErr == nil {
				if full.State == "" || full.State == "live" {
					terminals = append(terminals, full)
				}
				continue
			}
		}
		labels := make(map[string]string, len(item.Labels)+1)
		for k, v := range item.Labels {
			labels[k] = v
		}
		if labels[labelWhere] == "" && item.Where != "" {
			labels[labelWhere] = item.Where
		}
		terminals = append(terminals, hcTerminal{
			Address: item.Address,
			Cwd:     item.Cwd,
			Labels:  labels,
			Name:    item.Name,
			State:   item.State,
			Title:   item.Title,
		})
	}
	return terminals, nil
}

func (b *HerdrBackend) getTerminalCLI(ctx context.Context, target string) (hcTerminal, error) {
	out, err := b.runCLI(ctx, "get", target, "--json")
	if err != nil {
		return hcTerminal{}, err
	}
	var term hcTerminal
	if err := json.Unmarshal([]byte(out), &term); err != nil {
		return hcTerminal{}, fmt.Errorf("failed to parse hc get JSON: %w", err)
	}
	return term, nil
}

func (b *HerdrBackend) getTerminal(ctx context.Context, target string) (hcTerminal, error) {
	if b.rpcClient != nil {
		params := map[string]any{
			"terminal": target,
		}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		var term hcTerminal
		err := b.rpcClient.Call(ctx, "terminal.get", params, &term)
		if err == nil {
			return term, nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return hcTerminal{}, err
		}
	}
	return b.getTerminalCLI(ctx, target)
}

func effectiveCwd(t hcTerminal) string {
	if strings.TrimSpace(t.Cwd) != "" {
		return t.Cwd
	}
	if t.Foreground != nil {
		return t.Foreground.Cwd
	}
	return ""
}

func projectNameForTerminal(t hcTerminal) string {
	if p := strings.TrimSpace(t.Labels[labelBuddyProject]); p != "" {
		return p
	}
	if w := strings.TrimSpace(t.Labels[labelWhere]); w != "" {
		if idx := strings.Index(w, " / "); idx > 0 {
			if prefix := strings.TrimSpace(w[:idx]); prefix != "" {
				return prefix
			}
		}
	}
	if cwd := effectiveCwd(t); cwd != "" {
		base := filepath.Base(filepath.Clean(cwd))
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	return "default"
}

func windowLabelForTerminal(t hcTerminal) string {
	if task := strings.TrimSpace(t.Labels[labelBuddyTask]); task != "" {
		return task
	}
	if t.Name != nil && strings.TrimSpace(*t.Name) != "" {
		return strings.TrimSpace(*t.Name)
	}
	if w := strings.TrimSpace(t.Labels[labelWhere]); w != "" {
		return w
	}
	if strings.TrimSpace(t.Title) != "" {
		return strings.TrimSpace(t.Title)
	}
	return t.Address
}

func (b *HerdrBackend) ListSessions(ctx context.Context) ([]backend.SessionInfo, error) {
	var (
		appLs      *appLsOutput
		appTermIDs map[string]bool
		spaceIDs   map[string]bool
		spaceNames map[string]bool
	)
	if b.isAppRunning(ctx) {
		ls, err := b.appList(ctx)
		if err != nil {
			return nil, err
		}
		appLs = ls
		appTermIDs, spaceIDs, spaceNames = collectSpaceTerminalIDs(appLs)
	}

	sessions := make([]backend.SessionInfo, 0)
	if appLs != nil {
		for _, sp := range appLs.Spaces {
			sessions = append(sessions, backend.SessionInfo{
				SessionID: sp.ID,
				Name:      sp.Name,
				Path:      sp.Folder,
			})
		}
	}

	if appLs != nil && !b.hasHC() {
		return sessions, nil
	}

	terminals, err := b.listLiveTerminals(ctx)
	if err != nil {
		return nil, err
	}

	indexByKey := make(map[string]int)
	for _, t := range terminals {
		if appLs != nil {
			if appTermIDs[t.Address] {
				continue
			}
			if spID := strings.TrimSpace(t.Labels[labelHerdrSpace]); spID != "" && spaceIDs[spID] {
				continue
			}
			if bp := strings.ToLower(strings.TrimSpace(t.Labels[labelBuddyProject])); bp != "" && spaceNames[bp] {
				continue
			}
		}

		projName := projectNameForTerminal(t)
		key := strings.ToLower(projName)
		cwd := effectiveCwd(t)
		hasBuddyLabel := strings.TrimSpace(t.Labels[labelBuddyProject]) != ""

		if idx, exists := indexByKey[key]; exists {
			if sessions[idx].Path == "" && cwd != "" {
				sessions[idx].Path = cwd
			} else if hasBuddyLabel && cwd != "" {
				sessions[idx].Path = cwd
			}
			continue
		}

		indexByKey[key] = len(sessions)
		sessions = append(sessions, backend.SessionInfo{
			SessionID: sessionPrefix + projName,
			Name:      projName,
			Path:      cwd,
		})
	}

	return sessions, nil
}

func (b *HerdrBackend) ListWindows(ctx context.Context, sessionID string) ([]backend.WindowInfo, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, fmt.Errorf("herdr list windows: sessionID is required")
	}

	var (
		appLs       *appLsOutput
		subAgentIDs map[string]bool
	)
	if b.isAppRunning(ctx) {
		ls, err := b.appList(ctx)
		if err != nil {
			return nil, err
		}
		appLs = ls
		subAgentIDs = collectSubAgentIDs(appLs)
	}

	var terminals []hcTerminal
	if appLs == nil || b.hasHC() {
		var err error
		terminals, err = b.listLiveTerminals(ctx)
		if err != nil {
			return nil, err
		}
	}

	hcByAddr := make(map[string]hcTerminal, len(terminals))
	for _, t := range terminals {
		hcByAddr[t.Address] = t
	}

	windows := make([]backend.WindowInfo, 0)
	seen := make(map[string]bool)

	addAppSpaceWindows := func(sp appSpace) {
		for _, tab := range sp.Tabs {
			for _, at := range tab.Terminals {
				if at.Terminal == "" || seen[at.Terminal] {
					continue
				}
				seen[at.Terminal] = true
				var hcPtr *hcTerminal
				if hcT, ok := hcByAddr[at.Terminal]; ok {
					hcCopy := hcT
					hcPtr = &hcCopy
				}
				cwd := ""
				if hcPtr != nil {
					cwd = effectiveCwd(*hcPtr)
				}
				windows = append(windows, backend.WindowInfo{
					WindowID:  at.Terminal,
					Label:     windowLabelForAppTerminal(at, tab, hcPtr),
					SessionID: sessionID,
					Cwd:       cwd,
					BlockIDs:  []string{at.Terminal},
				})
			}
		}
	}

	if strings.HasPrefix(sessionID, sessionPrefix) {
		targetProject := strings.TrimPrefix(sessionID, sessionPrefix)
		if appLs != nil {
			for _, sp := range appLs.Spaces {
				if isLocalAppSpace(sp) && strings.EqualFold(sp.Name, targetProject) {
					addAppSpaceWindows(sp)
				}
			}
		}
		for _, t := range terminals {
			if seen[t.Address] || (subAgentIDs[t.Address] && strings.TrimSpace(t.Labels[labelBuddyTask]) == "") {
				continue
			}
			if !strings.EqualFold(projectNameForTerminal(t), targetProject) {
				continue
			}
			seen[t.Address] = true
			windows = append(windows, backend.WindowInfo{
				WindowID:  t.Address,
				Label:     windowLabelForTerminal(t),
				SessionID: sessionID,
				Cwd:       effectiveCwd(t),
				BlockIDs:  []string{t.Address},
			})
		}
		return windows, nil
	}

	var targetSpace *appSpace
	if appLs != nil {
		if sp, ok := findAppSpaceByID(appLs, sessionID); ok {
			targetSpace = &sp
			addAppSpaceWindows(sp)
		}
	}

	for _, t := range terminals {
		if seen[t.Address] || (subAgentIDs[t.Address] && strings.TrimSpace(t.Labels[labelBuddyTask]) == "") {
			continue
		}
		matchesSpace := strings.TrimSpace(t.Labels[labelHerdrSpace]) == sessionID
		if !matchesSpace && targetSpace != nil {
			if bp := strings.TrimSpace(t.Labels[labelBuddyProject]); bp != "" && strings.EqualFold(bp, targetSpace.Name) {
				matchesSpace = true
			}
		}
		if !matchesSpace {
			continue
		}
		seen[t.Address] = true
		windows = append(windows, backend.WindowInfo{
			WindowID:  t.Address,
			Label:     windowLabelForTerminal(t),
			SessionID: sessionID,
			Cwd:       effectiveCwd(t),
			BlockIDs:  []string{t.Address},
		})
	}
	return windows, nil
}

func (b *HerdrBackend) InspectWindow(ctx context.Context, sessionID, windowID string) (backend.WindowInfo, error) {
	if strings.TrimSpace(windowID) == "" {
		return backend.WindowInfo{}, fmt.Errorf("herdr inspect window: windowID is required")
	}

	if !b.hasHC() && b.isAppRunning(ctx) {
		ls, err := b.appList(ctx)
		if err != nil {
			return backend.WindowInfo{}, err
		}
		if loc, ok := findTerminalLocation(ls, windowID); ok {
			resolvedSessionID := sessionID
			if resolvedSessionID == "" {
				resolvedSessionID = loc.SpaceID
			}
			label := loc.TabName
			if label == "" || isNumericTabName(label) {
				label = windowID
			}
			return backend.WindowInfo{
				WindowID:  windowID,
				Label:     label,
				SessionID: resolvedSessionID,
				BlockIDs:  []string{windowID},
			}, nil
		}
		return backend.WindowInfo{}, fmt.Errorf("herdr inspect window: terminal %q not found", windowID)
	}

	term, err := b.getTerminal(ctx, windowID)
	if err != nil {
		return backend.WindowInfo{}, err
	}

	resolvedSessionID := sessionID
	if resolvedSessionID == "" {
		if spID := strings.TrimSpace(term.Labels[labelHerdrSpace]); spID != "" {
			resolvedSessionID = spID
		} else {
			resolvedSessionID = sessionPrefix + projectNameForTerminal(term)
		}
	}

	return backend.WindowInfo{
		WindowID:  term.Address,
		Label:     windowLabelForTerminal(term),
		SessionID: resolvedSessionID,
		Cwd:       effectiveCwd(term),
		BlockIDs:  []string{term.Address},
	}, nil
}

func formatWhereLabel(projectName, taskSlug string) string {
	switch {
	case projectName != "" && taskSlug != "":
		return projectName + " / " + taskSlug
	case projectName != "":
		return projectName
	default:
		return taskSlug
	}
}

// sanitizeTerminalName formats a safe hc --name value: 1-32 chars of [a-z0-9_-].
func sanitizeTerminalName(projectName, taskSlug string) string {
	raw := taskSlug
	if projectName != "" && taskSlug != "" {
		raw = projectName + "-" + taskSlug
	} else if projectName != "" {
		raw = projectName
	}

	var buf strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(raw) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			buf.WriteRune(r)
			lastDash = false
		case r == '-':
			if buf.Len() > 0 && !lastDash {
				buf.WriteRune('-')
				lastDash = true
			}
		default:
			if buf.Len() > 0 && !lastDash {
				buf.WriteRune('-')
				lastDash = true
			}
		}
		if buf.Len() >= maxTerminalNameLen {
			break
		}
	}

	cleaned := strings.Trim(buf.String(), "-_")
	if len(cleaned) > maxTerminalNameLen {
		cleaned = strings.Trim(cleaned[:maxTerminalNameLen], "-_")
	}
	return cleaned
}

func projectNameFromCwd(cwd string) string {
	if clean := strings.TrimSpace(cwd); clean != "" {
		base := filepath.Base(filepath.Clean(clean))
		if base != "" && base != "." && base != string(filepath.Separator) {
			return base
		}
	}
	return "default"
}

func buildBuddyLabels(projectName, taskSlug string) map[string]string {
	labels := make(map[string]string, 3)
	if projectName != "" {
		labels[labelBuddyProject] = projectName
	}
	if taskSlug != "" {
		labels[labelBuddyTask] = taskSlug
	}
	if where := formatWhereLabel(projectName, taskSlug); where != "" {
		labels[labelWhere] = where
	}
	return labels
}

func (b *HerdrBackend) CreateTaskWindow(ctx context.Context, sessionID, taskSlug, cwd string, agentCmd []string) (string, string, error) {
	if b.isAppRunning(ctx) {
		var spaceID, projectName string
		switch {
		case strings.HasPrefix(sessionID, sessionPrefix):
			proj := strings.TrimPrefix(sessionID, sessionPrefix)
			sess, err := b.ensureSpace(ctx, proj, cwd)
			if err != nil {
				return "", "", fmt.Errorf("create task window failed: %w", err)
			}
			spaceID = sess.SessionID
			projectName = sess.Name
			if projectName == "" {
				projectName = proj
			}
		case strings.TrimSpace(sessionID) != "":
			ls, err := b.appList(ctx)
			if err != nil {
				return "", "", fmt.Errorf("create task window failed: %w", err)
			}
			if sp, ok := findAppSpaceByID(ls, sessionID); ok {
				spaceID = sp.ID
				projectName = sp.Name
			} else if strings.HasPrefix(sessionID, "sp") {
				spaceID = sessionID
				projectName = projectNameFromCwd(cwd)
			} else {
				sess, err := b.ensureSpace(ctx, sessionID, cwd)
				if err != nil {
					return "", "", fmt.Errorf("create task window failed: %w", err)
				}
				spaceID = sess.SessionID
				projectName = sess.Name
			}
		default:
			proj := projectNameFromCwd(cwd)
			sess, err := b.ensureSpace(ctx, proj, cwd)
			if err != nil {
				return "", "", fmt.Errorf("create task window failed: %w", err)
			}
			spaceID = sess.SessionID
			projectName = sess.Name
		}

		args := []string{"--space", spaceID}
		if taskSlug != "" {
			args = append(args, "--name", taskSlug)
		}
		if cwd != "" {
			args = append(args, "--folder", cwd)
		}
		if len(agentCmd) > 0 {
			argvJSON, err := json.Marshal(agentCmd)
			if err != nil {
				return "", "", fmt.Errorf("create task window failed: marshal argv: %w", err)
			}
			args = append(args, "--argv", string(argvJSON))
		}
		args = append(args, "--focus", "false")

		res, err := b.appDo(ctx, "tab.new", args...)
		if err != nil {
			return "", "", fmt.Errorf("create task window failed: %w", err)
		}

		termID := strings.TrimSpace(res.Terminal)
		if termID == "" && res.Tab != "" {
			if lsAfter, lsErr := b.appList(ctx); lsErr == nil {
				if foundID, ok := findFirstTerminalInTab(lsAfter, res.Tab); ok {
					termID = foundID
				}
			}
		}
		if termID == "" {
			return "", "", fmt.Errorf("create task window failed: herdr-app tab.new returned empty terminal id")
		}

		if labels := buildBuddyLabels(projectName, taskSlug); len(labels) > 0 && b.hasHC() {
			if err := b.labelTerminal(ctx, termID, labels); err != nil {
				return "", "", fmt.Errorf("create task window failed: label terminal %s: %w", termID, err)
			}
		}
		return termID, termID, nil
	}

	projectName := strings.TrimPrefix(sessionID, sessionPrefix)
	labels := buildBuddyLabels(projectName, taskSlug)

	termName := sanitizeTerminalName(projectName, taskSlug)
	res, err := b.runTerminal(ctx, termName, cwd, labels, agentCmd)
	if err != nil && termName != "" && isNameTakenError(err) {
		// --name must be unique across live terminals; address (tN) and labels are authoritative.
		res, err = b.runTerminal(ctx, "", cwd, labels, agentCmd)
	}
	if err != nil {
		return "", "", fmt.Errorf("create task window failed: %w", err)
	}
	if res.Address == "" {
		return "", "", fmt.Errorf("create task window failed: hc run returned empty terminal address")
	}
	return res.Address, res.Address, nil
}

func (b *HerdrBackend) labelTerminal(ctx context.Context, target string, labels map[string]string) error {
	if len(labels) == 0 {
		return nil
	}
	if b.rpcClient != nil {
		params := map[string]any{
			"terminal": target,
			"labels":   labels,
		}
		err := b.rpcClient.Call(ctx, "terminal.label", params, nil)
		if err == nil {
			return nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return err
		}
	}

	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	args := make([]string, 0, len(keys)+3)
	args = append(args, "label", target)
	for _, k := range keys {
		args = append(args, k+"="+labels[k])
	}
	args = append(args, "--json")

	_, err := b.runCLI(ctx, args...)
	return err
}

func (b *HerdrBackend) runTerminal(ctx context.Context, termName, cwd string, labels map[string]string, agentCmd []string) (hcTerminal, error) {
	if b.rpcClient != nil {
		params := map[string]any{
			"outlive_parent": true,
			"no_notify":      true,
			"wait":           false,
		}
		if len(agentCmd) > 0 {
			params["argv"] = agentCmd
		}
		if cwd != "" {
			params["cwd"] = cwd
		}
		if termName != "" {
			params["name"] = termName
		}
		if len(labels) > 0 {
			params["labels"] = labels
		}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}

		var res hcTerminal
		err := b.rpcClient.Call(ctx, "terminal.run", params, &res)
		if err == nil {
			return res, nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return hcTerminal{}, err
		}
	}

	args := []string{
		"run",
		"--bg",
		"--outlive-parent",
		"--no-notify",
		"--json",
	}
	if cwd != "" {
		args = append(args, "--cwd", cwd)
	}
	if termName != "" {
		args = append(args, "--name", termName)
	}
	if len(labels) > 0 {
		keys := make([]string, 0, len(labels))
		for k := range labels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--label", k+"="+labels[k])
		}
	}
	if len(agentCmd) > 0 {
		args = append(args, "--")
		args = append(args, agentCmd...)
	}

	out, err := b.runCLI(ctx, args...)
	if err != nil {
		return hcTerminal{}, err
	}

	var res hcTerminal
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return hcTerminal{}, fmt.Errorf("failed to parse hc run JSON: %w", err)
	}
	return res, nil
}

func (b *HerdrBackend) Close(ctx context.Context, sessionID, windowID string) error {
	if strings.TrimSpace(windowID) == "" {
		return fmt.Errorf("herdr close: windowID is required")
	}

	if b.isAppRunning(ctx) {
		if ls, err := b.appList(ctx); err == nil {
			if loc, ok := findTerminalLocation(ls, windowID); ok && loc.PaneID != "" {
				if _, closeErr := b.appDo(ctx, "pane.close", "--pane", loc.PaneID); closeErr == nil {
					if !b.hasHC() {
						return nil
					}
					rmErr := b.rmTerminal(ctx, windowID)
					if rmErr == nil || isNotFoundError(rmErr) {
						return nil
					}
					if isLiveError(rmErr) {
						if killErr := b.killTerminal(ctx, windowID); killErr != nil && !isNotFoundError(killErr) && !isFinishedError(killErr) {
							return killErr
						}
						if retryErr := b.rmTerminal(ctx, windowID); retryErr != nil && !isNotFoundError(retryErr) {
							return retryErr
						}
						return nil
					}
					return rmErr
				}
			}
		}
	}

	if err := b.killTerminal(ctx, windowID); err != nil && !isFinishedError(err) {
		return err
	}
	if err := b.rmTerminal(ctx, windowID); err != nil && !isNotFoundError(err) {
		return err
	}
	return nil
}

func (b *HerdrBackend) killTerminal(ctx context.Context, target string) error {
	if b.rpcClient != nil {
		params := map[string]any{"terminal": target}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		err := b.rpcClient.Call(ctx, "terminal.kill", params, nil)
		if err == nil {
			return nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return err
		}
	}
	_, err := b.runCLI(ctx, "kill", target, "--json")
	return err
}

func (b *HerdrBackend) rmTerminal(ctx context.Context, target string) error {
	if b.rpcClient != nil {
		params := map[string]any{"terminal": target}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		err := b.rpcClient.Call(ctx, "terminal.rm", params, nil)
		if err == nil {
			return nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return err
		}
	}
	_, err := b.runCLI(ctx, "rm", target, "--json")
	return err
}

// Focus focuses the terminal's pane or sub-agent in herdr-app when running,
// and acts as a headless no-op when herdr-app is not running.
func (b *HerdrBackend) Focus(ctx context.Context, sessionID, windowID string) error {
	if !b.isAppRunning(ctx) {
		return nil
	}
	if strings.TrimSpace(windowID) == "" {
		return fmt.Errorf("herdr focus: windowID is required")
	}

	ls, err := b.appList(ctx)
	if err != nil {
		return err
	}
	loc, ok := findTerminalLocation(ls, windowID)
	if !ok {
		return nil
	}
	if loc.IsSubAgent {
		_, err = b.appDo(ctx, "agent.focus", "--terminal", windowID)
		return err
	}
	_, err = b.appDo(ctx, "pane.focus", "--terminal", windowID)
	return err
}

// OpenDevSplit splits the pane showing blockID to the right in herdr-app, returning
// the new terminal ID. Returns errors.ErrUnsupported when herdr-app is not running
// or when blockID has no pane.
func (b *HerdrBackend) OpenDevSplit(ctx context.Context, sessionID, blockID, cwd, cmd string) (string, error) {
	if !b.isAppRunning(ctx) {
		return "", fmt.Errorf("%w: herdr-app is not running", errors.ErrUnsupported)
	}
	if strings.TrimSpace(blockID) == "" {
		return "", fmt.Errorf("%w: blockID is required", errors.ErrUnsupported)
	}

	ls, err := b.appList(ctx)
	if err != nil {
		return "", err
	}
	loc, ok := findTerminalLocation(ls, blockID)
	if !ok || loc.PaneID == "" {
		return "", fmt.Errorf("%w: terminal %q has no herdr-app pane", errors.ErrUnsupported, blockID)
	}

	args := []string{"--direction", "right", "--pane", loc.PaneID}
	if trimmedCmd := strings.TrimSpace(cmd); trimmedCmd != "" {
		shellCmd := trimmedCmd
		if trimmedCwd := strings.TrimSpace(cwd); trimmedCwd != "" {
			shellCmd = "cd " + shellSingleQuote(trimmedCwd) + " && " + trimmedCmd
		}
		argvJSON, err := json.Marshal([]string{"/bin/sh", "-lc", shellCmd})
		if err != nil {
			return "", fmt.Errorf("open dev split: marshal argv: %w", err)
		}
		args = append(args, "--argv", string(argvJSON))
	}

	res, err := b.appDo(ctx, "pane.split", args...)
	if err != nil {
		return "", fmt.Errorf("open dev split failed: %w", err)
	}

	termID := strings.TrimSpace(res.Terminal)
	if termID == "" && res.Pane != "" {
		if lsAfter, lsErr := b.appList(ctx); lsErr == nil {
			if foundID, found := findTerminalByPane(lsAfter, res.Pane); found {
				termID = foundID
			}
		}
	}
	if termID == "" {
		return "", fmt.Errorf("open dev split failed: herdr-app pane.split returned empty terminal id")
	}
	return termID, nil
}

func (b *HerdrBackend) Capture(ctx context.Context, sessionID, blockID string, lines int) (string, error) {
	if strings.TrimSpace(blockID) == "" {
		return "", fmt.Errorf("herdr capture: blockID is required")
	}
	if lines < 0 {
		lines = 0
	}

	if b.rpcClient != nil {
		params := map[string]any{
			"terminal": blockID,
			"lines":    lines,
		}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		var res hcReadResult
		err := b.rpcClient.Call(ctx, "terminal.read", params, &res)
		if err == nil {
			return res.Text, nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return "", err
		}
	}

	out, err := b.runCLI(ctx, "read", blockID, "--lines", strconv.Itoa(lines), "--json")
	if err != nil {
		return "", err
	}

	var res hcReadResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return "", fmt.Errorf("failed to parse hc read JSON: %w", err)
	}
	return res.Text, nil
}

func normalizeKeyName(key string) string {
	k := strings.ToLower(strings.TrimSpace(key))
	switch k {
	case "return":
		return "enter"
	case "escape":
		return "esc"
	default:
		return k
	}
}

// textToKeys converts printable ASCII text into individual hc keys tokens so
// Enter: false can be delivered without pressing Enter. Returns false if text
// contains characters that cannot be represented reliably as named keys.
func textToKeys(text string) ([]string, bool) {
	if text == "" {
		return nil, true
	}
	keys := make([]string, 0, len(text))
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == ' ':
			keys = append(keys, "space")
		case r == '\t':
			keys = append(keys, "tab")
		case r == '\r':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				i++
			}
			keys = append(keys, "enter")
		case r == '\n':
			keys = append(keys, "enter")
		case r >= 0x21 && r <= 0x7e:
			keys = append(keys, string(r))
		default:
			return nil, false
		}
	}
	return keys, true
}

func (b *HerdrBackend) Send(ctx context.Context, sessionID, blockID string, input backend.Input) error {
	if input.Text == "" && input.Key == "" && !input.Enter {
		return nil
	}
	if strings.TrimSpace(blockID) == "" {
		return fmt.Errorf("herdr send: blockID is required")
	}

	normKey := normalizeKeyName(input.Key)

	if input.Text == "" {
		var keys []string
		if normKey != "" {
			keys = append(keys, normKey)
		}
		if input.Enter && normKey != "enter" {
			keys = append(keys, "enter")
		}
		return b.sendKeys(ctx, blockID, keys)
	}

	// hc send / terminal.send always pastes text and presses Enter.
	if input.Enter && normKey == "" {
		return b.sendTextAndEnter(ctx, blockID, input.Text)
	}

	// For Enter: false (or Text + Key + Enter), encode text via hc keys when possible
	// so Enter is not prematurely pressed before Key or suppressed when Enter is false.
	if textKeys, ok := textToKeys(input.Text); ok {
		if normKey != "" {
			textKeys = append(textKeys, normKey)
		}
		if input.Enter && normKey != "enter" {
			textKeys = append(textKeys, "enter")
		}
		return b.sendKeys(ctx, blockID, textKeys)
	}

	if !input.Enter {
		return fmt.Errorf("herdr send: Enter=false is unsupported for text containing non-ASCII or control characters (hc send always presses Enter)")
	}

	if err := b.sendTextAndEnter(ctx, blockID, input.Text); err != nil {
		return err
	}
	if normKey != "" {
		return b.sendKeys(ctx, blockID, []string{normKey})
	}
	return nil
}

func (b *HerdrBackend) sendTextAndEnter(ctx context.Context, blockID, text string) error {
	if b.rpcClient != nil {
		params := map[string]any{
			"terminal": blockID,
			"text":     text,
			"force":    true,
		}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		err := b.rpcClient.Call(ctx, "terminal.send", params, nil)
		if err == nil {
			return nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return err
		}
	}
	_, err := b.runCLI(ctx, "send", "--force", "--json", blockID, "--", text)
	return err
}

func (b *HerdrBackend) sendKeys(ctx context.Context, blockID string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if b.rpcClient != nil {
		params := map[string]any{
			"terminal": blockID,
			"keys":     keys,
		}
		if caller := b.effectiveCallerID(); caller != nil {
			params["caller"] = *caller
		}
		err := b.rpcClient.Call(ctx, "terminal.keys", params, nil)
		if err == nil {
			return nil
		}
		if !b.canFallbackToCLI(ctx, err) {
			return err
		}
	}
	args := make([]string, 0, len(keys)+4)
	args = append(args, "keys", "--json", blockID, "--")
	args = append(args, keys...)
	_, err := b.runCLI(ctx, args...)
	return err
}

func (b *HerdrBackend) IsBlockAlive(ctx context.Context, sessionID, blockID string) (bool, error) {
	if strings.TrimSpace(blockID) == "" {
		return false, nil
	}
	term, err := b.getTerminal(ctx, blockID)
	if err != nil {
		if isNotFoundError(err) {
			return false, nil
		}
		return false, err
	}
	return term.State == "live", nil
}

// GetProgramStatus queries herdr-core's native OSC 7501 status and records
// for a terminal and maps them to Buddy ProgramStatusRecord entries.
func (b *HerdrBackend) GetProgramStatus(ctx context.Context, sessionID, blockID string) ([]backend.ProgramStatusRecord, error) {
	if strings.TrimSpace(blockID) == "" {
		return nil, fmt.Errorf("herdr program status: blockID is required")
	}

	term, err := b.getTerminal(ctx, blockID)
	if err != nil {
		return nil, err
	}

	if term.Status == nil && len(term.Records) == 0 {
		return nil, nil
	}

	var updatedAt string
	if term.StatusMs != nil {
		updatedAt = time.UnixMilli(int64(*term.StatusMs)).UTC().Format(time.RFC3339)
	}
	fgName := ""
	if term.Foreground != nil {
		fgName = term.Foreground.Name
	}

	toRecord := func(id string, s hcStatus) backend.ProgramStatusRecord {
		effApp := s.App
		if effApp == "" {
			effApp = fgName
		}
		return backend.ProgramStatusRecord{
			ID:           id,
			State:        s.State,
			Kind:         s.Kind,
			Progress:     s.Progress,
			App:          s.App,
			EffectiveApp: effApp,
			Title:        s.Title,
			Msg:          s.Msg,
			UpdatedAt:    updatedAt,
		}
	}

	records := make([]backend.ProgramStatusRecord, 0, 1+len(term.Records))
	if term.Status != nil {
		records = append(records, toRecord("", *term.Status))
	}
	if len(term.Records) > 0 {
		keys := make([]string, 0, len(term.Records))
		for k := range term.Records {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			records = append(records, toRecord(k, term.Records[k]))
		}
	}
	return records, nil
}
