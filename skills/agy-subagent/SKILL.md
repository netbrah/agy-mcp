---
name: agy-subagent
description: Run Google Antigravity (agy) agents as background subagents from a Grok Bot - pick host (bot, mac, remote) and mode (plain, boost, swarm, teamwork, workflow), steer, stop, read quota. Use when delegating coding or research to agy.
---

# agy subagents

## route by host
- bot (this box): MCP tools agy_start / agy_check / agy_steer / agy_stop / agy_list / agy_usage.
- mac (M4 Max): run the agy-sub CLI through the desktop app's machine-targeted shell: agy-sub start --host bot --hook-env ~/.config/agy-bot-hook/<bot>.env ... (on the mac, "bot" means the mac itself). same verbs: check, steer, stop, usage, list. first time: agy-sub install-hooks --bot <bot>, then the owner fills WEBHOOK_URL and WEBHOOK_SECRET.
- remote (Google cloud): not available yet; use bot or mac.

## after starting
- do not poll. the done/failed webhook wakes you. progress pings (worker finished, leader paused, steer delivered) arrive at most once a minute.
- agy_check only when something looks stuck.
- agy_steer to add or correct instructions mid-run; it lands before the agent's next model call. use target=<conversation id> for one swarm worker.
- follow up a finished job with agy_start resume=<job_id>.

## pick a mode
- plain: one agent, one task. first try more effort before more agents (choosing-an-agent-pattern.md:21).
- boost: hard rather than broad - root-cause debugging, race conditions, algorithms, tightly coupled refactors (boost.md:67).
- swarm: broad work that splits cleanly across files, packages, test suites or questions (boost.md:68). costs quota much faster (swarm.md:11). ask for "the verifier on a different model" for cross-model review (swarm.md:179-185).
- teamwork: hours-to-days multi-milestone projects (boost.md:69). runs with [skip-interview]; write the full brief up front. "keep it small" picks the light path (teamwork.md:59).
- workflow: many independent pieces (one review per file) or staged steps; lighter models per step (dynamic-workflows.md:5,204).

## model, effort, quota
- check agy_usage first. two pools: Gemini Models and Claude and GPT models, each with weekly and 5-hour limits.
- gemini-4-neon-high for most work; xhigh on Neon/Hydrogen for the hardest; claude-opus-5-5-high for one hard piece when the Claude pool has room.
- priority=optional for skippable work (reviews, second opinions): it is refused when the pool is low.
