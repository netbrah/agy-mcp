# Antigravity plugin and factory harness

This plugin packages `agy-mcp` natively for Google Antigravity (`agy` CLI, Antigravity App, and Antigravity IDE) so one Antigravity session can orchestrate detached multi-repo and multi-mode jobs (`/boost`, `/goal`, `/swarm`, `/teamwork`, `/run-workflow`, and `plain`) without webhooks or polling.

## What the plugin installs

| File | Role |
| --- | --- |
| `.antigravity-plugin/plugin.json` | Native Antigravity v1 manifest (`displayName: "agy-mcp"`, `logo: "assets/agy-mcp.svg"`). |
| `mcp_config.json` | Launches `sh ${PLUGIN_ROOT}/scripts/agy-mcp-plugin` with `AGY_MCP_SYNC_WAIT_CAP=24h`, `timeoutSeconds: -1`, `AGY_BOT=""`, `AGY_BOT_HOOK_ENV=""`, 6 eager foreground tools (`agy_start`, `agy_check`, `agy_steer`, `agy_stop`, `agy_list`, `agy_usage`), eager background `agy_wait`, and lazy background `agy_run_sync` (`"background": "always"`). |
| `hooks.json` | Registers four Antigravity lifecycle hooks backed by `scripts/agy-session-hook.mjs`, `scripts/agy-child-guard.sh`, and `scripts/agy-child-steer.sh`. |
| `skills/agy-factory/SKILL.md` | Model-invocable orchestrator playbook for multi-day, multi-campaign, multi-repo Linear-managed runs. |
| `skills/agy-subagent/SKILL.md` | `SubagentJob` schema, modes, and cross-host reference. |

## Install

Antigravity loads third-party plugins either per-workspace from `.agents/plugins/<name>/` (including directories passed via `--add-dir`) or globally via `agy plugin install`.

### Recommended: opt-in workspace plugin + `agy-factory` alias

Keep `agy-mcp` out of `~/.gemini/config/plugins/` so plain `agy` sessions and every spawned child job run with zero `agy-mcp` process, zero `agy_*` schemas, and zero `agy-factory` skill, while keeping all global MCP servers and skills intact:

```bash
mkdir -p ~/.agy-factory/.agents/plugins
git clone https://github.com/netbrah/agy-mcp ~/.agy-factory/.agents/plugins/agy-mcp
```

Add a shell helper to `~/.zshrc` (or `~/.bashrc`):

```bash
agy-factory() { agy --add-dir "$HOME/.agy-factory" "$@"; }
```

Launch factory sessions from any repository with `agy-factory`, and update the plugin later with `git -C ~/.agy-factory/.agents/plugins/agy-mcp pull`. For child `agy_steer` delivery under opt-in installs, install the global `PreInvocation` hook once via `agy-sub install-hooks`.

### Alternative: global install

```bash
agy plugin install https://github.com/netbrah/agy-mcp
# or from a local checkout or branch:
agy plugin install /path/to/agy-mcp
```

Re-run the same command to update a global install in place. When installed globally, `scripts/agy-mcp-plugin` detects `AGYBOT_JOB_DIR` inside spawned child jobs and serves a zero-tool stdio MCP responder (`scripts/agy-mcp-noop.mjs`) instead of starting the `agy-mcp` Go binary, so child jobs see zero `agy_*` schemas without retries or startup errors (set `AGY_MCP_ALLOW_NESTED=1` to bypass).

### Binary resolution

`scripts/agy-mcp-plugin` resolves the `agy-mcp` binary in order:

1. `AGY_MCP_BIN` (when set and executable)
2. `<plugin-root>/bin/agy-mcp`
3. `agy-mcp` on `PATH`
4. `~/.local/bin/agy-mcp`
5. `/opt/homebrew/bin/agy-mcp`
6. Atomic `go build` into `<plugin-root>/bin/agy-mcp` when `go` is on `PATH`

Do not set `AGY_MCP_STATE_DIR` or `XDG_STATE_HOME` inside `mcp_config.json` `env`, because Antigravity hooks run in your shell environment rather than the MCP server's `env` block. Export `AGY_MCP_STATE_DIR` in your shell if you need a custom state root so server and hooks agree.

## Eager tools and reactive background wakes

All seven core subagent tools are marked `"eager": true` so the orchestrator calls them directly on turn 0 without lazy schema reads. Legacy upstream aliases (`agy_run`, `agy_run_sync`, `agy_status`, `agy_cancel`, `list_*`) stay lazy-loaded.

`agy_wait` (eager) and `agy_run_sync` (lazy) both carry `"background": "always"` with `"timeoutSeconds": -1` and `AGY_MCP_SYNC_WAIT_CAP=24h`. Calling `agy_wait(job_id=...)` returns an Antigravity background task immediately so the orchestrator sleeps at zero tokens and wakes automatically when the job finishes.

Omitting `timeout` on `agy_start` falls back to `DefaultTimeout: 30m`. Pass generous ceilings matching the job class (`2h` to `6h` for `boost` and `swarm`, and `8h` to `24h` for `goal` and `teamwork`), because `timeout` is a runaway-process ceiling up to `MaxJobTimeout` (`24h`) rather than a normal stop condition.

## Lifecycle hooks

- **`agy-mcp-guard` (`PreToolUse`).** Fast POSIX shell gate (`scripts/agy-child-guard.sh`) exits immediately with `{}` outside child jobs. Inside spawned child jobs (`AGYBOT_JOB_DIR` set), blocks recursive `agy_start`, `agy_run`, and `agy_run_sync` calls unless `AGY_MCP_ALLOW_NESTED=1` is set. Under global installs, `scripts/agy-mcp-plugin` also short-circuits to the zero-tool `scripts/agy-mcp-noop.mjs` responder inside child jobs (falling back to `AGY_MCP_USAGE_INTERVAL=0` when `AGY_MCP_ALLOW_NESTED=1` or `node` is unavailable).
- **`agy-mcp-track` (`PostToolUse`).** Records each started `job_id` as one atomic file under `<stateDir>/agy-sessions/<rootConversationId>/<job_id>.json` (mode `0600`), covering jobs launched by both the root orchestrator and in-process subagents.
- **`agy-mcp-complete` (`Stop`).** Runs only for root orchestrator conversations (`AGYBOT_JOB_DIR` unset, `conversationId == rootConversationId`) when `fullyIdle === true` and `terminationReason === "NO_TOOL_CALL"`. Inspects owned jobs via `agy-mcp wait-job -timeout 1ms <job_id>` (matching Go `status.go` for crashes, PID reuse, and 24-hour GC) and returns `{"decision": "continue", "reason": "..."}` when an owned job finished uncollected or is still running with no active background `agy_wait`. Persists the last reminded state fingerprint in `.guard.json` so an unchanged state never traps the user in a repeat loop. Set `AGY_MCP_DISABLE_STOP_HOOK=1` or create `~/.agents/agy-mcp-stop-hook-off` to opt out.
- **`agy-mcp-child-steer` (`PreInvocation`).** Fast POSIX shell gate (`scripts/agy-child-steer.sh`) exits immediately with `{}` unless `AGYBOT_JOB_DIR` is set. Inside child jobs, atomically claims matching `inbox/*.json` steer messages into `inbox/claimed/`, returns `{"injectSteps": [{"userMessage": "..."}]}`, and appends `steer_delivered` to `events.ndjson`. Safe to run alongside global `~/.gemini/config/hooks.json` `steer.sh` because atomic rename guarantees single delivery.
