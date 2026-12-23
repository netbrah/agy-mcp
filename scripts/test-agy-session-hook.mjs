import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const REPO_ROOT = path.resolve(
  path.dirname(fileURLToPath(import.meta.url)),
  "..",
);
const HOOK_SCRIPT = path.join(REPO_ROOT, "scripts", "agy-session-hook.mjs");
const GUARD_WRAPPER = path.join(REPO_ROOT, "scripts", "agy-child-guard.sh");
const STEER_WRAPPER = path.join(REPO_ROOT, "scripts", "agy-child-steer.sh");
const DEFAULT_HOME = fs.mkdtempSync(
  path.join(os.tmpdir(), "agy-mcp-hook-home-"),
);

test.after(() => {
  fs.rmSync(DEFAULT_HOME, { recursive: true, force: true });
});

function mkTempDir(prefix) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  fs.chmodSync(dir, 0o700);
  return dir;
}

function runHook({ args = [], stdin = "", env = {}, cwd = os.tmpdir() } = {}) {
  const cleanEnv = {
    PATH: process.env.PATH,
    HOME: DEFAULT_HOME,
  };
  for (const [k, v] of Object.entries(env)) {
    if (v !== undefined) {
      cleanEnv[k] = v;
    }
  }
  const res = spawnSync(process.execPath, [HOOK_SCRIPT, ...args], {
    input: stdin,
    encoding: "utf8",
    cwd,
    env: cleanEnv,
  });
  assert.equal(res.error, undefined);
  assert.equal(res.status, 0, `stderr: ${res.stderr}`);
  assert.equal(res.stderr, "");
  assert.ok(res.stdout.endsWith("\n"), "stdout must end with newline");
  return JSON.parse(res.stdout.trim());
}

function writeFakeWaitBinary(dir, behaviorScript) {
  const binPath = path.join(dir, "fake-agy-mcp");
  fs.writeFileSync(binPath, `#!/bin/sh\n${behaviorScript}\n`, { mode: 0o755 });
  fs.chmodSync(binPath, 0o755);
  return binPath;
}

function makeJobDir(stateDir, jobId, { exitCode, pid, collected, dismissed } = {}) {
  const jobDir = path.join(stateDir, "jobs", jobId);
  fs.mkdirSync(jobDir, { recursive: true, mode: 0o700 });
  fs.writeFileSync(
    path.join(jobDir, "meta.json"),
    JSON.stringify({ id: jobId, pid: pid ?? 9999999 }),
  );
  if (exitCode !== undefined) {
    fs.writeFileSync(path.join(jobDir, "exit_code"), `${exitCode}\n`);
  }
  if (collected) {
    fs.writeFileSync(path.join(jobDir, "collected"), "");
  }
  if (dismissed) {
    fs.writeFileSync(path.join(jobDir, "dismissed"), "");
  }
  return jobDir;
}

test("missing event or malformed/empty/non-object stdin fails open to {}", () => {
  assert.deepEqual(runHook({ stdin: "{}" }), {});
  assert.deepEqual(runHook({ args: ["--event", "unknown"], stdin: "{}" }), {});
  for (const ev of ["pre-tool-use", "post-tool-use", "stop", "child-steer"]) {
    for (const stdin of ["", "   \n", "{bad", "[]", "null", "\"str\""]) {
      assert.deepEqual(runHook({ args: ["--event", ev], stdin }), {});
    }
  }
});

