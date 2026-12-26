"use strict";

// Run with: node --test internal/webui/*.test.cjs (from v2).
// The real embedded app handles events and state; only DOM, time and API are stubbed.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

function element(tagName = "div") {
  let ownText = "";
  let ownValue = "";
  return {
    tagName, children: [], dataset: {}, events: new Map(), attributes: {}, open: false,
    get textContent() { return ownText + this.children.map((child) => child.textContent).join(""); },
    set textContent(value) { ownText = String(value); this.children = []; },
    get value() { return tagName === "select" && !this.options.some((option) => option.value === ownValue) ? "" : ownValue; },
    set value(value) { ownValue = value; },
    get options() { return this.children.filter((child) => child.tagName === "option"); },
    addEventListener(type, handler) { this.events.set(type, handler); },
    setAttribute(key, value) { this.attributes[key] = value; },
    querySelector(selector) { return selector === ".empty" ? null : element("button"); },
    append(...children) { this.children.push(...children); },
    replaceChildren(...children) { ownText = ""; this.children = children; },
    focus() { this.focused = true; }, scrollIntoView() { this.scrolledIntoView = true; },
    set innerHTML(_) { throw new Error("Untrusted text must not be rendered as HTML"); }
  };
}

function client() {
  const source = fs.readFileSync(path.join(__dirname, "static/app.js"), "utf8");
  const startup = "  bootstrap().catch((error) => {";
  assert.equal(source.split(startup).length, 2);
  const elements = new Map();
  const byId = (id) => {
    if (!elements.has(id)) elements.set(id, element(["ask-collection", "search-collection", "assistant-collection"].includes(id) ? "select" : "div"));
    return elements.get(id);
  };
  let now = Date.parse("2026-09-11T08:00:00Z");
  const timers = new Map();
  let timerID = 0;
  class TestDate extends Date { static now() { return now; } }
  const context = vm.createContext({
    URLSearchParams, TextEncoder, AbortController, Headers, Date: TestDate, crypto: require("node:crypto").webcrypto,
    document: { getElementById: byId, createElement: element,
      createTextNode(text) { const node = element("#text"); node.textContent = text; return node; },
      querySelectorAll() { return []; } },
    window: {
      setTimeout(callback, delay) { const id = ++timerID; timers.set(id, { callback, at: now + delay }); return id; },
      clearTimeout(id) { timers.delete(id); },
      confirm() { return true; }
    }
  });
  vm.runInContext(source.replace(startup, `
  globalThis.client = {
    previewAssistant, executeAssistant, activateCollection, selectAssistantCollection, setModelConfigurationState, loadOllamaConfiguration,
    setAssistantConfigurationState, loadAssistantConfiguration, loadDiagnostics,
    renderDocument, renderCollection, renderConversation, renderMessage, renderSearchHit, renderPurge, checkPurgeStatus,
    updateScopeSelect, scopeCollectionID, loadCollections, loadMembers, selectCollection, deleteCollection, setBackupCapability, showBackupStatus,
    showToast, rawAPI: api, previewAnswerPlan, submitAskAnswer, selectConversation,
    get modelState() { return { version: modelConfigVersion, configured: modelConfigured }; },
    setConversation(value) { activeConversation = value; updateAskAvailability(); },
    configure(network) { api = network; }
  };
  return;
${startup}`), context, { filename: "app.js" });
  const ui = context.client;
  const requests = [];
  let serverConfigVersion = 7;
  let deferConfigReads = false;
  let deferAssistantReads = 0;
  const config = (overrides = {}) => ({ configured: true, provider: "ollama", model: "local-model",
    providerConfigVersion: 7, promptVersion: "collection-search-v1", promptSha256: "1".repeat(64), ...overrides });
  let serverAssistantConfig = config();
  ui.configure((url, options = {}) => new Promise((resolve, reject) => {
    // Intentionally ignore abort: guards must also reject already-delivered replies.
    requests.push({ url, options, body: options.body ? JSON.parse(options.body) : undefined, resolve, reject });
    if (url === "/api/v1/ollama" && !options.method && !deferConfigReads) {
      resolve({ configured: true, config: { version: serverConfigVersion, endpoint: "http://127.0.0.1:11434", model: "local-model", timeoutMilliseconds: 60000 } });
    }
    if (url === "/api/v1/assistant/config") {
      if (deferAssistantReads > 0) --deferAssistantReads;
      else resolve(serverAssistantConfig);
    }
    if (url === "/api/v1/diagnostics") resolve({ vaultStatus: "ready", databaseStatus: "ready", workerStatus: "idle", modelStatus: "configured" });
  }));
  ui.activateCollection({ id: "A", name: "项目资料", revision: 1 });
  ui.selectAssistantCollection("A");
  ui.setModelConfigurationState(7, true);
  ui.setAssistantConfigurationState(config());
  byId("assistant-request").value = "找一下项目验收标准";
  const plan = (overrides = {}) => ({
    planId: "a".repeat(32), collectionId: "A", action: "search_collection", searchQuery: "验收标准",
    message: "", resultLimit: 8, expiresAt: new Date(now + 300000).toISOString(),
    provider: "ollama", providerConfigVersion: 7, model: "local-model", promptVersion: "collection-search-v1",
    promptSha256: "1".repeat(64), ...overrides
  });
  const result = (overrides = {}) => ({
    planId: "a".repeat(32), collectionId: "A", searchQuery: "验收标准", hits: [{
      chunkId: "chunk-1", documentId: "document-1", revisionId: "revision-1", ordinal: 0,
      snippet: "这是资料里的验收标准。", snippetTruncated: true, rank: -2
    }], ...overrides
  });
  const input = (text) => {
    byId("assistant-request").value = text;
    byId("assistant-request").events.get("input")();
  };
  async function readyPlan(overrides) {
    const pending = ui.previewAssistant();
    requests.at(-1).resolve(plan(overrides));
    await pending;
  }
  return {
    ui, byId, requests, plan, result, input, readyPlan, config,
    setFetch(handler) { context.fetch = handler; },
    setServerConfigVersion(version) { serverConfigVersion = version; serverAssistantConfig = config({ providerConfigVersion: version }); },
    setServerAssistant(overrides) { serverAssistantConfig = config(overrides); },
    setAssistant(overrides) { serverAssistantConfig = config(overrides); ui.setAssistantConfigurationState(serverAssistantConfig); },
    deferSavedConfigReads() { deferConfigReads = true; },
    deferNextAssistantConfigRead() { ++deferAssistantReads; },
    advance(milliseconds) {
      now += milliseconds;
      for (const [id, timer] of timers) {
        if (timer.at <= now) { timers.delete(id); timer.callback(); }
      }
    }
  };
}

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

