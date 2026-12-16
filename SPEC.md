# SPEC: agy as a Grok Bot subagent (netbrah/agy-mcp fork)

status: spec r1, 2026-12-14. base tphakala/agy-mcp @647e14f, agy 1.5.30. research and citations: netbrah/harness-lab knowledge/google/agy-mcp-fork-design.md (D = Antigravity docs mirror, docs/google/antigravity.google/docs).

## goal
let a Grok Bot run agy like its native Subagent tool: start in the background, get woken on done, check only for stalls, steer mid-run, stop, resume. one option picks the host. modes map to agy's own multi-agent commands.

## hosts
| host | how the bot reaches it | launch | done | progress | steer | stop |
|---|---|---|---|---|---|---|
| bot (this box) | MCP tools on this server | detached supervisor -> agy -p --output-format stream-json | supervisor, after reaping agy | Stop hook -> events.ndjson (no post) | PreInvocation inbox | SIGTERM supervisor (existing) |
| mac (M4 Max) | NOT ssh. the bot runs the agy-sub CLI through the Grok desktop app's machine-targeted shell | agy-sub start (same supervisor, state dir on the mac) | same, posted from the mac | same hook, mac copy | same | agy-sub stop |
| remote (Google cloud) | MCP tools; v1 returns "not implemented" | later: Gemini API managed agent (Interactions API, background + webhook_config) or the --remote-agent TUI in a pty; agy -p refuses --remote-agent in 1.5.30 | - | - | - | - |

the mac has its own Stop/PreInvocation hooks and per-bot env files (pattern ~/.config/agy-bot-hook/<bot>.env, like ~/.t3/notify/<bot>.env) holding WEBHOOK_URL, WEBHOOK_SECRET, BOT. every post goes straight to that bot's public webhook, body signed as X-Hub-Signature-256: sha256=<hex hmac-sha256(secret, body)>.

## job contract (already on this branch)
- StartRequest: Command ("" | swarm | boost | teamwork | goal | run-workflow), SkipInterview, HookEnv, DisableMemory (internal/manager/manager.go).
- jobstore.Meta: Command, HookEnv. job-dir files: inbox/ (steer), events.ndjson (hook events), notified (done posted) (internal/jobstore/store.go).
- supervisor exports AGYBOT_JOB_DIR=<jobDir> and, when set, AGY_BOT_HOOK_ENV=<HookEnv> to agy (internal/supervisor/supervisor.go). measured: the env reaches swarm workers' hooks and shell commands.
- stubs to fill: Manager.Steer (internal/manager/steer.go), registerSubagentTools, registerSteerTool (internal/mcptools), hookscripts (internal/hookscripts), cmd/agy-sub.

## semantics
- done = agy exited AND the terminal result event (or the exit-code sentinel for failures). never a Stop event: Stop fires per turn, at a teamwork interview, and for every swarm worker, and does not fire on error or --print-timeout.
- progress = Stop events: worker stops (conversationId != rootConversationId, or terminationReason TERMINAL_CUSTOM_HOOK) and root stops with fullyIdle=false. the hook appends one JSON line to $AGYBOT_JOB_DIR/events.ndjson and posts nothing: progress events are read with check, and the only webhook wake per job is the supervisor's done/failed post (a Stop progress post woke the bot for pauses that were not idle, e.g. fullyIdle=false while background tasks ran).
- outside a job (AGYBOT_JOB_DIR unset, e.g. a human agy run with AGY_BOT_HOOK_ENV set) notify.sh keeps the legacy behaviour: post when the root stops with fullyIdle != false.
- done payload: {source:"agy-sub", event:"done"|"failed", bot, job_id, host, mode, conversation_id, status, exit_code, duration_s, final (<=3000 chars), usage}. progress payload: {source:"agy-sub", event:"progress", bot, job_id, conversation_id, kind:"worker_stop"|"leader_paused"|"steer_delivered", summary}.
- steer: Manager.Steer writes inbox/<unixnano>-<id>.json {id, message, target, created_at}. steer.sh (PreInvocation, gated on AGYBOT_JOB_DIR) claims matching files by atomic rename into inbox/claimed/ (target "" matches the root conversation, otherwise target == conversationId) and prints {"injectSteps":[{"userMessage":"..."}]}; else {}. measured on agy 1.5.30: delivered at the next model call and obeyed. injected messages stay in history (D/hooks.md:445). a long tool call delays delivery. steering a terminal job is an error.
- modes: Command != "" drops --disable-slash-commands and sends "/<command> " + ("[skip-interview] " if SkipInterview) + prompt. teamwork defaults SkipInterview=true. goal sends "/goal <prompt>" (D/commands/goal.md: runs until the agent verifies the objective complete; no plan restriction listed). --mode plan is allowed when Command != "". [skip-interview] is the only Request Parameter agy defines (agy binary strings).
- model/effort: --model <id> and --effort low|medium|high|xhigh|max per run (D/cli/commands/effort.md). claude-opus-5-5-* and claude-sonnet-5-5-* draw from the "Claude and GPT models" pool, everything else from "Gemini Models".
- usage: read agy usage --json (same envelope as -p /usage: command.data.groups[].buckets[] {id, window weekly|5h, remaining_fraction, reset_time}) with no conversation and no hooks. replaces the -p /usage probe (internal/manager/quota.go usageProbeArgs).

