package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tortoise10h/buddy/internal/backend"
	"github.com/tortoise10h/buddy/internal/backend/t3"
)

type mockT3Runner struct {
	projectAddCalls  []struct{ path, title string }
	threadStartCalls []t3.ThreadStartOptions
	threadShowCalls  []string
	threadSendCalls  []struct{ threadID, message string }
	threadListCalls  []string

	projectAddErr  error
	threadStartOut *t3.ThreadStartOutput
	threadStartErr error
	threadShowOut  *t3.ThreadShowOutput
	threadShowErr  error
	threadSendErr  error
	threadListOut  *t3.ThreadListOutput
	threadListErr  error
}

func (m *mockT3Runner) ProjectAdd(_ context.Context, projectPath, title string) error {
	m.projectAddCalls = append(m.projectAddCalls, struct{ path, title string }{projectPath, title})
	return m.projectAddErr
}

func (m *mockT3Runner) ThreadStart(_ context.Context, opts t3.ThreadStartOptions) (*t3.ThreadStartOutput, error) {
	m.threadStartCalls = append(m.threadStartCalls, opts)
	if m.threadStartErr != nil {
		return nil, m.threadStartErr
	}
	return m.threadStartOut, nil
}

func (m *mockT3Runner) ThreadShow(_ context.Context, threadID string) (*t3.ThreadShowOutput, error) {
	m.threadShowCalls = append(m.threadShowCalls, threadID)
	if m.threadShowErr != nil {
		return nil, m.threadShowErr
	}
	return m.threadShowOut, nil
}

func (m *mockT3Runner) ThreadSend(_ context.Context, threadID, message string) error {
	m.threadSendCalls = append(m.threadSendCalls, struct{ threadID, message string }{threadID, message})
	return m.threadSendErr
}

func (m *mockT3Runner) ThreadList(_ context.Context, projectPath string) (*t3.ThreadListOutput, error) {
	m.threadListCalls = append(m.threadListCalls, projectPath)
	if m.threadListErr != nil {
		return nil, m.threadListErr
	}
	return m.threadListOut, nil
}

func TestT3Engine_Dispatch_AddsProjectAndStartsThread(t *testing.T) {
	mock := &mockT3Runner{
		threadStartOut: &t3.ThreadStartOutput{
			ThreadID:  "mcp:thread-1",
			ProjectID: "proj-1",
			RunID:     "run-1",
		},
	}
	eng := NewT3EngineWithRunner(mock)

	res, err := eng.Dispatch(context.Background(), DispatchRequest{
		ProjectName: "buddy",
		ProjectPath: "/tmp/buddy",
		TaskSlug:    "feat-t3",
		Prompt:      "Implement T3 engine",
		AgentCmd:    []string{"antigravity/gemini-3.8-flash-medium"},
	})
	if err != nil {
		t.Fatalf("unexpected Dispatch error: %v", err)
	}

	if len(mock.projectAddCalls) != 1 || mock.projectAddCalls[0].path != "/tmp/buddy" || mock.projectAddCalls[0].title != "buddy" {
		t.Fatalf("unexpected ProjectAdd calls: %+v", mock.projectAddCalls)
	}
	if len(mock.threadStartCalls) != 1 {
		t.Fatalf("expected 1 ThreadStart call, got %d", len(mock.threadStartCalls))
	}
	startOpts := mock.threadStartCalls[0]
	if startOpts.ProjectPath != "/tmp/buddy" || startOpts.Prompt != "Implement T3 engine" {
		t.Errorf("unexpected ThreadStart path/prompt: %+v", startOpts)
	}
	if startOpts.Provider != "antigravity" || startOpts.Model != "gemini-3.8-flash-medium" {
		t.Errorf("expected provider/model parsed, got %q / %q", startOpts.Provider, startOpts.Model)
	}

	if res.SessionID != "proj-1" || res.WindowID != "mcp:thread-1" || res.BlockID != "mcp:thread-1" || !res.PickedUp {
		t.Errorf("unexpected DispatchResult: %+v", res)
	}
	if res.Extra["backend"] != "t3" || res.Extra["run_id"] != "run-1" {
		t.Errorf("unexpected DispatchResult.Extra: %+v", res.Extra)
	}
}

