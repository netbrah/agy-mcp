#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const PLUGIN_ROOT = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
);

const SAFE_ID = /^[A-Za-z0-9._-]+$/;
const START_TOOL_RE = /(?:^|_)agy_(start|run|run_sync)$/;
const START_TOOL_NAMES = new Set(["agy_start", "agy_run", "agy_run_sync"]);

function isSafeId(value) {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    value !== "." &&
    value !== ".." &&
    SAFE_ID.test(value)
  );
}

function isTruthy(value) {
  const normalized = (value ?? "").trim().toLowerCase();
  return normalized === "1" || normalized === "true";
}

function pickString(...values) {
  for (const value of values) {
    if (typeof value === "string" && value.length > 0) {
      return value;
    }
  }
  return "";
}

function parseEventArg(argv) {
  for (let i = 0; i < argv.length; i += 1) {
    if (argv[i] === "--event" && i + 1 < argv.length) {
      return argv[i + 1].trim().toLowerCase();
    }
    if (argv[i].startsWith("--event=")) {
      return argv[i].slice("--event=".length).trim().toLowerCase();
    }
  }
  return null;
}

async function readStdinJson() {
  if (process.stdin.isTTY) {
    return null;
  }
  process.stdin.setEncoding("utf8");
  let raw = "";
  for await (const chunk of process.stdin) {
    raw += chunk;
  }
  if (!raw.trim()) {
    return null;
  }
  try {
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed)
      ? parsed
      : null;
  } catch {
    return null;
  }
}

function resolveStateDir(env) {
  const explicit = (env.AGY_MCP_STATE_DIR ?? "").trim();
  if (explicit) {
    return path.resolve(explicit);
  }
  const xdg = (env.XDG_STATE_HOME ?? "").trim();
  const base = xdg || path.join(os.homedir(), ".local", "state");
  return path.resolve(path.join(base, "agy-mcp"));
}