function descendants(node, predicate) {
  return node.children.flatMap((child) => [...(predicate(child) ? [child] : []), ...descendants(child, predicate)]);
}

function outsideDetails(node) {
  return node.children.filter((child) => child.tagName !== "details").map((child) => child.textContent).join(" ");
}

function messageFixture(overrides = {}) {
  return { id: "message-id", conversationId: "conversation-id", role: "assistant", status: "completed",
    content: "依据这份记录 [1]，可以再次查看 [1]。", providerConfigVersion: 7,
    retrieval: { searchQuery: "验收标准", planId: "plan-secret-id", plannerProvider: "provider-secret",
      plannerModel: "model-secret", plannerConfigVersion: 91, plannerPromptSha256: "hash-secret" },
    sources: [
      { position: 1, documentTitle: "验收记录", content: "这是第一个来源的原文。", documentId: "doc-secret-id",
        chunkId: "chunk-secret-id", revisionId: "revision-secret-id", chunkOrdinal: 2, contentHash: "hash-secret" },
      { position: 2, documentTitle: "部署记录", content: "这是未被引用的参考资料。", documentId: "ref-secret-id", chunkOrdinal: 0 }
    ], citations: [{ occurrence: 1, position: 1 }, { occurrence: 2, position: 1 }], ...overrides };
}

test("normal renderers never place internal identifiers in DOM text", () => {
  const c = client();
  const rows = [
    c.ui.renderDocument({ id: "doc-secret-id", revision: 123, title: "项目记录", status: "active", ingestionStatus: "failed", ingestionErrorCode: "FAIL_SECRET" }).item,
    c.ui.renderCollection({ id: "collection-secret-id", revision: 123, name: "项目记录" }),
    c.ui.renderConversation({ id: "conversation-secret-id", revision: 123, title: "项目记录" })
  ];
  for (const row of rows) {
    assert.match(row.textContent, /项目记录/);
    assert.doesNotMatch(row.textContent, /secret-id|123|FAIL_SECRET/);
    assert.equal(descendants(row, (node) => node.className === "technical-details").length, 0);
  }
  const answer = c.ui.renderMessage(messageFixture());
  assert.match(answer.textContent, /本次使用的搜索词：验收标准/);
  assert.doesNotMatch(answer.textContent, /plan-secret-id|provider-secret|model-secret|hash-secret|91|doc-secret-id|revision-secret-id/);
});

test("search hits use supplied titles, preserve original text and never infer a missing title", () => {
  const c = client();
  const hit = { documentId: "doc-secret-id", revisionId: "revision-secret-id", chunkId: "chunk-secret-id", ordinal: 3,
    snippet: "<img src=x onerror=alert(1)> 原文", documentTitle: "<script>文档标题</script>", rank: -2 };
  const item = c.ui.renderSearchHit(hit);
  assert.equal(item.children[0].textContent, hit.documentTitle);
  assert.equal(item.children.find((node) => node.className === "snippet").textContent, hit.snippet);
  assert.match(outsideDetails(item), /第 4 段/);
  assert.doesNotMatch(item.textContent, /secret-id|-2/);
  assert.equal(c.ui.renderSearchHit({ ...hit, documentTitle: undefined }).children[0].textContent, "资料（未提供标题）");
  assert.equal(descendants(item, (node) => ["img", "script"].includes(node.tagName)).length, 0);
});

