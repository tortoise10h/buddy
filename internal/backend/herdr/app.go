package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tortoise10h/buddy/internal/backend"
)

const (
	labelHerdrSpace     = "herdr.space"
	labelHerdrTab       = "herdr.tab"
	defaultAppBundleBin = "/Applications/Herdr.app/Contents/MacOS/Herdr"
)

// WithAppRunner overrides the herdr-app CLI command runner (intended for tests).
func WithAppRunner(r Runner) Option {
	return func(b *HerdrBackend) {
		b.appRunner = r
		b.hasCustomAppRunner = true
	}
}

// WithAppBinPath overrides the path to the herdr-app CLI binary.
func WithAppBinPath(p string) Option {
	return func(b *HerdrBackend) {
		b.appBinPath = p
	}
}

func isExecutableFile(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Mode().Perm()&0111 != 0
}

func (b *HerdrBackend) getHerdrAppBin() string {
	if b.appBinPath != "" {
		return b.appBinPath
	}
	if envBin := strings.TrimSpace(os.Getenv("BUDDY_HERDR_APP_BIN")); envBin != "" {
		return envBin
	}
	if path, err := exec.LookPath("herdr-app"); err == nil {
		return path
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		standardPath := filepath.Join(home, ".local", "bin", "herdr-app")
		if isExecutableFile(standardPath) {
			return standardPath
		}
	}
	if isExecutableFile(defaultAppBundleBin) {
		return defaultAppBundleBin
	}
	return "herdr-app"
}

func (b *HerdrBackend) runApp(ctx context.Context, args ...string) (string, error) {
	if b.appRunner == nil {
		return "", fmt.Errorf("herdr-app runner is not configured")
	}
	return b.appRunner(ctx, b.getHerdrAppBin(), args...)
}

func (b *HerdrBackend) isAppRunning(ctx context.Context) bool {
	if b.appRunner == nil {
		return false
	}
	_, err := b.runApp(ctx, "status")
	return err == nil
}

type appTerminal struct {
	Terminal  string        `json:"terminal"`
	Pane      *string       `json:"pane,omitempty"`
	Status    *string       `json:"status,omitempty"`
	App       *string       `json:"app,omitempty"`
	Name      *string       `json:"name,omitempty"`
	SubAgents []appTerminal `json:"sub_agents,omitempty"`
}

type appTab struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Active    bool          `json:"active"`
	Settled   bool          `json:"settled"`
	Terminals []appTerminal `json:"terminals"`
}

type appSpace struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Folder  string   `json:"folder"`
	Machine *string  `json:"machine,omitempty"`
	Active  bool     `json:"active"`
	Tabs    []appTab `json:"tabs"`
}

type appLsOutput struct {
	Spaces []appSpace `json:"spaces"`
}

type appDoResult struct {
	Space    string `json:"space,omitempty"`
	Tab      string `json:"tab,omitempty"`
	Pane     string `json:"pane,omitempty"`
	Terminal string `json:"terminal,omitempty"`
	Error    string `json:"error,omitempty"`
}

type terminalLocation struct {
	SpaceID    string
	SpaceName  string
	TabID      string
	TabName    string
	PaneID     string
	IsSubAgent bool
}

func (b *HerdrBackend) appList(ctx context.Context) (*appLsOutput, error) {
	out, err := b.runApp(ctx, "ls")
	if err != nil {
		return nil, err
	}
	var ls appLsOutput
	if err := json.Unmarshal([]byte(out), &ls); err != nil {
		return nil, fmt.Errorf("failed to parse herdr-app ls JSON: %w", err)
	}
	return &ls, nil
}

func (b *HerdrBackend) appDo(ctx context.Context, cmd string, args ...string) (appDoResult, error) {
	fullArgs := make([]string, 0, len(args)+2)
	fullArgs = append(fullArgs, "do", cmd)
	fullArgs = append(fullArgs, args...)

	out, err := b.runApp(ctx, fullArgs...)
	if err != nil {
		return appDoResult{}, err
	}

	var res appDoResult
	trimmed := strings.TrimSpace(out)
	if trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &res); err != nil {
			return appDoResult{}, fmt.Errorf("failed to parse herdr-app do %s JSON: %w", cmd, err)
		}
		if res.Error != "" {
			return res, fmt.Errorf("herdr-app %s failed: %s", cmd, res.Error)
		}
	}
	return res, nil
}