test("pre-tool-use denies nested agy_start/agy_run in child jobs unless AGY_MCP_ALLOW_NESTED=1", () => {
  const eager = JSON.stringify({
    toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: { prompt: "hi" } },
  });
  const lazy = JSON.stringify({
    toolCall: {
      name: "call_mcp_tool",
      args: { ServerName: "agy-mcp_agy", ToolName: "agy_run", Arguments: {} },
    },
  });
  const other = JSON.stringify({
    toolCall: { name: "mcp_agy-mcp_agy_agy_check", args: { job_id: "j1" } },
  });

  assert.deepEqual(runHook({ args: ["--event", "pre-tool-use"], stdin: eager }), {});
  assert.deepEqual(
    runHook({
      args: ["--event", "pre-tool-use"],
      stdin: other,
      env: { AGYBOT_JOB_DIR: "/tmp/job" },
    }),
    {},
  );

  for (const stdin of [eager, lazy]) {
    const denied = runHook({
      args: ["--event", "pre-tool-use"],
      stdin,
      env: { AGYBOT_JOB_DIR: "/tmp/job" },
    });
    assert.equal(denied.decision, "deny");
    assert.match(denied.reason, /AGY_MCP_ALLOW_NESTED=1/);

    const allowed = runHook({
      args: ["--event", "pre-tool-use"],
      stdin,
      env: { AGYBOT_JOB_DIR: "/tmp/job", AGY_MCP_ALLOW_NESTED: "1" },
    });
    assert.deepEqual(allowed, {});
  }
});

test("post-tool-use tracks eager and lazy jobs under rootConversationId with private modes and rejects unsafe ids", () => {
  const stateDir = mkTempDir("agy-mcp-track-");
  try {
    const eagerPayload = {
      conversationId: "subagent-1",
      rootConversationId: "root-conv-1",
      error: "",
      toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
      result: JSON.stringify({ job_id: "job-from-subagent", state: "running" }),
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(eagerPayload),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const lazyPayload = {
      conversationId: "root-conv-1",
      rootConversationId: "root-conv-1",
      error: "",
      toolCall: {
        name: "call_mcp_tool",
        args: { ToolName: "agy_run_sync", Arguments: {} },
      },
      result: JSON.stringify({ job_id: "job-from-lazy", state: "running" }),
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(lazyPayload),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const traversalPayload = {
      conversationId: "../escape",
      error: "",
      toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
      result: JSON.stringify({ job_id: "../bad", state: "running" }),
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(traversalPayload),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const errPayload = {
      conversationId: "root-conv-1",
      error: "boom",
      toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
      result: JSON.stringify({ job_id: "job-errored", state: "running" }),
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(errPayload),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const sessionDir = path.join(stateDir, "agy-sessions", "root-conv-1");
    assert.equal(fs.statSync(sessionDir).mode & 0o777, 0o700);
    const files = fs.readdirSync(sessionDir).sort();
    assert.deepEqual(files, ["job-from-lazy.json", "job-from-subagent.json"]);
    assert.equal(
      fs.statSync(path.join(sessionDir, "job-from-subagent.json")).mode & 0o777,
      0o600,
    );
  } finally {
    fs.rmSync(stateDir, { recursive: true, force: true });
  }
});

test("stop hook enforces completion only for owned root session, uses wait-job parity, and deduplicates by fingerprint", () => {
  const stateDir = mkTempDir("agy-mcp-stop-");
  const binDir = mkTempDir("agy-mcp-bin-");
  try {
    const fakeBin = writeFakeWaitBinary(
      binDir,
      `
job="$4"
case "$job" in
  job-running) exit 3 ;;
  job-done-uncollected) echo "done"; exit 0 ;;
  job-crashed) echo "failed"; exit 0 ;;
  job-done-collected) echo "done"; exit 0 ;;
  job-cancelled-dismissed) echo "cancelled"; exit 0 ;;
  job-cancelled-undismissed) echo "cancelled"; exit 0 ;;
  *) exit 1 ;;
esac
`,
    );

    makeJobDir(stateDir, "job-running");
    makeJobDir(stateDir, "job-done-uncollected", { exitCode: 0 });
    makeJobDir(stateDir, "job-crashed");
    makeJobDir(stateDir, "job-done-collected", { exitCode: 0, collected: true });
    makeJobDir(stateDir, "job-cancelled-dismissed", { exitCode: 143, dismissed: true });
    makeJobDir(stateDir, "job-cancelled-undismissed", { exitCode: 143, dismissed: false });

    const env = { AGY_MCP_STATE_DIR: stateDir, AGY_MCP_BIN: fakeBin };
    for (const id of [
      "job-running",
      "job-done-uncollected",
      "job-crashed",
      "job-done-collected",
      "job-cancelled-dismissed",
      "job-cancelled-undismissed",
      "job-gcd",
    ]) {
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify({
          conversationId: "root-a",
          rootConversationId: "root-a",
          error: "",
          toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
          result: JSON.stringify({ job_id: id, state: "running" }),
        }),
        env,
      });
    }

    assert.deepEqual(
      runHook({
        args: ["--event", "stop"],
        stdin: JSON.stringify({
          conversationId: "root-a",
          rootConversationId: "root-a",
          fullyIdle: false,
          terminationReason: "NO_TOOL_CALL",
        }),
        env,
      }),
      {},
    );

    assert.deepEqual(
      runHook({
        args: ["--event", "stop"],
        stdin: JSON.stringify({
          conversationId: "root-a",
          rootConversationId: "root-a",
          fullyIdle: true,
          terminationReason: "USER_CANCELED",
        }),
        env,
      }),
      {},
    );

    assert.deepEqual(
      runHook({
        args: ["--event", "stop"],
        stdin: JSON.stringify({
          conversationId: "sub-a",
          rootConversationId: "root-a",
          fullyIdle: true,
          terminationReason: "NO_TOOL_CALL",
        }),
        env,
      }),
      {},
    );

    assert.deepEqual(
      runHook({
        args: ["--event", "stop"],
        stdin: JSON.stringify({
          conversationId: "root-b",
          rootConversationId: "root-b",
          fullyIdle: true,
          terminationReason: "NO_TOOL_CALL",
        }),
        env,
      }),
      {},
    );

    const first = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-a",
        rootConversationId: "root-a",
        fullyIdle: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env,
    });
    assert.equal(first.decision, "continue");
    assert.match(first.reason, /job-done-uncollected \(done\)/);
    assert.match(first.reason, /job-crashed \(failed\)/);
    assert.match(first.reason, /job-cancelled-undismissed \(cancelled\)/);
    assert.match(first.reason, /job-running/);
    assert.ok(!first.reason.includes("job-done-collected"));
    assert.ok(!first.reason.includes("job-cancelled-dismissed"));
    assert.ok(!first.reason.includes("job-gcd"));

    const secondSameState = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-a",
        rootConversationId: "root-a",
        fullyIdle: true,
        continuationActive: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env,
    });
    assert.deepEqual(secondSameState, {});

    fs.writeFileSync(path.join(stateDir, "jobs", "job-done-uncollected", "collected"), "");
    const changedState = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-a",
        rootConversationId: "root-a",
        fullyIdle: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env,
    });
    assert.equal(changedState.decision, "continue");
    assert.ok(!changedState.reason.includes("job-done-uncollected"));
    assert.match(changedState.reason, /job-crashed \(failed\)/);

    for (const id of ["job-crashed", "job-cancelled-undismissed", "job-running"]) {
      fs.writeFileSync(path.join(stateDir, "jobs", id, "collected"), "");
    }
    const allClear = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-a",
        rootConversationId: "root-a",
        fullyIdle: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env,
    });
    assert.deepEqual(allClear, {});
  } finally {
    fs.rmSync(stateDir, { recursive: true, force: true });
    fs.rmSync(binDir, { recursive: true, force: true });
  }
});