test("citation buttons open the exact same answer's source snapshot; repeated references share one target", () => {
  const c = client();
  const rendered = c.ui.renderMessage(messageFixture());
  const links = descendants(rendered, (node) => node.className === "citation-link");
  const sources = descendants(rendered, (node) => node.className === "source-entry");
  const wrapper = rendered.children.find((node) => node.className === "citations");
  assert.equal(links.length, 2);
  assert.equal(links[0].attributes["aria-controls"], sources[0].id);
  assert.equal(links[1].attributes["aria-controls"], sources[0].id);
  assert.equal(wrapper.open, false);
  assert.equal(sources[0].open, false);
  links[1].events.get("click")();
  assert.equal(wrapper.open, true);
  assert.equal(sources[0].open, true);
  assert.equal(sources[0].focused, true);
  assert.equal(sources[0].scrolledIntoView, true);
  assert.equal(sources[1].open, false);
  assert.match(sources[0].textContent, /片段快照.*不是资料全文/);
  assert.match(sources[1].children[0].textContent, /^参考资料/);
  assert.doesNotMatch(sources[1].children[0].textContent, /\[2\]|引用原文/);
  assert.doesNotMatch(sources[0].textContent, /secret-id|hash-secret/);
});

test("identical citation numbers in separate messages never open another answer's original", () => {
  const c = client();
  const first = c.ui.renderMessage(messageFixture());
  const second = c.ui.renderMessage(messageFixture({ id: "another-message", sources: [
    { position: 1, documentTitle: "另一份记录", content: "完全不同的原文", chunkOrdinal: 0 }
  ] }));
  const firstSource = descendants(first, (node) => node.className === "source-entry")[0];
  const secondSource = descendants(second, (node) => node.className === "source-entry")[0];
  assert.notEqual(firstSource.id, secondSource.id);
  descendants(second, (node) => node.className === "citation-link")[0].events.get("click")();
  assert.equal(secondSource.open, true);
  assert.equal(firstSource.open, false);
  assert.match(secondSource.textContent, /完全不同的原文/);
});

test("only recorded source positions at the corresponding occurrence become clickable", () => {
  const c = client();
  const rendered = c.ui.renderMessage(messageFixture({ content: "未登记 [1]，已登记 [2]，前导零 [01]，无来源 [9]。",
    citations: [{ occurrence: 1, position: 2 }, { occurrence: 2, position: 2 }, { occurrence: 3, position: 1 }, { occurrence: 4, position: 9 }] }));
  const links = descendants(rendered, (node) => node.className === "citation-link");
  assert.equal(links.length, 1);
  assert.equal(links[0].textContent, "[2]");
  assert.equal(rendered.children.find((node) => node.className === "message-content").textContent,
    "未登记 [1]，已登记 [2]，前导零 [01]，无来源 [9]。");
  const sources = descendants(rendered, (node) => node.className === "source-entry");
  assert.match(sources[0].children[0].textContent, /^参考资料/);
});

test("ambiguous or missing citation metadata stays plain text and sources stay reference material", () => {
  const c = client();
  for (const overrides of [
    { citations: [] },
    { citations: [{ occurrence: 1, position: 1 }, { occurrence: 1, position: 1 }] },
    { sources: [...messageFixture().sources, { ...messageFixture().sources[0] }] }
  ]) {
    const rendered = c.ui.renderMessage(messageFixture(overrides));
    assert.equal(descendants(rendered, (node) => node.className === "citation-link").length, 0);
    for (const source of descendants(rendered, (node) => node.className === "source-entry")) {
      assert.match(source.children[0].textContent, /^参考资料/);
    }
  }
});

test("malicious answer, source and title remain text; user messages do not gain source links", () => {
  const c = client();
  const content = '<script>alert("x")</script> [1] <a href="javascript:evil()">点击</a>';
  const fixture = messageFixture({ content, sources: [{ position: 1, documentTitle: "<img onerror=evil()>", content: "<svg onload=evil()>" }],
    citations: [{ occurrence: 1, position: 1 }] });
  const answer = c.ui.renderMessage(fixture);
  assert.equal(answer.children.find((node) => node.className === "message-content").textContent, content);
  assert.equal(descendants(answer, (node) => ["script", "a", "img", "svg"].includes(node.tagName)).length, 0);
  assert.match(descendants(answer, (node) => node.className === "source-entry")[0].textContent, /<svg onload=evil\(\)>/);
  const question = c.ui.renderMessage({ ...fixture, role: "user" });
  assert.equal(descendants(question, (node) => node.className === "citation-link").length, 0);
  assert.equal(question.children.find((node) => node.className === "message-content").textContent, content);
});

test("collection selects retain a selected scope outside the loaded page and acquire its title on pagination", async () => {
  const c = client();
  c.ui.updateScopeSelect("search-collection", "B-unloaded");
  c.ui.updateScopeSelect("ask-collection", "");
  const first = c.ui.loadCollections(true);
  c.requests.at(-1).resolve({ collections: [{ id: "A", name: "第一集合", revision: 1 }], nextCursor: "page-2" });
  await first;
  assert.equal(c.ui.scopeCollectionID("search-collection"), "B-unloaded");
  assert.equal(c.byId("ask-collection").value, "");
  assert.equal(c.byId("search-collection").options.find((option) => option.value === c.byId("search-collection").value).textContent, "已选资料集（名称尚未加载）");
  assert.doesNotMatch(c.byId("search-collection").options.map((option) => option.value).join(" "), /B-unloaded|A/);
  const next = c.ui.loadCollections(false);
  c.requests.at(-1).resolve({ collections: [{ id: "B-unloaded", name: "第二集合", revision: 5 }] });
  await next;
  assert.equal(c.ui.scopeCollectionID("search-collection"), "B-unloaded");
  assert.equal(c.byId("search-collection").options.find((option) => option.value === c.byId("search-collection").value).textContent, "第二集合");
});

