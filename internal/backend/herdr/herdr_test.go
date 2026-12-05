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
		{WindowID: "t1", Label: "task-one", SessionID: "hc:alpha", Cwd: "/work/alpha", BlockIDs: []string{"t1"}},
	}
	if !reflect.DeepEqual(wins, wantWins) {
		t.Fatalf("ListWindows(hc:alpha) = %+v, want %+v", wins, wantWins)
	}

	betaWins, err := b.ListWindows(context.Background(), "hc:beta")
	if err != nil {
		t.Fatalf("ListWindows(hc:beta) failed: %v", err)
	}
	wantBetaWins := []backend.WindowInfo{
		{WindowID: "t2", Label: "custom-name", SessionID: "hc:beta", Cwd: "/work/beta", BlockIDs: []string{"t2"}},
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
		Cwd:       "/repo/proj",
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

func TestHerdrBackend_FocusAndOpenDevSplit_HeadlessFallback(t *testing.T) {
	b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
		return "", errors.New("no Herdr window")
	}))
	if err := b.Focus(context.Background(), "hc:buddy", "t1"); err != nil {
		t.Fatalf("Focus() should be a no-op when headless, got %v", err)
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

func TestHerdrBackend_AppBinAndIsolation(t *testing.T) {
	t.Run("binary resolution precedence", func(t *testing.T) {
		t.Setenv("BUDDY_HERDR_APP_BIN", "/env/herdr-app")
		b := NewHerdrBackend(WithAppBinPath("/opt/herdr-app"), WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			return "", nil
		}))
		if got := b.getHerdrAppBin(); got != "/opt/herdr-app" {
			t.Fatalf("getHerdrAppBin() = %q, want /opt/herdr-app", got)
		}

		b2 := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			return "", nil
		}))
		if got := b2.getHerdrAppBin(); got != "/env/herdr-app" {
			t.Fatalf("getHerdrAppBin() = %q, want /env/herdr-app", got)
		}
	})

	t.Run("WithRunner isolates appRunner and rpcClient", func(t *testing.T) {
		b := NewHerdrBackend(WithRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			return `{}`, nil
		}))
		if b.appRunner != nil || b.rpcClient != nil {
			t.Fatalf("expected appRunner and rpcClient to be nil when only WithRunner is set")
		}
		if b.isAppRunning(context.Background()) {
			t.Fatalf("expected isAppRunning() == false when appRunner is nil")
		}
	})

	t.Run("WithRPCClient isolates appRunner and runner", func(t *testing.T) {
		b := NewHerdrBackend(WithRPCClient(&mockRPCClient{}))
		if b.appRunner != nil || b.runner != nil {
			t.Fatalf("expected appRunner and runner to be nil when only WithRPCClient is set")
		}
	})

	t.Run("WithAppRunner isolates hc runner and rpcClient", func(t *testing.T) {
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			return `{}`, nil
		}))
		if b.runner != nil || b.rpcClient != nil {
			t.Fatalf("expected hc runner and rpcClient to be nil when only WithAppRunner is set")
		}
	})
}

