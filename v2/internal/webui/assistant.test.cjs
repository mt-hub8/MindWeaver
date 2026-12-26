"use strict";

const assert = require("node:assert/strict");
const test = require("node:test");
const { client, element } = require("./client_fixture.cjs");

test("assistant suggestion is explicit; execution sends only the confirmed plan ID and renders no source identifiers", async () => {
  const c = client();
  c.byId("assistant-request").value = "  找一下项目验收标准  ";
  const preview = c.byId("assistant-form").events.get("submit")({ preventDefault() {} });
  assert.deepEqual(c.requests[0].body, { collectionId: "A", requestText: "找一下项目验收标准" });
  c.requests[0].resolve(c.plan());
  await preview;
  assert.equal(c.requests.length, 1, "preview must not execute automatically");
  assert.equal(c.byId("assistant-execute").disabled, false);
  assert.match(c.byId("assistant-plan").textContent, /验收标准/);
  const execution = c.byId("assistant-execute").events.get("click")();
  assert.equal(c.requests[1].url, "/api/v1/assistant/execute");
  assert.deepEqual(c.requests[1].body, { planId: "a".repeat(32) });
  const result = c.result();
  result.hits[0].snippet = "<script>这只是资料原文</script>";
  c.requests[1].resolve(result);
  await execution;
  const hit = c.byId("assistant-results").children[0];
  assert.equal(hit.children[0].textContent, "资料（未提供标题）");
  assert.equal(hit.children.find((node) => node.className === "snippet").textContent, result.hits[0].snippet);
  assert.doesNotMatch(hit.textContent, /document-1|revision-1|chunk-1|-2/);
  assert.equal(hit.children.some((node) => node.className === "technical-details"), false);
});

const changes = [
  ["input edit", (c) => c.input("找项目部署记录"), {}],
  ["collection change", (c) => c.ui.selectAssistantCollection("B"), { collectionId: "B" }],
  ["A → B → A", (c) => {
    c.ui.selectAssistantCollection("B");
    c.ui.selectAssistantCollection("A");
  }, {}],
  ["assistant version change", (c) => c.setAssistant({ providerConfigVersion: 8 }), { providerConfigVersion: 8 }],
  ...[{ provider: "openai-compatible", providerConfigVersion: 1 }, { model: "another-model" },
      { promptVersion: "collection-search-custom" }, { promptSha256: "2".repeat(64) }]
    .map((metadata) => ["assistant identity " + JSON.stringify(metadata), (c) => c.setAssistant(metadata), metadata])
];

for (const [name, change, overrides] of changes) {
  test(`${name}: late preview cannot restore a plan or unlock a newer request`, async () => {
    const c = client();
    const old = c.ui.previewAssistant();
    change(c);
    assert.equal(c.requests[0].options.signal.aborted, true);
    const current = c.ui.previewAssistant();
    c.requests[0].resolve(c.plan());
    await old;
    assert.equal(c.byId("assistant-plan").hidden, true);
    assert.equal(c.byId("assistant-preview").disabled, true);
    assert.equal(c.byId("assistant-execute").hidden, true);
    assert.match(c.byId("assistant-status").textContent, /正在整理/);
    c.requests[1].resolve(c.plan({ planId: "b".repeat(32), ...overrides }));
    await current;
    assert.equal(c.byId("assistant-execute").disabled, false);
    const execute = c.ui.executeAssistant();
    assert.deepEqual(c.requests[2].body, { planId: "b".repeat(32) });
    c.requests[2].resolve(c.result({ planId: "b".repeat(32), collectionId: overrides.collectionId || "A" }));
    await execute;
  });

  test(`${name}: late execution cannot display results in the new context`, async () => {
    const c = client();
    await c.readyPlan();
    const execution = c.ui.executeAssistant();
    change(c);
    assert.equal(c.requests[1].options.signal.aborted, true);
    c.requests[1].resolve(c.result());
    await execution;
    assert.equal(c.byId("assistant-results").children.length, 0);
    assert.equal(c.byId("assistant-plan").hidden, true);
    assert.equal(c.byId("assistant-execute").hidden, true);
  });
}

