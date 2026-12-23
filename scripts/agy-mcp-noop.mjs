#!/usr/bin/env node
import readline from "node:readline";

const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });

rl.on("line", (line) => {
  if (!line.trim()) {
    return;
  }
  let msg;
  try {
    msg = JSON.parse(line);
  } catch {
    return;
  }
  if (!msg || typeof msg !== "object" || Array.isArray(msg) || msg.id === undefined || typeof msg.method !== "string") {
    return;
  }

  let response;
  switch (msg.method) {
    case "initialize":
      response = {
        jsonrpc: "2.0",
        id: msg.id,
        result: {
          protocolVersion:
            typeof msg.params?.protocolVersion === "string"
              ? msg.params.protocolVersion
              : "2024-11-05",
          capabilities: { tools: {} },
          serverInfo: { name: "agy-mcp-noop", version: "0.1.0" },
        },
      };
      break;
    case "ping":
      response = { jsonrpc: "2.0", id: msg.id, result: {} };
      break;
    case "tools/list":
      response = { jsonrpc: "2.0", id: msg.id, result: { tools: [] } };
      break;
    case "resources/list":
      response = { jsonrpc: "2.0", id: msg.id, result: { resources: [] } };
      break;
    case "prompts/list":
      response = { jsonrpc: "2.0", id: msg.id, result: { prompts: [] } };
      break;
    default:
      response = {
        jsonrpc: "2.0",
        id: msg.id,
        error: { code: -32601, message: "Method not found" },
      };
      break;
  }
  process.stdout.write(`${JSON.stringify(response)}\n`);
});
