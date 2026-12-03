package herdr

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tortoise10h/buddy/internal/backend"
)

type rpcCallRecord struct {
	method string
	params map[string]any
}

type mockRPCClient struct {
	calls   []rpcCallRecord
	handler func(ctx context.Context, method string, params map[string]any) (any, error)
}

func (m *mockRPCClient) Call(ctx context.Context, method string, params any, result any) error {
	var paramMap map[string]any
	if params != nil {
		raw, err := json.Marshal(params)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &paramMap); err != nil {
			return err
		}
	}
	m.calls = append(m.calls, rpcCallRecord{method: method, params: paramMap})

	if m.handler == nil {
		return nil
	}
	resVal, err := m.handler(ctx, method, paramMap)
	if err != nil {
		return err
	}
	if result != nil && resVal != nil {
		raw, err := json.Marshal(resVal)
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, result)
	}
	return nil
}

func TestHerdrBackend_Name(t *testing.T) {
	b := NewHerdrBackend()
	if got := b.Name(); got != "herdr" {
		t.Fatalf("Name() = %q, want %q", got, "herdr")
	}
}

func TestResolveSocketPath(t *testing.T) {
	t.Run("prefers HC_SOCKET", func(t *testing.T) {
		t.Setenv("HC_SOCKET", "/tmp/custom-hc.sock")
		t.Setenv("HC_SESSION", "other")
		if got := ResolveSocketPath(); got != "/tmp/custom-hc.sock" {
			t.Fatalf("ResolveSocketPath() = %q, want %q", got, "/tmp/custom-hc.sock")
		}
	})

	t.Run("uses XDG_STATE_HOME and HC_SESSION", func(t *testing.T) {
		stateDir := t.TempDir()
		t.Setenv("HC_SOCKET", "")
		t.Setenv("XDG_STATE_HOME", stateDir)
		t.Setenv("HC_SESSION", "work")
		want := filepath.Join(stateDir, "herdr-core", "work", "work.sock")
		if got := ResolveSocketPath(); got != want {
			t.Fatalf("ResolveSocketPath() = %q, want %q", got, want)
		}
	})

	t.Run("defaults to HOME/.local/state/herdr-core/default/default.sock", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HC_SOCKET", "")
		t.Setenv("XDG_STATE_HOME", "")
		t.Setenv("HC_SESSION", "")
		t.Setenv("HOME", home)
		want := filepath.Join(home, ".local", "state", "herdr-core", "default", "default.sock")
		if got := ResolveSocketPath(); got != want {
			t.Fatalf("ResolveSocketPath() = %q, want %q", got, want)
		}
	})
}

func TestHerdrBackend_IsAvailable(t *testing.T) {
	t.Run("rpc available", func(t *testing.T) {
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				if method != "server.status" {
					t.Fatalf("unexpected rpc method: %s", method)
				}
				return map[string]any{"pid": 123}, nil
			},
		}
		b := NewHerdrBackend(WithRPCClient(rpc))
		if !b.IsAvailable(context.Background()) {
			t.Fatalf("expected IsAvailable() == true")
		}
	})

	t.Run("transport error falls back to CLI", func(t *testing.T) {
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				return nil, errors.New("dial unix: connection refused")
			},
		}
		var cliCalls [][]string
		runner := func(ctx context.Context, name string, args ...string) (string, error) {
			cliCalls = append(cliCalls, append([]string(nil), args...))
			return `{"pid":123}`, nil
		}
		b := NewHerdrBackend(WithRPCClient(rpc), WithRunner(runner))
		if !b.IsAvailable(context.Background()) {
			t.Fatalf("expected IsAvailable() == true via CLI fallback")
		}
		want := [][]string{{"server", "status", "--json"}}
		if !reflect.DeepEqual(cliCalls, want) {
			t.Fatalf("cliCalls = %#v, want %#v", cliCalls, want)
		}
	})

	t.Run("rpc protocol error does not fall back to CLI", func(t *testing.T) {
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				return nil, &RPCError{Code: -32000, Message: "unavailable", Kind: "unavailable"}
			},
		}
		cliCalled := false
		runner := func(ctx context.Context, name string, args ...string) (string, error) {
			cliCalled = true
			return `{}`, nil
		}
		b := NewHerdrBackend(WithRPCClient(rpc), WithRunner(runner))
		if b.IsAvailable(context.Background()) {
			t.Fatalf("expected IsAvailable() == false")
		}
		if cliCalled {
			t.Fatalf("expected CLI fallback not to be called on protocol error")
		}
	})
}

