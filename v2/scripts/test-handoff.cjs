"use strict";

// End-to-end Codex lifecycle with an isolated project and deterministic local
// Responses fixture. No user profile, real model, API key or transcript.
const assert = require("node:assert/strict");
const { execFileSync, spawn } = require("node:child_process");
const { once } = require("node:events");
const fs = require("node:fs");
const http = require("node:http");
const os = require("node:os");
const path = require("node:path");

const binary = fs.realpathSync(process.argv[2] || path.join(__dirname, "..", ".build", "mindweaver"));
const root = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), "mw-handoff-"));
const project = path.join(root, "Codex's 测试项目");
const directory = path.join(root, "project memory");
const home = path.join(root, "user", ".codex");
const env = { CODEX_HOME: home, HOME: path.dirname(home), TMPDIR: root, PATH: process.env.PATH };
const config = path.join(project, ".codex", "hooks.json");
const command = (verb) => execFileSync(binary,
  ["codex", verb, "-project", project, "-context-dir", directory], { cwd: project, env, encoding: "utf8" });

let reply, interrupt;
const requests = [];
const server = http.createServer(async (req, res) => {
  if (req.url !== "/v1/responses") return res.writeHead(404).end();
  const chunks = [];
  for await (const chunk of req) chunks.push(chunk);
  requests.push(JSON.parse(Buffer.concat(chunks)));
  res.writeHead(200, { "content-type": "text/event-stream", "cache-control": "no-cache" });
  function send(type, fields) {
    res.write("event: " + type + "\ndata: " + JSON.stringify({ type, ...fields }) + "\n\n");
  }
  const item = { type: "message", role: "assistant", id: "msg_1", status: "completed",
    phase: "final_answer", content: [{ type: "output_text", text: reply }] };
  send("response.created", { response: { id: "resp_1", status: "in_progress" } });
  if (interrupt) {
    // Interrupt the test child only after we know its turn is active.
    // Keep the response pending so Stop cannot race a finished reply.
    interrupt.kill("SIGINT");
    return;
  }
  send("response.output_item.added", { output_index: 0, item: { ...item, status: "in_progress", content: [] } });
  send("response.output_text.delta", { content_index: 0, output_index: 0, item_id: item.id, delta: reply });
  send("response.output_item.done", { output_index: 0, item });
  send("response.completed", { response: { id: "resp_1", object: "response", status: "completed",
    output: [item], usage: { input_tokens: 64, output_tokens: 20, total_tokens: 84 } } });
  res.end();
});

// Vet every command before allowing hooks for this one invocation. The test
// has a new HOME and Git root and never writes a persisted hook-trust entry.
function vetConfig() {
  const quote = (s) => "'" + s.replaceAll("'", "'\\''") + "'";
  const cmd = quote(binary) + " codex hook -project " + quote(project) + " -context-dir " + quote(directory);
  const hooks = {};
  for (const event of ["SessionStart", "UserPromptSubmit", "Stop", "Interrupt"]) {
    hooks[event] = [{ hooks: [{ type: "command", command: cmd, timeout: event === "Interrupt" ? 3 : 5 }] }];
  }
  assert.deepEqual(JSON.parse(fs.readFileSync(config, "utf8")), { hooks });
}

async function run(prompt, message) {
  vetConfig();
  reply = message;
  const count = requests.length;
  const client = spawn(process.env.MW_CODEX || "codex",
    ["exec", "--sandbox", "read-only", "--ephemeral", "--json", "--dangerously-bypass-hook-trust", prompt],
    { cwd: project, env, stdio: ["ignore", "ignore", "pipe"] });
  interrupt = message === null ? client : undefined;
  let stderr = "";
  client.stderr.on("data", (b) => { stderr += b; });
  const timeout = setTimeout(() => client.kill(), 30000);
  try {
    const [code] = await once(client, "close");
    if (message !== null) assert.equal(code, 0, stderr.slice(-1000));
    assert.equal(requests.length, count + 1, "expected one local turn without a second model call");
    return JSON.stringify(requests.at(-1).input);
  } finally { clearTimeout(timeout); }
}

async function check() {
  fs.mkdirSync(home, { recursive: true });
  execFileSync("/usr/bin/git", ["init", "-q", project], { env });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  fs.writeFileSync(path.join(home, "config.toml"), [
    'model_provider = "fixture"', 'model = "gpt-5.2"', '[model_providers.fixture]',
    'name = "Local fixture"', 'base_url = "http://127.0.0.1:' + server.address().port + '/v1"',
    'wire_api = "responses"', 'requires_openai_auth = false', 'request_max_retries = 0',
    'stream_max_retries = 0', '[analytics]', 'enabled = false',
    '[projects.' + JSON.stringify(project) + ']', 'trust_level = "trusted"'
  ].join("\n"));
  command("install");
  command("install");
  assert.match(command("status"), /4\/4/);
  const first = await run("新任务：PDF 导入", "已完成 单页样本。\n验证 7 项通过。\n下一步 核对跨页标记。");
  assert.match(first, /MindWeaver/);
  const next = await run("接着昨天的做", "进展 跨页已验证。\n状态 已完成");
  for (const expected of ["交接/PDF 导入", "单页样本", "7 项通过", "核对跨页标记"]) {
    assert.ok(next.includes(expected), "missing restored " + expected);
  }
  await run("本轮不记 新任务：隐私测试", "下一步 不应出现在记忆中。");
  const last = await run("继续上次", "没有可恢复的任务。");
  assert.match(last, /没有找到对应的未完成交接/);
  assert.doesNotMatch(last, /跨页标记|隐私测试|不应出现在记忆中/);
  await run("新任务：中断后恢复", null);
  const recovered = await run("继续上次", "进展 已核对工作树。");
  assert.match(recovered, /中断后恢复/);
  assert.match(recovered, /用户中断了上轮操作/);
  command("uninstall");
  assert.ok(!fs.existsSync(config));
  console.log("PASS  Codex saved, restored and closed a task, respected opt-out and recovered an interrupted turn.");
}

check().catch((error) => { console.error(error); process.exitCode = 1; }).finally(() => {
  server.close();
  fs.rmSync(root, { recursive: true, force: true, maxRetries: 4 });
});
