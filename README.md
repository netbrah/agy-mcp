<p align="center">
  <img src="assets/agy-mcp.svg" alt="agy-mcp Banner" width="100%">
</p>

<p align="center">
  <a href="https://github.com/tphakala/agy-mcp/actions/workflows/ci.yml"><img src="https://github.com/tphakala/agy-mcp/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/tphakala/agy-mcp/actions/workflows/codeql.yml"><img src="https://github.com/tphakala/agy-mcp/actions/workflows/codeql.yml/badge.svg" alt="CodeQL"></a>
  <a href="https://github.com/tphakala/agy-mcp/tags"><img src="https://img.shields.io/github/v/tag/tphakala/agy-mcp?label=version&sort=semver" alt="Version"></a>
  <a href="https://pkg.go.dev/github.com/tphakala/agy-mcp/v2"><img src="https://pkg.go.dev/badge/github.com/tphakala/agy-mcp/v2.svg" alt="Go Reference"></a>
  <a href="https://codecov.io/gh/tphakala/agy-mcp"><img src="https://codecov.io/gh/tphakala/agy-mcp/branch/main/graph/badge.svg" alt="Coverage"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/tphakala/agy-mcp" alt="License: MIT"></a>
  <a href="https://modelcontextprotocol.io"><img src="https://img.shields.io/badge/MCP-Protocol-00ADD8" alt="MCP Spec"></a>
  <a href="https://github.com/sponsors/tphakala"><img src="https://img.shields.io/github/sponsors/tphakala?logo=githubsponsors&color=ea4aaa&label=Sponsor" alt="Sponsor"></a>
</p>