func TestHerdrBackend_EnsureSession_AppRunning(t *testing.T) {
	t.Run("matches existing space by name case-insensitively", func(t *testing.T) {
		var appCalls [][]string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			appCalls = append(appCalls, append([]string(nil), args...))
			switch args[0] {
			case "status":
				return `{"space":"sp1"}`, nil
			case "ls":
				return `{"spaces":[{"id":"sp_remote","name":"Buddy","folder":"/srv/buddy","machine":"vps","tabs":[]},{"id":"sp1","name":"Buddy","folder":"/repo/buddy","machine":null,"tabs":[]}]}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		sess, err := b.EnsureSession(context.Background(), "buddy", "/other/path")
		if err != nil {
			t.Fatalf("EnsureSession failed: %v", err)
		}
		want := backend.SessionInfo{SessionID: "sp1", Name: "Buddy", Path: "/repo/buddy"}
		if sess != want {
			t.Fatalf("EnsureSession = %+v, want %+v", sess, want)
		}
		wantCalls := [][]string{{"status"}, {"ls"}}
		if !reflect.DeepEqual(appCalls, wantCalls) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, wantCalls)
		}
	})

	t.Run("matches existing space by cleaned folder path", func(t *testing.T) {
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return `{"spaces":[{"id":"sp2","name":"custom-label","folder":"/repo/buddy/","machine":null,"tabs":[]}]}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		sess, err := b.EnsureSession(context.Background(), "buddy", "/repo/buddy")
		if err != nil {
			t.Fatalf("EnsureSession failed: %v", err)
		}
		want := backend.SessionInfo{SessionID: "sp2", Name: "custom-label", Path: "/repo/buddy/"}
		if sess != want {
			t.Fatalf("EnsureSession = %+v, want %+v", sess, want)
		}
	})

	t.Run("creates new space with --focus false when no match", func(t *testing.T) {
		var appCalls [][]string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			appCalls = append(appCalls, append([]string(nil), args...))
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return `{"spaces":[]}`, nil
			case "do":
				return `{"space":"sp_new","tab":"tb1","terminal":"t1"}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		sess, err := b.EnsureSession(context.Background(), "api", "/repo/api")
		if err != nil {
			t.Fatalf("EnsureSession failed: %v", err)
		}
		want := backend.SessionInfo{SessionID: "sp_new", Name: "api", Path: "/repo/api"}
		if sess != want {
			t.Fatalf("EnsureSession = %+v, want %+v", sess, want)
		}
		wantCalls := [][]string{
			{"status"},
			{"ls"},
			{"do", "space.new", "--name", "api", "--folder", "/repo/api", "--focus", "false"},
		}
		if !reflect.DeepEqual(appCalls, wantCalls) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, wantCalls)
		}
	})

	t.Run("falls back to headless hc:<project> when herdr-app status fails", func(t *testing.T) {
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			return "", errors.New("herdr-app: no Herdr window")
		}))
		sess, err := b.EnsureSession(context.Background(), "buddy", "/repo/buddy")
		if err != nil {
			t.Fatalf("EnsureSession failed: %v", err)
		}
		want := backend.SessionInfo{SessionID: "hc:buddy", Name: "buddy", Path: "/repo/buddy"}
		if sess != want {
			t.Fatalf("EnsureSession = %+v, want %+v", sess, want)
		}
	})
}

func TestHerdrBackend_ListSessionsAndWindows_HybridMerge(t *testing.T) {
	appLSJSON := `{
		"spaces": [
			{
				"id": "sp1",
				"name": "buddy",
				"folder": "/repo/buddy",
				"machine": null,
				"tabs": [
					{
						"id": "tb1",
						"name": "1",
						"terminals": [
							{"terminal": "t1", "pane": "p1", "status": null, "app": null, "sub_agents": [{"terminal": "t1a", "pane": null}]}
						]
					},
					{
						"id": "tb2",
						"name": "feat-hybrid",
						"terminals": [
							{"terminal": "t2", "pane": "p2", "status": "working", "app": "claude", "sub_agents": []}
						]
					}
				]
			},
			{
				"id": "sp2",
				"name": "empty-space",
				"folder": "/repo/empty",
				"machine": null,
				"tabs": []
			}
		]
	}`

	rpc := &mockRPCClient{
		handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
			if method != "terminal.list" {
				t.Fatalf("unexpected rpc method: %s", method)
			}
			return hcListResult{
				Terminals: []hcTerminal{
					{Address: "t1", Cwd: "/repo/buddy", State: "live", Labels: map[string]string{"herdr.space": "sp1"}},
					{Address: "t1a", Cwd: "/repo/buddy", State: "live", Labels: map[string]string{}},
					{Address: "t2", Cwd: "/repo/buddy", State: "live", Labels: map[string]string{"buddy.project": "buddy", "buddy.task": "feat-hybrid", "herdr.space": "sp1"}},
					// Headless terminal belonging to buddy via buddy.project label
					{Address: "t3", Cwd: "/repo/buddy", State: "live", Labels: map[string]string{"buddy.project": "buddy", "buddy.task": "legacy-task"}},
					// Headless terminal opted into sp2 via herdr.space
					{Address: "t4", Cwd: "/repo/empty", State: "live", Labels: map[string]string{"herdr.space": "sp2", "buddy.task": "opt-in"}},
					// Headless-only terminal for another project
					{Address: "t5", Cwd: "/repo/worker", State: "live", Labels: map[string]string{"buddy.project": "worker", "buddy.task": "bg-job"}},
				},
			}, nil
		},
	}

	b := NewHerdrBackend(
		WithRPCClient(rpc),
		WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return appLSJSON, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}),
	)

	sessions, err := b.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}
	wantSessions := []backend.SessionInfo{
		{SessionID: "sp1", Name: "buddy", Path: "/repo/buddy"},
		{SessionID: "sp2", Name: "empty-space", Path: "/repo/empty"},
		{SessionID: "hc:worker", Name: "worker", Path: "/repo/worker"},
	}
	if !reflect.DeepEqual(sessions, wantSessions) {
		t.Fatalf("ListSessions = %+v, want %+v", sessions, wantSessions)
	}

	sp1Wins, err := b.ListWindows(context.Background(), "sp1")
	if err != nil {
		t.Fatalf("ListWindows(sp1) failed: %v", err)
	}
	wantSp1Wins := []backend.WindowInfo{
		{WindowID: "t1", Label: "shell", SessionID: "sp1", Cwd: "/repo/buddy", BlockIDs: []string{"t1"}},
		{WindowID: "t2", Label: "feat-hybrid", SessionID: "sp1", Cwd: "/repo/buddy", BlockIDs: []string{"t2"}},
		{WindowID: "t3", Label: "legacy-task", SessionID: "sp1", Cwd: "/repo/buddy", BlockIDs: []string{"t3"}},
	}
	if !reflect.DeepEqual(sp1Wins, wantSp1Wins) {
		t.Fatalf("ListWindows(sp1) = %+v, want %+v", sp1Wins, wantSp1Wins)
	}

	sp2Wins, err := b.ListWindows(context.Background(), "sp2")
	if err != nil {
		t.Fatalf("ListWindows(sp2) failed: %v", err)
	}
	wantSp2Wins := []backend.WindowInfo{
		{WindowID: "t4", Label: "opt-in", SessionID: "sp2", Cwd: "/repo/empty", BlockIDs: []string{"t4"}},
	}
	if !reflect.DeepEqual(sp2Wins, wantSp2Wins) {
		t.Fatalf("ListWindows(sp2) = %+v, want %+v", sp2Wins, wantSp2Wins)
	}

	// Mixed hc:<project> query also sees space terminals + headless buddy terminals
	hcBuddyWins, err := b.ListWindows(context.Background(), "hc:buddy")
	if err != nil {
		t.Fatalf("ListWindows(hc:buddy) failed: %v", err)
	}
	wantHCBuddyWins := []backend.WindowInfo{
		{WindowID: "t1", Label: "shell", SessionID: "hc:buddy", Cwd: "/repo/buddy", BlockIDs: []string{"t1"}},
		{WindowID: "t2", Label: "feat-hybrid", SessionID: "hc:buddy", Cwd: "/repo/buddy", BlockIDs: []string{"t2"}},
		{WindowID: "t3", Label: "legacy-task", SessionID: "hc:buddy", Cwd: "/repo/buddy", BlockIDs: []string{"t3"}},
	}
	if !reflect.DeepEqual(hcBuddyWins, wantHCBuddyWins) {
		t.Fatalf("ListWindows(hc:buddy) = %+v, want %+v", hcBuddyWins, wantHCBuddyWins)
	}

	workerWins, err := b.ListWindows(context.Background(), "hc:worker")
	if err != nil {
		t.Fatalf("ListWindows(hc:worker) failed: %v", err)
	}
	wantWorkerWins := []backend.WindowInfo{
		{WindowID: "t5", Label: "bg-job", SessionID: "hc:worker", Cwd: "/repo/worker", BlockIDs: []string{"t5"}},
	}
	if !reflect.DeepEqual(workerWins, wantWorkerWins) {
		t.Fatalf("ListWindows(hc:worker) = %+v, want %+v", workerWins, wantWorkerWins)
	}
}

func TestHerdrBackend_CreateTaskWindow_AppRunning(t *testing.T) {
	t.Run("creates tab in existing sp... space and applies hc labels via RPC", func(t *testing.T) {
		var appCalls [][]string
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				if method != "terminal.label" {
					t.Fatalf("unexpected rpc method: %s", method)
				}
				return map[string]any{}, nil
			},
		}
		b := NewHerdrBackend(
			WithRPCClient(rpc),
			WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				appCalls = append(appCalls, append([]string(nil), args...))
				switch args[0] {
				case "status":
					return `{}`, nil
				case "ls":
					return `{"spaces":[{"id":"sp1","name":"buddy","folder":"/repo/buddy","tabs":[]}]}`, nil
				case "do":
					return `{"tab":"tb9","terminal":"t9"}`, nil
				default:
					t.Fatalf("unexpected app call: %v", args)
					return "", nil
				}
			}),
		)

		winID, blkID, err := b.CreateTaskWindow(context.Background(), "sp1", "feat-ui", "/repo/buddy", []string{"agy", "--yolo"})
		if err != nil {
			t.Fatalf("CreateTaskWindow failed: %v", err)
		}
		if winID != "t9" || blkID != "t9" {
			t.Fatalf("got (%q, %q), want (t9, t9)", winID, blkID)
		}

		wantAppCalls := [][]string{
			{"status"},
			{"ls"},
			{"do", "tab.new", "--space", "sp1", "--name", "feat-ui", "--folder", "/repo/buddy", "--argv", `["agy","--yolo"]`, "--focus", "false"},
		}
		if !reflect.DeepEqual(appCalls, wantAppCalls) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, wantAppCalls)
		}
		if len(rpc.calls) != 1 || rpc.calls[0].method != "terminal.label" {
			t.Fatalf("expected 1 terminal.label RPC call, got %+v", rpc.calls)
		}
		if rpc.calls[0].params["terminal"] != "t9" {
			t.Fatalf("expected terminal=t9, got %v", rpc.calls[0].params["terminal"])
		}
		wantLabels := map[string]any{
			"buddy.project": "buddy",
			"buddy.task":    "feat-ui",
			"where":         "buddy / feat-ui",
		}
		if !reflect.DeepEqual(rpc.calls[0].params["labels"], wantLabels) {
			t.Fatalf("labels = %#v, want %#v", rpc.calls[0].params["labels"], wantLabels)
		}
	})

	t.Run("migrates hc:<project> by ensuring space first and labels via CLI when RPC unset", func(t *testing.T) {
		var appCalls [][]string
		var hcCalls [][]string
		b := NewHerdrBackend(
			WithRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				hcCalls = append(hcCalls, append([]string(nil), args...))
				return `{}`, nil
			}),
			WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				appCalls = append(appCalls, append([]string(nil), args...))
				switch args[0] {
				case "status":
					return `{}`, nil
				case "ls":
					return `{"spaces":[]}`, nil
				case "do":
					switch args[1] {
					case "space.new":
						return `{"space":"sp_migrated","tab":"tb1","terminal":"t1"}`, nil
					case "tab.new":
						return `{"tab":"tb2","terminal":"t10"}`, nil
					}
				}
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}),
		)

		winID, blkID, err := b.CreateTaskWindow(context.Background(), "hc:api", "fix-auth", "/repo/api", nil)
		if err != nil {
			t.Fatalf("CreateTaskWindow failed: %v", err)
		}
		if winID != "t10" || blkID != "t10" {
			t.Fatalf("got (%q, %q), want (t10, t10)", winID, blkID)
		}

		wantAppCalls := [][]string{
			{"status"},
			{"ls"},
			{"do", "space.new", "--name", "api", "--folder", "/repo/api", "--focus", "false"},
			{"do", "tab.new", "--space", "sp_migrated", "--name", "fix-auth", "--folder", "/repo/api", "--focus", "false"},
		}
		if !reflect.DeepEqual(appCalls, wantAppCalls) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, wantAppCalls)
		}
		wantHCCalls := [][]string{
			{"label", "t10", "buddy.project=api", "buddy.task=fix-auth", "where=api / fix-auth", "--json"},
		}
		if !reflect.DeepEqual(hcCalls, wantHCCalls) {
			t.Fatalf("hcCalls = %#v, want %#v", hcCalls, wantHCCalls)
		}
	})
}

func TestHerdrBackend_Focus_AppRunning(t *testing.T) {
	lsJSON := `{"spaces":[{"id":"sp1","name":"buddy","folder":"/repo","tabs":[{"id":"tb1","name":"task1","terminals":[{"terminal":"t1","pane":"p1","sub_agents":[{"terminal":"t2","pane":null,"sub_agents":[{"terminal":"t3"}]}]}]}]}]}`

	t.Run("focuses pane terminal via pane.focus", func(t *testing.T) {
		var appCalls [][]string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			appCalls = append(appCalls, append([]string(nil), args...))
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			case "do":
				return `{}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		if err := b.Focus(context.Background(), "sp1", "t1"); err != nil {
			t.Fatalf("Focus(t1) failed: %v", err)
		}
		want := [][]string{{"status"}, {"ls"}, {"do", "pane.focus", "--terminal", "t1"}}
		if !reflect.DeepEqual(appCalls, want) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, want)
		}
	})

	t.Run("focuses sub_agent via agent.focus", func(t *testing.T) {
		var appCalls [][]string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			appCalls = append(appCalls, append([]string(nil), args...))
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			case "do":
				return `{}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		if err := b.Focus(context.Background(), "sp1", "t3"); err != nil {
			t.Fatalf("Focus(t3) failed: %v", err)
		}
		want := [][]string{{"status"}, {"ls"}, {"do", "agent.focus", "--terminal", "t3"}}
		if !reflect.DeepEqual(appCalls, want) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, want)
		}
	})

	t.Run("headless terminal absent from herdr-app ls is a no-op", func(t *testing.T) {
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))
		if err := b.Focus(context.Background(), "hc:other", "t99"); err != nil {
			t.Fatalf("Focus(t99) failed: %v", err)
		}
	})
}

func TestHerdrBackend_OpenDevSplit_AppRunning(t *testing.T) {
	lsJSON := `{"spaces":[{"id":"sp1","name":"buddy","folder":"/repo","tabs":[{"id":"tb1","name":"task1","terminals":[{"terminal":"t1","pane":"p12","sub_agents":[{"terminal":"t2"}]}]}]}]}`

	t.Run("splits pane right with /bin/sh -lc and cwd", func(t *testing.T) {
		var appCalls [][]string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			appCalls = append(appCalls, append([]string(nil), args...))
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			case "do":
				return `{"pane":"p13","terminal":"t13"}`, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		splitID, err := b.OpenDevSplit(context.Background(), "sp1", "t1", "/repo/it's app", "npm run dev")
		if err != nil {
			t.Fatalf("OpenDevSplit failed: %v", err)
		}
		if splitID != "t13" {
			t.Fatalf("splitID = %q, want t13", splitID)
		}

		wantArgv, _ := json.Marshal([]string{"/bin/sh", "-lc", `cd '/repo/it'\''s app' && npm run dev`})
		want := [][]string{
			{"status"},
			{"ls"},
			{"do", "pane.split", "--direction", "right", "--pane", "p12", "--argv", string(wantArgv)},
		}
		if !reflect.DeepEqual(appCalls, want) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, want)
		}
	})

	t.Run("splits pane right without cd when cwd is empty", func(t *testing.T) {
		var gotArgs []string
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			case "do":
				gotArgs = append([]string(nil), args...)
				return `{"pane":"p14","terminal":"t14"}`, nil
			default:
				return "", nil
			}
		}))

		splitID, err := b.OpenDevSplit(context.Background(), "sp1", "t1", "", "npm run dev")
		if err != nil {
			t.Fatalf("OpenDevSplit failed: %v", err)
		}
		if splitID != "t14" {
			t.Fatalf("splitID = %q, want t14", splitID)
		}
		wantArgv, _ := json.Marshal([]string{"/bin/sh", "-lc", "npm run dev"})
		want := []string{"do", "pane.split", "--direction", "right", "--pane", "p12", "--argv", string(wantArgv)}
		if !reflect.DeepEqual(gotArgs, want) {
			t.Fatalf("gotArgs = %#v, want %#v", gotArgs, want)
		}
	})

	t.Run("sub-agent without pane returns ErrUnsupported", func(t *testing.T) {
		b := NewHerdrBackend(WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
			switch args[0] {
			case "status":
				return `{}`, nil
			case "ls":
				return lsJSON, nil
			default:
				t.Fatalf("unexpected app call: %v", args)
				return "", nil
			}
		}))

		if _, err := b.OpenDevSplit(context.Background(), "sp1", "t2", "/repo", "npm run dev"); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("OpenDevSplit(sub_agent) err = %v, want errors.ErrUnsupported", err)
		}
	})
}