function isExecutableFile(candidate) {
  if (!candidate) {
    return false;
  }
  try {
    const st = fs.statSync(candidate);
    if (!st.isFile()) {
      return false;
    }
    fs.accessSync(candidate, fs.constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function resolveAgyMcpBinary(env) {
  const candidates = [];
  if (env.AGY_MCP_BIN) {
    candidates.push(env.AGY_MCP_BIN);
  }
  candidates.push(path.join(PLUGIN_ROOT, "bin", "agy-mcp"));
  for (const dir of (env.PATH ?? "").split(path.delimiter)) {
    if (dir) {
      candidates.push(path.join(dir, "agy-mcp"));
    }
  }
  candidates.push(path.join(os.homedir(), ".local", "bin", "agy-mcp"));
  candidates.push("/opt/homebrew/bin/agy-mcp");
  for (const candidate of candidates) {
    if (isExecutableFile(candidate)) {
      return candidate;
    }
  }
  return null;
}

function isStartTool(toolCall) {
  if (!toolCall || typeof toolCall !== "object") {
    return false;
  }
  const name = toolCall.name;
  if (typeof name !== "string" || !name) {
    return false;
  }
  if (name === "call_mcp_tool") {
    const args = toolCall.args;
    const inner =
      args && typeof args === "object"
        ? pickString(args.ToolName, args.toolName)
        : "";
    return START_TOOL_NAMES.has(inner);
  }
  return START_TOOL_RE.test(name);
}

function writeAtomicJson(filePath, data) {
  const dir = path.dirname(filePath);
  const tmpName = `.tmp-${process.pid}-${crypto.randomBytes(6).toString("hex")}`;
  const tmpPath = path.join(dir, tmpName);
  fs.writeFileSync(tmpPath, `${JSON.stringify(data)}\n`, { mode: 0o600 });
  fs.chmodSync(tmpPath, 0o600);
  fs.renameSync(tmpPath, filePath);
}

function ensurePrivateDir(dirPath) {
  fs.mkdirSync(dirPath, { recursive: true, mode: 0o700 });
  fs.chmodSync(dirPath, 0o700);
}

function handlePreToolUse(input, env) {
  if (!isStartTool(input.toolCall)) {
    return {};
  }
  if (!env.AGYBOT_JOB_DIR) {
    return {};
  }
  if (isTruthy(env.AGY_MCP_ALLOW_NESTED)) {
    return {};
  }
  return {
    decision: "deny",
    reason:
      "Nested agy_start or agy_run inside an agy-mcp child job is blocked by default to prevent recursive fan-out. Set AGY_MCP_ALLOW_NESTED=1 to allow.",
  };
}

function extractJobId(result) {
  if (result && typeof result === "object" && !Array.isArray(result)) {
    if (isSafeId(result.job_id)) {
      return result.job_id;
    }
    if (
      result.structuredContent &&
      typeof result.structuredContent === "object" &&
      isSafeId(result.structuredContent.job_id)
    ) {
      return result.structuredContent.job_id;
    }
    return null;
  }
  if (typeof result !== "string" || !result.trim()) {
    return null;
  }
  let parsed;
  try {
    parsed = JSON.parse(result);
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return null;
  }
  if (isSafeId(parsed.job_id)) {
    return parsed.job_id;
  }
  if (
    parsed.structuredContent &&
    typeof parsed.structuredContent === "object" &&
    isSafeId(parsed.structuredContent.job_id)
  ) {
    return parsed.structuredContent.job_id;
  }
  return null;
}

function handlePostToolUse(input, env) {
  if (env.AGYBOT_JOB_DIR) {
    return {};
  }
  if (typeof input.error === "string" && input.error.length > 0) {
    return {};
  }
  if (!isStartTool(input.toolCall)) {
    return {};
  }
  const owner = pickString(input.rootConversationId, input.conversationId);
  if (!isSafeId(owner)) {
    return {};
  }
  const jobId = extractJobId(input.result);
  if (!jobId) {
    return {};
  }
  const stateDir = resolveStateDir(env);
  if (!fs.existsSync(stateDir)) {
    return {};
  }
  const sessionsRoot = path.join(stateDir, "agy-sessions");
  const sessionDir = path.join(sessionsRoot, owner);
  try {
    ensurePrivateDir(sessionsRoot);
    ensurePrivateDir(sessionDir);
    writeAtomicJson(path.join(sessionDir, `${jobId}.json`), {
      job_id: jobId,
      tool: input.toolCall.name,
      conversation_id: pickString(input.conversationId) || owner,
      recorded_at: new Date().toISOString(),
    });
  } catch {
    return {};
  }
  return {};
}

function isStopDisabled(env) {
  if (isTruthy(env.AGY_MCP_DISABLE_STOP_HOOK)) {
    return true;
  }
  return fs.existsSync(
    path.join(os.homedir(), ".agents", "agy-mcp-stop-hook-off"),
  );
}

function inspectJobStateFallback(jobDir) {
  const exitPath = path.join(jobDir, "exit_code");
  if (fs.existsSync(exitPath)) {
    try {
      const code = Number.parseInt(fs.readFileSync(exitPath, "utf8").trim(), 10);
      if (code === 0) {
        return "done";
      }
      if (code === 130 || code === 143) {
        return "cancelled";
      }
      return "failed";
    } catch {
      return "failed";
    }
  }
  const metaPath = path.join(jobDir, "meta.json");
  try {
    const meta = JSON.parse(fs.readFileSync(metaPath, "utf8"));
    const pid = meta?.pid;
    if (Number.isInteger(pid) && pid > 0) {
      try {
        process.kill(pid, 0);
        return "running";
      } catch (err) {
        if (err && err.code === "EPERM") {
          return "running";
        }
        return "failed";
      }
    }
  } catch {
    return "failed";
  }
  return "failed";
}

function inspectJobState(binary, stateDir, jobId, jobDir, env) {
  if (binary) {
    const childEnv = { ...env, AGY_MCP_STATE_DIR: stateDir };
    const res = spawnSync(binary, ["wait-job", "-timeout", "1ms", jobId], {
      env: childEnv,
      encoding: "utf8",
      timeout: 4000,
    });
    if (!res.error) {
      if (res.status === 3) {
        return "running";
      }
      if (res.status === 0) {
        return res.stdout.trim() || "done";
      }
    }
  }
  return inspectJobStateFallback(jobDir);
}

function safeUnlink(filePath) {
  try {
    fs.rmSync(filePath, { force: true });
  } catch {}
}

function handleStop(input, env) {
  if (env.AGYBOT_JOB_DIR || isStopDisabled(env)) {
    return {};
  }
  const owner = pickString(input.conversationId);
  if (!isSafeId(owner)) {
    return {};
  }
  if (input.rootConversationId && input.rootConversationId !== owner) {
    return {};
  }
  if (input.fullyIdle !== true) {
    return {};
  }
  if (input.terminationReason !== "NO_TOOL_CALL") {
    return {};
  }
  const stateDir = resolveStateDir(env);
  const sessionDir = path.join(stateDir, "agy-sessions", owner);
  if (!fs.existsSync(sessionDir)) {
    return {};
  }
  let entries;
  try {
    entries = fs
      .readdirSync(sessionDir)
      .filter((name) => !name.startsWith(".") && name.endsWith(".json"))
      .sort();
  } catch {
    return {};
  }
  const guardPath = path.join(sessionDir, ".guard.json");
  if (entries.length === 0) {
    safeUnlink(guardPath);
    return {};
  }

  const binary = resolveAgyMcpBinary(env);
  const uncollected = [];
  const unwatched = [];

  for (const name of entries) {
    const jobId = name.slice(0, -".json".length);
    const entryPath = path.join(sessionDir, name);
    if (!isSafeId(jobId)) {
      continue;
    }
    const jobDir = path.join(stateDir, "jobs", jobId);
    if (!fs.existsSync(jobDir)) {
      safeUnlink(entryPath);
      continue;
    }
    if (fs.existsSync(path.join(jobDir, "collected"))) {
      safeUnlink(entryPath);
      continue;
    }
    const state = inspectJobState(binary, stateDir, jobId, jobDir, env);
    if (state !== "running" && fs.existsSync(path.join(jobDir, "dismissed"))) {
      safeUnlink(entryPath);
      continue;
    }
    if (state === "running") {
      unwatched.push(jobId);
    } else {
      uncollected.push(`${jobId} (${state})`);
    }
  }

  if (uncollected.length === 0 && unwatched.length === 0) {
    safeUnlink(guardPath);
    return {};
  }

  const fingerprint = JSON.stringify({ uncollected, unwatched });
  try {
    const existing = JSON.parse(fs.readFileSync(guardPath, "utf8"));
    if (existing && existing.fingerprint === fingerprint) {
      return {};
    }
  } catch {}

  try {
    writeAtomicJson(guardPath, {
      fingerprint,
      updated_at: new Date().toISOString(),
    });
  } catch {
    if (input.continuationActive === true) {
      return {};
    }
  }

  const parts = [];
  if (uncollected.length > 0) {
    parts.push(
      `Finished agy-mcp job(s) have uncollected results: ${uncollected.join(", ")}. Call agy_check on each job_id to collect and record the outcome.`,
    );
  }
  if (unwatched.length > 0) {
    parts.push(
      `Running agy-mcp job(s) have no active background watcher: ${unwatched.join(", ")}. Call agy_wait on each job_id so completion wakes this session, or call agy_stop with an explicit job_id if no longer needed.`,
    );
  }
  return {
    decision: "continue",
    reason: parts.join(" "),
  };
}

function formatUtcNoMs() {
  return new Date().toISOString().replace(/\.\d{3}Z$/, "Z");
}

function runChildSteer(input, env) {
  const jobDir = (env.AGYBOT_JOB_DIR ?? "").trim();
  if (!jobDir) {
    emit({});
    return;
  }
  const conv = pickString(input.conversationId, input.conversation_id);
  const root = pickString(input.rootConversationId, input.root_conversation_id) || conv;
  const inboxDir = path.join(jobDir, "inbox");
  if (!fs.existsSync(inboxDir)) {
    emit({});
    return;
  }
  let names;
  try {
    names = fs
      .readdirSync(inboxDir)
      .filter((name) => !name.startsWith(".") && name.endsWith(".json"))
      .sort();
  } catch {
    emit({});
    return;
  }
  if (names.length === 0) {
    emit({});
    return;
  }

  const claimedDir = path.join(inboxDir, "claimed");
  const claimed = [];

  for (const name of names) {
    const src = path.join(inboxDir, name);
    let st;
    try {
      st = fs.lstatSync(src);
    } catch {
      continue;
    }
    if (!st.isFile()) {
      continue;
    }
    let parsed;
    try {
      parsed = JSON.parse(fs.readFileSync(src, "utf8"));
    } catch {
      continue;
    }
    if (
      !parsed ||
      typeof parsed !== "object" ||
      Array.isArray(parsed) ||
      typeof parsed.message !== "string"
    ) {
      continue;
    }
    const target =
      parsed.target === undefined || parsed.target === null
        ? ""
        : String(parsed.target);
    const matches = target === "" ? conv === root : target === conv;
    if (!matches) {
      continue;
    }
    try {
      ensurePrivateDir(claimedDir);
    } catch {
      continue;
    }
    const dst = path.join(claimedDir, name);
    try {
      fs.renameSync(src, dst);
    } catch {
      continue;
    }
    claimed.push({
      src,
      dst,
      id:
        parsed.id === undefined || parsed.id === null ? "" : String(parsed.id),
      message: parsed.message,
    });
  }

  if (claimed.length === 0) {
    emit({});
    return;
  }

  const payload = {
    injectSteps: claimed.map((item) => ({ userMessage: item.message })),
  };
  try {
    fs.writeFileSync(1, `${JSON.stringify(payload)}\n`);
  } catch {
    for (const item of claimed) {
      try {
        fs.renameSync(item.dst, item.src);
      } catch {}
    }
    return;
  }

  const eventsPath = path.join(jobDir, "events.ndjson");
  const ts = formatUtcNoMs();
  const lines = claimed
    .map((item) =>
      JSON.stringify({
        ts,
        kind: "steer_delivered",
        id: item.id,
        conversation_id: conv,
      }),
    )
    .join("\n");
  try {
    fs.appendFileSync(eventsPath, `${lines}\n`, { mode: 0o600 });
    fs.chmodSync(eventsPath, 0o600);
  } catch {}
}

function emit(payload) {
  process.stdout.write(`${JSON.stringify(payload)}\n`);
}

async function main() {
  const event = parseEventArg(process.argv.slice(2));
  if (!event) {
    emit({});
    return;
  }
  const input = await readStdinJson();
  if (input === null) {
    emit({});
    return;
  }
  if (event === "child-steer") {
    runChildSteer(input, process.env);
    return;
  }
  if (event === "pre-tool-use") {
    emit(handlePreToolUse(input, process.env));
    return;
  }
  if (event === "post-tool-use") {
    emit(handlePostToolUse(input, process.env));
    return;
  }
  if (event === "stop") {
    emit(handleStop(input, process.env));
    return;
  }
  emit({});
}

main().catch(() => {
  emit({});
});