func TestT3Engine_Dispatch_ModelFieldTakesPrecedence(t *testing.T) {
	t.Setenv("BUDDY_T3_MODEL", "env-prov/env-model")
	mock := &mockT3Runner{
		threadStartOut: &t3.ThreadStartOutput{
			ThreadID:  "mcp:thread-2",
			ProjectID: "proj-2",
			RunID:     "run-2",
		},
	}
	eng := NewT3EngineWithRunner(mock)

	_, err := eng.Dispatch(context.Background(), DispatchRequest{
		ProjectName: "buddy",
		ProjectPath: "/tmp/buddy",
		TaskSlug:    "feat-model",
		Prompt:      "Implement custom model",
		Model:       "antigravity/gemini-4-neon-high",
		AgentCmd:    []string{"legacy-prov/legacy-model"},
	})
	if err != nil {
		t.Fatalf("unexpected Dispatch error: %v", err)
	}
	if len(mock.threadStartCalls) != 1 {
		t.Fatalf("expected 1 ThreadStart call, got %d", len(mock.threadStartCalls))
	}
	got := mock.threadStartCalls[0]
	if got.Provider != "antigravity" || got.Model != "gemini-4-neon-high" {
		t.Fatalf("expected req.Model to take precedence, got %q / %q", got.Provider, got.Model)
	}
}

func TestT3Engine_Dispatch_MissingProviderModelFailsFast(t *testing.T) {
	t.Setenv("BUDDY_T3_MODEL", "")
	mock := &mockT3Runner{
		threadStartOut: &t3.ThreadStartOutput{ThreadID: "th-1", ProjectID: "p-1"},
	}
	eng := NewT3EngineWithRunner(mock)

	_, err := eng.Dispatch(context.Background(), DispatchRequest{
		ProjectName: "buddy",
		ProjectPath: "/tmp/buddy",
		Prompt:      "Hello",
		AgentCmd:    []string{"agy"},
	})
	if err == nil {
		t.Fatalf("expected error for missing provider/model, got nil")
	}
	if !strings.Contains(err.Error(), "engines.t3.provider") {
		t.Errorf("expected actionable error mentioning engines.t3.provider, got: %v", err)
	}
	if len(mock.projectAddCalls) != 0 || len(mock.threadStartCalls) != 0 {
		t.Errorf("expected fail-fast before calling runner, got projectAdd=%d threadStart=%d", len(mock.projectAddCalls), len(mock.threadStartCalls))
	}
}

func TestT3Engine_Dispatch_ValidationAndErrors(t *testing.T) {
	t.Setenv("BUDDY_T3_MODEL", "")
	eng := NewT3EngineWithRunner(&mockT3Runner{})
	ctx := context.Background()

	if _, err := eng.Dispatch(ctx, DispatchRequest{Prompt: "hi"}); err == nil {
		t.Error("expected error for missing ProjectPath")
	}
	if _, err := eng.Dispatch(ctx, DispatchRequest{ProjectPath: "/tmp/p"}); err == nil {
		t.Error("expected error for missing Prompt")
	}

	engAddFail := NewT3EngineWithRunner(&mockT3Runner{projectAddErr: errors.New("boom")})
	if _, err := engAddFail.Dispatch(ctx, DispatchRequest{
		ProjectPath: "/tmp/p",
		Prompt:      "hi",
		AgentCmd:    []string{"antigravity/gemini-3.8-flash-medium"},
	}); err == nil {
		t.Error("expected error when ProjectAdd fails")
	}

	engAlreadyExists := NewT3EngineWithRunner(&mockT3Runner{
		projectAddErr:  errors.New("t3 command failed (exit 1): ProjectAlreadyExistsError: An active project already exists for '/tmp/p'."),
		threadStartOut: &t3.ThreadStartOutput{ThreadID: "th-existing", ProjectID: "proj-existing"},
	})
	res, err := engAlreadyExists.Dispatch(ctx, DispatchRequest{
		ProjectPath: "/tmp/p",
		Prompt:      "hi",
		AgentCmd:    []string{"antigravity/gemini-3.8-flash-medium"},
	})
	if err != nil {
		t.Fatalf("expected Dispatch to ignore ProjectAlreadyExistsError, got: %v", err)
	}
	if res.WindowID != "th-existing" || res.SessionID != "proj-existing" {
		t.Errorf("unexpected DispatchResult: %+v", res)
	}
}

