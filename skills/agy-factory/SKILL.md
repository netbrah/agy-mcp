---
name: agy-factory
description: >-
  In Google Antigravity only: run one terminal session as a multi-day,
  multi-campaign, multi-repo orchestrator backed by Linear and eager agy-mcp
  tools. Use when coordinating work across repositories, running /boost or
  /goal jobs programmatically, or managing detached worker waves.
---

# Antigravity Factory Orchestrator

This playbook applies to Google Antigravity sessions with the `agy-mcp` plugin enabled. In Grok Bot, Cursor, or other webhook hosts, use the `agy-subagent` skill instead. Stay single-agent for quick questions and small single-file edits.

## Choose the right execution surface

- **In-process Antigravity tools** (`invoke_subagent`, `run_workflow`, native `swarm`, `TypeName: "teamwork"` with `[skip-interview]`): best for work inside the current repository where tight conversation feedback, live board collaboration, or cross-vendor `swarm` reviews fit.
- **Out-of-process `agy-mcp` jobs** (`agy_start` plus background `agy_wait`): required when you need `/boost` (`mode: "boost"`), `/goal` (`mode: "goal"`), a different repository (`cwd: "/abs/path/to/repo"`), or detached execution that survives terminal restarts and multi-hour waves.

## Mode selection for `agy_start`

- `plain`. One focused task in another repo or worktree. Try higher `effort` before spawning more agents.
- `boost`. Hard rather than broad problems: root-cause debugging, race conditions, algorithmic bugs, or tightly coupled refactors needing iterative challenge rounds (paid plans). Pass a generous `timeout` (`2h` to `6h`) rather than relying on the 30-minute default so verification rounds finish cleanly.
- `goal`. One long objective with explicit, verifiable completion criteria (tests exit 0, build passes). Pass a generous `timeout` (`8h` to `24h`, the `MaxJobTimeout` ceiling), because omitting `timeout` cuts the job off at 30 minutes while `/goal` has no iteration cap.
- `swarm`. Broad work that splits cleanly across files, packages, or test suites inside the target `cwd`. Spends quota faster than one conversation. Pass `timeout` (`2h` to `6h`) for multi-track campaigns.
- `teamwork`. Multi-milestone, hours-to-days builds inside `cwd`. Starts with `[skip-interview]` by default. Pass a generous `timeout` (`8h` to `24h`) and state the exact working directory in `prompt`.
- `workflow`. Scripted fan-out or staged pipelines inside `cwd`.

If a deep job ever hits its timeout ceiling, resume it with `agy_start(resume=<job_id>, ...)` to continue the same conversation with its context intact, and use `agy_steer` or `agy_stop(job_id=...)` for active supervision instead of short timeouts.

## Operating loop

1. **Record campaign state durably.** Track milestones, issue IDs, worktree paths, branches, and owned `job_id`s in Linear. When Linear MCP is unavailable, maintain a local ledger outside the repository (such as `~/.local/state/agy-mcp/factory-ledger.md` or the conversation artifact directory) so workers never commit it. Never rely on memory alone across days or compactions.
2. **Check quota before heavy waves.** Call `agy_usage` before launching parallel jobs or `swarm`/`boost`/`teamwork` waves. Use `priority: "optional"` for skippable work when a pool is low.
3. **Isolate every writer.** Give each mutating job its own git worktree (`cwd`) so concurrent workers never edit the same checkout. Remember child `agy` jobs run with `--dangerously-skip-permissions`: state exact scope, forbidden files, and verification commands in `prompt`, and never push or open PRs unless the user asked.
4. **Prevent pstack double-orchestration.** If `pstack` is installed, open every `agy_start` `prompt` with `Read <pstack-root>/skills/poteto-mode/worker.md before anything else.` so the child executes its slice instead of re-entering orchestrator mode.
5. **Launch and attach background waits.** Call `agy_start` for each independent work unit, record the returned `job_id`s, then call `agy_wait(job_id=...)` on each running job in the same wave. Because `agy_wait` runs with `"background": "always"`, it returns a background task ID immediately and wakes this session automatically when the job finishes. End your turn to sleep at zero tokens while jobs run.
6. **Steer without restarting.** Use `agy_steer(job_id=..., message=...)` to inject mid-flight corrections into a running job (delivered before its next model call via the plugin `PreInvocation` hook).
7. **Collect within 24 hours.** `agy-mcp` garbage-collects finished jobs after 24 hours (`JobTTL`). Once woken, read results from `agy_wait` or `agy_check(job_id=...)`, copy outcomes and SHAs into Linear, verify diffs and tests yourself, and advance the next wave.
8. **Recover after a restart.** Background `agy_wait` tasks do not survive a terminal restart, while detached `agy-mcp` jobs do. Read your owned `job_id`s from Linear (or the local ledger), check finished ones with `agy_check`, and re-attach `agy_wait` on any still-running `job_id`.

## Shared-host safety rules

- **Never call `agy_stop` with `all: true`.** That kills every running job on the machine, including other sessions' work. Always pass an explicit owned `job_id`.
- **Operate only on your own `job_id`s.** `agy_list(kind="jobs")` and `agy_check` are host-wide, and `agy_check` marks terminal jobs `collected`. Never call `agy_check` on another session's job.
- **No recursive `agy_start` inside children.** The plugin's `PreToolUse` guard blocks `agy_start`/`agy_run` inside child jobs (`AGYBOT_JOB_DIR` set) unless `AGY_MCP_ALLOW_NESTED=1` is explicitly exported.
- **Completion `Stop` hook.** The plugin tracks jobs started by this session (including in-process subagents) and reminds you on `Stop` if an owned job finished uncollected or is still running with no active background `agy_wait`. Set `AGY_MCP_DISABLE_STOP_HOOK=1` or create `~/.agents/agy-mcp-stop-hook-off` to disable that guard.