test("stop hook never creates missing stateDir and respects env and sentinel opt-outs", () => {
  const tempHome = mkTempDir("agy-mcp-optout-");
  const missingState = path.join(tempHome, "does-not-exist");
  try {
    assert.deepEqual(
      runHook({
        args: ["--event", "stop"],
        stdin: JSON.stringify({
          conversationId: "root-x",
          fullyIdle: true,
          terminationReason: "NO_TOOL_CALL",
        }),
        env: { HOME: tempHome, AGY_MCP_STATE_DIR: missingState },
      }),
      {},
    );
    assert.equal(fs.existsSync(missingState), false);

    const stateDir = mkTempDir("agy-mcp-optout-state-");
    try {
      makeJobDir(stateDir, "job-1", { exitCode: 0 });
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify({
          conversationId: "root-x",
          error: "",
          toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
          result: JSON.stringify({ job_id: "job-1", state: "running" }),
        }),
        env: { HOME: tempHome, AGY_MCP_STATE_DIR: stateDir },
      });

      assert.deepEqual(
        runHook({
          args: ["--event", "stop"],
          stdin: JSON.stringify({
            conversationId: "root-x",
            fullyIdle: true,
            terminationReason: "NO_TOOL_CALL",
          }),
          env: {
            HOME: tempHome,
            AGY_MCP_STATE_DIR: stateDir,
            AGY_MCP_DISABLE_STOP_HOOK: "1",
          },
        }),
        {},
      );

      fs.mkdirSync(path.join(tempHome, ".agents"), { recursive: true });
      fs.writeFileSync(
        path.join(tempHome, ".agents", "agy-mcp-stop-hook-off"),
        "",
      );
      assert.deepEqual(
        runHook({
          args: ["--event", "stop"],
          stdin: JSON.stringify({
            conversationId: "root-x",
            fullyIdle: true,
            terminationReason: "NO_TOOL_CALL",
          }),
          env: { HOME: tempHome, AGY_MCP_STATE_DIR: stateDir },
        }),
        {},
      );
    } finally {
      fs.rmSync(stateDir, { recursive: true, force: true });
    }
  } finally {
    fs.rmSync(tempHome, { recursive: true, force: true });
  }
});

