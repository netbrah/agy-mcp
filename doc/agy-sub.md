# `agy-sub` CLI

`agy-sub` is a self-contained CLI for running Antigravity (`agy`) as a background subagent. It wraps the same disk-backed job store and detached supervisor as `agy-mcp`, with the same semantics as the `agy_start`, `agy_check`, `agy_steer`, `agy_stop`, `agy_usage`, and `agy_list` MCP tools, without requiring an MCP server process on the host.

It is designed for both local shell use and remote execution on a Mac via the Grok desktop app's machine-targeted shell (no SSH required).

## Output and exit contract

Every user-facing subcommand writes JSON to stdout and exits `0` on success. On error, it writes a JSON error object to stdout and exits `1`:

```json
{"error":"<message>"}
```

The one exception is the internal `run-job` subcommand, which runs the detached supervisor directly (just like `agy-mcp run-job`).

Jobs notify the owning bot directly via webhook when they finish (or fail), so callers do not need to poll; use `agy-sub check` to inspect progress or diagnose a stall.

## Environment variables

`agy-sub` reads the same environment configuration as `agy-mcp` (see [Setup and configuration](setup.md#configuration)), including:

| Env | Default | Meaning |
|---|---|---|
| `AGY_MCP_AGY_PATH` | `agy` on `PATH` | Path to the `agy` binary. |
| `AGY_MCP_STATE_DIR` | `$XDG_STATE_HOME/agy-mcp` | Private (`0700`) job state directory on this host. |
| `AGY_MCP_DEFAULT_MODEL` | `agy` default | Default model id when `--model` is omitted. |
| `AGY_BOT` | (none) | Bot name. Selects `~/.config/agy-bot-hook/<AGY_BOT>.env` when `AGY_BOT_HOOK_ENV` is unset. The file must be mode `600`. If that file is absent, `WEBHOOK_URL`, `WEBHOOK_SECRET`, and `BOT` (defaulting to `AGY_BOT`) are the fallback and are not written to disk. |
| `AGY_BOT_HOOK_ENV` | (none) | Explicit env-file path. When set it wins over `AGY_BOT`. The file must be mode `600`. Default value for `--hook-env` on `agy-sub start`. |

## Subcommands

| Subcommand | Purpose |
|---|---|
| [`start`](#start) | Start an `agy` job in the background and return its `job_id`. |
| [`check`](#check) | Inspect one job's state, recent progress events, pending steers, and result. |
| [`steer`](#steer) | Inject a message into a running job without stopping it. |
| [`stop`](#stop) | Stop one running job or every running job. |
| [`usage`](#usage) | Report remaining quota per model pool without spending quota. |
| [`list`](#list) | List jobs, models (with quota pool), agents, or resumable sessions. |
| [`install-hooks`](#install-hooks) | Install `notify.sh` and `steer.sh`, merge `hooks.json`, and scaffold a bot env file. |
| [`run-job`](#run-job) | Internal detached supervisor entrypoint spawned by `start`. |

### `start`

```bash
agy-sub start [flags] <PROMPT | ->
```

Starts an `agy` job in the background under a detached supervisor and prints JSON containing `job_id`, `conversation_id` (when available within the brief startup wait), `state`, `host`, and `mode`. Pass `-` instead of a prompt string to read the prompt from stdin.

| Flag | Default | Meaning |
|---|---|---|
| `--host` | `bot` | Target host label: `bot`, `mac`, or `remote` (`remote` returns `not implemented` in v1). |
| `--mode` | `plain` | Execution mode: `plain`, `boost`, `swarm`, `teamwork`, `goal`, or `workflow` (maps to `/run-workflow`). |
| `--cwd` | current dir | Absolute working directory for the `agy` run. It must be an existing directory; otherwise `start` fails with `cwd does not exist: <path>` and no job is created. |
| `--model` | server/agy default | Model id from `agy-sub list models`. |
| `--effort` | (none) | Reasoning effort: `low`, `medium`, `high`, or `xhigh` (`xhigh` only on models that offer it, such as Neon and Hydrogen). |
| `--hook-env` | `$AGY_BOT_HOOK_ENV` | Path to the per-bot env file (`WEBHOOK_URL`, `WEBHOOK_SECRET`, `BOT`) exported to `agy` as `AGY_BOT_HOOK_ENV`. |
| `--resume` | (none) | Existing `job_id` (resolved to its `conversation_id`) or raw `conversation_id` to continue with its prior context. |
| `--skip-interview` | `true` for `teamwork`, else `false` | Prepends `[skip-interview]` when using a slash-command mode. Pass `--skip-interview=false` or `--skip-interview=true` to override. |
| `--disable-memory` | `true` | Disables `agy` memory loading for the run. |
| `--timeout` | (none) | Whole-job timeout as a Go duration (for example `2h`). |
| `--json-schema` | (none) | JSON Schema string constraining the final structured output. |
| `--priority` | `normal` | Job priority: `normal` or `optional`. |
| `--agent` | (none) | Agent name from `agy-sub list agents`. |
| `--sandbox` | `false` | Forward `--sandbox` to `agy`. |
| `--isolated` | `false` | Run `agy` in an empty job-scoped working directory. |

Mode selection guidelines:

- `plain`: prompt sent literally; best default for focused single-agent tasks. Try higher `--effort` before reaching for multi-agent modes.
- `boost`: hard rather than broad work (root-cause debugging, race conditions, algorithmic optimization, tightly coupled refactors; paid plans).
- `swarm`: broad work that divides cleanly across separate files, packages, test suites, or questions, using named workers and a verifier on a shared board. Uses quota much faster than a single conversation.
- `teamwork`: long-horizon, multi-milestone projects spanning hours or days. Defaults to `--skip-interview=true` because headless runs cannot answer an interactive interview.
- `goal`: sends `/goal <prompt>`. agy keeps working, verifying and fixing until it is confident every deliverable is done; there is no iteration cap and no interview, so leave `--skip-interview` off. Write explicit, checkable completion criteria in the prompt (tests pass, build exits 0). Only one goal is active per conversation. The docs list no plan or tier restriction (D/commands/goal.md).
- `workflow`: runs `/run-workflow` for many independent pieces or staged steps driven by a short Python script (`parallel()` cancels remaining work on first failure).

### `check`

```bash
agy-sub check <JOB_ID>
```

Returns JSON with the job's current `state` (`running`, `done`, `failed`, or `cancelled`), `host`, `mode`, `conversation_id`, `elapsed`, the last 10 progress events from the job's `events.ndjson` (tool steps, worker stops, delivered steers), the count of pending steer messages in the job's `inbox/` directory, and the result, error, or usage fields once terminal.

Use `check` to inspect progress or diagnose a stall. Normal completion wakes the bot via webhook without calling `check`.

### `steer`

```bash
agy-sub steer <JOB_ID> [--target <CONVERSATION_ID>] <MESSAGE>
```

Queues a steering message into a running job's `inbox/` directory without stopping the job. The `PreInvocation` hook (`steer.sh`) claims matching files atomically before the agent's next model call and injects the message into the conversation, where it stays in history. Delivery takes seconds while the agent is stepping between calls; a long tool call delays delivery until that tool returns.

- Omit `--target` to address the job's root leader conversation.
- Pass `--target <CONVERSATION_ID>` (using a conversation id reported by `agy-sub check`) to steer a specific subagent such as a swarm worker.
- Steering a finished job returns an error; continue a finished job with `agy-sub start --resume <JOB_ID>` instead.

### `stop`

```bash
agy-sub stop <JOB_ID>
agy-sub stop --all
```

Stops one running job (`<JOB_ID>`) or every running job (`--all`) by terminating its `agy` process tree. `<JOB_ID>` and `--all` are mutually exclusive. Partial output produced before the stop remains readable via `agy-sub check`.

### `usage`

```bash
agy-sub usage
```

Queries remaining quota per pool using `agy usage --json` and prints the groups with their weekly and 5-hour buckets, status levels (`ok`, `low`, `critical`, `exhausted`), and reset times. Starts no conversation, triggers no hooks, and spends no model quota.

### `list`

```bash
agy-sub list [jobs|models|agents|sessions] [--cwd <DIR>]
```

Lists resources of the given kind (defaults to `jobs` when omitted):

- `jobs`: known jobs in the local state directory, running jobs first and newest first.
- `models`: model ids with their effort variants and quota `pool` (`"Claude and GPT models"` for `claude-*` and `gpt-*` ids; `"Gemini Models"` for all others).
- `agents`: configured `agy` agent names. Pass `--cwd <DIR>` to include project agents from that repository's `.agents/agents/`.
- `sessions`: resumable `agy` conversations. Pass `--cwd <DIR>` to filter to one workspace.

### `install-hooks`

```bash
agy-sub install-hooks [--bot <NAME>] [--hooks-file <PATH>] [--dir <PATH>] [--dry-run]
```

Installs the embedded hook scripts and configures `agy`'s `hooks.json` in one idempotent step:

| Flag | Default | Meaning |
|---|---|---|
| `--bot` | (none) | Bot name (`[A-Za-z0-9._-]+`, no `..` or path separators). Creates `<dir>/<NAME>.env` (`0600`) with empty `WEBHOOK_URL=` / `WEBHOOK_SECRET=` and `BOT=<NAME>` if it does not already exist. |
| `--hooks-file` | `~/.gemini/config/hooks.json` | Path to `agy`'s hooks configuration file. Leading `~/` is expanded. |
| `--dir` | `~/.config/agy-bot-hook` | Directory (`0700`) where `notify.sh`, `steer.sh`, and per-bot `.env` files live. Leading `~/` is expanded. |
| `--dry-run` | `false` | Do not create directories or modify any files; print the merged `hooks.json` directly to stdout. |

Behavior details:

- Writes embedded `notify.sh` and `steer.sh` into `--dir` with mode `0755`.
- Reads `--hooks-file` if present, preserves every unrelated top-level hook group untouched, and sets `"agy-sub-notify"` (`Stop`, timeout `15`s) and `"agy-sub-steer"` (`PreInvocation`, timeout `10`s). Running `install-hooks` repeatedly produces identical `hooks.json` output.
- Before overwriting an existing `--hooks-file`, saves a backup copy to `<hooks-file>.bak-<timestamp>` with mode `0600`.
- When `--bot` is passed and `<dir>/<NAME>.env` already exists, the file is left untouched and its contents are never read or printed.

### `run-job`

```bash
agy-sub run-job <JOB_DIR>
```

Internal detached supervisor entrypoint invoked automatically by `agy-sub start`. `agy-sub` configures its job manager's supervisor executable to point at its own binary path, so `agy-sub` runs completely standalone without needing `agy-mcp` installed alongside it.

## Mac setup guide

Use this setup to let a Grok Bot launch and supervise `agy` jobs directly on an Apple Silicon Mac through the Grok desktop app's machine-targeted shell.

### 1. Cross-compile the binary

From the repository root on Linux (or build natively on the Mac with `go build -o agy-sub ./cmd/agy-sub`):

```bash
GOOS=darwin GOARCH=arm64 go build -o agy-sub ./cmd/agy-sub
```

### 2. Copy `agy-sub` to the Mac

Install the binary at `~/.local/bin/agy-sub` on the Mac and make it executable:

```bash
mkdir -p ~/.local/bin
cp agy-sub ~/.local/bin/agy-sub
chmod 755 ~/.local/bin/agy-sub
```

Ensure `~/.local/bin` is on `PATH` and `agy` is installed and signed in on the Mac (`agy --version`).

### 3. Install the hooks on the Mac

Preview the `hooks.json` merge first with `--dry-run`, then apply it for your bot name:

```bash
agy-sub install-hooks --bot mybot --dry-run
agy-sub install-hooks --bot mybot
```

This writes `~/.config/agy-bot-hook/notify.sh` and `~/.config/agy-bot-hook/steer.sh` (`0755`), merges `agy-sub-notify` and `agy-sub-steer` into `~/.gemini/config/hooks.json` (backing up any existing file first), and creates `~/.config/agy-bot-hook/mybot.env` (`0600`).

### 4. Populate the bot env file

Edit `~/.config/agy-bot-hook/mybot.env` on the Mac and fill in the bot's webhook endpoint and shared secret:

```ini
WEBHOOK_URL=https://bot.example.com/webhooks/agy
WEBHOOK_SECRET=replace-with-shared-secret
BOT=mybot
```

Keep permissions at `0600`. `agy-mcp` and `agy-sub` refuse to start, and `notify.sh` refuses to post, when the file is any other mode. Repeat `agy-sub install-hooks --bot <other-bot>` to add env files for additional bots sharing the same Mac; existing `.env` files are never overwritten.

### How Mac execution works

- The bot invokes `agy-sub` directly through the Grok desktop app's machine-targeted shell, not over SSH.
- `agy-sub start` spawns its own detached `agy-sub run-job <jobDir>` supervisor on the Mac and writes job state to the Mac's local state directory.
- When `agy` finishes (or fails), the Mac's supervisor posts the signed `done` or `failed` payload (`X-Hub-Signature-256: sha256=<hex hmac-sha256(secret, body)>`) straight to `WEBHOOK_URL` from the Mac.
- During a run, the Mac's `notify.sh` appends `Stop` progress events to `events.ndjson` for `check` and posts nothing to `WEBHOOK_URL`; the only wake is the supervisor's `done`/`failed` post, while `steer.sh` claims messages written by `agy-sub steer` on the Mac.

## Examples

### Start a plain job

```bash
agy-sub start \
  --cwd /Users/dev/src/myapp \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Add unit tests for internal/auth/token.go and run go test ./internal/auth/..."
```

Read a longer prompt from stdin using `-`:

```bash
agy-sub start \
  --cwd /Users/dev/src/myapp \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  - <<'EOF'
Investigate why TestSessionRefresh flakes under -race.
Fix the race and explain the root cause in your final summary.
EOF
```

### Start a boost job (hard debugging or coupled refactor)

```bash
agy-sub start \
  --mode boost \
  --cwd /Users/dev/src/myapp \
  --model gemini-4-neon-high \
  --effort high \
  --timeout 1h \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Find and fix the deadlock between the scheduler and connection pool under concurrent shutdown."
```

### Start a swarm job (broad multi-file work)

```bash
agy-sub start \
  --host mac \
  --mode swarm \
  --cwd /Users/dev/src/myapp \
  --timeout 2h \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Migrate packages a, b, and c to the v2 storage interface in parallel, with a verifier running the full test suite before finishing."
```

### Start a teamwork job (multi-milestone project)

`--skip-interview` defaults to `true` for `teamwork` so headless runs do not block on an interactive interview. Pass `--skip-interview=false` only if you want `agy` to stop at the interview phase.

```bash
agy-sub start \
  --mode teamwork \
  --cwd /Users/dev/src/myapp \
  --timeout 6h \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Implement milestone 1 through 3 of SPEC.md, keeping each milestone small and verified with tests."
```

### Start a workflow job

```bash
agy-sub start \
  --mode workflow \
  --cwd /Users/dev/src/myapp \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Audit every package under internal/ for unchecked Close errors and produce a consolidated report."
```

### Check job progress or diagnose a stall

```bash
agy-sub check 20261214-081500-ab12cd
```

### Steer a running job

Send a message to the job's leader:

```bash
agy-sub steer 20261214-081500-ab12cd "Skip the legacy v1 adapter; focus only on v2."
```

Send a message to a specific worker conversation id shown in `agy-sub check`:

```bash
agy-sub steer 20261214-081500-ab12cd \
  --target conv-worker-2 \
  "Use testutil.StateDir(t) instead of a bare t.TempDir()."
```

### Stop jobs

```bash
agy-sub stop 20261214-081500-ab12cd
agy-sub stop --all
```

### Check quota

```bash
agy-sub usage
```

### List jobs, models, agents, and sessions

```bash
agy-sub list jobs
agy-sub list models
agy-sub list agents --cwd /Users/dev/src/myapp
agy-sub list sessions --cwd /Users/dev/src/myapp
```

### Resume a finished job

Pass either the previous `job_id` or a raw `conversation_id` to `--resume`:

```bash
agy-sub start \
  --resume 20261214-081500-ab12cd \
  --cwd /Users/dev/src/myapp \
  --hook-env ~/.config/agy-bot-hook/mybot.env \
  "Address the review comments on the error path and re-run the race detector."
```
