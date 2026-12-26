"use strict";

const assert = require("node:assert/strict");
const test = require("node:test");
const { client, messageFixture } = require("./client_fixture.cjs");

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