func TestHerdrBackend_Close_AppRunning(t *testing.T) {
	lsJSON := `{"spaces":[{"id":"sp1","name":"buddy","folder":"/repo","tabs":[{"id":"tb1","name":"task1","terminals":[{"terminal":"t5","pane":"p5","sub_agents":[{"terminal":"t6"}]}]}]}]}`

	t.Run("closes pane via pane.close and handles already-removed terminal on rm", func(t *testing.T) {
		var appCalls [][]string
		var rpcMethods []string
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				rpcMethods = append(rpcMethods, method)
				if method == "terminal.rm" {
					return nil, &RPCError{Code: -32000, Message: "not_found", Kind: "not_found"}
				}
				return nil, nil
			},
		}
		b := NewHerdrBackend(
			WithRPCClient(rpc),
			WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				appCalls = append(appCalls, append([]string(nil), args...))
				switch args[0] {
				case "status":
					return `{}`, nil
				case "ls":
					return lsJSON, nil
				case "do":
					return `{}`, nil
				default:
					return "", nil
				}
			}),
		)

		if err := b.Close(context.Background(), "sp1", "t5"); err != nil {
			t.Fatalf("Close(t5) failed: %v", err)
		}
		wantApp := [][]string{{"status"}, {"ls"}, {"do", "pane.close", "--pane", "p5"}}
		if !reflect.DeepEqual(appCalls, wantApp) {
			t.Fatalf("appCalls = %#v, want %#v", appCalls, wantApp)
		}
		wantRPC := []string{"terminal.rm"}
		if !reflect.DeepEqual(rpcMethods, wantRPC) {
			t.Fatalf("rpcMethods = %v, want %v", rpcMethods, wantRPC)
		}
	})

	t.Run("kills and removes if terminal still live after pane.close", func(t *testing.T) {
		var rpcMethods []string
		rmAttempts := 0
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				rpcMethods = append(rpcMethods, method)
				if method == "terminal.rm" {
					rmAttempts++
					if rmAttempts == 1 {
						return nil, &RPCError{Code: -32000, Message: "live", Kind: "live"}
					}
					return nil, nil
				}
				return nil, nil
			},
		}
		b := NewHerdrBackend(
			WithRPCClient(rpc),
			WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				switch args[0] {
				case "status":
					return `{}`, nil
				case "ls":
					return lsJSON, nil
				case "do":
					return `{}`, nil
				default:
					return "", nil
				}
			}),
		)

		if err := b.Close(context.Background(), "sp1", "t5"); err != nil {
			t.Fatalf("Close(t5) failed: %v", err)
		}
		wantRPC := []string{"terminal.rm", "terminal.kill", "terminal.rm"}
		if !reflect.DeepEqual(rpcMethods, wantRPC) {
			t.Fatalf("rpcMethods = %v, want %v", rpcMethods, wantRPC)
		}
	})

	t.Run("sub-agent without pane falls back to kill + rm", func(t *testing.T) {
		var rpcMethods []string
		rpc := &mockRPCClient{
			handler: func(ctx context.Context, method string, params map[string]any) (any, error) {
				rpcMethods = append(rpcMethods, method)
				return nil, nil
			},
		}
		b := NewHerdrBackend(
			WithRPCClient(rpc),
			WithAppRunner(func(ctx context.Context, name string, args ...string) (string, error) {
				switch args[0] {
				case "status":
					return `{}`, nil
				case "ls":
					return lsJSON, nil
				default:
					t.Fatalf("unexpected app call: %v", args)
					return "", nil
				}
			}),
		)

		if err := b.Close(context.Background(), "sp1", "t6"); err != nil {
			t.Fatalf("Close(t6) failed: %v", err)
		}
		wantRPC := []string{"terminal.kill", "terminal.rm"}
		if !reflect.DeepEqual(rpcMethods, wantRPC) {
			t.Fatalf("rpcMethods = %v, want %v", rpcMethods, wantRPC)
		}
	})
}
