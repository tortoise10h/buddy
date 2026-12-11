package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/tortoise10h/buddy/internal/config"
)

func stubWaitRunner(t *testing.T, fn waitRunnerFunc) {
	t.Helper()
	prev := waitCommandRunnerFn
	waitCommandRunnerFn = fn
	t.Cleanup(func() {
		waitCommandRunnerFn = prev
	})
}

func stubWaitNotifier(t *testing.T) *notificationRecorder {
	t.Helper()
	rec := &notificationRecorder{}
	prev := notifyFn
	notifyFn = rec.Record
	t.Cleanup(func() {
		notifyFn = prev
	})
	return rec
}

func TestTailBuffer_BoundedAndUTF8Safe(t *testing.T) {
	t.Run("under and exact capacity", func(t *testing.T) {
		b := newTailBuffer(4)
		_, _ = b.Write([]byte("ab"))
		if b.Truncated() || b.TotalBytes() != 2 || b.String() != "ab" {
			t.Fatalf("got (%q, total=%d, trunc=%v), want (ab, 2, false)", b.String(), b.TotalBytes(), b.Truncated())
		}
		_, _ = b.Write([]byte("cd"))
		if b.Truncated() || b.TotalBytes() != 4 || b.String() != "abcd" {
			t.Fatalf("got (%q, total=%d, trunc=%v), want (abcd, 4, false)", b.String(), b.TotalBytes(), b.Truncated())
		}
	})

	t.Run("wrap around small and large writes", func(t *testing.T) {
		b := newTailBuffer(4)
		_, _ = b.Write([]byte("abcd"))
		_, _ = b.Write([]byte("ef"))
		if !b.Truncated() || b.TotalBytes() != 6 || b.String() != "cdef" {
			t.Fatalf("got (%q, total=%d, trunc=%v), want (cdef, 6, true)", b.String(), b.TotalBytes(), b.Truncated())
		}
		_, _ = b.Write([]byte("123456789"))
		if !b.Truncated() || b.TotalBytes() != 15 || b.String() != "6789" {
			t.Fatalf("got (%q, total=%d, trunc=%v), want (6789, 15, true)", b.String(), b.TotalBytes(), b.Truncated())
		}
	})

	t.Run("multi-byte UTF-8 boundary stays valid", func(t *testing.T) {
		// Each "✓" is 3 bytes (0xE2 0x9C 0x93). Writing 10 of them (30 bytes) into a
		// 10-byte buffer wraps mid-rune, leaving leading continuation bytes that must be dropped.
		b := newTailBuffer(10)
		_, _ = b.Write([]byte(strings.Repeat("✓", 10)))
		got := b.String()
		if !b.Truncated() || b.TotalBytes() != 30 {
			t.Fatalf("total=%d trunc=%v, want 30, true", b.TotalBytes(), b.Truncated())
		}
		if !utf8.ValidString(got) {
			t.Fatalf("expected valid UTF-8 string, got %q", got)
		}
		if got != "✓✓✓" {
			t.Fatalf("got %q, want %q", got, "✓✓✓")
		}
	})

	t.Run("zero capacity counts bytes without retaining content", func(t *testing.T) {
		b := newTailBuffer(0)
		_, _ = b.Write([]byte("hello"))
		if !b.Truncated() || b.TotalBytes() != 5 || b.String() != "" {
			t.Fatalf("got (%q, total=%d, trunc=%v), want ('', 5, true)", b.String(), b.TotalBytes(), b.Truncated())
		}
	})
}

