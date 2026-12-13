---
name: buddy-config
description: Inspect and update Buddy's own configuration (~/.buddy/config.json). Use this skill whenever the user asks to change, check, or tune Buddy settings — including switching orchestrator or worker agents (e.g. from opencode to agy or pi), changing default models or providers, switching the default execution engine (rex, herdr, opencode, t3), toggling desktop notifications or worktree defaults, managing project roots, or discovering valid config keys.
---

# Buddy Configuration Management

Use this skill to inspect and update Buddy's configuration in `~/.buddy/config.json` quickly and safely via `buddy-ctl`.

> [!IMPORTANT]
> Always prefer `buddy-ctl config` or `buddy-ctl setup` over hand-editing `~/.buddy/config.json` so changes are validated and saved atomically.

---

## 1. Inspect Current Configuration & Active Engine

Before changing settings, check the active engine and current values:

```sh
# See detected host and active execution engine
buddy-ctl engine

# Show the full ~/.buddy/config.json
buddy-ctl config show

# List all supported config keys with types, current values, and descriptions
buddy-ctl config keys
buddy-ctl config keys --json

# Inspect orchestrator and worker agents for the active engine
buddy-ctl config agents

# Read a specific dotted key
buddy-ctl config get default_engine
buddy-ctl config get engines.rex.worker_agent
```

---

## 2. Discover Available Models & Agents

When the user asks for a specific model (for example, *"change worker agent from opencode to agy hydrogen"*), always look up the exact model ID first:

```sh
# List models for a specific agent harness (with optional search query)
buddy-ctl models -a agy -q hydrogen
buddy-ctl models -a pi -q sonnet
buddy-ctl models -a opencode -q claude

# List models for an engine (e.g. t3 or opencode)
buddy-ctl models --engine t3
buddy-ctl models --engine opencode -q gemini
```

---

## 3. Common Configuration Tasks

### A. Change Orchestrator or Worker Agent (Terminal Engines: `rex`, `herdr`, `wezterm`)

Use the engine-aware shortcut `buddy-ctl config agents` (automatically targets the active terminal engine, or specify `--engine` / `--all-engines`):

```sh
# Switch worker agent on the active terminal engine
buddy-ctl config agents --worker agy

# Switch orchestrator agent on the active terminal engine
buddy-ctl config agents --orchestrator opencode

# Switch both at once on a specific engine
buddy-ctl config agents --engine rex --orchestrator agy --worker pi

# Apply to all terminal engines (rex, herdr, wezterm) at once
buddy-ctl config agents --all-engines --orchestrator agy --worker agy
```

Or set individual dotted keys directly:

```sh
buddy-ctl config set engines.rex.orchestrator_agent agy
buddy-ctl config set engines.rex.worker_agent agy
buddy-ctl config set engines.herdr.worker_agent pi
```

Or launch the interactive configuration TUI (scoped to Buddy settings without re-provisioning skills or hooks):

```sh
# Interactive TUI (engines & agents)
buddy-ctl config tui
buddy-ctl config tui --only agents
buddy-ctl config tui --only projects,engines,agents

# Full setup wizard (agents only) or non-interactive setup
buddy-ctl setup --only agents
buddy-ctl setup --yes --only agents --orchestrator-agent agy --worker-agent agy
```

### B. Switch Worker Agent AND Pin a Default Model (e.g. `opencode` -> `agy` with `hydrogen`)

Terminal engines store the worker harness name in `engines.<engine>.worker_agent` and the CLI argv in `agents.<name>.command`. To switch from `opencode` to `agy` with a default model like `hydrogen`:

1. **Resolve the exact model ID**:
   ```sh
   buddy-ctl models -a agy -q hydrogen
   ```
2. **Option 1 — Pin the model on the `agy` agent command** (applies whenever `agy` is spawned without `--model`):
   ```sh
   buddy-ctl config agents --worker agy
   buddy-ctl config set agents.agy.command '["agy","--model","<exact-model-id>"]'
   ```
   *(If you later pass `--model <other>` to `buddy-ctl dispatch`, Buddy automatically replaces the existing `--model` flag in-place.)*
3. **Option 2 — Keep `agy` clean and create a named variant** (e.g. `agy-hydrogen`):
   ```sh
   buddy-ctl config set agents.agy-hydrogen.command '["agy","--model","<exact-model-id>"]'
   buddy-ctl config set agents.agy-hydrogen.model_args '["--model","{{model}}"]'
   buddy-ctl config set agents.agy-hydrogen.models_cmd '["agy","models"]'
   buddy-ctl config set agents.agy-hydrogen.submit_delay_ms 1500
   buddy-ctl config set agents.agy-hydrogen.submit_key enter
   buddy-ctl config agents --worker agy-hydrogen
   ```
4. **One-off model override** (without changing config):
   ```sh
   buddy-ctl dispatch -p <project> -a agy -M <exact-model-id> -m "<prompt>"
   ```

### C. Change Default Model / Provider for API & Desktop Engines (`t3`, `opencode`)

```sh
# T3 engine
buddy-ctl config set engines.t3.provider anthropic
buddy-ctl config set engines.t3.model claude-sonnet-4

# OpenCode engine
buddy-ctl config set engines.opencode.provider anthropic
buddy-ctl config set engines.opencode.model claude-sonnet-4
buddy-ctl config set engines.opencode.default_agent build
```

### D. Change Default Execution Engine

```sh
buddy-ctl config set default_engine rex
buddy-ctl config set default_engine herdr
buddy-ctl config set default_engine opencode
buddy-ctl config set default_engine t3
```

### E. Toggle Notifications & Watchdog Settings

```sh
# Enable or disable macOS desktop notifications
buddy-ctl config set notifications.desktop_enabled true
buddy-ctl config set notifications.desktop_enabled false

# Change or silence notification sound
buddy-ctl config set notifications.sound Glass
buddy-ctl config set notifications.sound ""

# Adjust watchdog polling & timeout
buddy-ctl config set notifications.poll_interval_seconds 5
buddy-ctl config set notifications.watchdog_timeout_seconds 600
```

### F. Worktree Routing, Startup Update Checks & Project Roots

```sh
# Configure git worktree routing mode (auto, always, never)
buddy-ctl config set worktree.mode auto
buddy-ctl config set worktree.branch_prefix buddy/

# Enable or disable startup release checks
buddy-ctl config set update.check true

# Inspect or update project roots
buddy-ctl projects roots
buddy-ctl projects add-root ~/Work/Repos
buddy-ctl projects remove-root ~/Old/Repos
```

---

## 4. Verify Changes

After updating configuration, confirm the saved values and run a quick check if harnesses or engines changed:

```sh
buddy-ctl config agents
buddy-ctl config get <changed-key>
buddy-ctl doctor
```