for (const action of ["clarify", "unsupported"]) {
  test(`${action} shows the model message but cannot call execute`, async () => {
    const c = client();
    await c.readyPlan({ action, searchQuery: "", message: "请说明想查找的资料主题。" });
    assert.equal(c.byId("assistant-plan").textContent, "请说明想查找的资料主题。");
    assert.equal(c.byId("assistant-execute").hidden, true);
    await c.ui.executeAssistant();
    assert.equal(c.requests.length, 1);
  });
}

test("double clicks cannot issue concurrent preview or execution requests", async () => {
  const c = client();
  const preview = c.ui.previewAssistant();
  await c.ui.previewAssistant();
  assert.equal(c.requests.length, 1);
  c.requests[0].resolve(c.plan());
  await preview;
  const execution = c.ui.executeAssistant();
  await c.ui.executeAssistant();
  assert.equal(c.requests.length, 2);
  c.requests[1].resolve(c.result());
  await execution;
});

test("expired plans disable execution without another network request", async () => {
  const c = client();
  await c.readyPlan({ expiresAt: "2026-09-11T08:00:02Z" });
  c.advance(2001);
  assert.equal(c.byId("assistant-execute").disabled, true);
  assert.match(c.byId("assistant-status").textContent, /过期/);
  await c.ui.executeAssistant();
  assert.equal(c.requests.length, 1);
});

test("unconfigured assistant aborts generation independently of saved Ask configuration", async () => {
  const c = client();
  const preview = c.ui.previewAssistant();
  c.setAssistant({ configured: false, providerConfigVersion: 0, model: "" });
  c.requests[0].resolve(c.plan());
  await preview;
  assert.equal(c.requests[0].options.signal.aborted, true);
  assert.equal(c.byId("assistant-preview").disabled, true);
  assert.equal(c.byId("assistant-plan").hidden, true);
  await c.ui.previewAssistant();
  assert.equal(c.requests.length, 1);
});

test("late errors do not replace status or controls of a new preview", async () => {
  const c = client();
  const old = c.ui.previewAssistant();
  c.input("找部署记录");
  const current = c.ui.previewAssistant();
  c.requests[0].reject(new Error("old network error"));
  await old;
  assert.match(c.byId("assistant-status").textContent, /正在整理/);
  assert.equal(c.byId("assistant-preview").disabled, true);
  c.requests[1].resolve(c.plan());
  await current;
});

test("request size is measured in UTF-8 bytes and empty input never reaches the model", async () => {
  const c = client();
  c.input("中".repeat(1400));
  await c.ui.previewAssistant();
  c.input("   ");
  await c.ui.previewAssistant();
  assert.equal(c.requests.length, 0);
  assert.match(c.byId("assistant-status").textContent, /4096/);
});

for (const invalid of [
  { collectionId: "wrong" }, { resultLimit: 100 },
  { planId: "not-a-plan" }, { searchQuery: "两个" }, { action: "delete_document" }
]) {
  test(`invalid preview ${JSON.stringify(invalid)} never enables execution`, async () => {
    const c = client();
    await c.readyPlan(invalid);
    assert.equal(c.byId("assistant-plan").hidden, true);
    await c.ui.executeAssistant();
    assert.equal(c.requests.length, 1);
  });
}

test("mismatched execution provenance does not render otherwise valid snippets", async () => {
  const c = client();
  await c.readyPlan();
  const execution = c.ui.executeAssistant();
  c.requests[1].resolve(c.result({ collectionId: "B" }));
  await execution;
  assert.equal(c.byId("assistant-results").children.length, 0);
  assert.match(c.byId("assistant-status").textContent, /不符/);
});

test("server rejection 404 invalidates a plan before it can be executed again", async () => {
    const c = client();
    await c.readyPlan();
    const execution = c.ui.executeAssistant();
    c.requests[1].reject(Object.assign(new Error("计划已失效，请重新生成。"), { status: 404 }));
    await execution;
    assert.equal(c.byId("assistant-execute").hidden, true);
    await c.ui.executeAssistant();
    assert.equal(c.requests.length, 2);
});