func TestWaitCmd_Validation(t *testing.T) {
	t.Setenv("BUDDY_DIR", t.TempDir())

	tempFile := filepath.Join(t.TempDir(), "not-a-dir.txt")
	if err := os.WriteFile(tempFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "missing command",
			args:    []string{},
			wantErr: "provide a command to wait on",
		},
		{
			name:    "both --cmd and positional arg",
			args:    []string{"--cmd", "echo hi", "echo bye"},
			wantErr: "cannot combine --cmd with positional command arguments",
		},
		{
			name:    "whitespace positional command",
			args:    []string{"   "},
			wantErr: "command must not be empty",
		},
		{
			name:    "whitespace --cmd",
			args:    []string{"--cmd", " \t "},
			wantErr: "command must not be empty",
		},
		{
			name:    "unquoted multi-arg without --",
			args:    []string{"gh", "run", "watch", "123"},
			wantErr: "multiple positional arguments require '--'",
		},
		{
			name:    "positional arg before --",
			args:    []string{"foo", "--", "bar"},
			wantErr: "unexpected positional arguments before '--'",
		},
		{
			name:    "invalid format",
			args:    []string{"--format", "yaml", "echo hi"},
			wantErr: "invalid --format",
		},
		{
			name:    "negative max-output",
			args:    []string{"--max-output", "-1", "echo hi"},
			wantErr: "invalid --max-output",
		},
		{
			name:    "negative interval",
			args:    []string{"--interval", "-1", "echo hi"},
			wantErr: "invalid --interval",
		},
		{
			name:    "zero debounce",
			args:    []string{"--debounce", "0", "echo hi"},
			wantErr: "invalid --debounce",
		},
		{
			name:    "nonexistent cwd",
			args:    []string{"--cwd", filepath.Join(t.TempDir(), "missing"), "echo hi"},
			wantErr: "invalid --cwd",
		},
		{
			name:    "file as cwd",
			args:    []string{"--cwd", tempFile, "echo hi"},
			wantErr: "not a directory",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := new(bytes.Buffer)
			cmd := newWaitCmd()
			cmd.SetOut(buf)
			cmd.SetErr(buf)
			cmd.SetArgs(tc.args)
			err := cmd.Execute()
			if err == nil {
				t.Fatalf("expected error containing %q, got nil (out=%s)", tc.wantErr, buf.String())
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want containing %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestWaitCmd_OneShotSuccessAndFailure(t *testing.T) {
	t.Run("one-shot success with ANSI summary stripping and raw stdout", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		var gotSpec waitCommandSpec
		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			gotSpec = spec
			return waitExecResult{
				ExitCode:    0,
				Stdout:      "Step 1\rStep 2\n\x1b[32m✓ Run #42 completed\x1b[0m\n",
				StdoutBytes: 42,
			}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"gh run watch 42"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		if !gotSpec.Shell || gotSpec.Command != "gh run watch 42" {
			t.Fatalf("spec = %+v, want shell 'gh run watch 42'", gotSpec)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v\nraw: %s", err, buf.String())
		}
		if out.Status != "succeeded" || out.ExitCode != 0 || out.TimedOut || out.Poll || out.Attempts != 1 {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Summary != "✓ Run #42 completed" {
			t.Errorf("summary = %q, want %q", out.Summary, "✓ Run #42 completed")
		}
		if !strings.Contains(out.Stdout, "\x1b[32m") {
			t.Errorf("expected raw stdout to preserve ANSI bytes, got %q", out.Stdout)
		}
	})

	t.Run("one-shot non-zero exit returns structured failed JSON and exit 0", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			return waitExecResult{
				ExitCode:    2,
				Stdout:      "running checks...\n",
				Stderr:      "\x1b[31mError: workflow failed on job test\x1b[0m\n",
				StdoutBytes: 18,
				StderrBytes: 44,
			}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--cmd", "gh run watch 99"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("expected nil CLI error on command failure, got: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "failed" || out.ExitCode != 2 || out.TimedOut || out.Attempts != 1 {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Summary != "Error: workflow failed on job test" {
			t.Errorf("summary = %q, want stderr line", out.Summary)
		}
	})

	t.Run("spawn error fails fast with CLI error", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			return waitExecResult{}, errors.New("exec: missing-bin: executable file not found")
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--", "missing-bin"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "executable file not found") {
			t.Fatalf("expected spawn error, got %v", err)
		}
	})
}

func TestWaitCmd_PollingDebounceTimeoutAndCancel(t *testing.T) {
	t.Run("polling retries until exit 0 with implied poll from --interval", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		codes := []int{1, 1, 0}
		call := 0
		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			code := codes[call]
			call++
			return waitExecResult{
				ExitCode: code,
				Stdout:   fmt.Sprintf("attempt %d\n", call),
			}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--interval", "0", "check-ready"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "succeeded" || !out.Poll || out.Attempts != 3 || out.ExitCode != 0 {
			t.Fatalf("unexpected output: %+v", out)
		}
		if out.Summary != "attempt 3" {
			t.Errorf("summary = %q, want 'attempt 3'", out.Summary)
		}
	})

	t.Run("debounce requires consecutive exit 0 polls", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		codes := []int{0, 1, 0, 0}
		call := 0
		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			code := codes[call]
			call++
			return waitExecResult{ExitCode: code, Stdout: fmt.Sprintf("ok-%d\n", call)}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--interval", "0", "--debounce", "2", "check-health"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "succeeded" || !out.Poll || out.Attempts != 4 {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("polling timeout preserves last failed attempt output", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		rec := stubWaitNotifier(t)

		var calls int32
		runner := &waitRunner{
			cmd:           newWaitCmd(),
			spec:          waitCommandSpec{Shell: true, Command: "curl -sf http://127.0.0.1/health"},
			poll:          true,
			interval:      15 * time.Millisecond,
			timeout:       60 * time.Millisecond,
			debounceCount: 1,
			maxOutput:     4096,
			format:        "json",
			notifyEnabled: true,
			notifySound:   "Glass",
			runner: func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
				n := atomic.AddInt32(&calls, 1)
				return waitExecResult{
					ExitCode:    7,
					Stderr:      fmt.Sprintf("connect refused #%d\n", n),
					StderrBytes: 20,
				}, nil
			},
		}

		buf := new(bytes.Buffer)
		runner.cmd.SetOut(buf)
		if err := runner.run(context.Background()); err != nil {
			t.Fatalf("run failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "timeout" || !out.TimedOut || out.ExitCode != 7 || out.Attempts < 1 {
			t.Fatalf("unexpected output: %+v", out)
		}
		if !strings.Contains(out.Stderr, "connect refused") {
			t.Errorf("expected preserved stderr, got %q", out.Stderr)
		}
		if !strings.Contains(out.Summary, "Command timed out") || !strings.Contains(out.Summary, "connect refused") {
			t.Errorf("unexpected summary: %q", out.Summary)
		}

		notifs := rec.All()
		if len(notifs) != 1 || !strings.Contains(notifs[0].subtitle, "timed out") {
			t.Fatalf("expected 1 timeout notification, got %+v", notifs)
		}
	})

	t.Run("polling spawn error fails fast", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		calls := 0
		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			calls++
			return waitExecResult{}, errors.New("boom spawn failure")
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--poll", "--interval", "1", "--timeout", "10", "--", "nope"})
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "boom spawn failure") {
			t.Fatalf("expected spawn error, got %v", err)
		}
		if calls != 1 {
			t.Errorf("calls = %d, want 1 (fail fast)", calls)
		}
	})

	t.Run("context cancel stops cleanly with zero notifications", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		rec := stubWaitNotifier(t)

		ctx, cancel := context.WithCancel(context.Background())
		stubWaitRunner(t, func(runCtx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			cancel()
			<-runCtx.Done()
			return waitExecResult{ExitCode: -1}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--notify=true", "sleep 60"})
		if err := cmd.ExecuteContext(ctx); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "cancelled" || out.ExitCode != -1 || out.TimedOut {
			t.Fatalf("unexpected output: %+v", out)
		}
		if len(rec.All()) != 0 {
			t.Errorf("expected 0 notifications on cancel, got %d", len(rec.All()))
		}
	})
}