func TestHerdrBackend_EnsureSession(t *testing.T) {
	called := false
	runner := func(ctx context.Context, name string, args ...string) (string, error) {
		called = true
		return "", nil
	}
	b := NewHerdrBackend(WithRunner(runner))

	sess, err := b.EnsureSession(context.Background(), "buddy", "/repo/buddy")
	if err != nil {
		t.Fatalf("EnsureSession failed: %v", err)
	}
	if called {
		t.Fatalf("EnsureSession should not spawn or invoke hc")
	}
	want := backend.SessionInfo{
		SessionID: "hc:buddy",
		Name:      "buddy",
		Path:      "/repo/buddy",
	}
	if sess != want {
		t.Fatalf("EnsureSession = %+v, want %+v", sess, want)
	}

	if _, err := b.EnsureSession(context.Background(), "   ", "/repo"); err == nil {
		t.Fatalf("expected error for empty project name")
	}
}

func TestHerdrBackend_ListSessionsAndWindows_RPC(t *testing.T) {
	t2Name := "custom-name"
	rpc := &mockRPCClient{
		handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
			if method != "terminal.list" {
				t.Fatalf("unexpected method: %s", method)
			}
			if all, _ := params["all"].(bool); all {
				t.Fatalf("expected all=false, got %v", params["all"])
			}
			return hcListResult{
				Terminals: []hcTerminal{
					{
						Address: "t1",
						Cwd:     "/work/alpha",
						State:   "live",
						Labels: map[string]string{
							"buddy.project": "alpha",
							"buddy.task":    "task-one",
							"where":         "alpha / task-one",
						},
					},
					{
						Address: "t2",
						Cwd:     "/work/beta",
						State:   "live",
						Name:    &t2Name,
						Labels: map[string]string{
							"where": "beta / 1",
						},
					},
					{
						Address: "t3",
						Cwd:     "/work/gamma",
						State:   "live",
						Labels:  map[string]string{},
					},
					{
						Address: "t4",
						Cwd:     "/work/finished",
						State:   "finished",
						Labels: map[string]string{
							"buddy.project": "finished-proj",
							"buddy.task":    "old",
						},
					},
				},
			}, nil
		},
	}

	b := NewHerdrBackend(WithRPCClient(rpc))

	sessions, err := b.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	wantSessions := []backend.SessionInfo{
		{SessionID: "hc:alpha", Name: "alpha", Path: "/work/alpha"},
		{SessionID: "hc:beta", Name: "beta", Path: "/work/beta"},
		{SessionID: "hc:gamma", Name: "gamma", Path: "/work/gamma"},
	}
	if !reflect.DeepEqual(sessions, wantSessions) {
		t.Fatalf("ListSessions = %+v, want %+v", sessions, wantSessions)
	}

	wins, err := b.ListWindows(context.Background(), "hc:alpha")
	if err != nil {
		t.Fatalf("ListWindows failed: %v", err)
	}
	wantWins := []backend.WindowInfo{
		{WindowID: "t1", Label: "task-one", SessionID: "hc:alpha", BlockIDs: []string{"t1"}},
	}
	if !reflect.DeepEqual(wins, wantWins) {
		t.Fatalf("ListWindows(hc:alpha) = %+v, want %+v", wins, wantWins)
	}

	betaWins, err := b.ListWindows(context.Background(), "hc:beta")
	if err != nil {
		t.Fatalf("ListWindows(hc:beta) failed: %v", err)
	}
	wantBetaWins := []backend.WindowInfo{
		{WindowID: "t2", Label: "custom-name", SessionID: "hc:beta", BlockIDs: []string{"t2"}},
	}
	if !reflect.DeepEqual(betaWins, wantBetaWins) {
		t.Fatalf("ListWindows(hc:beta) = %+v, want %+v", betaWins, wantBetaWins)
	}
}

