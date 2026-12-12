package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/tortoise10h/buddy/internal/config"
	"github.com/tortoise10h/buddy/internal/engine"
	"github.com/tortoise10h/buddy/internal/setup"
)

var (
	configTuiIsTTY = func() bool {
		return isTerminal(os.Stdin) && isTerminal(os.Stdout)
	}
	configTuiRunFn = setup.Run
)

// ConfigKeyInfo describes one supported dotted configuration key in ~/.buddy/config.json.
type ConfigKeyInfo struct {
	Key         string `json:"key"`
	Type        string `json:"type"`
	Current     any    `json:"current,omitempty"`
	Default     any    `json:"default,omitempty"`
	Description string `json:"description"`
}

func newConfigCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect or update Buddy configuration (~/.buddy/config.json)",
		Long: `Inspect, discover, or update Buddy configuration stored in ~/.buddy/config.json.

Running 'buddy-ctl config' with no subcommand displays the full configuration as JSON.
Use 'buddy-ctl config tui' for an interactive settings wizard, 'buddy-ctl config keys'
to list supported dotted keys, or 'buddy-ctl config agents' for an engine-aware shortcut
to inspect or switch orchestrator and worker agents.`,
		Example: `  # Launch interactive settings TUI (engines & agents)
  buddy-ctl config tui
  buddy-ctl config tui --only agents

  # Show full configuration
  buddy-ctl config show

  # Discover supported keys with types and current values
  buddy-ctl config keys

  # Inspect or switch orchestrator/worker agents for the active terminal engine
  buddy-ctl config agents
  buddy-ctl config agents --worker agy
  buddy-ctl config agents --orchestrator opencode --worker agy

  # Get or set a specific dotted key
  buddy-ctl config get engines.rex.worker_agent
  buddy-ctl config set engines.rex.worker_agent agy
  buddy-ctl config set notifications.desktop_enabled true`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigShow(cmd.OutOrStdout())
		},
	}

	cmd.AddCommand(&cobra.Command{
		Use:   "show",
		Short: "Show full configuration as JSON",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runConfigShow(cmd.OutOrStdout())
		},
	})

	cmd.AddCommand(newConfigKeysCmd())
	cmd.AddCommand(newConfigAgentsCmd())
	cmd.AddCommand(newConfigTuiCmd())

	cmd.AddCommand(&cobra.Command{
		Use:   "get <key>",
		Short: "Get configuration value for a dotted key",
		Example: `  buddy-ctl config get default_engine
  buddy-ctl config get engines.rex.worker_agent
  buddy-ctl config get notifications.desktop_enabled`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadConfig()
			if err != nil {
				return err
			}
			val, err := cfg.GetPath(args[0])
			if err != nil {
				return err
			}
			resp := map[string]any{
				"key":   args[0],
				"value": val,
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	})

	cmd.AddCommand(&cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a dotted configuration key to a value",
		Long: `Set a dot-separated key in ~/.buddy/config.json and save it atomically.

Values are automatically parsed as booleans (true/false), integers, or JSON
(such as arrays like '["agy","--model","flash"]'); otherwise stored as strings.

Run 'buddy-ctl config keys' to list all supported dotted keys, or use
'buddy-ctl config agents' to switch orchestrator/worker agents without memorizing paths.`,
		Example: `  # Switch orchestrator or worker agent on a terminal engine
  buddy-ctl config set engines.rex.orchestrator_agent agy
  buddy-ctl config set engines.rex.worker_agent opencode
  buddy-ctl config set engines.herdr.worker_agent pi

  # Configure provider and model for T3 or OpenCode engines
  buddy-ctl config set engines.t3.provider anthropic
  buddy-ctl config set engines.t3.model claude-sonnet-4
  buddy-ctl config set engines.opencode.provider anthropic
  buddy-ctl config set engines.opencode.model claude-sonnet-4

  # Change default engine, desktop notifications, or worktree mode
  buddy-ctl config set default_engine herdr
  buddy-ctl config set notifications.desktop_enabled true
  buddy-ctl config set worktree.mode auto
  buddy-ctl config set update.check true

  # Pin a default model on an agent harness command (JSON array)
  buddy-ctl config set agents.agy.command '["agy","--model","gemini-3-flash"]'`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadConfig()
			if err != nil {
				return err
			}
			key := args[0]
			rawVal := args[1]

			var parsedVal any = rawVal
			if strings.EqualFold(rawVal, "true") {
				parsedVal = true
			} else if strings.EqualFold(rawVal, "false") {
				parsedVal = false
			} else if intVal, err := strconv.Atoi(rawVal); err == nil {
				parsedVal = intVal
			} else {
				var jsonVal any
				if err := json.Unmarshal([]byte(rawVal), &jsonVal); err == nil {
					parsedVal = jsonVal
				}
			}

			if err := cfg.SetPath(key, parsedVal); err != nil {
				return err
			}

			resp := map[string]any{
				"status": "ok",
				"key":    key,
				"value":  parsedVal,
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	})

	return cmd
}