func TestT3Engine_Dispatch_UsesEnvProviderModelFallback(t *testing.T) {
	t.Setenv("BUDDY_T3_MODEL", "anthropic/claude-sonnet-4-5")
	mock := &mockT3Runner{
		threadStartOut: &t3.ThreadStartOutput{ThreadID: "th-env", ProjectID: "proj-1", RunID: "run-1"},
	}
	eng := NewT3EngineWithRunner(mock)

	res, err := eng.Dispatch(context.Background(), DispatchRequest{
		ProjectName: "docnotate",
		ProjectPath: "/tmp/docnotate",
		Prompt:      "Implement search",
	})
	if err != nil {
		t.Fatalf("unexpected Dispatch error: %v", err)
	}
	if len(mock.threadStartCalls) != 1 {
		t.Fatalf("expected 1 ThreadStart call, got %d", len(mock.threadStartCalls))
	}
	if mock.threadStartCalls[0].Provider != "anthropic" || mock.threadStartCalls[0].Model != "claude-sonnet-4-5" {
		t.Errorf("expected anthropic/claude-sonnet-4-5, got %s/%s", mock.threadStartCalls[0].Provider, mock.threadStartCalls[0].Model)
	}
	if res.WindowID != "th-env" {
		t.Errorf("expected thread ID th-env, got %s", res.WindowID)
	}
}

func TestT3Engine_Send(t *testing.T) {
	mock := &mockT3Runner{}
	eng := NewT3EngineWithRunner(mock)
	ctx := context.Background()

	if err := eng.Send(ctx, "proj-1", "mcp:thread-1", backend.Input{Text: "follow up", Enter: true}); err != nil {
		t.Fatalf("unexpected Send error: %v", err)
	}
	if len(mock.threadSendCalls) != 1 || mock.threadSendCalls[0].threadID != "mcp:thread-1" || mock.threadSendCalls[0].message != "follow up" {
		t.Fatalf("unexpected ThreadSend calls: %+v", mock.threadSendCalls)
	}

	if err := eng.Send(ctx, "proj-1", "", backend.Input{Text: "hi"}); err == nil {
		t.Error("expected error for empty blockID")
	}
	if err := eng.Send(ctx, "proj-1", "mcp:thread-1", backend.Input{Key: "enter"}); err == nil {
		t.Error("expected error for key-only input")
	}
	if err := eng.Send(ctx, "proj-1", "mcp:thread-1", backend.Input{}); err == nil {
		t.Error("expected error for empty input")
	}
}

