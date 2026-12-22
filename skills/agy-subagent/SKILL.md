---
name: agy-subagent
description: >-
  Use when delegating coding or research to a Google Antigravity (agy)
  subagent that should run in the background: start it, steer it, stop it,
  or read its quota. agy_start, agy_check, and agy_list kind=jobs speak a
  SubagentJob (job_id, state, host, mode, conversation_id). Do not use this
  for a question you can answer in this conversation.
---

# agy subagents

A SubagentJob is the record `agy_start` returns, `agy_check` reads, and `agy_list` with `kind=jobs` lists. Fields below are the ones those calls return. An omitted string was empty.

## SubagentJob

- `job_id`: handle. Pass it to `agy_check`, `agy_steer`, `agy_stop`, and `agy_start` `resume`.
- `state`: `running`, `done`, `failed`, or `cancelled`. `agy_start` returns `running`.
- `host`: `bot` for a job this server started. `mac` is refused by the MCP tools (use `agy-sub` on the Mac). `remote` is not implemented.
- `mode`: `plain`, `boost`, `swarm`, `teamwork`, `goal`, or `workflow`.
- `conversation_id`: present once agy has named the conversation. Pass it as `agy_start` `resume`, or as `agy_steer` `target` for one swarm worker.
- `model`: on `agy_check` and `agy_list` when the server pinned a model.
- `cwd`: on `agy_list` only.
- `started_at`: on `agy_list` only, UTC RFC3339.
- `elapsed`: on `agy_check` and `agy_list`. Wall clock, frozen once the job is terminal.
- `result`, `error`, `failure_reason`, `recovery`, `retryable`, `error_id`, `partial`, `num_turns`, `usage`, `quota`, `step_type`: on `agy_check` only, with the same meanings as `agy_status`.
- `events`: on `agy_check` only. Up to the last 10 non-empty lines of the job's `events.ndjson`.
- `pending_steers`: on `agy_check` only. Steer messages still queued in the job inbox.
- `quota` on `agy_start`: present when the server already has a quota reading. Same shape as the compact quota on `agy_usage` (`checked_at`, `groups` of `name`, `level`, `remaining_percent`, `window`, `reset_time`).

`agy_list` `kind=jobs` returns `{kind, jobs: [SubagentJob]}` ordered running first, then newest first. `kind=models` returns `{kind, models: [{id, label, pool}]}`. `kind=agents` returns `{kind, agents: [name]}`. `kind=sessions` returns `{kind, sessions: [{workspace, conversation_id}]}`, which is not a SubagentJob.

`agy_steer` does not return a SubagentJob. It returns `job_id`, `message_id`, `target` (omitted for the leader), `path` (the inbox file), and `pending`.

`agy_stop` returns `stopped` (job ids) and, for one `job_id`, `state`. `all=true` may include `errors: [{job_id, error}]`.

`agy_usage` returns `checked_at` and `groups`. Each group has `name`, `level`, `remaining_percent`, `window`, `reset_time`, `description`, and `buckets` of `id`, `name`, `window`, `remaining_fraction`, `reset_time`, `refilled`. It is not a SubagentJob and spends no quota.

## When to call

- `agy_start` to delegate a task the agent cannot see from this conversation. Put the whole brief in `prompt`. In Antigravity, pair each `agy_start` with `agy_wait` (runs as a background task and wakes the session on completion; the `Stop` completion hook also guards against leaving owned jobs unwatched or uncollected). In webhook-driven bot hosts (Grok Bot, Cursor), do not poll; the done or failed webhook wakes you.
- `agy_wait` in Antigravity immediately after `agy_start`. It blocks in the background (`background: "always"`) and triggers a reactive wakeup when the job reaches a terminal state.
- `agy_check` to collect a finished job's result or inspect a stuck job (last 10 events and pending steers). Operate only on your own `job_id`s, because `agy_check` marks terminal jobs collected host-wide.
- `agy_steer` to add or correct instructions on a running job. It is delivered before the next model call. A long tool call delays it. Steering a finished job is an error; resume it with `agy_start` instead.
- `agy_stop` to kill one job by explicit `job_id`. Never call `agy_stop` with `all=true` on a shared machine because it kills every running job across all sessions. Partial output stays readable with `agy_check`.
- `agy_usage` before a large run. Two pools: `Gemini Models` and `Claude and GPT models`, each with weekly and 5-hour buckets. `priority=optional` refuses skippable work when the pool is low.
- `agy_list` `kind=models` for a `model` id, `kind=jobs` for SubagentJobs on this host (host-wide; track your own `job_id`s in Linear or a local ledger).

## Host

- `bot` (default): the MCP tools above, on the machine running this server.
- `mac`: the MCP tools refuse `host=mac`. On the Mac, run `agy-sub` with the same verbs (`start`, `check`, `steer`, `stop`, `usage`, `list`). First time: `agy-sub install-hooks --bot <name>`, then fill `WEBHOOK_URL` and `WEBHOOK_SECRET` in `~/.config/agy-bot-hook/<name>.env` and `chmod 600` that file.
- `remote`: not implemented. Use `bot` or `mac`.

The plugin variable `AGY_BOT` selects `~/.config/agy-bot-hook/${AGY_BOT}.env` for every bot that installs this plugin. The file must be mode 600. If it is absent, `WEBHOOK_URL`, `WEBHOOK_SECRET`, and `BOT` from the environment are the fallback.

## Mode

- `plain`: one agent, one task. Try more `effort` before more agents.
- `boost`: hard rather than broad. Root-cause debugging, race conditions, algorithms, tightly coupled refactors.
- `swarm`: broad work that splits across files, packages, test suites, or questions. It spends quota much faster than one conversation. Ask in the prompt for a verifier on a different model.
- `teamwork`: hours-to-days, multi-milestone work. Starts with `[skip-interview]`. Write the full brief in `prompt`.
- `goal`: one long objective that agy drives until it has verified every deliverable. Put checkable completion criteria in `prompt` (tests pass, build exits 0); no interview, no iteration cap.
- `workflow`: many independent pieces or staged steps. `parallel()` cancels the rest when one item fails.
