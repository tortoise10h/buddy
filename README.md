<div align="center">
  <img src="assets/icon.png" alt="Buddy icon" width="120" height="120" />
  <h1>Buddy</h1>
  <p>
    Single-session, multi-engine AI orchestrator and CLI for managing concurrent project sessions, feature tabs, and coding agent threads across terminal multiplexers and desktop/CLI coding engines—without cognitive overload or context drift.
  </p>
</div>

---

## Why Buddy?

Working with AI coding agents across multiple repositories quickly turns into tab chaos:

- **Constant context-switching**: You bounce between dozens of terminal tabs or desktop threads just to remember what each agent is working on.
- **Silent blockers**: A worker sits idle waiting for a one-line answer while you are busy in another project.
- **Scattered state**: Manually tracking which branch, tab, or session belongs to which task drains focus and breaks flow.

**Buddy flips the model.** Instead of babysitting every session yourself, you talk to **one** central orchestrator session: **Buddy**. Buddy dispatches tasks to isolated workers, tracks progress across every project, watches for questions or failures in the background, and brings only what needs your attention back to you. Every worker still runs as a real tab or thread—so you can **zoom into any session directly** whenever you want to inspect output, pair-program, or test a demo.

### Everyday Scenarios

- **Dispatch work across repos**: *"Hey Buddy, add inline comment shortcuts to `docnotate` and fix the timeout bug in `daily-catch`."* -> Buddy resolves each repo, spins up dedicated worker tabs/threads, verifies prompt pickup, and monitors them in the background.
- **Check progress & unblock workers**: *"How's `docnotate` going?"* -> Buddy reads live status in milliseconds, surfaces any clarifying questions from the worker, and relays your answer right back.
- **Review & demo finished work**: *"Show me a demo of `docnotate`."* -> Buddy opens a side-by-side dev server pane next to the worker (or focuses the active session) so you can inspect the result immediately.
- **Work outside Buddy anytime**: Open a manual tab, answer a worker directly, or start a session on your own—Buddy reconciles with live panes/threads and can adopt manual sessions on demand.

---
## Quick look (How I use)

