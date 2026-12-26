"use strict";

function createWorkbench({ request, notify } = {}) {
  let csrfToken = "";

  const byId = (id) => document.getElementById(id);
  let project = null;

  function setBadge(text, kind) {
    const badge = byId("runtime-badge");
    badge.textContent = text;
    badge.className = `badge ${kind}`;
  }

  function displayToast(message) {
    const toast = byId("toast");
    const error = typeof message === "object" && message !== null ? message : null;
    toast.textContent = error ? error.message : message;
    const details = byId("toast-details");
    const technical = byId("toast-technical");
    if (details && technical) {
      technical.textContent = error ? [error.status && `HTTP ${error.status}`, error.code,
        error.requestId && `请求 ID：${error.requestId}`].filter(Boolean).join(" · ") : "";
      details.hidden = !technical.textContent;
      details.open = false;
    }
    toast.hidden = false;
    window.setTimeout(() => { toast.hidden = true; }, 7000);
  }

  function emptyItem(message) {
    const item = document.createElement("li");
    item.className = "empty";
    item.textContent = message;
    return item;
  }

  function documentTitle(value) {
    return typeof value === "string" && value.trim() ? value : "资料（未提供标题）";
  }

  function actionButton(text, action, danger = false) {
    const button = document.createElement("button");
    button.type = "button";
    button.className = danger ? "danger" : "secondary";
    button.textContent = text;
    button.addEventListener("click", action);
    return button;
  }

  async function refreshCSRF() {
    const response = await fetch("/session/csrf", {
      method: "GET",
      credentials: "same-origin"
    });
    if (!response.ok) throw new Error("本地会话已失效，请返回终端重新打开工作台。");
    const payload = await response.json();
    if (typeof payload.csrfToken !== "string" || !/^[A-Za-z0-9_-]{43}$/.test(payload.csrfToken)) {
      throw new Error("本地会话返回了无效的安全凭据。");
    }
    return payload.csrfToken;
  }

  async function requestAPI(path, options = {}) {
    const request = { credentials: "same-origin", ...options };
    request.headers = new Headers(options.headers || {});
    if (request.method && !["GET", "HEAD"].includes(request.method)) {
      request.headers.set("X-MindWeaver-CSRF", csrfToken);
    }
    const response = await fetch(path, request);
    if (!response.ok) {
      let detail = "请求未完成，请稍后重试。";
      let code = "";
      let requestId = "";
      try {
        const problem = await response.json();
        detail = problem.detail || problem.title || detail;
        code = problem.code || "";
        requestId = typeof problem.requestId === "string" ? problem.requestId : "";
      } catch (_) {}
      const error = new Error(detail);
      error.status = response.status;
      error.code = code;
      error.requestId = requestId;
      throw error;
    }
    if (response.status === 204) return null;
    return response.json();
  }

  const definiteMutationCodes = new Set([
    "INVALID_ARGUMENT", "UNAUTHENTICATED", "FORBIDDEN", "NOT_FOUND",
    "CONFLICT", "RESOURCE_LIMIT"
  ]);

  function definiteMutationFailure(error) {
    return definiteMutationCodes.has(error.code);
  }

  async function loadDiagnostics() {
    const payload = await api("/api/v1/diagnostics");
    const target = byId("diagnostics");
    target.replaceChildren();
    const stateLabels = {
      ready: "正常",
      ok: "正常",
      healthy: "正常",
      idle: "空闲",
      running: "运行中",
      unavailable: "不可用",
      degraded: "需要检查",
      invalid: "配置需修复",
      configured: "已配置",
      unconfigured: "未配置"
    };
    const stateLabel = (value) => stateLabels[value] || "状态需检查";
    const entries = [
      ["资料空间", stateLabel(payload.vaultStatus)],
      ["本地数据库", stateLabel(payload.databaseStatus)],
      ["启动恢复任务", String(payload.recoveredJobs)],
      ["清理暂存文件", String(payload.cleanedStagingFiles)],
      ["启动清理对象", String(payload.sweptBlobCandidates)],
      ["后台处理", stateLabel(payload.workerStatus)],
      ["问答模型", payload.modelStatus === "unconfigured" ? "未配置（不影响本地检索）" :
        (payload.modelStatus === "invalid" ? "配置需修复（不影响本地检索）" : stateLabel(payload.modelStatus))],
      ["PDF 隔离解析", payload.pdfAvailable ? "可用" : "不可用（TXT / Markdown 可用）"]
    ];
    for (const [name, value] of entries) {
      const term = document.createElement("dt"); term.textContent = name;
      const description = document.createElement("dd"); description.textContent = value;
      target.append(term, description);
    }
  }

  const api = request || requestAPI;
  const showToast = notify || displayToast;
  const ui = { byId, api, showToast, emptyItem, actionButton, documentTitle, definiteMutationFailure, getProject: () => project };

  // Cross-panel callbacks run on interaction, after all panels are bound.
  const backups = createBackups(ui);
  const collections = createCollections(ui, {
    loadDocuments: (reset) => library.loadDocuments(reset), updateCollectionScopes, onScopeDeleted
  });
  const library = createLibrary(ui, collections);
  const search = createSearch(ui, collections);
  const messages = createMessages(ui, collections);
  const assistant = createAssistant(ui, collections, {
    renderSearchHit: search.renderSearchHit, loadDiagnostics,
    invalidateAnswerPlan: (message) => answers.invalidateAnswerPlan(message),
    updateAskAvailability: () => answers.updateAskAvailability()
  });
  const answers = createAnswers(ui, collections, assistant, messages, library.loadPurges);
  const { scopeCollectionID, updateScopeSelect, loadCollections, loadMembers } = collections;
  const { loadDocuments, loadPurges } = library;
  const { loadConversations, loadMessages } = answers;
  const { loadOllamaConfiguration, loadAssistantConfiguration } = assistant;

  function updateCollectionScopes() {
    updateScopeSelect("search-collection");
    updateScopeSelect("ask-collection", answers.lockedScope ?? scopeCollectionID("ask-collection"), !answers.naturalQuestionMode());
    updateScopeSelect("assistant-collection", assistant.selectedID, false);
    assistant.updateAssistantAvailability();
  }

  function onScopeDeleted(id, searchScope, askScope) {
    if (assistant.selectedID === id) assistant.selectAssistantCollection("");
    updateScopeSelect("search-collection", searchScope === id ? "" : searchScope);
    updateScopeSelect("ask-collection", answers.lockedScope ?? (askScope === id ? "" : askScope), !answers.naturalQuestionMode());
    if (searchScope === id) search.resetSearchResults("资料集已删除，查找范围已改为全部资料；请重新查找。");
    if (askScope === id) answers.invalidateAnswerPlan("资料集已删除，请重新选择范围。");
  }

  function onClick(id, run) {
    byId(id).addEventListener("click", () => run().catch((error) => showToast(error)));
  }

  onClick("documents-more", () => loadDocuments(false));
  onClick("collections-more", () => loadCollections(false));
  onClick("members-more", () => loadMembers(false));
  onClick("purges-more", () => loadPurges(false));
  onClick("refresh-documents", () => loadDocuments(true));
  onClick("refresh-collections", () => loadCollections(true));
  onClick("refresh-purges", () => loadPurges(true));
  onClick("conversations-more", () => loadConversations(false));
  onClick("messages-more", () => loadMessages(false));
  onClick("refresh-conversations", () => loadConversations(true));
  onClick("refresh-messages", () => loadMessages(true));
  onClick("refresh-diagnostics", () => loadDiagnostics());

  async function bootstrap() {
    const params = new URLSearchParams(window.location.hash.slice(1));
    const token = params.get("bootstrap");
    history.replaceState(null, "", window.location.pathname);
    if (token) {
      const response = await fetch("/bootstrap/exchange", {
        method: "POST",
        credentials: "same-origin",
        headers: { "X-MindWeaver-Bootstrap": token }
      });
      if (!response.ok) throw new Error("一次性启动链接已失效，请返回终端重新启动工作台。");
      const payload = await response.json();
      csrfToken = payload.csrfToken;
    } else {
      csrfToken = await refreshCSRF();
    }
    const runtime = await api("/api/v1/runtime");
    project = createContextPanel({ byId, api, actionButton, showToast });
    backups.setBackupCapability(runtime.backupAvailable);
    byId("startup").hidden = true;
    byId("workspace").hidden = false;
    setBadge("本地工作台已就绪", "ready");
    if (runtime.modelStatus === "unconfigured") {
      byId("model-detail").textContent = "当前未配置问答模型；导入、资料集管理和原文查找仍可正常使用。搜索词助手的状态见下方助手区域。";
    }
    if (runtime.pdfAvailable) {
      byId("file").accept = ".txt,.md,.markdown,.pdf,text/plain,text/markdown,application/pdf";
      byId("file").labels[0].textContent = "本地文件（TXT / Markdown / 文本型 PDF，最大 4 MiB）";
    }
    await Promise.all([
      project.start().catch((error) => showToast(error)),
      loadDocuments(true), loadCollections(true), loadMembers(true), loadPurges(true), loadDiagnostics(),
      loadOllamaConfiguration(), loadAssistantConfiguration().catch((error) => showToast(error)),
      loadConversations(true), loadMessages(true)
    ]);
  }

  async function start() {
    bindWorkspaceNavigation();
    try {
      await bootstrap();
    } catch (error) {
      setBadge("启动失败", "error");
      byId("startup-title").textContent = "无法打开工作台";
      byId("startup-detail").textContent = error.message;
      const spinner = document.querySelector(".spinner");
      if (spinner) spinner.remove();
    }
  }

  return {
    start, library, collections, search, messages, assistant, answers, backups,
    loadDiagnostics, showToast, requestAPI
  };
}