An MCP (Model Context Protocol) server that wraps the [Antigravity CLI](https://antigravity.google) (`agy`), so any MCP client (Claude Code, Cursor, Cline and others) can hand work to `agy` and collect the result: peer reviews, second opinions, research, or a self-contained task running in the background.

## Why

Driving `agy` from a shell for automation has two recurring problems. `agy -p` reads stdin even when the prompt is on the command line, so it blocks forever on a pipe that never closes. And a review can run for many minutes, which outlives a client's tool-call timeout and leaves nothing to recover.

agy-mcp runs each prompt as a managed background job instead:

- **Results are not lost.** Output is captured to disk, so a run survives a client disconnect, a server restart or a crash. A run that fails still returns whatever text could be recovered.
- **No blocked calls.** Start a job and collect it later, or wait inline for a bounded time and pick it up again if it takes longer.
- **Threads continue.** Pass a `conversation_id` to follow up without restating the context.
- **Failures are machine-readable.** A quota wall, a timeout and an agy error each have their own stable reason.
- **Quota-aware.** See the remaining quota, and let optional work be skipped when it runs low.
- **Structured output.** Constrain a result to a JSON Schema.

## Install

```bash
brew install tphakala/tap/agy-mcp                 # macOS, Linux
go install github.com/tphakala/agy-mcp/v2@latest  # Linux, macOS, Windows; needs Go 1.27 or newer
```

Prebuilt binaries for Linux, macOS and Windows are on the [releases page](https://github.com/tphakala/agy-mcp/releases).

You also need **agy 1.1.15 or newer** on `PATH`, signed in. agy-mcp uses agy's own sign-in; for hosts without a browser see [Sign-in](doc/setup.md#sign-in). Run `agy-mcp doctor` to check the setup.

## Agent plugin

This fork is also an [Agent Plugin](https://agent-plugins.org/specification) and a native Google Antigravity plugin: `.antigravity-plugin/plugin.json`, `mcp_config.json`, `hooks.json`, and `skills/agy-factory/` for Antigravity (see [Antigravity plugin and factory harness](doc/antigravity.md)), plus root `plugin.json`, `mcp.json`, `.cursor-plugin/plugin.json`, and `skills/agy-subagent/` for Grok Bot and Cursor. Nothing here is published to a marketplace.

Three manifests describe the same plugin. Antigravity reads `.antigravity-plugin/plugin.json`, `mcp_config.json`, and `hooks.json` (see [doc/antigravity.md](doc/antigravity.md)). Portable Agent Plugins 1.0.0 clients read root `plugin.json` and `mcp.json`. That schema is closed, so the variables object lives at `extensions["com.cursor"].variables`, `cwd` is `${PLUGIN_ROOT}`, and `command` is `./scripts/agy-mcp-plugin`. Grok Build reads `.cursor-plugin/plugin.json`: the same name, description, version, and author name, with top-level `variables`, `skills` set to `./skills`, and an inline MCP server whose `command` and `cwd` use `${CURSOR_PLUGIN_ROOT}`. That inline `mcpServers` entry overrides root `mcp.json` for Grok Build, which does not expand `${PLUGIN_ROOT}`. The Cursor author object allows `name` and `email` only, so the mirror keeps the name and omits the root manifest's `url`. Secrets are only `${AGY_BOT}`, `${WEBHOOK_URL}`, and `${WEBHOOK_SECRET}` placeholders. No secret values are in the repo.

### Per-bot setup

Create the env file for that bot, mode 600, and set the plugin variable `AGY_BOT` to the file's name without `.env`. Every bot uses the same plugin with its own `AGY_BOT`.

```bash
mkdir -p ~/.config/agy-bot-hook
install -m 600 /dev/null ~/.config/agy-bot-hook/mybot.env
cat > ~/.config/agy-bot-hook/mybot.env <<'EOF'
WEBHOOK_URL=
WEBHOOK_SECRET=
BOT=mybot
EOF
chmod 600 ~/.config/agy-bot-hook/mybot.env
```

Fill `WEBHOOK_URL` and `WEBHOOK_SECRET` in that file. Do not commit it.

Resolution order, in `agy-mcp` and `agy-sub`:

1. `AGY_BOT_HOOK_ENV`, when set, is the env file. It must exist and be mode 600.
2. Otherwise `AGY_BOT` selects `~/.config/agy-bot-hook/${AGY_BOT}.env`. A file that exists and is not mode 600 is a startup error (`chmod 600` the file). `notify.sh` also refuses to post and writes that error to stderr.
3. If `AGY_BOT` is set and the file is absent, the process falls back to `WEBHOOK_URL`, `WEBHOOK_SECRET`, and `BOT` (BOT defaults to `AGY_BOT`). Those values are not written to disk. Set them as the optional plugin variables, or export them. A value that is still the literal `${NAME}` is treated as unset.

`AGY_BOT` must be a single file name (letters, digits, `.`, `_`, `-`).

### Prove it locally

Build the server, copy the plugin into the local plugin directory, validate both JSON files, and list tools over stdio. `./scripts/agy-mcp-plugin` is the stdio command: it execs `bin/agy-mcp`, then `agy-mcp` on `PATH`, and otherwise runs `go build`.

```bash
go build -o bin/agy-mcp .
mkdir -p ~/.cursor/plugins/local/agy-mcp/bin
cp plugin.json mcp.json ~/.cursor/plugins/local/agy-mcp/
cp -a skills scripts ~/.cursor/plugins/local/agy-mcp/
cp bin/agy-mcp ~/.cursor/plugins/local/agy-mcp/bin/
chmod 755 ~/.cursor/plugins/local/agy-mcp/scripts/agy-mcp-plugin

# Schemas: https://agent-plugins.org/schemas/1.0.0/plugin.schema.json
#          https://agent-plugins.org/schemas/1.0.0/mcp.schema.json
python3 - <<'PY'
import json, urllib.request
from jsonschema import Draft202012Validator
for name in ("plugin.json", "mcp.json"):
    doc = json.load(open(name))
    schema = json.load(urllib.request.urlopen(doc["$schema"]))
    Draft202012Validator(schema).validate(doc)
    print(name, "ok")
PY

# initialize + tools/list. Read each response before closing stdin.
# Unset AGY_BOT so a missing env file is not required.
python3 - <<'PY'
import json, os, subprocess
env = os.environ.copy()
for key in ("AGY_BOT", "AGY_BOT_HOOK_ENV", "AGY_BOT_HOOK_FROM_ENV"):
    env.pop(key, None)
proc = subprocess.Popen(["./scripts/agy-mcp-plugin"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)

def send(msg):
    proc.stdin.write((json.dumps(msg) + "\n").encode())
    proc.stdin.flush()

send({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "proof", "version": "0"}}})
print(proc.stdout.readline().decode())
send({"jsonrpc": "2.0", "method": "notifications/initialized"})
send({"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
listed = json.loads(proc.stdout.readline())
proc.stdin.close()
proc.wait(timeout=5)
for tool in listed["result"]["tools"]:
    print(tool["name"])
PY
```

A conforming Agent Plugins client expands `${PLUGIN_ROOT}` in `cwd` and resolves `./scripts/agy-mcp-plugin` against the plugin root. The command field is not expanded. Grok Build expands `${CURSOR_PLUGIN_ROOT}` in the mirror's `command` and `cwd` (plugin reference checked 2026-12-14) and does not expand `${PLUGIN_ROOT}`. The 1.0.0 `mcp.schema.json` rejects `${CURSOR_PLUGIN_ROOT}` in `cwd`, so that placeholder stays in `.cursor-plugin/plugin.json` only.

## Use

In Claude Code:

```bash
claude mcp add agy -- agy-mcp
```

In any other MCP client:

```json
{
  "mcpServers": {
    "agy": { "command": "agy-mcp" }
  }
}
```

Then ask for what you want ("have agy review this branch"), or call a tool directly:

```
agy_run_sync(
  prompt: "Review the changes on this branch against main for bugs. Do not modify any files.",
  cwd: "/path/to/repo"
)
```

> **A run can modify your files.** agy is started with `--dangerously-skip-permissions`, so asking it not to edit is a request, not a limit. It also loads the project's `AGENTS.md` and agy hooks; [`isolated`](doc/runs.md#project-rules-and-hooks) keeps those out.

## Documentation

- [Tools](doc/tools.md): starting, waiting for and cancelling runs, checking quota, listing models, agents and sessions, and every parameter
- [How runs behave](doc/runs.md): writing prompts that return an answer, project rules and isolation, conversations and concurrency
- [Results and failures](doc/results.md): partial results, failure reasons and how to recover
- [Setup and configuration](doc/setup.md): agy versions, platforms, environment variables, sign-in, HTTP mode, verifying a download
- [Completion wake for Claude Code](doc/claude-code.md): a hook that wakes Claude when a job finishes, so it does not have to poll
- [Upgrading](doc/upgrading.md): from v1 and from early v2 releases
- [AGENTS.md](AGENTS.md): building, testing and contributing
- [Agent plugin](#agent-plugin): install the same MCP server and skill for any bot, with per-bot `AGY_BOT`

## Sponsor

agy-mcp is maintained in my own time. If it is useful to you or your project, you can support continued maintenance through GitHub Sponsors; sponsorship is entirely optional and never gates any feature.

[![Sponsor on GitHub](https://img.shields.io/github/sponsors/tphakala?logo=githubsponsors&color=ea4aaa&label=Sponsor%20%40tphakala)](https://github.com/sponsors/tphakala)

## License

MIT. See [LICENSE](LICENSE).