func TestWaitCmd_BriefFormatAndNotifications(t *testing.T) {
	t.Run("brief format shows truncation header and omits empty stderr", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
			return waitExecResult{
				ExitCode:        0,
				Stdout:          "tail-line\n",
				StdoutTruncated: true,
				StdoutBytes:     50000,
			}, nil
		})

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--format", "brief", "--max-output", "10", "make test"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		got := buf.String()
		for _, want := range []string{
			"[succeeded] exit=0",
			"command: make test",
			"summary: tail-line",
			"--- stdout (truncated, showing last 10 of 50000 bytes) ---",
			"tail-line",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("brief output missing %q:\n%s", want, got)
			}
		}
		if strings.Contains(got, "--- stderr") {
			t.Errorf("expected empty stderr section to be omitted:\n%s", got)
		}
	})

	t.Run("notification config and flag precedence", func(t *testing.T) {
		cases := []struct {
			name          string
			configEnabled bool
			configSound   string
			extraArgs     []string
			wantNotifs    int
			wantSound     string
		}{
			{
				name:          "default config off and no flag sends zero notifications",
				configEnabled: false,
				configSound:   "Glass",
				wantNotifs:    0,
			},
			{
				name:          "config enabled sends notification with configured sound",
				configEnabled: true,
				configSound:   "Ping",
				wantNotifs:    1,
				wantSound:     "Ping",
			},
			{
				name:          "explicit --notify overrides config disabled",
				configEnabled: false,
				configSound:   "Glass",
				extraArgs:     []string{"--notify"},
				wantNotifs:    1,
				wantSound:     "Glass",
			},
			{
				name:          "explicit --notify=false overrides config enabled",
				configEnabled: true,
				configSound:   "Glass",
				extraArgs:     []string{"--notify=false"},
				wantNotifs:    0,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tmpDir := t.TempDir()
				t.Setenv("BUDDY_DIR", tmpDir)

				cfg := config.DefaultConfig()
				cfg.Notifications["desktop_enabled"] = tc.configEnabled
				cfg.Notifications["sound"] = tc.configSound
				if err := config.SaveConfig(cfg); err != nil {
					t.Fatalf("SaveConfig failed: %v", err)
				}

				rec := stubWaitNotifier(t)
				stubWaitRunner(t, func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
					return waitExecResult{ExitCode: 0, Stdout: "all green\n", StdoutBytes: 10}, nil
				})

				args := append([]string{}, tc.extraArgs...)
				args = append(args, "echo ok")

				buf := new(bytes.Buffer)
				cmd := newWaitCmd()
				cmd.SetOut(buf)
				cmd.SetErr(buf)
				cmd.SetArgs(args)
				if err := cmd.Execute(); err != nil {
					t.Fatalf("execute failed: %v", err)
				}

				notifs := rec.All()
				if len(notifs) != tc.wantNotifs {
					t.Fatalf("notifications = %d, want %d", len(notifs), tc.wantNotifs)
				}
				if tc.wantNotifs == 1 {
					if notifs[0].title != "Buddy Wait" {
						t.Errorf("title = %q, want Buddy Wait", notifs[0].title)
					}
					if notifs[0].sound != tc.wantSound {
						t.Errorf("sound = %q, want %q", notifs[0].sound, tc.wantSound)
					}
					if !strings.Contains(notifs[0].subtitle, "succeeded") {
						t.Errorf("subtitle = %q, want containing 'succeeded'", notifs[0].subtitle)
					}
				}
			})
		}
	})
}