test("child-steer wrapper fast-paths outside job and delivers matching inbox messages atomically once", () => {
  const fast = spawnSync(STEER_WRAPPER, [], {
    input: JSON.stringify({ conversationId: "root-1" }),
    encoding: "utf8",
    env: { PATH: process.env.PATH, HOME: DEFAULT_HOME },
  });
  assert.equal(fast.status, 0);
  assert.deepEqual(JSON.parse(fast.stdout.trim()), {});

  const jobDir = mkTempDir("agy-mcp-steer-");
  try {
    const inboxDir = path.join(jobDir, "inbox");
    fs.mkdirSync(inboxDir, { recursive: true, mode: 0o700 });
    fs.writeFileSync(
      path.join(inboxDir, ".steer-tmp.json"),
      JSON.stringify({ id: "tmp", message: "ignore dotfile", target: "" }),
    );
    fs.writeFileSync(
      path.join(inboxDir, "001-bad.json"),
      JSON.stringify({ id: "bad", message: 123, target: "" }),
    );
    fs.writeFileSync(
      path.join(inboxDir, "002-root.json"),
      JSON.stringify({ id: "m1", message: "Focus on tests", target: "" }),
    );
    fs.writeFileSync(
      path.join(inboxDir, "003-worker.json"),
      JSON.stringify({ id: "m2", message: "Worker note", target: "worker-7" }),
    );

    const rootOut = spawnSync(STEER_WRAPPER, [], {
      input: JSON.stringify({
        conversationId: "root-1",
        rootConversationId: "root-1",
      }),
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: DEFAULT_HOME,
        AGYBOT_JOB_DIR: jobDir,
      },
    });
    assert.equal(rootOut.status, 0);
    assert.deepEqual(JSON.parse(rootOut.stdout.trim()), {
      injectSteps: [{ userMessage: "Focus on tests" }],
    });

    const rootRepeat = spawnSync(STEER_WRAPPER, [], {
      input: JSON.stringify({
        conversationId: "root-1",
        rootConversationId: "root-1",
      }),
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: DEFAULT_HOME,
        AGYBOT_JOB_DIR: jobDir,
      },
    });
    assert.equal(rootRepeat.status, 0);
    assert.deepEqual(JSON.parse(rootRepeat.stdout.trim()), {});

    const workerOut = spawnSync(STEER_WRAPPER, [], {
      input: JSON.stringify({
        conversationId: "worker-7",
        rootConversationId: "root-1",
      }),
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: DEFAULT_HOME,
        AGYBOT_JOB_DIR: jobDir,
      },
    });
    assert.equal(workerOut.status, 0);
    assert.deepEqual(JSON.parse(workerOut.stdout.trim()), {
      injectSteps: [{ userMessage: "Worker note" }],
    });

    assert.ok(fs.existsSync(path.join(inboxDir, "001-bad.json")));
    assert.ok(fs.existsSync(path.join(inboxDir, ".steer-tmp.json")));
    assert.ok(fs.existsSync(path.join(inboxDir, "claimed", "002-root.json")));
    assert.ok(fs.existsSync(path.join(inboxDir, "claimed", "003-worker.json")));

    const events = fs
      .readFileSync(path.join(jobDir, "events.ndjson"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    assert.equal(events.length, 2);
    assert.equal(events[0].kind, "steer_delivered");
    assert.equal(events[0].id, "m1");
    assert.equal(events[0].conversation_id, "root-1");
    assert.match(events[0].ts, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/);
    assert.equal(events[1].id, "m2");
    assert.equal(events[1].conversation_id, "worker-7");
  } finally {
    fs.rmSync(jobDir, { recursive: true, force: true });
  }
});