func TestT3Engine_Capture(t *testing.T) {
	mock := &mockT3Runner{
		threadShowOut: &t3.ThreadShowOutput{
			Thread: t3.ThreadInfo{
				ThreadID:            "mcp:thread-1",
				Status:              "running",
				Model:               "gemini-3.8-flash-medium",
				PendingRequestCount: 1,
			},
			Messages: []t3.MessageInfo{
				{Role: "user", Text: "Add auth"},
				{Role: "assistant", Text: "Line 1\nLine 2\nLine 3"},
			},
		},
	}
	eng := NewT3EngineWithRunner(mock)
	ctx := context.Background()

	out, err := eng.Capture(ctx, "proj-1", "mcp:thread-1", 100)
	if err != nil {
		t.Fatalf("unexpected Capture error: %v", err)
	}
	if len(mock.threadShowCalls) != 1 || mock.threadShowCalls[0] != "mcp:thread-1" {
		t.Fatalf("unexpected ThreadShow calls: %+v", mock.threadShowCalls)
	}
	for _, want := range []string{"status: running", "pending_requests: 1", "[user]\nAdd auth", "[assistant]\nLine 1\nLine 2\nLine 3"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected Capture output to contain %q, got:\n%s", want, out)
		}
	}

	tail, err := eng.Capture(ctx, "proj-1", "mcp:thread-1", 2)
	if err != nil {
		t.Fatalf("unexpected Capture(lines=2) error: %v", err)
	}
	if tail != "Line 2\nLine 3" {
		t.Errorf("expected last 2 lines 'Line 2\\nLine 3', got %q", tail)
	}

	if _, err := eng.Capture(ctx, "proj-1", "", 10); err == nil {
		t.Error("expected error for empty blockID")
	}
}

func TestT3Engine_Close(t *testing.T) {
	mock := &mockT3Runner{
		threadShowErr: errors.New("t3 daemon unavailable"),
	}
	eng := NewT3EngineWithRunner(mock)
	ctx := context.Background()

	cases := []struct {
		name      string
		sessionID string
		windowID  string
	}{
		{name: "with session and thread id", sessionID: "proj-1", windowID: "mcp:thread-1"},
		{name: "without session id", sessionID: "", windowID: "mcp:thread-1"},
		{name: "empty thread id", sessionID: "", windowID: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := eng.Close(ctx, tc.sessionID, tc.windowID)
			if err != nil {
				t.Fatalf("expected nil error from Close, got: %v", err)
			}
			var notImpl *ErrNotImplemented
			if errors.As(err, &notImpl) {
				t.Fatalf("Close must not return ErrNotImplemented")
			}
		})
	}

	// Idempotent: calling Close twice on the same thread succeeds both times.
	if err := eng.Close(ctx, "proj-1", "mcp:thread-1"); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := eng.Close(ctx, "proj-1", "mcp:thread-1"); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

var _ TaskStatusProvider = (*T3Engine)(nil)

func boolPtr(v bool) *bool { return &v }