func TestWaitCmd_RealSubprocessIntegration(t *testing.T) {
	t.Run("shell pipes and env vars", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{`FOO=hello; printf "%s\n" "$FOO" | tr a-z A-Z`})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v\nraw: %s", err, buf.String())
		}
		if out.Status != "succeeded" || out.Stdout != "HELLO\n" || out.Summary != "HELLO" {
			t.Fatalf("unexpected output: %+v", out)
		}
		if strings.Contains(buf.String(), `\u0026`) {
			t.Errorf("expected unescaped shell characters in JSON output: %s", buf.String())
		}
	})

	t.Run("direct argv after -- avoids Cobra stealing child flags", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--", "/bin/echo", "-n", "direct-ok"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "succeeded" || out.Stdout != "direct-ok" {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("--cwd runs inside requested directory", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		workDir := t.TempDir()
		realWorkDir, err := filepath.EvalSymlinks(workDir)
		if err != nil {
			realWorkDir = workDir
		}

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--cwd", workDir, "pwd -P"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Cwd != workDir {
			t.Errorf("cwd = %q, want %q", out.Cwd, workDir)
		}
		if strings.TrimSpace(out.Stdout) != realWorkDir {
			t.Errorf("pwd stdout = %q, want %q", strings.TrimSpace(out.Stdout), realWorkDir)
		}
	})

	t.Run("large output is bounded to --max-output bytes", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		buf := new(bytes.Buffer)
		cmd := newWaitCmd()
		cmd.SetOut(buf)
		cmd.SetErr(buf)
		cmd.SetArgs([]string{"--max-output", "64", `awk 'BEGIN{for(i=1;i<=500;i++) printf "line-%04d\n", i}'`})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("execute failed: %v", err)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if !out.StdoutTruncated || out.StdoutBytes <= 64 || len(out.Stdout) > 64 {
			t.Fatalf("expected truncated stdout <= 64 bytes: len=%d bytes=%d trunc=%v", len(out.Stdout), out.StdoutBytes, out.StdoutTruncated)
		}
		if !strings.Contains(out.Stdout, "line-0500") {
			t.Errorf("expected tail to retain final line-0500, got %q", out.Stdout)
		}
	})

	t.Run("timeout stops entire process group including child sleep", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		pidFile := filepath.Join(t.TempDir(), "child.pid")
		script := fmt.Sprintf("sleep 30 & echo $! > %q; wait", pidFile)

		runner := &waitRunner{
			cmd:           newWaitCmd(),
			spec:          waitCommandSpec{Shell: true, Command: script},
			poll:          false,
			timeout:       300 * time.Millisecond,
			debounceCount: 1,
			maxOutput:     4096,
			format:        "json",
			runner:        defaultRunWaitCommand,
		}

		buf := new(bytes.Buffer)
		runner.cmd.SetOut(buf)

		start := time.Now()
		if err := runner.run(context.Background()); err != nil {
			t.Fatalf("run failed: %v", err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("timeout took too long (%v); child process may have held pipes open", elapsed)
		}

		var out waitOutput
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid json: %v", err)
		}
		if out.Status != "timeout" || !out.TimedOut || out.ExitCode != -1 {
			t.Fatalf("unexpected output: %+v", out)
		}

		rawPID, err := os.ReadFile(pidFile)
		if err == nil {
			childPID, convErr := strconv.Atoi(strings.TrimSpace(string(rawPID)))
			if convErr == nil && childPID > 0 {
				// Give the OS a brief moment to reap the terminated child.
				deadline := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(deadline) {
					if killErr := syscall.Kill(childPID, 0); errors.Is(killErr, syscall.ESRCH) {
						return
					}
					time.Sleep(20 * time.Millisecond)
				}
				if killErr := syscall.Kill(childPID, 0); !errors.Is(killErr, syscall.ESRCH) {
					_ = syscall.Kill(childPID, syscall.SIGKILL)
					t.Fatalf("child sleep process %d survived process-group timeout teardown (err=%v)", childPID, killErr)
				}
			}
		}
	})

	t.Run("rootCmd registration and flag reset across consecutive calls", func(t *testing.T) {
		t.Setenv("BUDDY_DIR", t.TempDir())
		stubWaitNotifier(t)

		// First call uses --format brief
		buf1 := new(bytes.Buffer)
		rootCmd.SetOut(buf1)
		rootCmd.SetErr(buf1)
		rootCmd.SetArgs([]string{"wait", "--format", "brief", "echo first"})
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("first rootCmd wait failed: %v", err)
		}
		if !strings.Contains(buf1.String(), "[succeeded]") {
			t.Fatalf("expected brief output, got: %s", buf1.String())
		}

		// Second call omits --format and must reset cleanly back to JSON
		buf2 := new(bytes.Buffer)
		rootCmd.SetOut(buf2)
		rootCmd.SetErr(buf2)
		rootCmd.SetArgs([]string{"wait", "echo second"})
		if err := rootCmd.Execute(); err != nil {
			t.Fatalf("second rootCmd wait failed: %v", err)
		}
		var out waitOutput
		if err := json.Unmarshal(buf2.Bytes(), &out); err != nil {
			t.Fatalf("expected JSON after flag reset, got error %v, raw: %s", err, buf2.String())
		}
		if out.Status != "succeeded" || out.Summary != "second" {
			t.Fatalf("unexpected second output: %+v", out)
		}
	})
}