func isLocalAppSpace(sp appSpace) bool {
	return sp.Machine == nil || strings.TrimSpace(*sp.Machine) == ""
}

func findMatchingAppSpace(ls *appLsOutput, name, cwd string) (appSpace, bool) {
	if ls == nil {
		return appSpace{}, false
	}
	for _, sp := range ls.Spaces {
		if !isLocalAppSpace(sp) {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(sp.Name), strings.TrimSpace(name)) {
			return sp, true
		}
	}
	if cleanCwd := strings.TrimSpace(cwd); cleanCwd != "" {
		cleanCwd = filepath.Clean(cleanCwd)
		for _, sp := range ls.Spaces {
			if !isLocalAppSpace(sp) || strings.TrimSpace(sp.Folder) == "" {
				continue
			}
			if filepath.Clean(sp.Folder) == cleanCwd {
				return sp, true
			}
		}
	}
	return appSpace{}, false
}

func findAppSpaceByID(ls *appLsOutput, spaceID string) (appSpace, bool) {
	if ls == nil || spaceID == "" {
		return appSpace{}, false
	}
	for _, sp := range ls.Spaces {
		if sp.ID == spaceID {
			return sp, true
		}
	}
	return appSpace{}, false
}

func findTerminalLocation(ls *appLsOutput, termID string) (terminalLocation, bool) {
	if ls == nil || termID == "" {
		return terminalLocation{}, false
	}
	for _, sp := range ls.Spaces {
		for _, tab := range sp.Tabs {
			for _, t := range tab.Terminals {
				if t.Terminal == termID {
					paneID := ""
					if t.Pane != nil {
						paneID = strings.TrimSpace(*t.Pane)
					}
					return terminalLocation{
						SpaceID:    sp.ID,
						SpaceName:  sp.Name,
						TabID:      tab.ID,
						TabName:    tab.Name,
						PaneID:     paneID,
						IsSubAgent: paneID == "",
					}, true
				}
				if found := findSubAgent(t.SubAgents, termID); found {
					return terminalLocation{
						SpaceID:    sp.ID,
						SpaceName:  sp.Name,
						TabID:      tab.ID,
						TabName:    tab.Name,
						IsSubAgent: true,
					}, true
				}
			}
		}
	}
	return terminalLocation{}, false
}

func findSubAgent(subs []appTerminal, termID string) bool {
	for _, sub := range subs {
		if sub.Terminal == termID || findSubAgent(sub.SubAgents, termID) {
			return true
		}
	}
	return false
}

func findTerminalByPane(ls *appLsOutput, paneID string) (string, bool) {
	if ls == nil || paneID == "" {
		return "", false
	}
	for _, sp := range ls.Spaces {
		for _, tab := range sp.Tabs {
			for _, t := range tab.Terminals {
				if t.Pane != nil && strings.TrimSpace(*t.Pane) == paneID {
					return t.Terminal, true
				}
			}
		}
	}
	return "", false
}

func findFirstTerminalInTab(ls *appLsOutput, tabID string) (string, bool) {
	if ls == nil || tabID == "" {
		return "", false
	}
	for _, sp := range ls.Spaces {
		for _, tab := range sp.Tabs {
			if tab.ID == tabID && len(tab.Terminals) > 0 {
				return tab.Terminals[0].Terminal, true
			}
		}
	}
	return "", false
}