func newConfigKeysCmd() *cobra.Command {
	var (
		flagEngine string
		jsonOutput bool
		formatStr  string
	)

	cmd := &cobra.Command{
		Use:   "keys",
		Short: "List supported configuration keys, types, and current values",
		Long: `List supported dot-separated keys for ~/.buddy/config.json along with their
value types, current values, defaults, and descriptions.

Engine-specific keys default to the active execution engine (or pass --engine to inspect another).`,
		Example: `  buddy-ctl config keys
  buddy-ctl config keys --engine herdr
  buddy-ctl config keys --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadConfig()
			if err != nil {
				return err
			}

			if flagEngine != "" {
				if err := validateKnownEngine(flagEngine); err != nil {
					return err
				}
			}

			resEngine := engine.ResolveEngine(flagEngine, os.Getenv, cfg)
			targetEngine := resEngine.EngineName
			keys := buildConfigKeyCatalog(cfg, targetEngine)

			format := strings.ToLower(strings.TrimSpace(formatStr))
			if jsonOutput {
				format = "json"
			}
			if format == "" {
				format = "table"
			}

			out := cmd.OutOrStdout()
			switch format {
			case "json":
				resp := map[string]any{
					"engine": targetEngine,
					"keys":   keys,
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)

			case "table":
				fmt.Fprintf(out, "Active engine: %s (use --engine <name> to inspect another engine)\n\n", targetEngine)
				tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
				fmt.Fprintln(tw, "KEY\tTYPE\tCURRENT\tDESCRIPTION")
				fmt.Fprintln(tw, "---\t----\t-------\t-----------")
				for _, k := range keys {
					fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Key, k.Type, formatConfigValue(k.Current), k.Description)
				}
				return tw.Flush()

			default:
				return fmt.Errorf("invalid --format %q: expected table or json", formatStr)
			}
		},
	}

	cmd.Flags().StringVar(&flagEngine, "engine", "", "Target engine for engine-specific keys (rex, herdr, wezterm, t3, opencode)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output keys as JSON")
	cmd.Flags().StringVarP(&formatStr, "format", "f", "table", "Output format: table, json")

	return cmd
}

func newConfigAgentsCmd() *cobra.Command {
	var (
		flagOrchestrator string
		flagWorker       string
		flagEngine       string
		allEngines       bool
	)

	cmd := &cobra.Command{
		Use:   "agents",
		Short: "Inspect or update orchestrator and worker agents for the active terminal engine",
		Long: `Inspect or update orchestrator_agent and worker_agent without memorizing dotted config paths.

With no flags, displays the resolved engine and current orchestrator/worker agent settings.
With --orchestrator and/or --worker, updates the active terminal engine (or --engine / --all-engines).`,
		Example: `  # Inspect current orchestrator and worker agents
  buddy-ctl config agents

  # Switch worker agent on the active terminal engine
  buddy-ctl config agents --worker agy

  # Switch both orchestrator and worker on a specific engine
  buddy-ctl config agents --engine herdr --orchestrator opencode --worker agy

  # Update all terminal engines (rex, herdr, wezterm) at once
  buddy-ctl config agents --all-engines --orchestrator agy --worker pi`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.LoadConfig()
			if err != nil {
				return err
			}

			orch := strings.TrimSpace(flagOrchestrator)
			worker := strings.TrimSpace(flagWorker)
			engFlag := strings.ToLower(strings.TrimSpace(flagEngine))

			if engFlag != "" {
				if err := validateKnownEngine(engFlag); err != nil {
					return err
				}
			}

			out := cmd.OutOrStdout()
			resEngine := engine.ResolveEngine(engFlag, os.Getenv, cfg)
			targetEngine := resEngine.EngineName

			// Read-only inspect mode
			if orch == "" && worker == "" {
				termEngines := make(map[string]map[string]string, 3)
				for _, name := range []string{"rex", "herdr", "wezterm"} {
					termEngines[name] = map[string]string{
						"orchestrator_agent": cfg.GetEffectiveOrchestratorAgent(name),
						"worker_agent":       cfg.GetEffectiveWorkerAgent(name),
					}
				}
				agentNames := make([]string, 0, len(cfg.Agents))
				for name := range cfg.Agents {
					agentNames = append(agentNames, name)
				}
				sort.Strings(agentNames)

				resp := map[string]any{
					"engine":             targetEngine,
					"engine_source":      resEngine.Source,
					"orchestrator_agent": cfg.GetEffectiveOrchestratorAgent(targetEngine),
					"worker_agent":       cfg.GetEffectiveWorkerAgent(targetEngine),
					"terminal_engines":   termEngines,
					"configured_agents":  agentNames,
				}
				if config.IsNonTerminalEngine(targetEngine) {
					resp["note"] = fmt.Sprintf("%s is a non-terminal engine; configure its model via engines.%s.provider and engines.%s.model, or pass --engine rex|herdr|wezterm", targetEngine, targetEngine, targetEngine)
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}

			// Mutate mode: --all-engines updates all terminal engines at once
			if allEngines {
				cfg.SetTerminalAgents(orch, worker)
				if err := config.SaveConfig(cfg); err != nil {
					return err
				}
				resp := map[string]any{
					"status":             "ok",
					"engines":            []string{"rex", "herdr", "wezterm"},
					"orchestrator_agent": cfg.GetEffectiveOrchestratorAgent("rex"),
					"worker_agent":       cfg.GetEffectiveWorkerAgent("rex"),
				}
				enc := json.NewEncoder(out)
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}

			// Mutate mode: target a single terminal engine
			if config.IsNonTerminalEngine(targetEngine) {
				return fmt.Errorf("engine %q is a non-terminal engine and does not use orchestrator_agent/worker_agent; pass --engine rex|herdr|wezterm or --all-engines to update terminal engines, or use 'buddy-ctl config set engines.%s.model <model>'", targetEngine, targetEngine)
			}

			if cfg.Engines == nil {
				cfg.Engines = make(map[string]config.EngineConfig)
			}
			ec := cfg.Engines[targetEngine]
			if ec.SessionName == "" {
				ec.SessionName = "Buddy"
			}
			if ec.CaptureLines <= 0 {
				ec.CaptureLines = 120
			}
			if orch != "" {
				ec.OrchestratorAgent = orch
			}
			if worker != "" {
				ec.WorkerAgent = worker
			}
			cfg.Engines[targetEngine] = ec

			if err := config.SaveConfig(cfg); err != nil {
				return err
			}

			resp := map[string]any{
				"status":             "ok",
				"engine":             targetEngine,
				"orchestrator_agent": cfg.GetEffectiveOrchestratorAgent(targetEngine),
				"worker_agent":       cfg.GetEffectiveWorkerAgent(targetEngine),
			}
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(resp)
		},
	}

	cmd.Flags().StringVar(&flagOrchestrator, "orchestrator", "", "Set orchestrator agent harness (e.g. agy, opencode, pi, claude, codex)")
	cmd.Flags().StringVar(&flagWorker, "worker", "", "Set worker agent harness (e.g. agy, opencode, pi, claude, codex)")
	cmd.Flags().StringVar(&flagEngine, "engine", "", "Target terminal engine (rex, herdr, wezterm); defaults to active engine")
	cmd.Flags().BoolVar(&allEngines, "all-engines", false, "Apply agent changes to all terminal engines (rex, herdr, wezterm)")

	return cmd
}

func validateKnownEngine(name string) error {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "rex", "herdr", "wezterm", "t3", "opencode":
		return nil
	default:
		return fmt.Errorf("unknown engine %q: expected one of rex, herdr, wezterm, t3, opencode", name)
	}
}

func buildConfigKeyCatalog(cfg *config.Config, activeEngine string) []ConfigKeyInfo {
	defaults := config.DefaultConfig()
	getCur := func(path string) any {
		v, err := cfg.GetPath(path)
		if err != nil {
			return nil
		}
		return v
	}
	getDef := func(path string) any {
		v, err := defaults.GetPath(path)
		if err != nil {
			return nil
		}
		return v
	}

	var keys []ConfigKeyInfo
	add := func(key, typ, desc string) {
		keys = append(keys, ConfigKeyInfo{
			Key:         key,
			Type:        typ,
			Current:     getCur(key),
			Default:     getDef(key),
			Description: desc,
		})
	}

	// Core settings
	add("default_engine", "string", "Fallback execution engine (rex, herdr, opencode, t3, wezterm)")
	add("projects_roots", "[]string", "Directories scanned for project repositories")
	add("use_worktree_by_default", "bool", "Legacy worktree default toggle (prefer worktree.mode)")
	add("worktree.mode", "string", "Git worktree routing mode (auto, always, never)")
	add("worktree.root", "string", "Worktree base directory (empty defaults to ~/.buddy/worktree)")
	add("worktree.branch_prefix", "string", "Branch prefix for managed worktrees (default: buddy/)")
	add("worktree.default_base", "string", "Optional default base ref for new worktrees")
	add("worktree.port_base", "int", "Starting port for worktree dev-server allocation")
	add("worktree.port_step", "int", "Port increment between worktree allocations")
	add("worktree.apfs_clone", "bool", "Use APFS copy-on-write clones when seeding worktree dependencies")
	add("worktree.auto_setup", "bool", "Automatically run worktree setup commands")
	add("update.check", "bool", "Check for newer Buddy releases on startup")

	// Engine-specific settings for active engine first
	addTerminalEngineKeys := func(eng string) {
		add("engines."+eng+".orchestrator_agent", "string", fmt.Sprintf("Orchestrator agent harness for %s", eng))
		add("engines."+eng+".worker_agent", "string", fmt.Sprintf("Default worker agent harness for %s", eng))
		add("engines."+eng+".session_name", "string", fmt.Sprintf("Multiplexer session name for %s", eng))
		add("engines."+eng+".capture_lines", "int", fmt.Sprintf("Default scrollback capture line count for %s", eng))
	}
	addT3Keys := func() {
		add("engines.t3.provider", "string", "Default provider for T3 worker threads (e.g. anthropic)")
		add("engines.t3.model", "string", "Default model ID for T3 worker threads")
		add("engines.t3.models", "[]string", "Optional static model list for T3")
	}
	addOpenCodeKeys := func() {
		add("engines.opencode.provider", "string", "Default provider for OpenCode worker threads")
		add("engines.opencode.model", "string", "Default model ID for OpenCode worker threads")
		add("engines.opencode.default_agent", "string", "Default OpenCode agent mode (e.g. build, plan)")
		add("engines.opencode.server_url", "string", "Optional custom OpenCode server URL override")
		add("engines.opencode.auto_start_service", "bool", "Auto-start 'opencode serve' if unreachable")
		add("engines.opencode.focus_desktop", "bool", "Focus OpenCode Desktop on 'buddy-ctl focus'")
	}

	switch activeEngine {
	case "t3":
		addT3Keys()
		addTerminalEngineKeys("rex")
		addOpenCodeKeys()
	case "opencode":
		addOpenCodeKeys()
		addTerminalEngineKeys("rex")
		addT3Keys()
	default:
		if activeEngine == "" {
			activeEngine = "rex"
		}
		addTerminalEngineKeys(activeEngine)
		addT3Keys()
		addOpenCodeKeys()
	}

	// Notifications
	add("notifications.desktop_enabled", "bool", "Enable macOS desktop notifications")
	add("notifications.sound", "string", "Notification sound name (empty string to silence)")
	add("notifications.auto_watchdog", "bool", "Automatically arm background watchdog monitoring")
	add("notifications.watchdog_mode", "string", "Default watchdog scope mode")
	add("notifications.poll_interval_seconds", "int", "Watchdog poll interval in seconds")
	add("notifications.watchdog_timeout_seconds", "int", "Watchdog timeout in seconds")

	// Agent harness templates
	agentNames := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		agentNames = append(agentNames, name)
	}
	sort.Strings(agentNames)
	agentList := strings.Join(agentNames, ", ")
	if agentList == "" {
		agentList = "agy, claude, codex, opencode, pi"
	}
	keys = append(keys,
		ConfigKeyInfo{
			Key:         "agents.<agent>.command",
			Type:        "[]string",
			Description: fmt.Sprintf("Base CLI argv to launch agent (configured: %s)", agentList),
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.model_args",
			Type:        "[]string",
			Description: "Flag template appended when --model is passed (e.g. [\"--model\",\"{{model}}\"])",
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.model_command",
			Type:        "[]string",
			Description: "Full command override when --model is passed",
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.models_cmd",
			Type:        "[]string",
			Description: "Command run by 'buddy-ctl models' to discover models",
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.models",
			Type:        "[]string",
			Description: "Optional static model list fallback for 'buddy-ctl models'",
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.submit_delay_ms",
			Type:        "int",
			Description: "Delay in ms before sending submit key after prompt injection",
		},
		ConfigKeyInfo{
			Key:         "agents.<agent>.submit_key",
			Type:        "string",
			Description: "Key sent to submit prompts (default: enter)",
		},
	)

	return keys
}

func formatConfigValue(v any) string {
	if v == nil {
		return "-"
	}
	switch val := v.(type) {
	case string:
		if val == "" {
			return `""`
		}
		return val
	case bool:
		return strconv.FormatBool(val)
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprintf("%v", val)
		}
		return string(b)
	}
}

func runConfigShow(w io.Writer) error {
	cfg, err := config.LoadConfig()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(cfg)
}

func newConfigTuiCmd() *cobra.Command {
	var (
		only       []string
		accessible bool
	)

	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Launch interactive TUI to update Buddy settings",
		Long: `Launch the interactive configuration TUI scoped to Buddy settings (default: engines and agents)
without re-provisioning agent skills, hooks, or managed assets.

Use --only to narrow or expand sections (for example: --only agents, or --only projects,engines,agents).
Requires an interactive terminal (TTY).`,
		Example: `  # Configure engines and agents interactively
  buddy-ctl config tui

  # Configure only orchestrator and worker agents
  buddy-ctl config tui --only agents

  # Configure project roots, engines, and agents
  buddy-ctl config tui --only projects,engines,agents`,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true

			if !configTuiIsTTY() {
				return fmt.Errorf("buddy-ctl config tui requires an interactive terminal (stdin/stdout is not a TTY); use 'buddy-ctl config keys', 'buddy-ctl config agents', or 'buddy-ctl config set <key> <value>' instead")
			}

			effectiveOnly := only
			if len(effectiveOnly) == 0 {
				effectiveOnly = []string{"engines", "agents"}
			}

			wantSkills := hasConfigTuiSection(effectiveOnly, "skills")
			wantAssets := hasConfigTuiSection(effectiveOnly, "assets")

			baseCtx := cmd.Context()
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			ctx, stop := signal.NotifyContext(baseCtx, os.Interrupt, syscall.SIGTERM)
			defer stop()

			effectiveAccessible := accessible ||
				os.Getenv("ACCESSIBLE") == "1" ||
				strings.EqualFold(os.Getenv("ACCESSIBLE"), "true") ||
				os.Getenv("TERM") == "dumb"

			res, err := configTuiRunFn(ctx, setup.Options{
				Version:    Version,
				Only:       effectiveOnly,
				SkipSkills: !wantSkills,
				SkipHooks:  !wantAssets,
				Out:        cmd.OutOrStdout(),
				Prompter:   setup.NewHuhPrompter(os.Stdin, cmd.OutOrStdout(), effectiveAccessible),
			})
			if err != nil {
				if errors.Is(err, setup.ErrAborted) {
					fmt.Fprintln(cmd.ErrOrStderr(), "\nℹ Configuration cancelled — no changes were made.")
					return nil
				}
				return err
			}

			printConfigTuiSummary(cmd.OutOrStdout(), res)
			return nil
		},
	}

	cmd.Flags().StringSliceVar(&only, "only", nil, "Sections to configure: projects, engines, agents (default: engines,agents)")
	cmd.Flags().BoolVar(&accessible, "accessible", false, "Enable screen-reader / plain-text accessible prompt mode")

	return cmd
}

func hasConfigTuiSection(sections []string, target string) bool {
	for _, raw := range sections {
		for _, part := range strings.Split(raw, ",") {
			if strings.EqualFold(strings.TrimSpace(part), target) {
				return true
			}
		}
	}
	return false
}

func printConfigTuiSummary(w io.Writer, res *setup.Result) {
	if res == nil {
		return
	}
	home, _ := os.UserHomeDir()
	configPathDisplay := setup.FormatHomePath(res.ConfigPath, home)
	if configPathDisplay == "" {
		configPathDisplay = "~/.buddy/config.json"
	}

	fmt.Fprintln(w, "✔ Buddy configuration updated!")
	if len(res.SelectedEngines) > 0 {
		fmt.Fprintf(w, "  • Platforms:          %s (default: %s)\n", strings.Join(res.SelectedEngines, ", "), res.DefaultEngine)
	} else if res.DefaultEngine != "" {
		fmt.Fprintf(w, "  • Default engine:     %s\n", res.DefaultEngine)
	}
	if res.OrchestratorAgent != "" {
		fmt.Fprintf(w, "  • Orchestrator agent: %s\n", res.OrchestratorAgent)
	}
	if res.WorkerAgent != "" {
		fmt.Fprintf(w, "  • Worker agent:       %s\n", res.WorkerAgent)
	}
	if res.T3Provider != "" && res.T3Model != "" {
		fmt.Fprintf(w, "  • T3 worker model:    %s/%s\n", res.T3Provider, res.T3Model)
	}
	if res.OpenCodeModel != "" {
		fmt.Fprintf(w, "  • OpenCode model:     %s\n", res.OpenCodeModel)
	}
	fmt.Fprintf(w, "  • Config file:        %s\n", configPathDisplay)
}