test("post-tool-use accepts captured agy 1.6.2 eager PostToolUse payload and structuredContent object", () => {
  const stateDir = mkTempDir("agy-mcp-fixture-");
  try {
    const capturedAgy162 = {
      artifactDirectoryPath: "/tmp/brain/a68c6266-968e-4f4a-869e-991bba3b5fe6",
      conversationId: "a68c6266-968e-4f4a-869e-991bba3b5fe6",
      cwd: "/tmp/work",
      error: "",
      hookEventName: "PostToolUse",
      modelName: "gemini-4-neon-high",
      result:
        '{"conversation_id":"8548e918-5a38-4684-9e99-7676e62139d0","host":"bot","job_id":"1797974267409294000-1b49567cab05e51d7ca393c5","mode":"plain","state":"running"}',
      rootConversationId: "a68c6266-968e-4f4a-869e-991bba3b5fe6",
      stepIdx: 2,
      toolCall: {
        args: { cwd: "/tmp/work", mode: "plain", prompt: "Reply OK" },
        id: "call_14212515002254761519",
        name: "mcp_agy-mcp_agy_agy_start",
      },
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(capturedAgy162),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const objectResult = {
      conversationId: "a68c6266-968e-4f4a-869e-991bba3b5fe6",
      error: "",
      toolCall: {
        name: "call_mcp_tool",
        args: { ToolName: "agy_run", Arguments: {} },
      },
      result: { structuredContent: { job_id: "job-structured-1" } },
    };
    assert.deepEqual(
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify(objectResult),
        env: { AGY_MCP_STATE_DIR: stateDir },
      }),
      {},
    );

    const files = fs
      .readdirSync(
        path.join(
          stateDir,
          "agy-sessions",
          "a68c6266-968e-4f4a-869e-991bba3b5fe6",
        ),
      )
      .sort();
    assert.deepEqual(files, [
      "1797974267409294000-1b49567cab05e51d7ca393c5.json",
      "job-structured-1.json",
    ]);
  } finally {
    fs.rmSync(stateDir, { recursive: true, force: true });
  }
});