test("a stale collection response cannot replace options from a newer refresh", async () => {
  const c = client();
  c.ui.updateScopeSelect("ask-collection", "B");
  const old = c.ui.loadCollections(true);
  const latest = c.ui.loadCollections(true);
  c.requests[1].resolve({ collections: [{ id: "B", name: "最新名称", revision: 9 }] });
  await latest;
  c.requests[0].resolve({ collections: [{ id: "B", name: "旧名称", revision: 2 }] });
  await old;
  assert.equal(c.ui.scopeCollectionID("ask-collection"), "B");
  assert.equal(c.byId("ask-collection").options.find((option) => option.value === c.byId("ask-collection").value).textContent, "最新名称");
});

test("search select sends exact selected collection; its empty option retains the all-documents API", async () => {
  const c = client();
  const paths = [];
  c.ui.configure(async (url) => { paths.push(url); return { hits: [] }; });
  c.byId("query").value = "验收标准";
  for (const scope of ["not-loaded-yet", ""]) {
    c.ui.updateScopeSelect("search-collection", scope);
    await c.byId("search-form").events.get("submit")({ preventDefault() {} });
  }
  assert.equal(new URL(paths[0], "http://local").searchParams.get("collection_id"), "not-loaded-yet");
  assert.equal(new URL(paths[1], "http://local").searchParams.has("collection_id"), false);
});

test("an empty assistant scope is actionable and never widens to all documents", async () => {
  const c = client();
  const load = c.ui.loadCollections(true);
  c.requests.at(-1).resolve({ collections: [{ id: "empty-secret-id", name: "空资料集", revision: 2, memberCount: 0 }] });
  await load;
  c.ui.selectAssistantCollection("empty-secret-id");
  assert.equal(c.byId("assistant-preview").disabled, true);
  assert.match(c.byId("assistant-status").textContent, /还没有可查找的资料.*资料库.*切换资料集/);
  assert.doesNotMatch(c.byId("assistant-collection").options.map((option) => option.value).join(" "), /empty-secret-id/);
  const before = c.requests.length;
  await c.ui.previewAssistant();
  assert.equal(c.requests.length, before, "an empty scope must not call the model or silently become all documents");
});

test("library selection does not mutate find, Ask, or assistant scope", () => {
  const c = client();
  c.ui.activateCollection({ id: "B", name: "问答资料", revision: 1, memberCount: 2 });
  c.ui.updateScopeSelect("search-collection", "A");
  c.ui.updateScopeSelect("ask-collection", "B");
  c.ui.selectAssistantCollection("A");
  c.ui.activateCollection({ id: "C", name: "正在整理的资料", revision: 1, memberCount: 3 });
  assert.equal(c.ui.scopeCollectionID("search-collection"), "A");
  assert.equal(c.ui.scopeCollectionID("ask-collection"), "B");
  assert.equal(c.ui.scopeCollectionID("assistant-collection"), "A");
});

test("purge status stays actionable without exposing document identity or raw failure code", async () => {
  const c = client();
  const purge = { documentId: "document-secret-id", status: "failed", remainingBlobCount: 2, lastErrorCode: "FAIL_SECRET" };
  const rendered = c.ui.renderPurge(purge);
  assert.match(rendered.textContent, /资料清理未完成.*2 个对象待处理.*重试/);
  assert.doesNotMatch(rendered.textContent, /document-secret-id|FAIL_SECRET/);
  c.ui.configure(async (url) => {
    if (url.includes("purge-status")) return purge;
    if (url.startsWith("/api/v1/documents/purges?")) return { purges: [] };
    throw new Error("Unexpected request: " + url);
  });
  await c.ui.checkPurgeStatus("document-secret-id");
  assert.match(c.byId("purge-status-result").textContent, /清理未完成.*2 个对象待处理.*安全重试/);
  assert.doesNotMatch(c.byId("purge-status-result").textContent, /document-secret-id|FAIL_SECRET/);
});

test("diagnostics renders an allowlist and ignores object identities, paths, and user content", async () => {
  const c = client();
  c.ui.configure(async () => ({
    vaultStatus: "ready", databaseStatus: "ready", recoveredJobs: 1, cleanedStagingFiles: 2,
    sweptBlobCandidates: 3, workerStatus: "idle", modelStatus: "configured", pdfAvailable: true,
    documentId: "document-secret-id", collectionId: "collection-secret-id", vaultPath: "/secret/path",
    rawError: "RAW_SECRET", userQuery: "USER_SECRET"
  }));
  await c.ui.loadDiagnostics();
  assert.match(c.byId("diagnostics").textContent, /资料空间正常.*本地数据库正常.*后台处理空闲/);
  assert.doesNotMatch(c.byId("diagnostics").textContent, /secret-id|\/secret\/path|RAW_SECRET|USER_SECRET/);
});

