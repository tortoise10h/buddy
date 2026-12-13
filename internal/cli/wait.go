package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/config"
)

const (
	defaultWaitIntervalSec = 5
	defaultWaitTimeoutSec  = 600
	defaultWaitDebounce    = 1
	defaultWaitMaxOutput   = 4096
)

type waitCommandSpec struct {
	Shell   bool
	Command string
	Argv    []string
	Cwd     string
}

func (s waitCommandSpec) Display() string {
	if s.Shell {
		return s.Command
	}
	parts := make([]string, len(s.Argv))
	for i, arg := range s.Argv {
		if arg == "" || strings.ContainsAny(arg, " \t\n\"'") {
			parts[i] = fmt.Sprintf("%q", arg)
		} else {
			parts[i] = arg
		}
	}
	return strings.Join(parts, " ")
}

type waitExecResult struct {
	ExitCode        int
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
	StdoutBytes     int64
	StderrBytes     int64
	Duration        time.Duration
}

type waitOutput struct {
	Status          string `json:"status"`
	Command         string `json:"command"`
	Cwd             string `json:"cwd,omitempty"`
	Poll            bool   `json:"poll"`
	ExitCode        int    `json:"exit_code"`
	TimedOut        bool   `json:"timed_out"`
	Attempts        int    `json:"attempts"`
	DurationMs      int64  `json:"duration_ms"`
	ElapsedSeconds  int    `json:"elapsed_seconds"`
	Summary         string `json:"summary"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
	StdoutBytes     int64  `json:"stdout_bytes"`
	StderrBytes     int64  `json:"stderr_bytes"`
}

type waitRunnerFunc func(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error)

// waitCommandRunnerFn executes a single waited command invocation.
// Tests override this hook to fake command results without spawning processes.
var waitCommandRunnerFn waitRunnerFunc = defaultRunWaitCommand

// tailBuffer is a thread-safe fixed-capacity ring buffer that keeps only the
// newest max bytes written to it while tracking exact total byte count.
type tailBuffer struct {
	mu    sync.Mutex
	buf   []byte
	max   int
	pos   int
	full  bool
	total int64
}

func newTailBuffer(maxBytes int) *tailBuffer {
	if maxBytes < 0 {
		maxBytes = 0
	}
	return &tailBuffer{max: maxBytes}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := len(p)
	b.total += int64(n)
	if b.max == 0 || n == 0 {
		return n, nil
	}
	if b.buf == nil {
		b.buf = make([]byte, b.max)
	}
	if n >= b.max {
		copy(b.buf, p[n-b.max:])
		b.pos = 0
		b.full = true
		return n, nil
	}

	first := copy(b.buf[b.pos:], p)
	if first < n {
		copy(b.buf, p[first:])
		b.pos = n - first
		b.full = true
	} else {
		b.pos += first
		if b.pos == b.max {
			b.pos = 0
			b.full = true
		}
	}
	return n, nil
}

func (b *tailBuffer) TotalBytes() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total
}

func (b *tailBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.total > int64(b.max)
}

func (b *tailBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.max == 0 || len(b.buf) == 0 {
		return nil
	}
	if !b.full {
		out := make([]byte, b.pos)
		copy(out, b.buf[:b.pos])
		return out
	}
	out := make([]byte, b.max)
	tail := copy(out, b.buf[b.pos:])
	copy(out[tail:], b.buf[:b.pos])
	return out
}

func (b *tailBuffer) String() string {
	raw := b.Bytes()
	if len(raw) == 0 {
		return ""
	}
	if b.Truncated() {
		// Drop leading UTF-8 continuation bytes left over from a mid-rune wrap.
		i := 0
		for i < len(raw) && !utf8.RuneStart(raw[i]) {
			i++
		}
		raw = raw[i:]
	}
	return string(raw)
}

func defaultRunWaitCommand(ctx context.Context, spec waitCommandSpec, maxOutput int) (waitExecResult, error) {
	var execCmd *exec.Cmd
	if spec.Shell {
		execCmd = exec.CommandContext(ctx, "/bin/sh", "-c", spec.Command)
	} else {
		if len(spec.Argv) == 0 {
			return waitExecResult{}, fmt.Errorf("empty command")
		}
		execCmd = exec.CommandContext(ctx, spec.Argv[0], spec.Argv[1:]...)
	}

	if spec.Cwd != "" {
		execCmd.Dir = spec.Cwd
	}

	stdoutBuf := newTailBuffer(maxOutput)
	stderrBuf := newTailBuffer(maxOutput)
	execCmd.Stdout = stdoutBuf
	execCmd.Stderr = stderrBuf

	execCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	execCmd.Cancel = func() error {
		if execCmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-execCmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	execCmd.WaitDelay = 3 * time.Second

	start := time.Now()
	if err := execCmd.Start(); err != nil {
		return waitExecResult{}, err
	}
	pid := execCmd.Process.Pid

	waitErr := execCmd.Wait()
	duration := time.Since(start)

	if ctx.Err() != nil && pid > 0 {
		// Ensure stubborn child processes in the process group are stopped cleanly.
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}

	exitCode := 0
	if waitErr != nil {
		if ctx.Err() != nil {
			exitCode = -1
		} else {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else {
				return waitExecResult{}, waitErr
			}
		}
	}

	return waitExecResult{
		ExitCode:        exitCode,
		Stdout:          stdoutBuf.String(),
		Stderr:          stderrBuf.String(),
		StdoutTruncated: stdoutBuf.Truncated(),
		StderrTruncated: stderrBuf.Truncated(),
		StdoutBytes:     stdoutBuf.TotalBytes(),
		StderrBytes:     stderrBuf.TotalBytes(),
		Duration:        duration,
	}, nil
}

type waitRunner struct {
	cmd           *cobra.Command
	spec          waitCommandSpec
	poll          bool
	interval      time.Duration
	timeout       time.Duration
	debounceCount int
	maxOutput     int
	format        string
	notifyEnabled bool
	notifySound   string
	runner        waitRunnerFunc
}

func (w *waitRunner) run(sigCtx context.Context) error {
	startTime := time.Now()
	var (
		out waitOutput
		err error
	)
	if w.poll {
		out, err = w.runPoll(sigCtx, startTime)
	} else {
		out, err = w.runOneShot(sigCtx, startTime)
	}
	if err != nil {
		return err
	}

	elapsed := time.Since(startTime)
	out.Command = w.spec.Display()
	out.Cwd = w.spec.Cwd
	out.Poll = w.poll
	out.DurationMs = elapsed.Milliseconds()
	out.ElapsedSeconds = int(elapsed.Seconds())
	out.Summary = extractWaitSummary(out.Status, out.ExitCode, out.Stdout, out.Stderr, out.ElapsedSeconds)

	w.maybeNotify(out)
	return w.writeOutput(out)
}

func (w *waitRunner) runOneShot(sigCtx context.Context, startTime time.Time) (waitOutput, error) {
	runCtx, cancel := context.WithTimeout(sigCtx, w.timeout)
	defer cancel()

	res, err := w.runner(runCtx, w.spec, w.maxOutput)
	if err != nil {
		if sigCtx.Err() != nil {
			return waitOutput{Status: "cancelled", ExitCode: -1, Attempts: 1}, nil
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return waitOutput{Status: "timeout", ExitCode: -1, TimedOut: true, Attempts: 1}, nil
		}
		return waitOutput{}, err
	}

	out := waitOutputFromExec(res, 1)
	switch {
	case sigCtx.Err() != nil:
		out.Status = "cancelled"
		out.ExitCode = -1
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		out.Status = "timeout"
		out.TimedOut = true
		out.ExitCode = -1
	case res.ExitCode == 0:
		out.Status = "succeeded"
	default:
		out.Status = "failed"
	}
	return out, nil
}

func (w *waitRunner) runPoll(sigCtx context.Context, startTime time.Time) (waitOutput, error) {
	deadline := startTime.Add(w.timeout)
	attempts := 0
	consecutiveSuccess := 0
	var (
		lastRes waitExecResult
		hasLast bool
	)

	makeTimeout := func() waitOutput {
		if hasLast {
			out := waitOutputFromExec(lastRes, attempts)
			out.Status = "timeout"
			out.TimedOut = true
			return out
		}
		return waitOutput{
			Status:   "timeout",
			ExitCode: -1,
			TimedOut: true,
			Attempts: attempts,
		}
	}

	makeCancelled := func() waitOutput {
		if hasLast {
			out := waitOutputFromExec(lastRes, attempts)
			out.Status = "cancelled"
			out.ExitCode = -1
			return out
		}
		return waitOutput{
			Status:   "cancelled",
			ExitCode: -1,
			Attempts: attempts,
		}
	}

	for {
		if sigCtx.Err() != nil {
			return makeCancelled(), nil
		}
		if time.Until(deadline) <= 0 {
			return makeTimeout(), nil
		}

		attemptCtx, cancel := context.WithDeadline(sigCtx, deadline)
		res, err := w.runner(attemptCtx, w.spec, w.maxOutput)
		cancel()

		if err != nil {
			if sigCtx.Err() != nil {
				return makeCancelled(), nil
			}
			if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
				return makeTimeout(), nil
			}
			return waitOutput{}, err
		}

		attempts++
		lastRes = res
		hasLast = true

		if sigCtx.Err() != nil {
			return makeCancelled(), nil
		}
		if errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
			return makeTimeout(), nil
		}

		if res.ExitCode == 0 {
			consecutiveSuccess++
			if consecutiveSuccess >= w.debounceCount {
				out := waitOutputFromExec(res, attempts)
				out.Status = "succeeded"
				return out, nil
			}
		} else {
			consecutiveSuccess = 0
		}

		rem := time.Until(deadline)
		if rem <= 0 {
			return makeTimeout(), nil
		}
		if w.interval > 0 {
			sleepDur := w.interval
			if rem < sleepDur {
				sleepDur = rem
			}
			timer := time.NewTimer(sleepDur)
			select {
			case <-sigCtx.Done():
				timer.Stop()
				return makeCancelled(), nil
			case <-timer.C:
			}
			if time.Until(deadline) <= 0 {
				return makeTimeout(), nil
			}
		}
	}
}

func waitOutputFromExec(res waitExecResult, attempts int) waitOutput {
	return waitOutput{
		ExitCode:        res.ExitCode,
		Attempts:        attempts,
		Stdout:          res.Stdout,
		Stderr:          res.Stderr,
		StdoutTruncated: res.StdoutTruncated,
		StderrTruncated: res.StderrTruncated,
		StdoutBytes:     res.StdoutBytes,
		StderrBytes:     res.StderrBytes,
	}
}

func lastCleanLine(s string) string {
	clean := stripANSI(s)
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	lines := strings.Split(clean, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func extractWaitSummary(status string, exitCode int, stdout, stderr string, elapsedSec int) string {
	var summary string
	switch status {
	case "succeeded":
		if line := lastCleanLine(stdout); line != "" {
			summary = line
		} else {
			summary = "Command succeeded"
		}
	case "failed":
		if line := lastCleanLine(stderr); line != "" {
			summary = line
		} else if line := lastCleanLine(stdout); line != "" {
			summary = line
		} else {
			summary = fmt.Sprintf("Command exited with code %d", exitCode)
		}
	case "timeout":
		summary = fmt.Sprintf("Command timed out after %ds", elapsedSec)
		detail := lastCleanLine(stderr)
		if detail == "" {
			detail = lastCleanLine(stdout)
		}
		if detail != "" {
			summary = summary + ": " + detail
		}
	case "cancelled":
		summary = "Wait cancelled"
	default:
		summary = fmt.Sprintf("Command finished (%s)", status)
	}
	return truncateRunes(summary, 240)
}

func (w *waitRunner) maybeNotify(out waitOutput) {
	if !w.notifyEnabled || out.Status == "cancelled" {
		return
	}
	var subtitle string
	switch out.Status {
	case "succeeded":
		subtitle = "Command succeeded (exit 0)"
	case "failed":
		subtitle = fmt.Sprintf("Command failed (exit %d)", out.ExitCode)
	case "timeout":
		subtitle = fmt.Sprintf("Command timed out (%ds)", out.ElapsedSeconds)
	default:
		subtitle = fmt.Sprintf("Command %s", out.Status)
	}
	message := fmt.Sprintf("%s — %s", truncateRunes(out.Command, 60), truncateRunes(out.Summary, 160))
	notifyFn("Buddy Wait", subtitle, message, w.notifySound, true)
}

func (w *waitRunner) writeOutput(out waitOutput) error {
	dest := w.cmd.OutOrStdout()
	if w.format == "brief" {
		return writeWaitBrief(dest, out, w.maxOutput)
	}
	enc := json.NewEncoder(dest)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func writeWaitBrief(w io.Writer, out waitOutput, maxOutput int) error {
	durStr := fmt.Sprintf("%.1fs", float64(out.DurationMs)/1000.0)
	if _, err := fmt.Fprintf(w, "[%s] exit=%d duration=%s attempts=%d\n", out.Status, out.ExitCode, durStr, out.Attempts); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "command: %s\n", out.Command); err != nil {
		return err
	}
	if out.Cwd != "" {
		if _, err := fmt.Fprintf(w, "cwd: %s\n", out.Cwd); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "summary: %s\n", out.Summary); err != nil {
		return err
	}

	writeStream := func(name, content string, truncated bool, totalBytes int64) error {
		if content == "" && !truncated {
			return nil
		}
		if truncated {
			if maxOutput == 0 {
				_, err := fmt.Fprintf(w, "--- %s (omitted, %d bytes) ---\n", name, totalBytes)
				return err
			}
			if _, err := fmt.Fprintf(w, "--- %s (truncated, showing last %d of %d bytes) ---\n", name, len(content), totalBytes); err != nil {
				return err
			}
		} else {
			if _, err := fmt.Fprintf(w, "--- %s (%d bytes) ---\n", name, totalBytes); err != nil {
				return err
			}
		}
		if content != "" {
			if !strings.HasSuffix(content, "\n") {
				content += "\n"
			}
			if _, err := io.WriteString(w, content); err != nil {
				return err
			}
		}
		return nil
	}

	if err := writeStream("stdout", out.Stdout, out.StdoutTruncated, out.StdoutBytes); err != nil {
		return err
	}
	return writeStream("stderr", out.Stderr, out.StderrTruncated, out.StderrBytes)
}

func parseWaitSpec(cmd *cobra.Command, args []string, cmdFlag, cwd string) (waitCommandSpec, error) {
	if cmdFlag != "" && len(args) > 0 {
		return waitCommandSpec{}, fmt.Errorf("cannot combine --cmd with positional command arguments")
	}
	if cmdFlag == "" && len(args) == 0 {
		return waitCommandSpec{}, fmt.Errorf(`provide a command to wait on (e.g. buddy-ctl wait "<command>", --cmd "<command>", or buddy-ctl wait -- <bin> [args...])`)
	}

	if cwd != "" {
		info, err := os.Stat(cwd)
		if err != nil {
			return waitCommandSpec{}, fmt.Errorf("invalid --cwd %q: %w", cwd, err)
		}
		if !info.IsDir() {
			return waitCommandSpec{}, fmt.Errorf("invalid --cwd %q: path is not a directory", cwd)
		}
	}

	dashIdx := cmd.ArgsLenAtDash()
	if cmdFlag != "" {
		if strings.TrimSpace(cmdFlag) == "" {
			return waitCommandSpec{}, fmt.Errorf("command must not be empty")
		}
		return waitCommandSpec{Shell: true, Command: cmdFlag, Cwd: cwd}, nil
	}

	if dashIdx == 0 {
		if len(args) == 0 || strings.TrimSpace(args[0]) == "" {
			return waitCommandSpec{}, fmt.Errorf("command after '--' must not be empty")
		}
		argvCopy := make([]string, len(args))
		copy(argvCopy, args)
		return waitCommandSpec{Shell: false, Argv: argvCopy, Cwd: cwd}, nil
	}
	if dashIdx > 0 {
		return waitCommandSpec{}, fmt.Errorf("unexpected positional arguments before '--'; pass a single quoted command or place the full command after '--'")
	}

	if len(args) == 1 {
		if strings.TrimSpace(args[0]) == "" {
			return waitCommandSpec{}, fmt.Errorf("command must not be empty")
		}
		return waitCommandSpec{Shell: true, Command: args[0], Cwd: cwd}, nil
	}

	joined := strings.Join(args, " ")
	return waitCommandSpec{}, fmt.Errorf("multiple positional arguments require '--' (e.g. buddy-ctl wait -- %s) or quoting as a single shell command (e.g. buddy-ctl wait %q)", joined, joined)
}

func newWaitCmd() *cobra.Command {
	var (
		cmdFlag       string
		poll          bool
		intervalSec   int
		timeoutSec    int
		debounceCount int
		cwd           string
		formatStr     string
		maxOutput     int
		notifyEnabled bool
	)

	cmd := &cobra.Command{
		Use:   "wait [command] [-- <bin> [args...]]",
		Short: "Wait for an external CLI command or readiness check to finish",
		Long: `Wait for an external shell command or executable to finish, once or on a polling interval.
Captures bounded stdout/stderr tails, stops the full process group on timeout or cancel,
and prints structured JSON or brief text output with optional desktop notifications.`,
		Example: `  # Wait for a blocking CI command (one-shot)
  buddy-ctl wait "gh run watch $(gh run list --commit HEAD --limit 1 --json databaseId --jq '.[0].databaseId')"

  # Poll an API health check every 5 seconds until it succeeds
  buddy-ctl wait --poll --interval 5 --timeout 120 "curl -sf http://localhost:8080/health"

  # Run an executable directly without a shell
  buddy-ctl wait --timeout 300 -- gh run watch 123456789 --exit-status`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = false

			spec, err := parseWaitSpec(cmd, args, cmdFlag, cwd)
			if err != nil {
				return err
			}

			format := strings.ToLower(strings.TrimSpace(formatStr))
			if format == "" {
				format = "json"
			}
			if format != "json" && format != "brief" {
				return fmt.Errorf("invalid --format %q: expected json or brief", formatStr)
			}
			if maxOutput < 0 {
				return fmt.Errorf("invalid --max-output %d: must be >= 0", maxOutput)
			}
			if intervalSec < 0 {
				return fmt.Errorf("invalid --interval %d: must be >= 0", intervalSec)
			}
			if debounceCount < 1 {
				return fmt.Errorf("invalid --debounce %d: must be >= 1", debounceCount)
			}
			if timeoutSec <= 0 {
				timeoutSec = defaultWaitTimeoutSec
			}

			effectivePoll := poll || cmd.Flags().Changed("interval") || cmd.Flags().Changed("debounce")

			cfg, err := config.LoadConfig()
			if err != nil {
				cfg = config.DefaultConfig()
			}
			effectiveNotify := cfg.DesktopNotificationsEnabled()
			if cmd.Flags().Changed("notify") {
				effectiveNotify = notifyEnabled
			}

			cmd.SilenceUsage = true

			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			sigCtx, stop := signal.NotifyContext(baseCtx, os.Interrupt, syscall.SIGTERM)
			defer stop()

			runner := &waitRunner{
				cmd:           cmd,
				spec:          spec,
				poll:          effectivePoll,
				interval:      time.Duration(intervalSec) * time.Second,
				timeout:       time.Duration(timeoutSec) * time.Second,
				debounceCount: debounceCount,
				maxOutput:     maxOutput,
				format:        format,
				notifyEnabled: effectiveNotify,
				notifySound:   cfg.NotificationSound(),
				runner:        waitCommandRunnerFn,
			}
			return runner.run(sigCtx)
		},
	}

	cmd.Flags().StringVarP(&cmdFlag, "cmd", "c", "", "Shell command string to run (alternative to positional argument)")
	cmd.Flags().BoolVar(&poll, "poll", false, "Poll mode: repeat command until exit 0 or timeout")
	cmd.Flags().IntVarP(&intervalSec, "interval", "i", defaultWaitIntervalSec, "Polling interval in seconds (implies --poll when set)")
	cmd.Flags().IntVarP(&timeoutSec, "timeout", "t", defaultWaitTimeoutSec, "Overall timeout in seconds")
	cmd.Flags().IntVar(&debounceCount, "debounce", defaultWaitDebounce, "Consecutive exit-0 polls required in poll mode (implies --poll when set)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "Working directory for the command")
	cmd.Flags().StringVarP(&formatStr, "format", "f", "json", "Output format: json, brief")
	cmd.Flags().IntVar(&maxOutput, "max-output", defaultWaitMaxOutput, "Maximum bytes of stdout and stderr tail to retain per stream")
	cmd.Flags().BoolVar(&notifyEnabled, "notify", false, "Send desktop notification on completion (defaults to config notifications.desktop_enabled)")

	return cmd
}