test("stop hook falls back to file inspection on wait-job exit 1 and when binary is absent, and skips dismissed terminal jobs", () => {
  const stateDir = mkTempDir("agy-mcp-fallback-");
  const binDir = mkTempDir("agy-mcp-errbin-");
  try {
    const errBin = writeFakeWaitBinary(binDir, "exit 1");
    makeJobDir(stateDir, "job-done-fallback", { exitCode: 0 });
    makeJobDir(stateDir, "job-live-pid", { pid: process.pid });
    makeJobDir(stateDir, "job-dead-pid", { pid: 9999999 });
    makeJobDir(stateDir, "job-dismissed-failed", { exitCode: 1, dismissed: true });

    const envWithErrBin = { AGY_MCP_STATE_DIR: stateDir, AGY_MCP_BIN: errBin };
    for (const id of [
      "job-done-fallback",
      "job-live-pid",
      "job-dead-pid",
      "job-dismissed-failed",
    ]) {
      runHook({
        args: ["--event", "post-tool-use"],
        stdin: JSON.stringify({
          conversationId: "root-fb",
          rootConversationId: "root-fb",
          error: "",
          toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
          result: JSON.stringify({ job_id: id, state: "running" }),
        }),
        env: envWithErrBin,
      });
    }

    const resErrBin = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-fb",
        rootConversationId: "root-fb",
        fullyIdle: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env: envWithErrBin,
    });
    assert.equal(resErrBin.decision, "continue");
    assert.match(resErrBin.reason, /job-done-fallback \(done\)/);
    assert.match(resErrBin.reason, /job-dead-pid \(failed\)/);
    assert.match(resErrBin.reason, /job-live-pid/);
    assert.ok(!resErrBin.reason.includes("job-dismissed-failed"));

    fs.rmSync(
      path.join(stateDir, "agy-sessions", "root-fb", ".guard.json"),
      { force: true },
    );
    const resNoBin = runHook({
      args: ["--event", "stop"],
      stdin: JSON.stringify({
        conversationId: "root-fb",
        rootConversationId: "root-fb",
        fullyIdle: true,
        terminationReason: "NO_TOOL_CALL",
      }),
      env: { AGY_MCP_STATE_DIR: stateDir, PATH: "/nonexistent" },
    });
    assert.equal(resNoBin.decision, "continue");
    assert.match(resNoBin.reason, /job-done-fallback \(done\)/);
    assert.match(resNoBin.reason, /job-live-pid/);
  } finally {
    fs.rmSync(stateDir, { recursive: true, force: true });
    fs.rmSync(binDir, { recursive: true, force: true });
  }
});

test("guard wrapper fast-paths outside child job and denies inside child job, and steer matches scalar target/id and empty message", () => {
  const fast = spawnSync(GUARD_WRAPPER, [], {
    input: JSON.stringify({
      toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
    }),
    encoding: "utf8",
    env: { PATH: process.env.PATH, HOME: DEFAULT_HOME },
  });
  assert.equal(fast.status, 0);
  assert.deepEqual(JSON.parse(fast.stdout.trim()), {});

  const denied = spawnSync(GUARD_WRAPPER, [], {
    input: JSON.stringify({
      toolCall: { name: "mcp_agy-mcp_agy_agy_start", args: {} },
    }),
    encoding: "utf8",
    env: { PATH: process.env.PATH, HOME: DEFAULT_HOME, AGYBOT_JOB_DIR: "/tmp/j" },
  });
  assert.equal(denied.status, 0);
  assert.equal(JSON.parse(denied.stdout.trim()).decision, "deny");

  const jobDir = mkTempDir("agy-mcp-steer-parity-");
  try {
    const inboxDir = path.join(jobDir, "inbox");
    fs.mkdirSync(inboxDir, { recursive: true, mode: 0o700 });
    fs.writeFileSync(
      path.join(inboxDir, "001-numtarget.json"),
      JSON.stringify({ id: 42, message: "for 123 only", target: 123 }),
    );
    fs.writeFileSync(
      path.join(inboxDir, "002-empty.json"),
      JSON.stringify({ id: 7, message: "", target: "" }),
    );

    const rootOut = spawnSync(STEER_WRAPPER, [], {
      input: JSON.stringify({
        conversationId: "root-1",
        rootConversationId: "root-1",
      }),
      encoding: "utf8",
      env: { PATH: process.env.PATH, HOME: DEFAULT_HOME, AGYBOT_JOB_DIR: jobDir },
    });
    assert.equal(rootOut.status, 0);
    assert.deepEqual(JSON.parse(rootOut.stdout.trim()), {
      injectSteps: [{ userMessage: "" }],
    });
    assert.ok(fs.existsSync(path.join(inboxDir, "001-numtarget.json")));
  } finally {
    fs.rmSync(jobDir, { recursive: true, force: true });
  }
});