test("uncertain Ask submission locks its exact scope across option refresh and reuses the original request", async () => {
  const c = client();
  c.ui.setConversation({ id: "conversation-1", title: "问题记录", revision: 4 });
  c.ui.updateScopeSelect("ask-collection", "selected-unloaded");
  c.byId("ask-question").value = "验收标准";
  const first = c.byId("ask-form").events.get("submit")({ preventDefault() {} });
  const submitted = c.requests[0];
  assert.equal(submitted.body.scopeCollectionId, "selected-unloaded");
  submitted.reject(new Error("network response lost"));
  await first;
  assert.equal(c.byId("ask-collection").disabled, true);
  const refresh = c.ui.loadCollections(true);
  c.requests.at(-1).resolve({ collections: [{ id: "other", name: "另一个集合", revision: 1 }] });
  await refresh;
  c.byId("ask-collection").value = "";
  c.byId("ask-collection").events.get("change")();
  assert.equal(c.ui.scopeCollectionID("ask-collection"), "selected-unloaded");
  c.ui.activateCollection({ id: "other", name: "另一个集合", revision: 1 });
  assert.equal(c.ui.scopeCollectionID("ask-collection"), "selected-unloaded");
  const retry = c.byId("ask-form").events.get("submit")({ preventDefault() {} });
  const replayed = c.requests.at(-1);
  assert.equal(replayed.options.body, submitted.options.body);
  assert.equal(replayed.options.headers["Idempotency-Key"], submitted.options.headers["Idempotency-Key"]);
  replayed.reject(new Error("still uncertain"));
  await retry;
});

test("unsupported backup capability disables controls and prevents a programmatic submit", async () => {
  const c = client();
  c.ui.setBackupCapability(false);
  assert.equal(c.byId("backup-submit").disabled, true);
  assert.equal(c.byId("backup-destination").disabled, true);
  assert.match(c.byId("backup-capability").textContent, /暂不支持/);
  await c.byId("backup-form").events.get("submit")({ preventDefault() {} });
  c.byId("backup-destination").events.get("input")();
  assert.equal(c.requests.length, 0);
  assert.equal(c.byId("backup-submit").disabled, true);
  c.ui.setBackupCapability(true);
  assert.equal(c.byId("backup-submit").disabled, false);
});

test("error status and code are available in collapsed details without cluttering the toast", () => {
  const c = client();
  c.ui.showToast(Object.assign(new Error("服务暂时不可用"), { status: 503, code: "MODEL_UNAVAILABLE" }));
  assert.equal(c.byId("toast").textContent, "服务暂时不可用");
  assert.equal(c.byId("toast-details").hidden, false);
  assert.equal(c.byId("toast-details").open, false);
  assert.match(c.byId("toast-technical").textContent, /503.*MODEL_UNAVAILABLE/);
});

test("collection row exposes human actions and member count without internal identifiers", () => {
  const c = client();
  const item = c.ui.renderCollection({ id: "collection-secret", name: "项目资料", revision: 3, memberCount: 4 });
  const buttons = descendants(item, (node) => node.tagName === "button");
  assert.deepEqual(buttons.map((button) => button.textContent), ["管理资料", "改名", "删除"]);
  assert.match(item.textContent, /项目资料.*4 份可查找资料/);
  assert.doesNotMatch(item.textContent, /collection-secret|3/);
  assert.equal(buttons[0].attributes["aria-pressed"], "false");
  assert.equal(buttons[0].attributes["aria-label"], "管理资料集：项目资料");
});

test("deleting the selected find scope clears stale results and explains the move to all materials", async () => {
  const c = client();
  c.ui.updateScopeSelect("search-collection", "A");
  c.byId("search-results").append(element("li"));
  c.ui.configure(async (url, options = {}) => {
    if (url === "/api/v1/collections" && options.method === "DELETE") return { collectionId: "A", deleted: true };
    if (url.startsWith("/api/v1/collections?")) return { collections: [], nextCursor: "" };
    if (url.startsWith("/api/v1/documents?")) return { documents: [], nextCursor: "" };
    throw new Error("Unexpected request: " + url);
  });
  await c.ui.deleteCollection({ id: "A", name: "项目资料", revision: 1 });
  assert.equal(c.ui.scopeCollectionID("search-collection"), "");
  assert.equal(c.byId("search-results").children.length, 0);
  assert.match(c.byId("search-status").textContent, /资料集已删除.*全部资料.*重新查找/);
  assert.doesNotMatch(c.byId("collection-result").textContent, /collection:/);
});

test("model citation and empty-body refusals identify model output failure rather than blaming the query", () => {
  const c = client();
  for (const limitationCode of ["MISSING_CITATION", "MALFORMED_CITATION", "FOREIGN_CITATION", "MISSING_ANSWER_CONTENT"]) {
    const item = c.ui.renderMessage(messageFixture({ status: "refused", limitationCode, content: "回答未发布。", citations: [] }));
    const explanation = item.children.find((node) => node.className === "limitation").textContent;
    assert.match(explanation, /模型没有给出完整且可核对的回答.*本次未发布.*查看资料原文/);
    assert.doesNotMatch(explanation, /调整.*短语|资料不足|未命中/);
  }
});

