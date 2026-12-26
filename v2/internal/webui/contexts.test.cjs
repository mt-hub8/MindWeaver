"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const tick = () => new Promise((resolve) => setImmediate(resolve));

async function panel() {
  const controls = new Map();
  const requests = [];
  function element() {
    const handlers = {};
    return {
      value: "", textContent: "", children: [], elements: [],
      setAttribute(name, value) { this[name] = value; },
      get options() { return this.children; },
      addEventListener(type, handler) { handlers[type] = handler; },
      fire(type) { handlers[type]({ preventDefault() {} }); },
      add(option) { this.children.push(option); },
      prepend(...children) { this.children.unshift(...children); },
      append(...children) { this.children.push(...children); },
      replaceChildren(...children) { this.children = children; },
      set innerHTML(_) { throw new Error("untrusted HTML"); }
    };
  }
  const byId = (id) => {
    if (!controls.has(id)) controls.set(id, element());
    return controls.get(id);
  };
  const context = vm.createContext({
    document: { createElement: element },
    Option: class { constructor(text, value) { this.value = value; this.text = text; } }
  });
  vm.runInContext(fs.readFileSync(path.join(__dirname, "static/contexts.js"), "utf8"), context);
  const ui = context.createContextPanel({
    byId, actionButton: (label, click) => ({ label, click }), showToast: assert.fail,
    api(url, opts) {
      return new Promise((resolve, reject) => requests.push({
        url, body: JSON.parse(opts.body), resolve, reject
      }));
    }
  });
  const ready = ui.start();
  ui.setModel(false);
  requests.shift().resolve({ project: "local", entries: [] });
  requests.shift().resolve({ sessions: [{ name: "测试会话", count: 1 }] });
  await tick();
  requests.shift().resolve({ turns: [{ id: 8, question: "q", reply: "a", createdAt: 0 }] });
  await ready;
  return { byId, requests, ui };
}

test("a stale context preview cannot replace a newer query or inject markup", async () => {
  const { byId, requests } = await panel();
  byId("context-query").value = "旧查询";
  byId("context-preview").fire("click");
  byId("context-query").value = "新查询";
  byId("context-query").fire("input");
  byId("context-filter").fire("submit");
  const [old, fresh] = requests;
  assert.equal(old.url, "/api/v1/contexts/recall");
  assert.equal(fresh.body.query, "新查询");
  fresh.resolve({ entries: [{ name: "<img>", text: "new", updatedAt: 0 }], next: 9 });
  await tick();
  old.resolve({ entries: [] });
  await tick();
  assert.equal(byId("context-list").children[0].children[1].textContent, "<img>");
  assert.equal(byId("context-more").hidden, false);
});

test("an MCP update cannot make a failed manual turn overwrite new history", async () => {
  const { byId, requests } = await panel();
  byId("turn-question").value = "任务";
  byId("turn-reply").value = "草稿";
  byId("turn-form").fire("submit");
  assert.equal(byId("thread-select").disabled, true);
  assert.equal(requests[0].url, "/api/v1/contexts/turns");
  assert.deepEqual(requests[0].body, { session: "测试会话", expectedTurn: 8, question: "任务", reply: "草稿" });
  requests.shift().reject({ code: "CONFLICT", message: "内容已更新" });
  await tick();
  assert.equal(byId("turn-submit").disabled, true);
  assert.equal(byId("turn-reply").value, "草稿");
  assert.equal(byId("thread-refresh").disabled, false);
  byId("thread-refresh").fire("click");
  requests.shift().resolve({ sessions: [{ name: "测试会话", count: 2 }] });
  await tick();
  requests.shift().resolve({ turns: [{ id: 11, question: "q", reply: "a", createdAt: 0 }] });
  await tick();
  byId("turn-form").fire("submit");
  assert.equal(requests[0].body.expectedTurn, 11);
  assert.equal(requests[0].body.reply, "草稿");
});

test("handoff view keeps its filter across pages and closes precisely the version shown", async () => {
  const { byId, requests } = await panel();
  const toggle = byId("context-handoffs");
  toggle.fire("click");
  assert.equal(toggle["aria-pressed"], "true");
  assert.deepEqual(requests[0].body, { query: "", before: 0, kind: "handoff" });
  const task = { name: "交接/PDF", text: "状态 阻塞\n目标 <img>\n下一步 验证", kind: "handoff",
    pinned: true, origin: "codex", updatedAt: 0, revision: 41 };
  requests.shift().resolve({ entries: [task], next: 41 });
  await tick();
  const [header, title, body, actions] = byId("context-list").children[0].children;
  assert.match(header.children[0].textContent, /置顶 · 交接 · 阻塞/);
  assert.match(header.children[1].textContent, /Codex 自动交接/);
  assert.equal(title.textContent, "PDF");
  assert.equal(body.children[0].children[1].textContent, "<img>");
  assert.equal(body.children[1].children[0].textContent, "下一步");
  assert.equal(body.children[1].children[1].textContent, "验证");
  byId("context-more").fire("click");
  assert.deepEqual(requests[0].body, { query: "", before: 41, kind: "handoff" });
  requests.shift().resolve({ entries: [], next: 0 });
  await tick();
  const button = actions.children[0];
  assert.equal(button.label, "标为完成");
  const finished = button.click({ currentTarget: button });
  const closed = "状态 已完成\n目标 <img>\n下一步 验证";
  assert.equal(button.disabled, true);
  assert.deepEqual(requests[0].body, {
    name: task.name, pinned: true, text: closed, kind: "handoff", expectedRevision: 41
  });
  requests.shift().resolve({});
  await tick();
  assert.equal(requests[0].body.kind, "handoff");
  requests.shift().resolve({ entries: [{ ...task, text: closed, revision: 42 }], next: 0 });
  await finished;
  assert.equal(byId("context-list").children[0].children[3].children[0].label, "编辑");
  byId("context-preview").fire("click");
  assert.equal(toggle["aria-pressed"], "false");
  assert.deepEqual(requests[0].body, { query: "" });
  requests.shift().resolve({ entries: [] });
  await tick();
});