func TestT3Engine_ProbeStatus(t *testing.T) {
	cases := []struct {
		name        string
		blockID     string
		showOut     *t3.ThreadShowOutput
		showErr     error
		wantErr     bool
		wantStatus  string
		wantWorking bool
		wantEvent   string
		wantSummary string
	}{
		{
			name:    "running",
			blockID: "th-run",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{ThreadID: "th-run", Status: "running", InteractionMode: "default"},
				Messages: []t3.MessageInfo{
					{Role: "user", Text: "Build feature X"},
					{Role: "assistant", Text: "Working on\nstep 2"},
				},
			},
			wantStatus:  "running",
			wantWorking: true,
			wantSummary: "Working on step 2",
		},
		{
			name:    "planning via interactionMode plan on active run",
			blockID: "th-plan-mode",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{ThreadID: "th-plan-mode", Status: "running", InteractionMode: "plan"},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Drafting implementation plan"},
				},
			},
			wantStatus:  "planning",
			wantWorking: true,
			wantSummary: "Drafting implementation plan",
		},
		{
			name:    "non-blocking pending request keeps working",
			blockID: "th-nonblock",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:            "th-nonblock",
					Status:              "running",
					PendingRequestCount: 1,
					PendingRuntimeRequest: &t3.PendingRuntimeRequest{
						Kind:     "user_input",
						Blocking: boolPtr(false),
					},
				},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Continuing background work"},
				},
			},
			wantStatus:  "running",
			wantWorking: true,
			wantSummary: "Continuing background work",
		},
		{
			name:    "blocking pending request maps to waiting_for_input",
			blockID: "th-block",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:            "th-block",
					Status:              "running",
					PendingRequestCount: 1,
					PendingRuntimeRequest: &t3.PendingRuntimeRequest{
						Kind:     "approval",
						Blocking: boolPtr(true),
					},
				},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Approve shell command?"},
				},
			},
			wantStatus:  "waiting_for_input",
			wantWorking: false,
			wantEvent:   "waiting_for_input",
			wantSummary: "Approve shell command?",
		},
		{
			name:    "pendingRequestCount fallback without metadata maps to waiting_for_input",
			blockID: "th-wait",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:            "th-wait",
					Status:              "running",
					PendingRequestCount: 1,
				},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Should I overwrite config.json?"},
				},
			},
			wantStatus:  "waiting_for_input",
			wantWorking: false,
			wantEvent:   "waiting_for_input",
			wantSummary: "Should I overwrite config.json?",
		},
		{
			name:    "idle with assistant reply",
			blockID: "th-idle",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{ThreadID: "th-idle", Status: "idle"},
				Messages: []t3.MessageInfo{
					{Role: "user", Text: "Add auth"},
					{Role: "assistant", Text: "Added JWT auth.\nAll tests pass."},
				},
			},
			wantStatus:  "ready_for_demo",
			wantWorking: false,
			wantEvent:   "ready_for_demo",
			wantSummary: "Added JWT auth. All tests pass.",
		},
		{
			name:    "plan ready on settled plan-mode thread",
			blockID: "th-plan-ready",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:                  "th-plan-ready",
					Status:                    "idle",
					InteractionMode:           "plan",
					HasActionableProposedPlan: true,
				},
			},
			wantStatus:  "ready_for_demo",
			wantWorking: false,
			wantEvent:   "ready_for_demo",
			wantSummary: "Plan ready for review",
		},
		{
			name:    "blocked on child thread wait is not ready_for_demo",
			blockID: "th-child-wait",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:            "th-child-wait",
					Status:              "idle",
					BlockedOnThreadWait: true,
				},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Spawned child thread"},
				},
			},
			wantStatus:  "running",
			wantWorking: true,
			wantSummary: "Spawned child thread",
		},
		{
			name:    "pending background tasks is not ready_for_demo",
			blockID: "th-bg-tasks",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:               "th-bg-tasks",
					Status:                 "waiting",
					PendingBackgroundTasks: []json.RawMessage{json.RawMessage(`{"id":"bg-1"}`)},
				},
			},
			wantStatus:  "running",
			wantWorking: true,
			wantSummary: "Waiting on background/child work",
		},
		{
			name:    "structured error prefers lastError over message text",
			blockID: "th-err-struct",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:       "th-err-struct",
					Status:         "failed",
					LastError:      "Provider returned 502 Bad Gateway",
					LastErrorClass: "provider_error",
				},
				Messages: []t3.MessageInfo{
					{Role: "assistant", Text: "Earlier unrelated assistant message"},
				},
			},
			wantStatus:  "error",
			wantWorking: false,
			wantEvent:   "error",
			wantSummary: "Provider returned 502 Bad Gateway",
		},
		{
			name:    "rate limit error surfaces reset time distinctly",
			blockID: "th-rate-limit",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{
					ThreadID:          "th-rate-limit",
					Status:            "failed",
					LastError:         "Too many requests",
					LastErrorClass:    "rate_limit",
					UsageLimitResetAt: "2026-11-15T10:00:00Z",
				},
			},
			wantStatus:  "error",
			wantWorking: false,
			wantEvent:   "error",
			wantSummary: "Rate limit reached (resets at 2026-11-15T10:00:00Z): Too many requests",
		},
		{
			name:    "idle without assistant reply stays unknown",
			blockID: "th-empty",
			showOut: &t3.ThreadShowOutput{
				Thread:   t3.ThreadInfo{ThreadID: "th-empty", Status: "idle"},
				Messages: []t3.MessageInfo{{Role: "user", Text: "Hello"}},
			},
			wantStatus:  "unknown",
			wantWorking: false,
			wantSummary: "Hello",
		},
		{
			name:    "unknown thread status",
			blockID: "th-unk",
			showOut: &t3.ThreadShowOutput{
				Thread: t3.ThreadInfo{ThreadID: "th-unk", Status: ""},
			},
			wantStatus:  "unknown",
			wantWorking: false,
		},
		{
			name:        "runner error returns error and unknown status",
			blockID:     "th-down",
			showErr:     errors.New("daemon unreachable"),
			wantErr:     true,
			wantStatus:  "unknown",
			wantWorking: false,
		},
		{
			name:        "empty thread id returns error and unknown status",
			blockID:     "",
			wantErr:     true,
			wantStatus:  "unknown",
			wantWorking: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := &mockT3Runner{
				threadShowOut: tc.showOut,
				threadShowErr: tc.showErr,
			}
			eng := NewT3EngineWithRunner(mock)
			probe, err := eng.ProbeStatus(context.Background(), "proj-1", tc.blockID)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (probe=%+v)", probe)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if probe.Status != tc.wantStatus {
				t.Errorf("Status = %q, want %q", probe.Status, tc.wantStatus)
			}
			if probe.Working != tc.wantWorking {
				t.Errorf("Working = %v, want %v", probe.Working, tc.wantWorking)
			}
			if probe.Event != tc.wantEvent {
				t.Errorf("Event = %q, want %q", probe.Event, tc.wantEvent)
			}
			if tc.wantSummary != "" && probe.Summary != tc.wantSummary {
				t.Errorf("Summary = %q, want %q", probe.Summary, tc.wantSummary)
			}
			if !tc.wantErr && probe.Snapshot == "" {
				t.Errorf("expected non-empty Snapshot on successful probe")
			}
		})
	}
}