test("source changes ask for a new question while missing context retains its distinct explanation", () => {
  const c = client();
  for (const status of ["refused", "failed"]) {
    const item = c.ui.renderMessage(messageFixture({ status, limitationCode: "SOURCE_CHANGED" }));
    assert.match(item.children.find((node) => node.className === "limitation").textContent, /资料已改变.*重新提问/);
  }
  const noContext = c.ui.renderMessage(messageFixture({ status: "refused", limitationCode: "NO_CONTEXT", citations: [], sources: [] }));
  assert.match(noContext.children.find((node) => node.className === "limitation").textContent, /未命中.*未调用.*模型/);
});

test("API problem request ID is retained for collapsed error details", async () => {
  const c = client();
  c.setFetch(async () => ({ ok: false, status: 503, json: async () => ({
    detail: "问答服务暂时不可用", code: "MODEL_UNAVAILABLE", requestId: "request-correlate-123"
  }) }));
  let error;
  try { await c.ui.rawAPI("/api/v1/ask"); } catch (caught) { error = caught; }
  assert.equal(error.requestId, "request-correlate-123");
  c.ui.showToast(error);
  assert.equal(c.byId("toast").textContent, "问答服务暂时不可用");
  assert.match(c.byId("toast-technical").textContent, /request-correlate-123/);
  assert.equal(c.byId("toast-details").open, false);
});

test("historical answers retain their recorded scopes when the current collection or Ask scope changes", () => {
  const c = client();
  c.ui.activateCollection({ id: "B", name: "部署资料", revision: 1 });
  const first = c.ui.renderMessage(messageFixture({ scopeCollectionId: "A" }));
  const second = c.ui.renderMessage(messageFixture({ scopeCollectionId: "B" }));
  c.ui.activateCollection({ id: "C", name: "新选集合", revision: 1 });
  c.ui.updateScopeSelect("ask-collection", "C");
  assert.match(first.children[0].textContent, /依据范围：项目资料/);
  assert.match(second.children[0].textContent, /依据范围：部署资料/);
  assert.doesNotMatch(first.children[0].textContent + second.children[0].textContent, /新选集合/);
  const refreshed = c.ui.renderMessage(messageFixture({ scopeCollectionId: "A" }));
  assert.match(refreshed.children[0].textContent, /依据范围：项目资料/);
  assert.doesNotMatch(refreshed.textContent, /消息 ID|范围集合|修订号|内容哈希/);
  for (const [scopeCollectionId, label] of [[null, "全部资料"], ["not-loaded", "指定资料集（名称暂不可用）"], [undefined, "范围信息不可用"]]) {
    const answer = c.ui.renderMessage(messageFixture({ scopeCollectionId }));
    assert.ok(answer.children[0].textContent.endsWith(`依据范围：${label}`));
  }
});


function naturalClient() {
  const c = client();
  const conversation = { id: "natural-conversation", title: "资料问题", revision: 4 };
  c.ui.setConversation(conversation);
  c.byId("ask-mode").value = "natural";
  c.byId("ask-mode").events.get("change")();
  c.ui.updateScopeSelect("ask-collection", "A", false);
  c.byId("ask-question").value = "部署方案有哪些验收要求？";
  const plan = (overrides = {}) => ({ planId: "d".repeat(32), scopeCollectionId: "A",
    action: "search_collection", searchQuery: "部署方案", message: "", expiresAt: "2026-09-11T08:05:00Z",
    provider: "ollama", model: "local-model", providerConfigVersion: 7,
    promptVersion: "natural-question-v1", promptSha256: "3".repeat(64), ...overrides });
  const submit = () => c.byId("ask-form").events.get("submit")({ preventDefault() {} });
  const confirm = () => c.byId("ask-confirm").events.get("click")();
  async function ready(overrides) {
    const pending = submit();
    c.requests.at(-1).resolve(plan(overrides));
    await pending;
  }
  const answer = (overrides = {}) => ({ id: "natural-answer", conversationId: conversation.id,
    conversationRevision: 6, question: "部署方案有哪些验收要求？", scopeCollectionId: "A", status: "completed", ...overrides });
  return { ...c, conversation, naturalPlan: plan, submit, confirm, ready, answer };
}

async function finishAnswer(c, pending, value = c.answer()) {
  c.requests.at(-1).resolve({ answer: value });
  await new Promise(setImmediate);
  for (const request of c.requests) {
    if (request.url.startsWith("/api/v1/conversations/messages?")) request.resolve({ messages: [] });
    else if (request.url.startsWith("/api/v1/conversations?")) request.resolve({ conversations: [{ ...c.conversation, revision: value.conversationRevision, pendingAnswer: value.status === "pending" }] });
  }
  await pending;
}

