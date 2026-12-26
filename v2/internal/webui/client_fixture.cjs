"use strict";

// Load the same factory functions the Go server bundles. Keep each test's
// globals isolated without rewriting the shipped source to intercept startup.
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const dir = path.join(__dirname, "static");
const scripts = fs.readdirSync(dir).filter((name) => name.endsWith(".js")).sort().map((name) =>
  new vm.Script(fs.readFileSync(path.join(dir, name), "utf8"), { filename: name }));

function createTestClient(context, notify) {
  for (const script of scripts) script.runInContext(context);
  let request;
  const app = context.createWorkbench({ request: (...args) => request(...args), notify });
  const { collections, assistant } = app;
  return {
    ...app.library, ...collections, ...app.search, ...app.messages, ...assistant, ...app.answers, ...app.backups,
    loadDiagnostics: app.loadDiagnostics, showToast: app.showToast, rawAPI: app.requestAPI,
    get modelState() { return assistant.modelState; },
    get state() {
      return { id: collections.activeID, revision: collections.activeRevision,
        memberCount: collections.collectionMetadata.get(collections.activeID)?.memberCount };
    },
    configure(network) { request = network; }
  };
}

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
    URLSearchParams, btoa, TextEncoder, AbortController, Headers, Date: TestDate, crypto: require("node:crypto").webcrypto,
    document: { getElementById: byId, createElement: element,
      createTextNode(text) { const node = element("#text"); node.textContent = text; return node; },
      querySelectorAll() { return []; } },
    window: {
      setTimeout(callback, delay) { const id = ++timerID; timers.set(id, { callback, at: now + delay }); return id; },
      clearTimeout(id) { timers.delete(id); },
      confirm() { return true; }
    }
  });
  const ui = createTestClient(context);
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

module.exports = { createTestClient, client, element, messageFixture };