func TestHerdrBackend_ListSessions_CLIEnrichesLabels(t *testing.T) {
	var calls [][]string
	runner := func(ctx context.Context, name string, args ...string) (string, error) {
		calls = append(calls, append([]string(nil), args...))
		cmd := strings.Join(args, " ")
		switch cmd {
		case "ls --json":
			// Real hc ls --json shape: omits labels, status is a string, where is top-level.
			return `{"hidden_finished":0,"terminals":[{"address":"t1","agent":"agy","cwd":"/repo/buddy","state":"live","status":"idle","turn":0,"where":"buddy / feat-hc"}]}`, nil
		case "get t1 --json":
			return `{"address":"t1","argv":["agy"],"cwd":"/repo/buddy","labels":{"buddy.project":"buddy","buddy.task":"feat-hc","where":"buddy / feat-hc"},"state":"live"}`, nil
		default:
			t.Fatalf("unexpected CLI call: %v", args)
			return "", nil
		}
	}

	b := NewHerdrBackend(WithRunner(runner))
	wins, err := b.ListWindows(context.Background(), "hc:buddy")
	if err != nil {
		t.Fatalf("ListWindows failed: %v", err)
	}
	if len(wins) != 1 || wins[0].WindowID != "t1" || wins[0].Label != "feat-hc" {
		t.Fatalf("unexpected windows: %+v", wins)
	}
	wantCalls := [][]string{
		{"ls", "--json"},
		{"get", "t1", "--json"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %#v, want %#v", calls, wantCalls)
	}
}

func TestHerdrBackend_InspectWindow(t *testing.T) {
	rpc := &mockRPCClient{
		handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
			if method != "terminal.get" || params["terminal"] != "t7" {
				t.Fatalf("unexpected rpc call: %s %+v", method, params)
			}
			return hcTerminal{
				Address: "t7",
				Cwd:     "/repo/proj",
				State:   "live",
				Labels: map[string]string{
					"buddy.project": "proj",
					"buddy.task":    "auth-fix",
				},
			}, nil
		},
	}

	b := NewHerdrBackend(WithRPCClient(rpc))
	win, err := b.InspectWindow(context.Background(), "", "t7")
	if err != nil {
		t.Fatalf("InspectWindow failed: %v", err)
	}
	want := backend.WindowInfo{
		WindowID:  "t7",
		Label:     "auth-fix",
		SessionID: "hc:proj",
		BlockIDs:  []string{"t7"},
	}
	if !reflect.DeepEqual(win, want) {
		t.Fatalf("InspectWindow = %+v, want %+v", win, want)
	}
}

func TestSanitizeTerminalName(t *testing.T) {
	tests := []struct {
		proj string
		slug string
		want string
	}{
		{"buddy", "feat-hc", "buddy-feat-hc"},
		{"My.Project", "Fix Auth / v2!", "my-project-fix-auth-v2"},
		{"very-long-project-name", "very-long-task-slug-exceeding-limit", "very-long-project-name-very-long"},
		{"", "___", ""},
		{"proj_1", "task_2", "proj_1-task_2"},
	}
	for _, tc := range tests {
		got := sanitizeTerminalName(tc.proj, tc.slug)
		if got != tc.want {
			t.Errorf("sanitizeTerminalName(%q, %q) = %q, want %q", tc.proj, tc.slug, got, tc.want)
		}
		if len(got) > maxTerminalNameLen {
			t.Errorf("length %d exceeds %d", len(got), maxTerminalNameLen)
		}
	}
}