test("natural questions are normalized, planned once, and answered only by explicit confirmation", async () => {
  const c = naturalClient();
  c.byId("ask-question").value = "  部署方案有哪些验收要求？  ";
  await c.ready();
  assert.deepEqual(c.requests[0].body, { question: "部署方案有哪些验收要求？", scopeCollectionId: "A" });
  assert.equal(c.requests[0].url, "/api/v1/assistant/answer-plans");
  assert.equal(c.requests.length, 1);
  assert.equal(c.byId("ask-confirm").disabled, false);
  assert.match(c.byId("ask-plan").textContent, /将在“项目资料”中查找：部署方案/);
  assert.doesNotMatch(c.byId("ask-plan").textContent, /dddd|local-model|natural-question-v1|"action"/);
  const pending = c.confirm();
  assert.equal(c.requests[1].url, "/api/v1/assistant/answers");
  assert.deepEqual(c.requests[1].body, { conversationId: c.conversation.id, expectedRevision: 4,
    question: "部署方案有哪些验收要求？", planId: "d".repeat(32) });
  assert.equal(c.byId("ask-mode").disabled, true);
  await finishAnswer(c, pending);
  assert.equal(c.byId("ask-confirm").hidden, true, "accepted plans cannot become a fresh request");
  assert.equal(c.byId("ask-mode").disabled, false);
});

test("natural question length and a known selected scope are checked before calling any model", async () => {
  const c = naturalClient();
  for (const text of [" ", "两字", "词".repeat(342), "部署\u0000方案", "部署\u0085方案"]) {
    c.byId("ask-question").value = text;
    await c.submit();
  }
  assert.equal(c.requests.length, 0);
  c.byId("ask-question").value = "部署方案要注意什么？";
  for (const scope of ["", "not-loaded"]) {
    c.ui.updateScopeSelect("ask-collection", scope, false);
    await c.submit();
  }
  assert.equal(c.requests.length, 0, "unknown scopes must never become all-documents requests");
  assert.match(c.byId("ask-status").textContent, /选择.*资料集/);
});

for (const action of ["clarify", "unsupported"]) {
  test(`natural ${action} displays safe guidance and never admits an answer request`, async () => {
    const c = naturalClient();
    await c.ready({ action, searchQuery: "", message: "请说明资料主题。<script>保留为文本</script>" });
    assert.equal(c.byId("ask-confirm").hidden, true);
    assert.match(c.byId("ask-plan").textContent, /<script>/);
    await c.confirm();
    assert.equal(c.requests.length, 1);
  });
}

for (const [label, change] of [
  ["question", (c) => { c.byId("ask-question").value = "更换为上线方案的问题"; c.byId("ask-question").events.get("input")(); }],
  ["scope A-B-A", (c) => { for (const scope of ["B", "A"]) { c.ui.updateScopeSelect("ask-collection", scope, false); c.byId("ask-collection").events.get("change")(); } }],
  ["mode", (c) => { c.byId("ask-mode").value = "keyword"; c.byId("ask-mode").events.get("change")(); }],
  ["model version", (c) => c.setAssistant({ providerConfigVersion: 8 })]
]) {
  test(`natural ${label} change invalidates a late preview, including transports that ignore abort`, async () => {
    const c = naturalClient();
    const pending = c.submit();
    const preview = c.requests[0];
    change(c);
    assert.equal(preview.options.signal.aborted, true);
    preview.resolve(c.naturalPlan());
    await pending;
    assert.equal(c.byId("ask-plan").hidden, true);
    assert.equal(c.byId("ask-confirm").hidden, true);
  });
}

test("switching conversation during natural planning rejects the old conversation's late preview", async () => {
  const c = naturalClient();
  const pending = c.submit();
  const switched = c.ui.selectConversation({ id: "second-conversation", title: "另一会话", revision: 0 });
  for (const request of c.requests.slice(1)) {
    if (request.url.startsWith("/api/v1/conversations/messages?")) request.resolve({ messages: [] });
    else if (request.url.startsWith("/api/v1/conversations?")) request.resolve({ conversations: [{ id: "second-conversation", title: "另一会话", revision: 0 }] });
  }
  await switched;
  c.requests[0].resolve(c.naturalPlan());
  await pending;
  assert.equal(c.byId("ask-plan").hidden, true);
  assert.equal(c.byId("ask-confirm").hidden, true);
});

for (const invalid of [{ scopeCollectionId: "other" }, { action: "delete_document" }, { searchQuery: "两字" },
    { planId: "wrong" }, { providerConfigVersion: 8 }, { model: "wrong-model" },
    { expiresAt: "2026-09-11T07:59:59Z" }, { promptSha256: "wrong" }]) {
  test(`natural malformed plan ${JSON.stringify(invalid)} cannot enable confirmation`, async () => {
    const c = naturalClient();
    await c.ready(invalid);
    assert.equal(c.byId("ask-confirm").hidden, true);
    await c.confirm();
    assert.equal(c.requests.length, 1);
  });
}

test("natural plan expiry blocks a fresh confirmation without a network request", async () => {
  const c = naturalClient();
  await c.ready({ expiresAt: "2026-09-11T08:00:01Z" });
  c.advance(1001);
  assert.equal(c.byId("ask-confirm").hidden, true);
  assert.match(c.byId("ask-status").textContent, /过期/);
  await c.confirm();
  assert.equal(c.requests.length, 1);
});

