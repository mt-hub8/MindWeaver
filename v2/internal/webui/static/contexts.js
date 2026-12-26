"use strict";

function createContextPanel({ byId: el, api, actionButton, showToast }) {
  const kinds = { note: "笔记", constraint: "约束", decision: "决策", handoff: "交接", source: "资料摘录" };
  const origins = { mcp: "MCP", web: "手动", ollama: "Ollama" };
  const request = (path, data, method = "POST") => api("/api/v1/contexts" + path, {
    method, headers: { "Content-Type": "application/json" }, body: JSON.stringify(data)
  });
  const node = (tag, text, className = "") => {
    const element = document.createElement(tag);
    element.className = className;
    element.textContent = text;
    return element;
  };
  const on = (id, event, handler) => el(id).addEventListener(event, (e) => {
    e.preventDefault();
    Promise.resolve(handler(e)).catch(showToast);
  });
  const when = (date) => new Date(date).toLocaleString("zh-CN", { dateStyle: "short", timeStyle: "short" });
  const editor = el("context-editor");
  let editing = null;
  let saving = false;
  let searchGeneration = 0;
  let cursor = 0;
  let filter = "";
  let preview = false;

  function edit(entry, kind = "note", name = "", text = "") {
    if (saving) return;
    editing = entry;
    el("context-editor-title").textContent = entry ? "编辑记忆" : "新建记忆";
    el("entry-name").value = entry ? entry.name : name.slice(0, 100);
    el("entry-name").readOnly = !!entry;
    el("entry-kind").value = entry ? entry.kind : kind;
    el("entry-text").value = entry ? entry.text : text;
    el("entry-pin").checked = !!entry?.pinned;
    el("entry-note").textContent = kind === "source"
      ? "摘录会独立保存。删除原资料不会删除摘录。请先核对内容。"
      : "保存后，连接此项目的 MCP 客户端可以读取这条记忆。";
    el("entry-status").textContent = text.length > 4096 ? "请先将内容整理到 4096 字以内。" : "";
    editor.showModal();
    el(entry ? "entry-text" : "entry-name").focus();
  }

  function draft(kind, name, text) {
    el("context-home").click();
    edit(null, kind, name, text);
  }

  function entryNode(entry) {
    const item = node("li", "");
    const header = node("div", "", "context-byline");
    header.append(node("span", (entry.pinned ? "置顶 · " : "") + kinds[entry.kind], "context-kind"),
      node("span", (origins[entry.origin] || "本地") + " · " + when(entry.updatedAt), "meta"));
    const body = node("div", entry.text, "context-body");
    const actions = node("div", "", "actions");
    actions.append(actionButton("编辑", () => edit(entry)), actionButton("删除", async (event) => {
      if (!window.confirm("永久删除记忆“" + entry.name + "”？已记录的对话仍会保留。")) return;
      const button = event.currentTarget;
      button.disabled = true;
      try {
        await request("", { name: entry.name, expectedRevision: entry.revision }, "DELETE");
        await list(preview);
      } catch (error) {
        showToast(error);
      } finally { button.disabled = false; }
    }, true));
    item.append(header, node("h3", entry.name), body, actions);
    return item;
  }

  async function list(recall = false, more = false) {
    const generation = ++searchGeneration;
    if (!more) {
      cursor = 0;
      preview = recall;
      filter = el("context-query").value.trim();
      el("context-list").replaceChildren();
      el("context-more").hidden = true;
    }
    el("context-preview").textContent = preview ? "返回列表" : "预览召回";
    el("context-more").disabled = true;
    el("context-status").textContent = "正在读取本机记忆…";
    try {
      const result = await request(recall ? "/recall" : "/list",
        recall ? { query: filter } : { query: filter, before: cursor });
      if (generation !== searchGeneration) return;
      el("context-project").textContent = "本机项目  /  " + result.project;
      cursor = result.next || 0;
      el("context-more").hidden = !cursor;
      const items = el("context-list");
      items.append(...result.entries.map(entryNode));
      if (!items.children.length) items.append(node("li", filter
        ? "没有匹配的记忆，试试其他词。" : "还没有项目记忆。先记下一个约束，或从资料中摘录一段原文。", "empty"));
      el("context-status").textContent = recall
        ? "召回 " + result.entries.length + " 条 · 置顶优先，按关键词匹配" + (result.truncated ? " · 已达到上下文上限" : "")
        : filter ? "匹配“" + filter + "”" : "按最近更新排序";
    } catch (error) {
      if (generation === searchGeneration) el("context-status").textContent = error.message;
    } finally {
      if (generation === searchGeneration) el("context-more").disabled = false;
    }
  }

  editor.addEventListener("cancel", (event) => { if (saving) event.preventDefault(); });
  on("context-add", "click", () => edit(null));
  on("entry-cancel", "click", () => editor.close());
  on("entry-form", "submit", async () => {
    if (saving) return;
    const body = { name: el("entry-name").value.trim(), text: el("entry-text").value,
      pinned: el("entry-pin").checked, kind: el("entry-kind").value, expectedRevision: editing?.revision || 0 };
    if (!body.name || !body.text.trim() || body.text.length > 4096) {
      el("entry-status").textContent = "请输入标题和内容，内容最多 4096 字。";
      return;
    }
    saving = true;
    const fields = Array.from(el("entry-form").elements);
    fields.forEach((field) => { field.disabled = true; });
    try {
      await request("", body, "PUT");
      editor.close();
      el("context-query").value = "";
      await list();
    } catch (error) {
      el("entry-status").textContent = error.code === "CONFLICT"
        ? (editing ? "记忆已变更。请复制草稿，关闭并刷新后再编辑。" : "已有同名记忆，请更换标题或编辑已有条目。")
        : error.message;
    } finally {
      saving = false;
      fields.forEach((field) => { field.disabled = false; });
    }
  });
  on("context-filter", "submit", () => list());
  on("context-preview", "click", () => list(!preview));
  on("context-refresh", "click", () => list(preview));
  on("context-more", "click", () => list(false, true));
  el("context-query").addEventListener("input", () => {
    ++searchGeneration;
    el("context-more").hidden = true;
    el("context-list").replaceChildren();
    preview = false;
    el("context-preview").textContent = "预览召回";
    if (!el("context-query").value) list();
    else el("context-status").textContent = "查找完整词句，或预览相关记忆。";
  });

  let session = "";
  let latest = 0;
  let sessionsNext = 0;
  let turnsNext = 0;
  let modelReady = false;
  let busy = false;
  let loaded = false;
  const chooser = el("thread-select");
  const log = el("thread-log");
  const status = el("turn-status");
  const mode = el("turn-mode");

  function controls() {
    const manual = mode.value === "manual";
    el("turn-reply").hidden = !manual;
    el("turn-reply").required = manual;
    el("turn-submit").textContent = manual ? "记录一轮" : "发送";
    el("turn-help").textContent = manual ? "仅保存本轮对话，不调用模型。"
      : modelReady ? "自动召回相关记忆及最近对话。" : "请先配置本地模型，或切换到手动记录。";
    for (const id of ["thread-select", "thread-new", "thread-refresh", "thread-more", "turns-more",
      "thread-clear", "turn-mode", "turn-question", "turn-reply"]) el(id).disabled = busy;
    el("turn-submit").disabled = busy || !loaded || (!manual && !modelReady);
    el("thread-clear").hidden = !latest || !loaded;
    el("turns-more").hidden = !turnsNext;
    el("thread-more").hidden = !sessionsNext;
  }

  // One flight across session selection, history pages and turn mutations
  // keeps an older response from rebinding a draft to another conversation.
  async function run(task) {
    if (busy) return;
    busy = true;
    controls();
    status.textContent = "";
    try { await task(); }
    catch (error) {
      if (error.code === "CONFLICT") loaded = false;
      status.textContent = error.message + " 请刷新对话后核对。";
    } finally { busy = false; controls(); }
  }

  function turnNode(turn) {
    const item = node("li", "");
    item.append(node("div", turn.question, "context-question"), node("div", turn.reply, "context-answer"),
      node("span", (origins[turn.origin] || "本地") + " · " + when(turn.createdAt), "meta"),
      actionButton("存为记忆", () => edit(null, "handoff", turn.question.replace(/\s+/g, " "), turn.reply)));
    return item;
  }

  async function history(older = false) {
    if (!older) {
      latest = turnsNext = 0;
      loaded = false;
      log.replaceChildren();
    }
    const page = await request("/history", { session, before: turnsNext });
    const height = log.scrollHeight;
    log.prepend(...page.turns.map(turnNode));
    turnsNext = page.next;
    if (!older) latest = page.turns.at(-1)?.id || 0;
    if (!latest) log.append(node("li", "写下当前任务，再记录进展。下次可以在这里或 Codex 中继续。", "empty"));
    log.scrollTop = older ? log.scrollHeight - height : log.scrollHeight;
    loaded = true;
  }

  async function sessions(more = false) {
    const page = await request("/sessions", { before: more ? sessionsNext : 0 });
    sessionsNext = page.next;
    if (!session) session = page.sessions[0]?.name || "默认对话";
    if (!more) chooser.replaceChildren();
    for (const row of page.sessions) {
      if (!Array.from(chooser.options).some((option) => option.value === row.name))
        chooser.add(new Option(row.name + " · " + row.count + " 轮", row.name));
    }
    if (!Array.from(chooser.options).some((option) => option.value === session))
      chooser.add(new Option(session, session), 0);
    chooser.value = session;
    if (!more) await history();
  }

  function select(name) {
    if (!name || session === name) return;
    if ((el("turn-question").value || el("turn-reply").value) && !window.confirm("切换对话会丢弃未提交的草稿，继续吗？")) {
      chooser.value = session;
      return;
    }
    el("turn-question").value = el("turn-reply").value = "";
    session = name;
    if (!Array.from(chooser.options).some((option) => option.value === session)) chooser.add(new Option(session, session), 0);
    chooser.value = session;
    return run(() => history());
  }

  on("thread-new", "click", () => {
    const name = window.prompt("输入对话名称。使用已有名称可继续原对话。")?.trim();
    if (name && name.length > 100) return showToast("对话名称最多 100 字。");
    return select(name);
  });
  on("thread-refresh", "click", () => run(() => sessions()));
  on("thread-more", "click", () => run(() => sessions(true)));
  on("turns-more", "click", () => run(() => history(true)));
  chooser.addEventListener("change", () => select(chooser.value));
  mode.addEventListener("change", controls);
  on("thread-clear", "click", () => run(async () => {
    if (!latest || !window.confirm("永久删除“" + session + "”的所有对话记录？已单独保存的记忆会保留。")) return;
    await request("/sessions", { session, expectedTurn: latest }, "DELETE");
    await sessions();
  }));
  on("turn-form", "submit", () => {
    if (el("turn-submit").disabled) return;
    return run(async () => {
      const body = { session, question: el("turn-question").value, expectedTurn: latest };
      const manual = mode.value === "manual";
      if (manual) body.reply = el("turn-reply").value;
      status.textContent = manual ? "正在记录…" : "正在召回记忆并等待本机模型…";
      const result = await request(manual ? "/turns" : "/chat", body);
      loaded = false;
      el("turn-question").value = "";
      if (manual) el("turn-reply").value = "";
      await sessions();
      status.textContent = manual ? "本轮已记录。" :
        "已使用 " + result.historyCount + " 轮对话，召回 " + (result.recalled.join("、") || "0 条记忆") +
        (result.truncated ? "。部分内容超出上下文上限。" : "。");
    });
  });

  return {
    draft,
    start: () => Promise.all([list(), run(() => sessions())]),
    setModel(ready) {
      if (!busy && !el("turn-reply").value && !el("turn-question").value && modelReady !== ready)
        mode.value = ready ? "model" : "manual";
      if (!ready) mode.value = "manual";
      modelReady = ready;
      controls();
    }
  };
}