test("server rejection 409 reloads saved model settings so a new preview can succeed", async () => {
  const c = client();
  await c.readyPlan();
  const execution = c.ui.executeAssistant();
  c.setServerConfigVersion(8);
  c.requests[1].reject(Object.assign(new Error("模型配置已改变。"), { status: 409 }));
  await execution;
  assert.equal(c.requests[2].url, "/api/v1/assistant/config");
  assert.equal(c.byId("assistant-execute").hidden, true);
  await c.ui.executeAssistant();
  assert.equal(c.requests.length, 3);
  await c.readyPlan({ providerConfigVersion: 8 });
  assert.equal(c.byId("assistant-execute").disabled, false);
});

test("preview model-version mismatch reloads settings without executing the mismatched plan", async () => {
  const c = client();
  c.setServerConfigVersion(8);
  await c.readyPlan({ providerConfigVersion: 8 });
  assert.equal(c.requests[1].url, "/api/v1/assistant/config");
  assert.equal(c.byId("assistant-plan").hidden, true);
  assert.equal(c.byId("assistant-preview").disabled, false);
  await c.readyPlan({ providerConfigVersion: 8 });
  assert.equal(c.byId("assistant-execute").disabled, false);
});

test("a delayed recovery GET cannot overwrite a newer saved configuration or its assistant plan", async () => {
  const c = client();
  await c.readyPlan();
  c.deferNextAssistantConfigRead();
  const execution = c.ui.executeAssistant();
  c.requests[1].reject(Object.assign(new Error("模型配置已改变。"), { status: 409 }));
  await new Promise(setImmediate);
  const oldRead = c.requests.find((request) => request.url === "/api/v1/assistant/config");
  assert.ok(oldRead, "recovery must start a saved-configuration GET");
  c.byId("ollama-endpoint").value = "http://127.0.0.1:11435";
  c.byId("ollama-model").value = "new-model";
  c.byId("ollama-timeout").value = "30000";
  const save = c.byId("ollama-form").events.get("submit")({ preventDefault() {}, submitter: element() });
  const put = c.requests.at(-1);
  assert.equal(put.options.method, "PUT");
  assert.equal(put.body.expectedVersion, 7);
  c.setServerAssistant({ providerConfigVersion: 8, model: "new-model" });
  put.resolve({ config: { version: 8, endpoint: "http://127.0.0.1:11435", model: "new-model", timeoutMilliseconds: 30000 } });
  await save;
  await c.readyPlan({ providerConfigVersion: 8, model: "new-model" });
  const currentPlan = c.byId("assistant-plan").textContent;
  oldRead.resolve(c.config({ providerConfigVersion: 7, model: "old-model" }));
  await execution;
  assert.equal(c.byId("ollama-model").value, "new-model");
  assert.equal(c.byId("ollama-endpoint").value, "http://127.0.0.1:11435");
  assert.equal(c.byId("ollama-timeout").value, "30000");
  assert.equal(c.ui.modelState.version, 8);
  assert.equal(c.byId("assistant-plan").textContent, currentPlan);
  assert.equal(c.byId("assistant-plan").hidden, false);
  assert.equal(c.byId("assistant-execute").disabled, false);
});

test("a delayed PUT response cannot lower an already-applied newer configuration", async () => {
  const c = client();
  c.byId("ollama-endpoint").value = "http://127.0.0.1:11434";
  c.byId("ollama-model").value = "pending-model";
  c.byId("ollama-timeout").value = "60000";
  const save = c.byId("ollama-form").events.get("submit")({ preventDefault() {}, submitter: element() });
  const put = c.requests[0];
  c.setServerConfigVersion(9);
  await c.ui.loadOllamaConfiguration();
  await c.ui.loadAssistantConfiguration();
  await c.readyPlan({ providerConfigVersion: 9 });
  put.resolve({ config: { version: 8, endpoint: "http://127.0.0.1:11434", model: "pending-model", timeoutMilliseconds: 60000 } });
  await save;
  assert.equal(c.ui.modelState.version, 9);
  assert.equal(c.byId("ollama-model").value, "local-model");
  assert.equal(c.byId("assistant-plan").hidden, false);
  assert.equal(c.byId("assistant-execute").disabled, false);
});

const customAssistant = {
  provider: "openai-compatible", model: "assistant-model", providerConfigVersion: 1,
  promptVersion: "collection-search-sha256-" + "2".repeat(64), promptSha256: "2".repeat(64)
};