test("an uncertain natural answer retries the immutable original request after plan expiry and configuration changes", async () => {
  const c = naturalClient();
  await c.ready();
  const pending = c.confirm();
  const original = c.requests[1];
  const duplicate = c.confirm();
  await duplicate;
  assert.equal(c.requests.length, 2, "double confirmation cannot cause a second request");
  original.reject(new Error("response lost"));
  await pending;
  c.byId("ask-question").value = "不能替换进去的新问题";
  c.byId("ask-question").events.get("input")();
  c.byId("ask-mode").value = "keyword";
  c.byId("ask-mode").events.get("change")();
  c.ui.updateScopeSelect("ask-collection", "B", false);
  c.byId("ask-collection").events.get("change")();
  assert.equal(c.byId("ask-mode").value, "natural");
  assert.equal(c.byId("ask-question").value, original.body.question);
  assert.equal(c.ui.scopeCollectionID("ask-collection"), "A");
  c.advance(300001);
  c.setAssistant({ providerConfigVersion: 8 });
  const retry = c.submit();
  const replay = c.requests.at(-1);
  assert.equal(replay.url, original.url);
  assert.equal(replay.options.body, original.options.body);
  assert.equal(replay.options.headers["Idempotency-Key"], original.options.headers["Idempotency-Key"]);
  assert.equal(c.requests.filter((request) => request.url.endsWith("answer-plans")).length, 1);
  await finishAnswer(c, retry);
});

test("a mismatched natural answer scope remains uncertain and cannot rewrite the frozen retry identity", async () => {
  const c = naturalClient();
  await c.ready();
  const pending = c.confirm();
  const original = c.requests[1];
  original.resolve({ answer: c.answer({ scopeCollectionId: "B" }) });
  await pending;
  assert.equal(c.byId("ask-mode").disabled, true);
  assert.match(c.byId("ask-status").textContent, /重试原问题/);
  assert.equal(c.byId("messages").children.length, 0);
  const retry = c.submit();
  assert.equal(c.requests.at(-1).options.body, original.options.body);
  assert.equal(c.requests.at(-1).options.headers["Idempotency-Key"], original.options.headers["Idempotency-Key"]);
  await finishAnswer(c, retry);
});

test("restored pending conversations lock natural mode until a terminal result", () => {
  const c = naturalClient();
  c.ui.setConversation({ ...c.conversation, pendingAnswer: true, pendingAnswerId: "restored-answer" });
  assert.equal(c.byId("ask-mode").disabled, true);
  assert.equal(c.byId("ask-question").disabled, true);
  c.byId("ask-mode").value = "keyword";
  c.byId("ask-mode").events.get("change")();
  assert.equal(c.byId("ask-mode").value, "natural");
  assert.equal(c.byId("ask-confirm").hidden, true);
});

test("natural retrieval summary stays historical without exposing planner internals or inventing old metadata", async () => {
  const c = naturalClient();
  await c.ready();
  const historical = messageFixture({ scopeCollectionId: "A", retrieval: {
    planId: "historic-plan", searchQuery: "旧问题的原文词语", plannerProvider: "ollama", plannerModel: "old-model",
    plannerConfigVersion: 2, plannerPromptSha256: "f".repeat(64)
  } });
  const rendered = c.ui.renderMessage(historical);
  const details = rendered.children.find((node) => node.className === "retrieval-summary meta");
  assert.match(details.textContent, /本次使用的搜索词：旧问题的原文词语/);
  assert.doesNotMatch(rendered.textContent, /部署方案|local-model|dddd|historic-plan|old-model|ffffffff/);
  for (const retrieval of [null, undefined, { unsafe: "do not guess" }]) {
    assert.equal(c.ui.renderMessage(messageFixture({ retrieval })).children.some((node) => node.className === "retrieval-summary meta"), false);
  }
});

test("keyword mode still sends the exact old Ask body without invoking a planner", async () => {
  const c = naturalClient();
  c.byId("ask-mode").value = "keyword";
  c.byId("ask-mode").events.get("change")();
  c.ui.updateScopeSelect("ask-collection", "");
  c.byId("ask-question").value = "验收标准";
  const pending = c.submit();
  const original = c.requests[0];
  assert.equal(original.url, "/api/v1/ask");
  assert.deepEqual(original.body, { conversationId: c.conversation.id, expectedRevision: 4, question: "验收标准" });
  await finishAnswer(c, pending, c.answer({ question: "验收标准", scopeCollectionId: null }));
});


test("an accepted-but-uncertain natural request can replay even if the current model is unconfigured", async () => {
  const c = naturalClient();
  await c.ready();
  const pending = c.confirm();
  const original = c.requests[1];
  original.reject(new Error("response lost"));
  await pending;
  c.ui.setModelConfigurationState(8, false);
  c.setAssistant({ configured: false, model: "", providerConfigVersion: 0 });
  assert.equal(c.byId("ask-submit").disabled, false);
  assert.match(c.byId("ask-status").textContent, /重试原问题/);
  const retry = c.submit();
  assert.equal(c.requests.at(-1).options.headers["Idempotency-Key"], original.options.headers["Idempotency-Key"]);
  assert.equal(c.requests.at(-1).options.body, original.options.body);
  await finishAnswer(c, retry);
});


test("natural question multiline text follows the server's allowed tabs and newlines", async () => {
  const c = naturalClient();
  c.byId("ask-question").value = "部署方案：\n请列出\t验收要求。";
  const pending = c.submit();
  assert.equal(c.requests[0].body.question, "部署方案：\n请列出\t验收要求。");
  c.requests[0].resolve(c.naturalPlan());
  await pending;
  assert.equal(c.byId("ask-confirm").disabled, false);
});