[How I use Buddy in Rex terminal](https://drive.google.com/file/d/1rP3pNhMPHMfzvOCh1RUjGRIASAqDohHK/view?usp=sharing)

[How I use Buddy in Herdr terminal](https://drive.google.com/file/d/1fx8or_NgyNHgeMO0Z038uiumlIm7V0b0/view?usp=sharing)

[How I use Buddy in Opencode desktop](https://drive.google.com/file/d/1tio1zCzXfbu9Mqui4w_mXBFyb_izXNfY/view?usp=sharing)
> [!note]
> Skipped the waiting for models parts

## Features

### Supported Engines

Buddy routes execution through pluggable engines, each with its own isolated state cache (`~/.buddy/state/<engine>.json`):

| Engine | Type | Highlights | Docs |
| :--- | :--- | :--- | :--- |
| **`rex`** | Terminal multiplexer *(default)* | Manages Rex sessions, task tabs, side-by-side dev demo panes, and live TUI probing. | — |
| **`herdr`** | Headless terminal engine (`hc`) | Manages `herdr-core` (`hc`) terminals via `--outlive-parent`, native OSC 7501 status, live capture, and task lifecycle (`focus` / dev splits unsupported). | — |
| **`opencode`** | Desktop / HTTP-SSE server | Connects directly to OpenCode's shared local background server (`opencode serve --service`) so dispatched sessions appear live in OpenCode Desktop. | [OpenCode Desktop Guide](docs/opencode-desktop.md) |
| **`t3`** | CLI thread engine | Drives the local `t3` CLI to register projects, start/message threads, and monitor thread status. | — |

### Standout Features

| Feature | What It Does |
| :--- | :--- |
| **Single Control Tower (`~/.buddy/`)** | Keeps orchestrator instructions isolated from your repos—Buddy coordinates work and never edits project files directly. |
| **Adaptive Engine Detection** | Automatically detects your active host environment (`rex`, `herdr`, `opencode`, `t3`) or falls back to your configured default engine. |
| **O(1) Local State Cache & Audit Log** | Tracks active projects, tabs, and threads per engine for sub-50ms status checks, and archives cleaned tasks to `~/.buddy/history/tasks.jsonl`. |
| **Zero-Bloat Context Injection** | Injects live task status transiently on each turn via a `PreInvocation` hook and discards it afterward so chat history stays lean. |
| **Automatic Git Worktree Isolation** | Runs on the main repo when idle and clean (or with `--allow-dirty-main` / `worktree.dirty_ignore` when pending changes are unrelated to the task), and automatically isolates concurrent or conflicting tasks into `~/.buddy/worktree/<project>/<worktree>` (or engine-native worktrees in `t3`/`opencode`) with `.env` seeding, APFS clone acceleration, and port isolation. |
| **Confidence-Gated Tab Reuse** | Automatically reuses matching tabs, asks before duplicating ambiguous work, and creates fresh tabs for distinct tasks. |
| **Background Watchdog & Alerts** | Monitors active workers asynchronously in a subagent and alerts you when input is needed or work completes (optional macOS desktop notifications, off by default). |
| **Live Reconciliation & Tab Adoption** | Treats live panes/threads as the source of truth and lets Buddy adopt sessions you started manually outside Buddy. |
| **Flexible Agent & Model Routing** | Mix and match orchestrator vs. worker harnesses (`agy`, `opencode`, `pi`, `claude`, `codex`, `cursor`, `gemini`), discover models, and override `--model` per task. |
| **Multi-Repo Batching & Live Demos** | Dispatch tasks across multiple repositories in parallel (`batch`) and launch side-by-side dev servers (`demo`) or focus any session (`focus`). |
| **Interactive Setup & Self-Healing Doctor** | Guided TUI onboarding (`buddy-ctl setup`) and environment diagnostics with safe auto-repair (`buddy-ctl doctor --fix`). |

---

## Installation

Clone the repository and run the installer:

```sh
git clone https://github.com/tortoise10h/buddy.git
cd buddy
./install.sh          # Downloads pre-built binary (falls back to local Go build if needed)
./install.sh --build  # Or build locally from source with Go
```

`install.sh` installs `buddy` and `buddy-ctl` into `~/.local/bin/` and launches the interactive **`buddy-ctl setup`** wizard, which:

1. Scans your machine for installed engines, agent harnesses, and project directories.
2. Lets you pick your project roots, default engine, orchestrator/worker agents, and skill targets.
3. Provisions `~/.buddy/` (`config.json`, `AGENTS.md`, `.agents/hooks.json`, and state directories) and checks your `$PATH`.

### Maintenance & Headless Installs

```sh
buddy update                   # Upgrade buddy-ctl, buddy launcher, and managed assets
buddy update --check           # Check current vs. latest GitHub release without installing
./install.sh --build           # Rebuild locally from source and symlink repo templates/skills
buddy-ctl setup                # Re-run the interactive setup wizard anytime
buddy-ctl setup --only engines # Reconfigure a single section (projects, engines, agents, skills, assets)
buddy-ctl doctor               # Check PATH, ~/.buddy/, hooks, engines, and harnesses
buddy-ctl doctor --fix         # Automatically repair safe issues
```

Buddy checks GitHub Releases in the background when launching `buddy` (non-blocking, cached under `~/.buddy/cache/update-check.json`) and shows a short notice when a newer release is available. Disable startup checks anytime via `BUDDY_NO_UPDATE_CHECK=1` or `buddy-ctl config set update.check false`.

For automated or CI installs, run with `BUDDY_NONINTERACTIVE=1 ./install.sh` (or `buddy-ctl setup --yes`).

### Engine-Specific Setup Guides

- **OpenCode Desktop**: See [docs/opencode-desktop.md](docs/opencode-desktop.md) for shared background service verification, auto-detection details, and optional default model configuration.

---

## Quick Start

### Terminal Engines (`rex`, `herdr`)

Launch Buddy from any terminal tab—it automatically starts your configured orchestrator agent with working directory `~/.buddy/`:

```sh
buddy
```

*(Override the orchestrator harness on demand with `buddy opencode`, `buddy -a pi`, or pass flags through with `buddy -- --model pro`.)*

Then talk to Buddy in natural language:
- *"Dispatch a task on `myapp` to add dark mode toggle."*
- *"What's the status across my active tasks?"*
- *"Tell the `myapp` worker to use CSS variables, then show me a demo when it's ready."*

### OpenCode Desktop (`opencode`)

1. Open **OpenCode Desktop** and open **`~/.buddy`** as a project folder.
2. Start a new session and talk to Buddy just like above.
3. Buddy auto-detects OpenCode Desktop—dispatched worker sessions appear live in OpenCode Desktop so you can inspect or jump into them anytime.

See [docs/opencode-desktop.md](docs/opencode-desktop.md) for full details.

### T3 Code (`t3`)

1. Configure your default T3 provider and model during `buddy-ctl setup` (or via CLI):
   ```sh
   buddy-ctl config set engines.t3.provider <provider>
   buddy-ctl config set engines.t3.model <model>
   ```
2. Open `~/.buddy` in T3 Code (auto-detected), or dispatch directly from any terminal with `--engine t3`:
   ```sh
   buddy-ctl dispatch -p myapp --engine t3 -m "Investigate sync race condition"
   ```

### Checking or Switching Engines Anytime

```sh
buddy-ctl engine                    # See detected host and active engine
buddy-ctl status --engine opencode  # Target a specific engine for one command
BUDDY_ENGINE=rex buddy-ctl status   # Override via environment variable
```

---

## How Buddy Works

### High-Level Architecture

```mermaid
flowchart TD
    User["User"] --> Tower["Buddy Control Tower (~/.buddy/)"]

    subgraph Context["Control Tower Context"]
        Identity["Orchestrator Identity (AGENTS.md)"]
        Hook["Ephemeral Turn Hook (PreInvocation context-inject)"]
        Cache["Per-Engine State Cache & Task History"]
    end

    Tower --- Identity
    Tower --- Hook
    Tower --- Cache

    Tower --> CLI["buddy-ctl CLI & Engine Resolver"]
    CLI --> Engines["Execution Engines (Terminal Multiplexers / Desktop & CLI Engines)"]
    Engines --> W1["Worker Session: Project A (Feature Tab / Thread)"]
    Engines --> W2["Worker Session: Project B (Bugfix Tab / Thread)"]
    Engines --> W3["Worker Session: Project C (Manual / Adopted Session)"]
```

Buddy cleanly separates **orchestration** from **execution**:

1. **Isolated Control Tower (`~/.buddy/`)**: Buddy runs in its own home directory with an always-on orchestrator prompt (`AGENTS.md`). Because it lives outside your project repositories, worker agents never inherit Buddy's orchestrator rules.
2. **Ephemeral Turn Context**: Before every turn, a lightweight hook injects a compact snapshot of active projects and tasks, then discards it after the turn so long conversations don't accumulate stale status noise.
3. **Engine-Agnostic Controller (`buddy-ctl`)**: Buddy delegates all operational actions to the `buddy-ctl` Go CLI. An adaptive engine resolver picks the right execution engine (flag -> env var -> host auto-detection -> config default) and reads/writes that engine's isolated O(1) state cache.
4. **Real Worker Surfaces**: Each task runs as a genuine tab or thread inside your chosen engine, working directly in the target repository while Buddy stays lightweight and responsive.

### Execution Flow

To keep chat fast and prevent codebase exploration or long polling from bloating the main conversation, Buddy routes each turn across inline actions and isolated subagents:

```mermaid
flowchart TD
    Req["User Request"] --> Think["1. Inspect Live State & Triage"]

    Think --> Path{"What Does the Request Need?"}

    Path -- "Quick check, relay, focus, demo, or direct dispatch" --> Inline["Inline Fast Path (<50ms Cache)"]
    Path -- "Repo research or multi-tab disambiguation" --> Scout["Spawn Buddy Scout Subagent"]
    Path -- "Crash or test-failure deep dive" --> Diag["Spawn Buddy Diagnostician Subagent"]

    Inline --> Triage{"Match Existing Tab?"}
    Scout --> ScoutOut{"Scout Result"}

    Triage -- "Clear match" --> Send["Reuse Worker (buddy-ctl send)"]
    Triage -- "Ambiguous match" --> Ask["Stop & Ask User"]
    Triage -- "Distinct topic" --> Dispatch["Dispatch New Worker (buddy-ctl dispatch)"]

    ScoutOut -- "Ambiguous" --> Ask
    ScoutOut -- "Brief ready & dispatched/reused" --> Watch

    Send --> Watch["Arm Background Buddy Watchdog Subagent"]
    Dispatch --> Watch

    Watch -. "Question / Done / Error" .-> Notify["Wake Buddy & Notify User"]
```

- **Thinking & Triage**: On every message, Buddy reads the injected live state (syncing with live sessions if stale) and checks whether the request matches an existing task or needs repo context first.
- **Inline Fast Path**: Status checks, quick output captures, answering a worker (`send`), focusing/demoing a tab, and self-contained dispatches run immediately on the main thread. If a request looks related to an open task but is ambiguous, Buddy stops and asks before creating a duplicate.
- **Subagent Delegation**:
  - **Buddy Scout**: When a request requires reading project code or inspecting git history to write a solid prompt brief, Buddy spawns a Scout subagent so file contents never bloat the main chat, then dispatches once the brief is ready.
  - **Buddy Diagnostician**: Deep log/stack-trace analysis runs in an isolated subagent via `buddy-ctl diagnose`.
  - **Buddy Watchdog**: After any dispatch or resumed task, Buddy spawns a background Watchdog subagent running `buddy-ctl watch`. It monitors the smallest necessary scope (single task, single project, or all projects) and wakes Buddy the moment a worker asks a question, finishes, or hits an error.

### Orchestrator & Worker Roles

Buddy's configuration (`~/.buddy/config.json`) separates **who coordinates** from **who executes** and **where execution runs**:

- **Orchestrator**: The single agent session you talk to in `~/.buddy/`. Its job is high-level coordination—understanding your goals, triaging requests, relaying questions, and surfacing results. It never modifies project files directly.
- **Worker Agent & Engine Backend**: The isolated coding session that actually reads files, writes code, and runs tests inside a project directory.
  - On **terminal engines** (such as `rex` and `herdr`), you can independently configure the `orchestrator_agent` and `worker_agent` harnesses (for example, using `opencode` as your orchestrator while dispatching `agy` or `pi` workers), and override either the `--agent` or `--model` on any task.
  - On **desktop/API engines** (`opencode`, `t3`), the app or CLI itself hosts the session while Buddy configures the target provider, model, or agent mode for dispatched worker threads.

You can adjust these roles anytime interactively, via the engine-aware `config agents` shortcut, via direct dotted keys, or non-interactively with setup flags:

```sh
# Interactive TUI (scoped to settings without re-provisioning skills/hooks)
buddy-ctl config tui
buddy-ctl config tui --only agents

# Interactive full setup wizard (agents section only)
buddy-ctl setup --only agents

# Engine-aware shortcut (inspect or update active terminal engine)
buddy-ctl config agents
buddy-ctl config agents --orchestrator agy --worker agy
buddy-ctl config agents --engine herdr --worker pi

# Direct CLI keys (discover all supported keys with `buddy-ctl config keys`)
buddy-ctl config keys
buddy-ctl config set engines.rex.orchestrator_agent agy
buddy-ctl config set engines.rex.worker_agent agy

# Non-interactive setup flags
buddy-ctl setup --yes --only agents --orchestrator-agent agy --worker-agent agy
```

---

## CLI Reference (`buddy-ctl`)

While Buddy calls `buddy-ctl` automatically on your behalf, you can also run any command directly for scripting, debugging, or manual control. Run `buddy-ctl --help` or `buddy-ctl <command> --help` for full flag details.

### Setup, Diagnostics & Discovery

| Command | Description |
| :--- | :--- |
| `buddy-ctl setup` | Interactive onboarding wizard (`--only <section>`, `--upgrade`, `--yes`, `--dry-run`) |
| `buddy-ctl update` *(alias: `upgrade`)* | Check GitHub Releases and upgrade `buddy-ctl` and managed assets (`--check`, `--version`, `--dry-run`, `--skip-setup`, `--json`) |
| `buddy-ctl doctor` | Diagnose installation, config, hooks, engines, and harnesses (`--fix`, `--json`, `--strict`) |
| `buddy-ctl init` | Initialize `~/.buddy/` directory and default config/state |
| `buddy-ctl engine` *(alias: `host`)* | Show detected host environment and active engine resolution (`--engine`, `--json`) |
| `buddy-ctl projects` | List discovered repos (`--query`) or manage roots (`roots`, `add-root`, `remove-root`) |
| `buddy-ctl config` | Inspect or update `~/.buddy/config.json` (`tui`, `show`, `keys`, `agents`, `get <key>`, `set <key> <val>`) |
| `buddy-ctl models` | List available models for an engine or agent (`--agent`, `--engine`, `--query`, `--format`) |
| `buddy-ctl version` | Print CLI version, commit, and build date |

### Dispatch & Task Lifecycle

| Command | Description |
| :--- | :--- |
| `buddy-ctl dispatch` | Atomic dispatch with auto main-vs-worktree routing, spawn, prompt injection, and pickup check (`-p`, `-m`, `-t`, `--agent`, `--model`, `--engine`, `--worktree`, `--no-worktree`, `--allow-dirty-main`, `--base`, `--branch`, `--dry-run`, `--force`) |
| `buddy-ctl batch` | Dispatch multiple tasks across repos concurrently (`--json`, `--file`; supports per-item `worktree`, `allow_dirty_main`, `base`, `branch`) |
| `buddy-ctl task start` | Start a new worker tab/thread (`-p`, `-t`, `--prompt`, `--agent`, `--model`, `--engine`, `--worktree`, `--no-worktree`, `--allow-dirty-main`, `--base`, `--branch`, `--dry-run`) |
| `buddy-ctl task adopt` | Bring an out-of-band manual tab/session under Buddy tracking (`-p`, `-w`, `-t`, `--agent`) |
| `buddy-ctl task update` | Update tracked status or summary (`-p`, `-t`, `--status`, `--summary`) |
| `buddy-ctl task close` | Stop/close a worker tab or interrupt an active desktop session (`-p`, `-t`, `--remove-worktree`, `--delete-branch`) |
| `buddy-ctl task clean` | Remove closed tasks from active state, remove task worktrees by default, and append audit log (`-p`, `-t`, `--close`, `--keep-worktree`, `--delete-branch`, `--all-closed`, `--reason`) |
| `buddy-ctl task history` | View archived task audit history (`-p`, `--limit`) |
| `buddy-ctl worktree` | Inspect main-repo routing/dirty diffs and manage git worktrees (`check`, `list`, `setup`, `remove`, `prune`) |

### Inspection, Interaction & Monitoring

| Command | Description |
| :--- | :--- |
| `buddy-ctl status` | View tracked projects, tasks, and untracked tabs (`--sync`, `--no-sync`, `--format`, `-p`, `--engine`, `--all-engines`) |
| `buddy-ctl capture` | Read recent output/scrollback from a worker (`-p`, `-t`, `--lines`, `--raw`) |
| `buddy-ctl send` | Relay text or a keypress to an active worker (`-p`, `-t`, `--text`, `--key`) |
| `buddy-ctl focus` | Focus a worker tab or session (`-p`, `-t`) |
| `buddy-ctl demo` | Open a side-by-side dev server pane next to a worker (`-p`, `-t`, `--cmd`, `--focus-only`) |
| `buddy-ctl watch` | Poll task(s) until input, demo, completion, or error (`-p`, `-t`, `--all`, `--interval`, `--timeout`, `--notify`) |
| `buddy-ctl wait` | Wait for an external CLI command or readiness check once or on a poll interval (`--cmd`, `--poll`, `--interval`, `--timeout`, `--debounce`, `--cwd`, `--format`, `--max-output`, `--notify`) |
| `buddy-ctl diagnose` | Extract error snippets and failure context from worker output (`-p`, `-t`, `--lines`) |
| `buddy-ctl notify` | Send a macOS desktop notification when enabled in config or with `--force` (`--title`, `--message`, `--force`) |

### Common Examples

```sh
# Check status across all projects (or across every configured engine)
buddy-ctl status --format table
buddy-ctl status --sync --all-engines

# Dispatch a task (auto-routes to main if idle & clean, or to a worktree if busy/dirty)
buddy-ctl dispatch -p docnotate -m "Add keyboard shortcut to resolve inline comments"
buddy-ctl dispatch -p docnotate -t perf-fix -a pi -M gemini-4-neon-high -m "Profile render loop"
buddy-ctl dispatch -p docnotate -t billing --worktree --dry-run -m "Preview worktree plan"

# Inspect main-repo occupancy & pending diffs, or allow unrelated dirty files on idle main
buddy-ctl worktree check -p docnotate
buddy-ctl dispatch -p docnotate -t fix-nav --allow-dirty-main -m "Fix navbar layout (do not touch plans/roadmap.md)"

# Manage worktrees directly or clean up tasks (removes task worktrees by default; pass --keep-worktree to preserve)
buddy-ctl worktree list -p docnotate --format table
buddy-ctl task clean -p docnotate -t perf-fix --close --reason "merged"

# Inspect output, answer a worker, or open a live demo
buddy-ctl capture -p docnotate -t perf-fix
buddy-ctl send -p docnotate -t perf-fix --text "Use requestAnimationFrame batching"
buddy-ctl demo -p docnotate -t perf-fix --cmd "npm run dev"

# Watch active work, adopt a manual tab, or clean up finished tasks
buddy-ctl watch --all --interval 5 --timeout 600
buddy-ctl task adopt -p docnotate -w manual-refactor
buddy-ctl task clean --all-closed --reason "merged"

# Wait for an external CI run or poll an endpoint until ready
buddy-ctl wait "gh run watch $(gh run list --commit HEAD --limit 1 --json databaseId --jq '.[0].databaseId')"
buddy-ctl wait --poll --interval 5 --timeout 120 "curl -sf http://localhost:8080/health"

# Optional: opt in to macOS desktop notifications (off by default)
buddy-ctl config set notifications.desktop_enabled true
```

---

## Documentation & Reference

- [OpenCode Desktop Integration Guide](docs/opencode-desktop.md)
- [Buddy Orchestrator Skill](skills/buddy/SKILL.md)
- [Buddy Config Management Skill](skills/buddy-config/SKILL.md)
- [Control Tower System Prompt Template](templates/orchestrator-AGENTS.md)
- [Worktree Setup Manifest Template (`.wt/setup.toml`)](templates/wt-setup.toml)

---

## License

Buddy is licensed under the MIT License; see the [LICENSE](LICENSE) file for details.