test("custom assistant remains usable while legacy Ask is unconfigured or being saved", async () => {
  const c = client();
  c.setAssistant(customAssistant);
  c.ui.setModelConfigurationState(0, false);
  const preview = c.ui.previewAssistant();
  assert.equal(c.requests[0].url, "/api/v1/assistant/preview");
  c.byId("ollama-endpoint").value = "http://127.0.0.1:11434";
  c.byId("ollama-model").value = "ask-model";
  c.byId("ollama-timeout").value = "60000";
  const save = c.byId("ollama-form").events.get("submit")({ preventDefault() {}, submitter: element() });
  c.requests[1].resolve({ config: { version: 8, model: "ask-model", timeoutMilliseconds: 60000 } });
  await save;
  assert.equal(c.requests[0].options.signal.aborted, false);
  c.requests[0].resolve(c.plan(customAssistant));
  await preview;
  assert.equal(c.byId("assistant-execute").disabled, false);
  assert.match(c.byId("assistant-model").textContent, /assistant-model.*已配置.*连接将在整理搜索词时验证/);
  assert.doesNotMatch(c.byId("assistant-model").textContent, /ask-model/);
  const execution = c.ui.executeAssistant();
  c.requests.at(-1).resolve(c.result());
  await execution;
  assert.equal(c.byId("assistant-results").children.length, 1);
});

test("an older configuration read cannot overwrite a new provider whose version restarts at one", async () => {
  const c = client();
  c.deferNextAssistantConfigRead();
  const old = c.ui.loadAssistantConfiguration();
  c.setServerAssistant(customAssistant);
  await c.ui.loadAssistantConfiguration();
  await c.readyPlan(customAssistant);
  c.requests[0].resolve(c.config({ providerConfigVersion: 99, model: "old-ollama" }));
  await old;
  assert.equal(c.requests[0].options.signal.aborted, true);
  assert.match(c.byId("assistant-model").textContent, /assistant-model/);
  assert.equal(c.byId("assistant-execute").disabled, false);
});

for (const metadata of [{ provider: "openai-compatible" }, { model: "wrong-model" },
    { promptVersion: "another-prompt" }, { promptSha256: "f".repeat(64) }]) {
  test(`preview rejects metadata not bound to assistant configuration: ${JSON.stringify(metadata)}`, async () => {
    const c = client();
    await c.readyPlan(metadata);
    assert.equal(c.byId("assistant-plan").hidden, true);
    assert.equal(c.requests[1].url, "/api/v1/assistant/config");
    await c.ui.executeAssistant();
    assert.equal(c.requests.length, 2);
  });
}

test("invalid assistant configuration fails closed without changing legacy Ask fields", async () => {
  const c = client();
  await c.readyPlan();
  c.byId("ollama-model").value = "keep-ask-model";
  c.setServerAssistant({ promptSha256: null });
  await assert.rejects(c.ui.loadAssistantConfiguration(), /配置响应无效/);
  assert.equal(c.byId("assistant-preview").disabled, true);
  assert.equal(c.byId("assistant-plan").hidden, true);
  assert.equal(c.byId("ollama-model").value, "keep-ask-model");
});

test("unconfigured Ask diagnostics do not describe a configured assistant as globally unavailable", async () => {
  const c = client();
  c.setAssistant(customAssistant);
  await c.readyPlan(customAssistant);
  c.ui.setModelConfigurationState(0, false);
  c.ui.configure(async (url) => {
    if (url === "/api/v1/ollama") return { configured: false, config: null };
    if (url === "/api/v1/diagnostics") return { modelStatus: "unconfigured", vaultStatus: "ready", databaseStatus: "ready" };
    throw new Error("Unexpected request: " + url);
  });
  await c.ui.loadOllamaConfiguration();
  await c.ui.loadDiagnostics();
  const diagnostics = c.byId("diagnostics").children.map((node) => node.textContent);
  assert.ok(diagnostics.includes("问答模型"));
  assert.ok(!diagnostics.includes("AI 模型"));
  assert.match(c.byId("ollama-status").textContent, /尚未配置 问答模型.*助手/);
  assert.match(c.byId("assistant-model").textContent, /assistant-model.*已配置/);
  assert.equal(c.byId("assistant-execute").disabled, false);
});