var _ WorktreeCapable = (*T3Engine)(nil)

func TestT3Engine_Dispatch_PassesWorktreeBaseAndBranch_DiscoversPath(t *testing.T) {
	mock := &mockT3Runner{
		threadStartOut: &t3.ThreadStartOutput{
			ThreadID:     "mcp:thread-wt",
			ProjectID:    "proj-1",
			RunID:        "run-wt",
			WorktreePath: "/Users/me/.t3/worktrees/buddy/feat-wt",
			Branch:       "buddy/feat-wt",
		},
	}
	eng := NewT3EngineWithRunner(mock)
	if eng.WorktreeCapability() != WorktreeNativeEngine {
		t.Fatalf("WorktreeCapability() = %q, want %q", eng.WorktreeCapability(), WorktreeNativeEngine)
	}

	res, err := eng.Dispatch(context.Background(), DispatchRequest{
		ProjectName: "buddy",
		ProjectPath: "/tmp/buddy",
		TaskSlug:    "feat-wt",
		Prompt:      "Implement feature in T3 worktree",
		Model:       "antigravity/gemini-3.8-flash-medium",
		Worktree: &WorktreeSpec{
			Enabled: true,
			BaseRef: "origin/main",
			Branch:  "buddy/feat-wt",
		},
	})
	if err != nil {
		t.Fatalf("Dispatch failed: %v", err)
	}
	if len(mock.threadStartCalls) != 1 {
		t.Fatalf("expected 1 ThreadStart call, got %d", len(mock.threadStartCalls))
	}
	gotOpts := mock.threadStartCalls[0]
	if gotOpts.Worktree != "origin/main" || gotOpts.Branch != "buddy/feat-wt" {
		t.Errorf("ThreadStartOptions = %+v, want Worktree=origin/main Branch=buddy/feat-wt", gotOpts)
	}
	if res.WorktreePath != "/Users/me/.t3/worktrees/buddy/feat-wt" || res.Cwd != "/Users/me/.t3/worktrees/buddy/feat-wt" || res.Branch != "buddy/feat-wt" || res.WorktreeOwner != "engine" {
		t.Errorf("unexpected DispatchResult: %+v", res)
	}
}