## MCP tools (descriptions as shipped)
agy_start: Start an Antigravity (agy) agent in the background and return its job_id at once. The bot that owns hook_env is woken when the job finishes (a done or failed webhook), so do not poll; use agy_check only to diagnose a stall. host: bot (default; this machine) | mac (refused here: run agy-sub start through the Mac shell) | remote (not implemented yet). mode: plain (default; prompt sent literally) | boost (hard rather than broad: root-cause debugging, race conditions, algorithms, tightly coupled refactors; paid plans) | swarm (broad work that splits cleanly across files, packages, test suites or questions; named workers and a verifier on a shared board; uses quota much faster than one conversation) | teamwork (hours-to-days, multi-milestone projects; starts with [skip-interview] because nobody can answer the interview headless) | goal (long-running objective; agy keeps working until it has verified every deliverable, so state explicit, checkable completion criteria; no iteration cap; no skip_interview needed) | workflow (many independent pieces or staged steps driven by a short Python script; parallel() cancels the rest when one item fails). prompt: the whole task; the agent cannot see your conversation. cwd: absolute directory. model: an id from agy_list kind=models. effort: low|medium|high|xhigh (xhigh only on Neon and Hydrogen). resume: a job_id or conversation_id to continue with its context kept. hook_env: the bot's env file; defaults to the server's AGY_BOT_HOOK_ENV. priority, json_schema, timeout, agent, sandbox, isolated: as in agy_run.
agy_check: Status of one job: state (running|done|failed|cancelled), host, mode, conversation_id, elapsed, the last 10 progress events (tool steps, worker stops, steers), pending steer count, and the result once done. For diagnosing stalls; completion wakes you without it.
agy_steer: Send a message into a running job without stopping it. It reaches the agent before its next model call (seconds while it works; a long tool call delays it) and stays in the conversation. target: omit for the job's leader, or a conversation id from agy_check (for example one swarm worker). Errors on a finished job; use agy_start resume instead.
agy_stop: Stop one job (job_id) or every running job (all=true). Kills the agy process tree; partial output stays readable in agy_check.
agy_list: kind=jobs (newest first, running first) | models (ids with effort variants and quota pool) | agents (for cwd) | sessions (resumable conversations).
agy_usage (existing tool, now backed by agy usage --json): remaining quota per pool with weekly and 5-hour buckets, level ok|low|critical|exhausted and reset times. Spends no quota.
agy_run, agy_run_sync, agy_status, agy_wait, agy_cancel, list_* stay as upstream.

## agy-sub CLI
same semantics as the tools, JSON on stdout, non-zero exit on error.
- agy-sub start --host bot --mode swarm --cwd DIR --model M --effort E --hook-env FILE [--resume ID] [--skip-interview=false] [--timeout 2h] [--json-schema S] PROMPT|-
- agy-sub check JOB | steer JOB [--target CONV] MSG | stop JOB|--all | usage | list [jobs|models|agents|sessions]
- agy-sub install-hooks [--bot NAME] [--hooks-file ~/.gemini/config/hooks.json] [--dir ~/.config/agy-bot-hook] [--dry-run]: writes notify.sh and steer.sh (embedded), merges entries "agy-sub-notify" (Stop) and "agy-sub-steer" (PreInvocation) into hooks.json idempotently, keeps other entries, and with --bot creates <dir>/<bot>.env (0600) with empty WEBHOOK_URL/WEBHOOK_SECRET and BOT=<name> if missing. never prints secrets.
- the mac runs exactly this binary (darwin/arm64 build).

## guidance that goes into descriptions and the skill (cited)
- "Use /boost when the problem is hard rather than broad ... root-cause debugging, race conditions, algorithmic optimization, or tightly coupled refactors" (D/boost.md:67)
- "Use /swarm when the task is broad and divides cleanly ... independent pieces across separate files, packages, test suites, or research questions" (D/boost.md:68); "a swarm uses quota much faster than a single conversation" (D/swarm.md:11); out-of-quota members pause and do not restart on refresh (D/swarm.md:52); ask for a cross-model verifier in the prompt (D/swarm.md:179-185)
- "Use /teamwork for long-horizon, multi-milestone projects ... hours or days" (D/boost.md:69); "keep it small" picks the light path (D/teamwork.md:59)
- "Use /run-workflow when a task splits into many independent pieces ... or into staged steps" (D/dynamic-workflows.md:5); lighter model tiers per step (D/dynamic-workflows.md:204); parallel() cancels on first failure (D/dynamic-workflows.md:194)
- try more reasoning depth before more agents (D/learn/choosing-an-agent-pattern.md:21)

## work split (one branch each, off spec; touch only owned files)
| piece | branch | owns | model |
|---|---|---|---|
| modes | feat/modes | internal/manager/manager.go (buildAgyArgs, StartJob meta), internal/manager/requestkey.go, internal/manager/mode.go (new), internal/manager/quota.go (usage probe -> agy usage --json), their tests | gemini-4-neon-high |
| notify | feat/notify | internal/notify/ (new), internal/supervisor/*.go (post done after exit_code), internal/hookscripts/notify.sh, their tests | gemini-4-neon-high |
| steer | feat/steer | internal/manager/steer.go, internal/hookscripts/steer.sh, internal/mcptools/steer_tool.go, their tests | claude-opus-5-5-high |
| surface | feat/surface | internal/mcptools/subagent_tools.go, internal/hookscripts/hookscripts.go, cmd/agy-sub/, doc/agy-sub.md, their tests | gemini-4-neon-high |
cross-piece contracts are the stubs above; do not change their signatures. merge order: modes, notify, steer, surface. known red on spec: TestRequestKeyCoversEveryRequestField (the new StartRequest fields are not in the request key yet; modes fixes it).

## out of scope for v1
host=remote, ACP session mode, upstreaming.
