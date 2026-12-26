"use strict";

// Real Codex MCP discovery and tool calls in two ephemeral threads.
// No model turn, user configuration, credentials or project data is needed.
const assert = require("node:assert/strict");
const { spawn } = require("node:child_process");
const { once } = require("node:events");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const readline = require("node:readline");

const binary = fs.realpathSync(process.argv[2] ||
  path.join(__dirname, "..", ".build", process.platform === "win32" ? "mindweaver.exe" : "mindweaver"));
const root = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), "mw-codex-"));
const project = path.join(root, "project");
const home = path.join(root, "codex");
const directory = path.join(root, "contexts");
fs.mkdirSync(home);
fs.mkdirSync(path.join(project, ".codex"), { recursive: true });
fs.writeFileSync(path.join(home, "config.toml"), [
  'model_provider = "local_test"',
  '[model_providers.local_test]',
  'name = "Local test"',
  'base_url = "http://127.0.0.1:1/v1"',
  '[analytics]',
  'enabled = false',
  '[projects.' + JSON.stringify(project) + ']',
  'trust_level = "trusted"'
].join("\n"));
fs.writeFileSync(path.join(project, ".codex", "config.toml"), [
  '[mcp_servers.mindweaver]',
  'command = ' + JSON.stringify(binary),
  'args = ["mcp", "-context-dir", ' + JSON.stringify(directory) + ']'
].join("\n"));

const env = { CODEX_HOME: home, HOME: root, USERPROFILE: root, PATH: process.env.PATH };
for (const key of ["SystemRoot", "TEMP", "TMP", "TMPDIR", "PATHEXT"]) {
  if (process.env[key]) env[key] = process.env[key];
}
const client = spawn(process.env.MW_CODEX || "codex", ["app-server", "--stdio"], {
  cwd: project, env, stdio: ["pipe", "pipe", "ignore"]
});
const closed = once(client, "close");
const pending = new Map();
let sequence = 0;
function rpc(method, params) {
  const id = ++sequence;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    client.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
  });
}
readline.createInterface({ input: client.stdout }).on("line", (line) => {
  const response = JSON.parse(line);
  const pair = pending.get(response.id);
  if (!pair) return;
  pending.delete(response.id);
  if (response.error) pair.reject(new Error(response.error.message));
  else pair.resolve(response.result);
});

async function start() {
  const { thread } = await rpc("thread/start", { ephemeral: true, cwd: project, sandbox: "read-only" });
  const threadId = thread.id;
  const result = await rpc("mcpServerStatus/list", { threadId, serverName: "mindweaver" });
  const server = result.data.find((item) => item.name === "mindweaver");
  assert.ok(server?.tools.context_recall && server.tools.context_save && server.tools.handoff_resume, "Codex did not discover project tools");
  return async (tool, args) => {
    const reply = await rpc("mcpServer/tool/call", { threadId, server: "mindweaver", tool, arguments: args });
    assert.ok(!reply.isError, reply.content[0].text);
    return JSON.parse(reply.content[0].text);
  };
}

async function check() {
  await rpc("initialize", {
    clientInfo: { name: "mindweaver_test", version: "1" }, capabilities: { experimentalApi: true }
  });
  client.stdin.write('{"jsonrpc":"2.0","method":"initialized"}\n');
  const write = await start();
  const saved = await write("context_save", {
    name: "开发约定", text: "本机回环访问", kind: "constraint", pinned: true, expectedRevision: 0
  });
  const read = await start();
  assert.deepEqual((await read("context_recall", { query: "开发约定" })).entries, [saved]);
  await read("context_forget", { name: saved.name, expectedRevision: saved.revision });
  assert.deepEqual((await write("context_list", {})).entries, []);
  console.log("PASS  Codex discovered MindWeaver and shared project notes across two threads.");
}

const timeout = setTimeout(() => client.kill(), 30000);
Promise.race([check(), closed.then(() => { throw new Error("Codex quit before completing the test"); })])
  .catch((error) => { console.error(error.message); process.exitCode = 1; })
  .finally(async () => {
    clearTimeout(timeout);
    client.stdin.end();
    const stop = setTimeout(() => client.kill(), 3000);
    await closed.catch(() => {});
    clearTimeout(stop);
    fs.rmSync(root, { recursive: true, force: true, maxRetries: 4 });
  });