func TestHerdrBackend_CreateTaskWindow_CLI(t *testing.T) {
	t.Run("passes required flags and labels", func(t *testing.T) {
		var gotArgs []string
		runner := func(ctx context.Context, name string, args ...string) (string, error) {
			gotArgs = append([]string(nil), args...)
			return `{"address":"t9","state":"live","cwd":"/repo/buddy"}`, nil
		}

		b := NewHerdrBackend(WithRunner(runner))
		winID, blkID, err := b.CreateTaskWindow(context.Background(), "hc:buddy", "hc-backend", "/repo/buddy", []string{"agy", "--yolo"})
		if err != nil {
			t.Fatalf("CreateTaskWindow failed: %v", err)
		}
		if winID != "t9" || blkID != "t9" {
			t.Fatalf("got (%q, %q), want (t9, t9)", winID, blkID)
		}

		wantArgs := []string{
			"run",
			"--bg",
			"--outlive-parent",
			"--no-notify",
			"--json",
			"--cwd", "/repo/buddy",
			"--name", "buddy-hc-backend",
			"--label", "buddy.project=buddy",
			"--label", "buddy.task=hc-backend",
			"--label", "where=buddy / hc-backend",
			"--",
			"agy", "--yolo",
		}
		if !reflect.DeepEqual(gotArgs, wantArgs) {
			t.Fatalf("args = %#v\nwant = %#v", gotArgs, wantArgs)
		}
	})

	t.Run("retries without --name on name_taken collision", func(t *testing.T) {
		var calls [][]string
		runner := func(ctx context.Context, name string, args ...string) (string, error) {
			calls = append(calls, append([]string(nil), args...))
			if len(calls) == 1 {
				return "", fmt.Errorf(`hc command failed (exit 1): {"error":{"kind":"name_taken","message":"name already in use"}}`)
			}
			return `{"address":"t10","state":"live"}`, nil
		}

		b := NewHerdrBackend(WithRunner(runner))
		winID, blkID, err := b.CreateTaskWindow(context.Background(), "hc:buddy", "dup-task", "/repo/buddy", []string{"agy"})
		if err != nil {
			t.Fatalf("CreateTaskWindow failed on retry: %v", err)
		}
		if winID != "t10" || blkID != "t10" {
			t.Fatalf("got (%q, %q), want (t10, t10)", winID, blkID)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 calls, got %d", len(calls))
		}
		if !containsArg(calls[0], "--name") {
			t.Fatalf("expected first call to include --name: %v", calls[0])
		}
		if containsArg(calls[1], "--name") {
			t.Fatalf("expected second call to omit --name: %v", calls[1])
		}
	})
}

func TestHerdrBackend_CreateTaskWindow_RPC(t *testing.T) {
	rpc := &mockRPCClient{
		handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
			if method != "terminal.run" {
				t.Fatalf("unexpected method: %s", method)
			}
			if params["outlive_parent"] != true || params["no_notify"] != true || params["wait"] != false {
				t.Fatalf("missing safety flags: %+v", params)
			}
			if params["caller"] != "t1" {
				t.Fatalf("expected caller t1, got %v", params["caller"])
			}
			labels, _ := params["labels"].(map[string]any)
			if labels["buddy.project"] != "buddy" || labels["buddy.task"] != "t-1" || labels["where"] != "buddy / t-1" {
				t.Fatalf("unexpected labels: %+v", labels)
			}
			return hcTerminal{Address: "t12", State: "live"}, nil
		},
	}

	b := NewHerdrBackend(WithRPCClient(rpc), WithCallerID("t1"))
	winID, blkID, err := b.CreateTaskWindow(context.Background(), "hc:buddy", "t-1", "/repo/buddy", []string{"claude"})
	if err != nil {
		t.Fatalf("CreateTaskWindow RPC failed: %v", err)
	}
	if winID != "t12" || blkID != "t12" {
		t.Fatalf("got (%q, %q), want (t12, t12)", winID, blkID)
	}
}

func TestHerdrBackend_Close(t *testing.T) {
	t.Run("runs kill and rm, ignoring not_found on rm", func(t *testing.T) {
		var methods []string
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				methods = append(methods, method)
				if method == "terminal.rm" {
					return nil, &RPCError{Code: -32000, Message: "not_found", Kind: "not_found"}
				}
				return nil, nil
			},
		}

		b := NewHerdrBackend(WithRPCClient(rpc))
		if err := b.Close(context.Background(), "hc:buddy", "t5"); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		want := []string{"terminal.kill", "terminal.rm"}
		if !reflect.DeepEqual(methods, want) {
			t.Fatalf("methods = %v, want %v", methods, want)
		}
	})

	t.Run("propagates non-not_found rm error", func(t *testing.T) {
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				if method == "terminal.rm" {
					return nil, &RPCError{Code: -32000, Message: "live", Kind: "live"}
				}
				return nil, nil
			},
		}

		b := NewHerdrBackend(WithRPCClient(rpc))
		if err := b.Close(context.Background(), "hc:buddy", "t5"); err == nil {
			t.Fatalf("expected Close to fail when rm returns live")
		}
	})
}

