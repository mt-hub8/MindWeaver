"use strict";

const assert = require("node:assert/strict");
const test = require("node:test");
const { client, element, messageFixture } = require("./client_fixture.cjs");

function descendants(node, predicate) {
  return node.children.flatMap((child) => [...(predicate(child) ? [child] : []), ...descendants(child, predicate)]);
}

function outsideDetails(node) {
  return node.children.filter((child) => child.tagName !== "details").map((child) => child.textContent).join(" ");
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