func collectSpaceTerminalIDs(ls *appLsOutput) (termIDs map[string]bool, spaceIDs map[string]bool, spaceNames map[string]bool) {
	termIDs = make(map[string]bool)
	spaceIDs = make(map[string]bool)
	spaceNames = make(map[string]bool)
	if ls == nil {
		return termIDs, spaceIDs, spaceNames
	}
	subAgentIDs := collectSubAgentIDs(ls)
	for id := range subAgentIDs {
		termIDs[id] = true
	}
	for _, sp := range ls.Spaces {
		if sp.ID != "" {
			spaceIDs[sp.ID] = true
		}
		if strings.TrimSpace(sp.Name) != "" {
			spaceNames[strings.ToLower(strings.TrimSpace(sp.Name))] = true
		}
		for _, tab := range sp.Tabs {
			for _, t := range tab.Terminals {
				if t.Terminal != "" {
					termIDs[t.Terminal] = true
				}
			}
		}
	}
	return termIDs, spaceIDs, spaceNames
}

func collectSubAgentIDs(ls *appLsOutput) map[string]bool {
	ids := make(map[string]bool)
	if ls == nil {
		return ids
	}
	var walk func(subs []appTerminal)
	walk = func(subs []appTerminal) {
		for _, sub := range subs {
			if sub.Terminal != "" {
				ids[sub.Terminal] = true
			}
			walk(sub.SubAgents)
		}
	}
	for _, sp := range ls.Spaces {
		for _, tab := range sp.Tabs {
			for _, t := range tab.Terminals {
				walk(t.SubAgents)
			}
		}
	}
	return ids
}

func (b *HerdrBackend) ensureSpace(ctx context.Context, name, cwd string) (backend.SessionInfo, error) {
	ls, err := b.appList(ctx)
	if err != nil {
		return backend.SessionInfo{}, err
	}
	if sp, ok := findMatchingAppSpace(ls, name, cwd); ok {
		path := sp.Folder
		if path == "" {
			path = cwd
		}
		return backend.SessionInfo{
			SessionID: sp.ID,
			Name:      sp.Name,
			Path:      path,
		}, nil
	}

	args := []string{"--name", name}
	if strings.TrimSpace(cwd) != "" {
		args = append(args, "--folder", cwd)
	}
	args = append(args, "--focus", "false")

	res, err := b.appDo(ctx, "space.new", args...)
	if err != nil {
		return backend.SessionInfo{}, fmt.Errorf("herdr-app space.new failed: %w", err)
	}
	if res.Space != "" {
		return backend.SessionInfo{
			SessionID: res.Space,
			Name:      name,
			Path:      cwd,
		}, nil
	}

	lsAfter, err := b.appList(ctx)
	if err != nil {
		return backend.SessionInfo{}, err
	}
	if sp, ok := findMatchingAppSpace(lsAfter, name, cwd); ok {
		path := sp.Folder
		if path == "" {
			path = cwd
		}
		return backend.SessionInfo{
			SessionID: sp.ID,
			Name:      sp.Name,
			Path:      path,
		}, nil
	}
	return backend.SessionInfo{}, fmt.Errorf("herdr-app space.new returned empty space id")
}

func isNumericTabName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func windowLabelForAppTerminal(at appTerminal, tab appTab, hcTerm *hcTerminal) string {
	if hcTerm != nil {
		if task := strings.TrimSpace(hcTerm.Labels[labelBuddyTask]); task != "" {
			return task
		}
		if hcTerm.Name != nil && strings.TrimSpace(*hcTerm.Name) != "" {
			return strings.TrimSpace(*hcTerm.Name)
		}
	}
	if at.Name != nil && strings.TrimSpace(*at.Name) != "" {
		return strings.TrimSpace(*at.Name)
	}
	if strings.TrimSpace(tab.Name) != "" && !isNumericTabName(strings.TrimSpace(tab.Name)) {
		return strings.TrimSpace(tab.Name)
	}
	if hcTerm != nil {
		if w := strings.TrimSpace(hcTerm.Labels[labelWhere]); w != "" {
			return w
		}
		if strings.TrimSpace(hcTerm.Title) != "" {
			return strings.TrimSpace(hcTerm.Title)
		}
	}
	if isNumericTabName(strings.TrimSpace(tab.Name)) &&
		(at.App == nil || strings.TrimSpace(*at.App) == "") &&
		(at.Status == nil || strings.TrimSpace(*at.Status) == "") {
		return "shell"
	}
	return at.Terminal
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