func TestHerdrBackend_Capture(t *testing.T) {
	tests := []struct {
		name      string
		lines     int
		wantLines string
	}{
		{name: "visible screen", lines: 0, wantLines: "0"},
		{name: "negative clamped to 0", lines: -5, wantLines: "0"},
		{name: "N history lines", lines: 50, wantLines: "50"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			runner := func(ctx context.Context, name string, args ...string) (string, error) {
				gotArgs = append([]string(nil), args...)
				return `{"text":"screen content","complete":true,"how":"screen"}`, nil
			}
			b := NewHerdrBackend(WithRunner(runner))
			out, err := b.Capture(context.Background(), "hc:buddy", "t2", tc.lines)
			if err != nil {
				t.Fatalf("Capture failed: %v", err)
			}
			if out != "screen content" {
				t.Fatalf("Capture = %q, want %q", out, "screen content")
			}
			wantArgs := []string{"read", "t2", "--lines", tc.wantLines, "--json"}
			if !reflect.DeepEqual(gotArgs, wantArgs) {
				t.Fatalf("args = %v, want %v", gotArgs, wantArgs)
			}
		})
	}
}

func TestHerdrBackend_Send(t *testing.T) {
	tests := []struct {
		name      string
		input     backend.Input
		wantCalls [][]string
		wantErr   bool
	}{
		{
			name:  "empty input is no-op",
			input: backend.Input{},
		},
		{
			name:  "text with enter uses hc send --force",
			input: backend.Input{Text: "implement feature", Enter: true},
			wantCalls: [][]string{
				{"send", "--force", "--json", "t4", "--", "implement feature"},
			},
		},
		{
			name:  "text starting with hyphen uses -- separator",
			input: backend.Input{Text: "-help", Enter: true},
			wantCalls: [][]string{
				{"send", "--force", "--json", "t4", "--", "-help"},
			},
		},
		{
			name:  "enter only uses hc keys enter",
			input: backend.Input{Enter: true},
			wantCalls: [][]string{
				{"keys", "--json", "t4", "--", "enter"},
			},
		},
		{
			name:  "key only normalizes Return and Escape",
			input: backend.Input{Key: "Return"},
			wantCalls: [][]string{
				{"keys", "--json", "t4", "--", "enter"},
			},
		},
		{
			name:  "key with enter appends enter once",
			input: backend.Input{Key: "Escape", Enter: true},
			wantCalls: [][]string{
				{"keys", "--json", "t4", "--", "esc", "enter"},
			},
		},
		{
			name:  "printable ASCII text with Enter=false uses hc keys",
			input: backend.Input{Text: "hi there", Enter: false},
			wantCalls: [][]string{
				{"keys", "--json", "t4", "--", "h", "i", "space", "t", "h", "e", "r", "e"},
			},
		},
		{
			name:    "non-ASCII text with Enter=false returns clear unsupported error",
			input:   backend.Input{Text: "hello 🚀", Enter: false},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var calls [][]string
			runner := func(ctx context.Context, name string, args ...string) (string, error) {
				calls = append(calls, append([]string(nil), args...))
				return `{}`, nil
			}
			b := NewHerdrBackend(WithRunner(runner))
			err := b.Send(context.Background(), "hc:buddy", "t4", tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("Send() error = %v, wantErr %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(calls, tc.wantCalls) {
				t.Fatalf("calls = %#v, want %#v", calls, tc.wantCalls)
			}
		})
	}
}

func TestHerdrBackend_FocusAndOpenDevSplit(t *testing.T) {
	b := NewHerdrBackend()
	if err := b.Focus(context.Background(), "hc:buddy", "t1"); err != nil {
		t.Fatalf("Focus() should be a no-op, got %v", err)
	}
	if _, err := b.OpenDevSplit(context.Background(), "hc:buddy", "t1", "/repo", "npm run dev"); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("OpenDevSplit() error = %v, want errors.ErrUnsupported", err)
	}
}

func TestHerdrBackend_IsBlockAlive(t *testing.T) {
	tests := []struct {
		name      string
		state     string
		rpcErr    error
		wantAlive bool
		wantErr   bool
	}{
		{name: "live is true", state: "live", wantAlive: true},
		{name: "finished is false", state: "finished", wantAlive: false},
		{name: "not_found is false without error", rpcErr: &RPCError{Code: -32000, Message: "not_found", Kind: "not_found"}, wantAlive: false},
		{name: "other error propagates", rpcErr: &RPCError{Code: -32000, Message: "unavailable", Kind: "unavailable"}, wantAlive: false, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rpc := &mockRPCClient{
				handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
					if tc.rpcErr != nil {
						return nil, tc.rpcErr
					}
					return hcTerminal{Address: "t1", State: tc.state}, nil
				},
			}
			b := NewHerdrBackend(WithRPCClient(rpc))
			alive, err := b.IsBlockAlive(context.Background(), "hc:buddy", "t1")
			if (err != nil) != tc.wantErr {
				t.Fatalf("IsBlockAlive() err = %v, wantErr %v", err, tc.wantErr)
			}
			if alive != tc.wantAlive {
				t.Fatalf("IsBlockAlive() = %v, want %v", alive, tc.wantAlive)
			}
		})
	}
}