test("agy-mcp-plugin serves zero-tool stdio stub in child jobs unless AGY_MCP_ALLOW_NESTED=1", () => {
  const launcher = path.join(REPO_ROOT, "scripts", "agy-mcp-plugin");
  const stubInput = [
    "{not json",
    JSON.stringify({ jsonrpc: "2.0", id: 99, result: {} }),
    JSON.stringify({ jsonrpc: "2.0", id: 0, method: "initialize", params: { protocolVersion: "2025-03-26" } }),
    JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }),
    JSON.stringify({ jsonrpc: "2.0", id: null, method: "tools/list" }),
    JSON.stringify({ jsonrpc: "2.0", id: 2, method: "resources/list" }),
    JSON.stringify({ jsonrpc: "2.0", id: 3, method: "prompts/list" }),
    JSON.stringify({ jsonrpc: "2.0", id: 4, method: "ping" }),
    JSON.stringify({ jsonrpc: "2.0", id: 5, method: "unknown/method" }),
  ].join("\n") + "\n";

  const childRun = spawnSync("sh", [launcher], {
    input: stubInput,
    encoding: "utf8",
    env: {
      PATH: process.env.PATH,
      HOME: DEFAULT_HOME,
      AGYBOT_JOB_DIR: "/tmp/fake-child-job",
      AGY_MCP_BIN: "/nonexistent/agy-mcp",
    },
  });
  assert.equal(childRun.status, 0);
  const replies = childRun.stdout.trim().split("\n").map((l) => JSON.parse(l));
  assert.equal(replies.length, 6);
  assert.equal(replies[0].id, 0);
  assert.equal(replies[0].result.protocolVersion, "2025-03-26");
  assert.equal(replies[0].result.serverInfo.name, "agy-mcp-noop");
  assert.equal(replies[1].id, null);
  assert.deepEqual(replies[1].result.tools, []);
  assert.deepEqual(replies[2].result.resources, []);
  assert.deepEqual(replies[3].result.prompts, []);
  assert.deepEqual(replies[4].result, {});
  assert.equal(replies[5].error.code, -32601);

  const binDir = mkTempDir("agy-mcp-allow-nested-");
  try {
    const fakeBin = path.join(binDir, "fake-agy-mcp");
    fs.writeFileSync(
      fakeBin,
      "#!/bin/sh\nprintf 'nested:%s\\n' \"${AGY_MCP_USAGE_INTERVAL:-unset}\"\n",
      { mode: 0o755 },
    );
    const nestedRun = spawnSync("sh", [launcher], {
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: DEFAULT_HOME,
        AGYBOT_JOB_DIR: "/tmp/fake-child-job",
        AGY_MCP_ALLOW_NESTED: "1",
        AGY_MCP_BIN: fakeBin,
      },
    });
    assert.equal(nestedRun.status, 0);
    assert.equal(nestedRun.stdout.trim(), "nested:0");

    const nestedTrueRun = spawnSync("sh", [launcher], {
      encoding: "utf8",
      env: {
        PATH: process.env.PATH,
        HOME: DEFAULT_HOME,
        AGYBOT_JOB_DIR: "/tmp/fake-child-job",
        AGY_MCP_ALLOW_NESTED: "TRUE",
        AGY_MCP_BIN: fakeBin,
      },
    });
    assert.equal(nestedTrueRun.status, 0);
    assert.equal(nestedTrueRun.stdout.trim(), "nested:0");

    const noNodeDir = mkTempDir("agy-mcp-no-node-");
    try {
      const dirnamePath = "/usr/bin/dirname";
      if (fs.existsSync(dirnamePath)) {
        fs.symlinkSync(dirnamePath, path.join(noNodeDir, "dirname"));
      }
      const noNodeRun = spawnSync("/bin/sh", [launcher], {
        encoding: "utf8",
        env: {
          PATH: noNodeDir,
          HOME: DEFAULT_HOME,
          AGYBOT_JOB_DIR: "/tmp/fake-child-job",
          AGY_MCP_BIN: fakeBin,
        },
      });
      assert.equal(noNodeRun.status, 0);
      assert.equal(noNodeRun.stdout.trim(), "nested:0");
    } finally {
      fs.rmSync(noNodeDir, { recursive: true, force: true });
    }
  } finally {
    fs.rmSync(binDir, { recursive: true, force: true });
  }
});
