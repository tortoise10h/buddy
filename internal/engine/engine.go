package engine

import (
	"context"

	"github.com/tortoise10h/buddy/internal/backend"
)

// WorktreeCapability describes how an Engine handles git worktrees.
type WorktreeCapability string

const (
	WorktreeManagedByBuddy WorktreeCapability = "buddy"         // rex, herdr, wezterm
	WorktreeNativeCustom   WorktreeCapability = "native_custom" // opencode (supports target directory)
	WorktreeNativeEngine   WorktreeCapability = "native_engine" // t3 (chooses own worktree directory)
)

// WorktreeSpec carries worktree routing parameters into Engine.Dispatch.
type WorktreeSpec struct {
	Enabled bool   // True when the task must execute in an isolated worktree
	Path    string // Canonical target path (~/.buddy/worktree/<project>/<worktree>)
	Branch  string // Target branch name (e.g. buddy/<slug>)
	BaseRef string // Base ref to branch from (e.g. origin/main, main, HEAD)
	Created bool   // True if Buddy already created and provisioned the worktree on disk
}

// DispatchRequest contains the parameters needed to start and initialize a task.
type DispatchRequest struct {
	ProjectName string
	ProjectPath string // Always the main repository root
	Cwd         string // Effective execution cwd (worktree path or ProjectPath)
	TaskSlug    string
	Prompt      string
	Agent       string   // Optional resolved agent name
	Model       string   // Optional resolved model identifier (empty when default)
	AgentCmd    []string // Full command argv for TerminalEngine (or legacy fallback)
	Worktree    *WorktreeSpec
}

// EffectiveCwd returns the task's execution working directory.
func (r DispatchRequest) EffectiveCwd() string {
	if r.Cwd != "" {
		return r.Cwd
	}
	if r.Worktree != nil && r.Worktree.Enabled && r.Worktree.Path != "" {
		return r.Worktree.Path
	}
	return r.ProjectPath
}

// DispatchResult represents the outcome of a task dispatch operation.
type DispatchResult struct {
	SessionID     string         `json:"session_id"`
	WindowID      string         `json:"window_id"`
	BlockID       string         `json:"block_id"`
	Cwd           string         `json:"cwd,omitempty"`
	WorktreePath  string         `json:"worktree_path,omitempty"`
	Branch        string         `json:"branch,omitempty"`
	WorktreeOwner string         `json:"worktree_owner,omitempty"` // "buddy" | "engine"
	PickedUp      bool           `json:"picked_up"`
	PickupReason  string         `json:"pickup_reason,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
}

// Engine defines the high-level task lifecycle interface that CLI commands interact with.
// CLI commands never care whether a target is a terminal multiplexer (Rex, WezTerm)
// or an API-based thread engine (T3); the Engine handles the specific lifecycle flow.
type Engine interface {
	Name() string
	Dispatch(ctx context.Context, req DispatchRequest) (*DispatchResult, error)
	Capture(ctx context.Context, sessionID, blockID string, lines int) (string, error)
	Send(ctx context.Context, sessionID, blockID string, input backend.Input) error
	Close(ctx context.Context, sessionID, windowID string) error
	Focus(ctx context.Context, sessionID, windowID string) error
	OpenDevSplit(ctx context.Context, sessionID, blockID, cwd, cmd string) (string, error)
}

// WorktreeCapable is an optional capability interface implemented by engines
// with native worktree lifecycle support (T3, OpenCode).
type WorktreeCapable interface {
	WorktreeCapability() WorktreeCapability
	RemoveWorktree(ctx context.Context, sessionID, projectPath, worktreePath string, force bool) error
}

// TaskStatusProbe represents a structured live status verdict for a tracked task.
// Status uses Buddy's task vocabulary: "running", "planning", "waiting_for_input",
// "ready_for_demo", "error", or "unknown".
type TaskStatusProbe struct {
	Status   string `json:"status"`
	Working  bool   `json:"working"`
	Event    string `json:"event,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Snapshot string `json:"snapshot,omitempty"`
}

// TaskStatusProvider is an optional capability interface implemented by engines
// that can query structured live task status directly (e.g. T3 thread API)
// instead of relying on terminal pane scraping.
//
// Implementations must never fail destructively: if live status cannot be
// determined (e.g. daemon unreachable or unknown thread), ProbeStatus should
// return an error so callers can treat the state as "unknown" rather than
// fabricating a completion such as "ready_for_demo".
type TaskStatusProvider interface {
	ProbeStatus(ctx context.Context, sessionID, blockID string) (TaskStatusProbe, error)
}