func TestHerdrBackend_GetProgramStatus(t *testing.T) {
	prog := 42
	statusMs := uint64(1700000000000)
	wantTS := time.UnixMilli(int64(statusMs)).UTC().Format(time.RFC3339)

	rpc := &mockRPCClient{
		handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
			return hcTerminal{
				Address:    "t1",
				State:      "live",
				Foreground: &hcForeground{Name: "claude", Pid: 99, Cwd: "/repo", Argv: []string{"claude"}},
				StatusMs:   &statusMs,
				Status: &hcStatus{
					State:    "working",
					Progress: &prog,
					App:      "opencode",
					Title:    "Editing files",
					Msg:      "Running tests",
				},
				Records: map[string]hcStatus{
					"b_child": {State: "blocked", Kind: "question", Msg: "Pick option"},
					"a_sub":   {State: "idle"},
				},
			}, nil
		},
	}

	b := NewHerdrBackend(WithRPCClient(rpc))
	recs, err := b.GetProgramStatus(context.Background(), "hc:buddy", "t1")
	if err != nil {
		t.Fatalf("GetProgramStatus failed: %v", err)
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 records, got %d", len(recs))
	}
	if recs[0].ID != "" || recs[0].State != "working" || recs[0].App != "opencode" || recs[0].EffectiveApp != "opencode" || *recs[0].Progress != 42 || recs[0].UpdatedAt != wantTS {
		t.Fatalf("unexpected root record: %+v", recs[0])
	}
	if recs[1].ID != "a_sub" || recs[1].State != "idle" || recs[1].EffectiveApp != "claude" {
		t.Fatalf("unexpected second record (should be sorted a_sub): %+v", recs[1])
	}
	if recs[2].ID != "b_child" || recs[2].State != "blocked" || recs[2].Kind != "question" || recs[2].Msg != "Pick option" {
		t.Fatalf("unexpected third record: %+v", recs[2])
	}
}

func TestUnixRPCClient_IntegrationOverTempSocket(t *testing.T) {
	// Use a short /tmp dir to stay well under macOS 104-byte Unix sun_path limit.
	sockDir, err := os.MkdirTemp("/tmp", "hc-rpc-test-")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	sockPath := filepath.Join(sockDir, "test.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix failed: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				scanner := bufio.NewScanner(c)
				for scanner.Scan() {
					var req struct {
						ID     int64           `json:"id"`
						Method string          `json:"method"`
						Params json.RawMessage `json:"params"`
					}
					if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
						return
					}
					switch req.Method {
					case "server.status":
						// Emit an unsolicited notification before the reply to verify ID matching.
						_, _ = c.Write([]byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{}}` + "\n"))
						resp, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"result":  map[string]any{"pid": 4242, "version": "0.1.21"},
						})
						_, _ = c.Write(append(resp, '\n'))
					case "terminal.get":
						resp, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      req.ID,
							"error": map[string]any{
								"code":    -32000,
								"message": "not_found",
								"data":    map[string]any{"kind": "not_found"},
							},
						})
						_, _ = c.Write(append(resp, '\n'))
					}
				}
			}(conn)
		}
	}()

	b := NewHerdrBackend(WithSocketPath(sockPath))
	if !b.IsAvailable(context.Background()) {
		t.Fatalf("expected IsAvailable() == true over test unix socket")
	}

	alive, err := b.IsBlockAlive(context.Background(), "hc:buddy", "missing-term")
	if err != nil {
		t.Fatalf("IsBlockAlive returned unexpected error on not_found: %v", err)
	}
	if alive {
		t.Fatalf("expected alive == false for not_found")
	}

	_, err = b.InspectWindow(context.Background(), "hc:buddy", "missing-term")
	if !isNotFoundError(err) {
		t.Fatalf("expected not_found RPCError, got %v", err)
	}
}

func containsArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}
