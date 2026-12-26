"use strict";

(() => {
  let csrfToken = "";
  let uploadAttempt = null;
  let uploadInFlight = false;
  let collectionAttempt = null;
  let collectionInFlight = false;
  let activeCollection = "";
  let activeCollectionRevision = null;
  let collectionSelectionGeneration = 0;
  let assistantCollection = "";
  let assistantCollectionSelectionGeneration = 0;
  let documentCursor = "";
  let collectionCursor = "";
  let memberCursor = "";
  let purgeCursor = "";
  let documentGeneration = 0;
  let collectionGeneration = 0;
  let memberGeneration = 0;
  let purgeGeneration = 0;
  let modelConfigVersion = 0;
  let modelConfigured = false;
  let assistantGeneration = 0;
  let assistantPlan = null;
  let assistantController = null;
  let assistantInFlight = false;
  let assistantExpiryTimer = null;
  let assistantConfiguration = null;
  let assistantConfigReadGeneration = 0;
  let assistantConfigController = null;
  let conversationAttempt = null;
  let conversationInFlight = false;
  let conversationCursor = "";
  let messageCursor = "";
  let conversationGeneration = 0;
  let messageGeneration = 0;
  let answerPollGeneration = 0;
  let activeAnswerPoll = "";
  let loadedConversations = 0;
  let loadedMessages = 0;
  let activeConversation = null;
  let askAttempt = null;
  let askInFlight = false;
  let askOutcomeUncertain = false;
  let askGeneration = 0;
  let answerPlan = null;
  let answerPlanGeneration = 0;
  let answerPlanController = null;
  let answerPlanInFlight = false;
  let answerPlanExpiryTimer = null;
  let loadedActiveDocuments = 0;
  let loadedTrashedDocuments = 0;
  let loadedCollections = 0;
  let loadedMembers = 0;
  let loadedPurges = 0;
  let currentSearch = null;
  let nextSearchOffset = null;
  let searchGeneration = 0;
  let backupAttempt = null;
  let backupGeneration = 0;
  let backupAvailable = false;
  const collectionChoices = new Map();
  const collectionMetadata = new Map();
  const collectionTokensByID = new Map();
  const collectionIDsByToken = new Map();
  const conversationControls = new Set();
  let collectionTokenSequence = 0;
  let citationTargetSequence = 0;
  const maxUploadBytes = 4 * 1024 * 1024;
  const byId = (id) => document.getElementById(id);
  let project = null;
  let askMode = byId("ask-mode").value === "natural" ? "natural" : "keyword";

  function setBadge(text, kind) {
    const badge = byId("runtime-badge");
    badge.textContent = text;
    badge.className = `badge ${kind}`;
  }

  function showToast(message) {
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

  function renderSearchHit(hit) {
    const item = document.createElement("li");
    const title = document.createElement("div"); title.className = "document-title";
    title.textContent = documentTitle(hit.documentTitle);
    const meta = document.createElement("div"); meta.className = "meta";
    meta.textContent = `第 ${hit.ordinal + 1} 段${hit.snippetTruncated ? " · 原文节选" : " · 原文片段"}`;
    const snippet = document.createElement("div"); snippet.className = "snippet";
    snippet.textContent = hit.snippet;
    item.append(title, meta, snippet);
    if (project) {
      item.append(actionButton("存为项目记忆", () => project.draft("source",
        documentTitle(hit.documentTitle) + " · 第 " + (hit.ordinal + 1) + " 段",
        meta.textContent + " · " + documentTitle(hit.documentTitle) + "\n" + hit.snippet)));
    }
    return item;
  }

  function collectionOptionToken(collectionID) {
    if (!collectionTokensByID.has(collectionID)) {
      const token = `scope-${++collectionTokenSequence}`;
      collectionTokensByID.set(collectionID, token);
      collectionIDsByToken.set(token, collectionID);
    }
    return collectionTokensByID.get(collectionID);
  }

  function scopeCollectionID(id) {
    return collectionIDsByToken.get(byId(id).value) || "";
  }

  function updateScopeSelect(id, selected = scopeCollectionID(id), includeAll = true) {
    const select = byId(id);
    const previous = scopeCollectionID(id) === selected
      ? Array.from(select.options || []).find((option) => option.value === select.value)
      : null;
    const options = [];
    const add = (collectionID, label) => {
      const option = document.createElement("option");
      option.value = collectionID ? collectionOptionToken(collectionID) : "";
      option.textContent = label;
      options.push(option);
    };
    add("", includeAll ? "全部资料" : "选择资料集");
    for (const [value, name] of collectionChoices) add(value, name);
    // A paginated refresh may not include this scope. Keep its internal binding;
    // never silently broaden a scoped request to all documents.
    if (selected && !collectionChoices.has(selected)) add(selected, previous?.textContent || "已选资料集（名称尚未加载）");
    select.replaceChildren(...options);
    select.value = selected ? collectionOptionToken(selected) : "";
  }

  function updateCollectionScopes() {
    updateScopeSelect("search-collection", scopeCollectionID("search-collection"));
    updateScopeSelect("ask-collection", askReplayLocked() ? askAttempt.scope : scopeCollectionID("ask-collection"), !naturalQuestionMode());
    updateScopeSelect("assistant-collection", assistantCollection, false);
    updateAssistantAvailability();
  }

  function setBackupCapability(available) {
    backupAvailable = available === true;
    const message = backupAvailable ? "此运行环境支持本地备份。" : "此运行环境暂不支持备份。";
    const capability = byId("backup-capability");
    if (capability) capability.textContent = message;
    byId("backup-destination").disabled = !backupAvailable || backupAttempt !== null;
    byId("backup-submit").disabled = !backupAvailable || backupAttempt !== null;
    if (!backupAvailable) {
      byId("backup-cancel").hidden = true;
      byId("backup-status").textContent = message;
    }
  }

  function actionButton(text, action, danger = false) {
    const button = document.createElement("button");
    button.type = "button";
    button.className = danger ? "danger" : "secondary";
    button.textContent = text;
    button.addEventListener("click", action);
    return button;
  }

  function encodeTextHeader(value) {
    const bytes = new TextEncoder().encode(value);
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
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

  async function api(path, options = {}) {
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
    setBackupCapability(runtime.backupAvailable);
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

  function renderDocument(documentItem) {
    const item = document.createElement("li");
    const title = document.createElement("div");
    title.className = "document-title";
    title.textContent = documentTitle(documentItem.title);
    const meta = document.createElement("div");
    meta.className = "meta";
    const ingestionLabels = {
      queued: "等待建立索引",
      running: "正在读取并建立索引",
      succeeded: "可以查找",
      failed: "导入失败，可重试",
      cancelled: "导入已取消，可重试"
    };
    const ingestionState = ingestionLabels[documentItem.ingestionStatus] || (documentItem.activeRevisionId ? "可以查找" : "等待处理");
    meta.textContent = `${documentItem.status === "active" ? "资料库" : "回收站"} · ${ingestionState}`;
    const actions = document.createElement("div");
    actions.className = "actions";
    item.append(title, meta, actions);

    if (documentItem.ingestionStatus === "failed" || documentItem.ingestionStatus === "cancelled") {
      actions.append(actionButton("重试导入", () => retryDocumentIngestion(documentItem)));
    } else if (documentItem.ingestionStatus === "queued" || documentItem.ingestionStatus === "running") {
      actions.append(actionButton("取消导入", () => cancelDocumentIngestion(documentItem)));
    }

    if (documentItem.status === "active") {
      if (activeCollection) {
        const intendedCollection = activeCollection;
        actions.append(actionButton("加入当前资料集", () => addDocumentToCollection(documentItem, intendedCollection)));
      }
      actions.append(actionButton("移到回收站", () => mutateDocument("trash", documentItem, "资料已移到回收站。")));
      return { item, target: byId("active-documents") };
    }
    if (documentItem.status === "trashed") {
      actions.append(
        actionButton("恢复", () => mutateDocument("restore", documentItem, "资料已恢复。")),
        actionButton("永久清理", () => purgeDocument(documentItem), true)
      );
    } else {
      actions.append(actionButton("检查清理状态", () => checkPurgeStatus(documentItem.id)));
    }
    return { item, target: byId("trashed-documents") };
  }

  async function loadDocuments(reset) {
    if (!reset && !documentCursor) return;
    const generation = ++documentGeneration;
    const more = byId("documents-more");
    more.disabled = true;
    if (reset) {
      documentCursor = "";
      loadedActiveDocuments = 0;
      loadedTrashedDocuments = 0;
      byId("active-documents").replaceChildren();
      byId("trashed-documents").replaceChildren();
    }
    const params = new URLSearchParams({ limit: "50" });
    if (documentCursor) params.set("cursor", documentCursor);
    try {
      const payload = await api(`/api/v1/documents?${params}`);
      if (generation !== documentGeneration) return;
      for (const documentItem of payload.documents) {
        const rendered = renderDocument(documentItem);
        const placeholder = rendered.target.querySelector(".empty");
        if (placeholder) placeholder.remove();
        rendered.target.append(rendered.item);
        if (documentItem.status === "active") loadedActiveDocuments += 1;
        else loadedTrashedDocuments += 1;
      }
      documentCursor = payload.nextCursor || "";
      more.hidden = !documentCursor;
      if (loadedActiveDocuments === 0) byId("active-documents").replaceChildren(emptyItem("还没有资料。添加第一份资料后，就可以从原文中查找。"));
      if (loadedTrashedDocuments === 0) byId("trashed-documents").replaceChildren(emptyItem("回收站为空。"));
    } finally {
      if (generation === documentGeneration) more.disabled = false;
    }
  }

  async function retryDocumentIngestion(documentItem) {
    try {
      const payload = await api("/api/v1/documents/retry-ingestion", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ documentId: documentItem.id, expectedRevision: documentItem.revision })
      });
      showToast(payload.changed ? "已重新排队摄取任务。" : "摄取任务已处于可执行状态。");
      await loadDocuments(true);
      monitorCatalogJob(payload.document.ingestionJobId).catch((error) => showToast(error));
    } catch (error) {
      showToast(error);
      await loadDocuments(true).catch((refreshError) => showToast(refreshError));
    }
  }

  async function cancelDocumentIngestion(documentItem) {
    try {
      await api("/api/v1/jobs/cancel", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: documentItem.ingestionJobId })
      });
      showToast("已请求取消摄取任务。");
      monitorCatalogJob(documentItem.ingestionJobId).catch((error) => showToast(error));
    } catch (error) {
      showToast(error);
    } finally {
      await loadDocuments(true).catch((error) => showToast(error));
    }
  }

  async function monitorCatalogJob(jobID) {
    if (!jobID) return;
    for (;;) {
      const payload = await api(`/api/v1/jobs?id=${encodeURIComponent(jobID)}`);
      if (payload.job.status === "failed" || payload.job.status === "cancelled" || payload.job.status === "succeeded") {
        await loadDocuments(true);
        if (activeCollection) await loadMembers(true);
        return;
      }
      await new Promise((resolve) => window.setTimeout(resolve, 700));
    }
  }

  async function mutateDocument(operation, documentItem, successMessage) {
    try {
      await api(`/api/v1/documents/${operation}`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ documentId: documentItem.id, expectedRevision: documentItem.revision })
      });
      showToast(successMessage);
    } catch (error) {
      showToast(error);
    } finally {
      await loadDocuments(true).catch((error) => showToast(error));
      if (activeCollection) await loadMembers(true).catch((error) => showToast(error));
    }
  }

  async function purgeDocument(documentItem) {
    if (!window.confirm(`永久清理“${documentItem.title}”？此操作不能撤销。`)) return;
    try {
      const payload = await api("/api/v1/documents/purge", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ documentId: documentItem.id, expectedRevision: documentItem.revision })
      });
      if (payload.complete === true && payload.state === "complete") {
        showToast("永久清理已完整完成。");
      } else {
        showToast(payload.state === "failed" ? "清理未完成，已保留可重试状态。" : "清理仍在进行中，尚未成功完成。");
      }
    } catch (error) {
      showToast(error);
    } finally {
      await Promise.all([
        loadDocuments(true).catch((error) => showToast(error)),
        loadPurges(true).catch((error) => showToast(error)),
        activeCollection ? loadMembers(true).catch((error) => showToast(error)) : Promise.resolve()
      ]);
    }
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

  function backupStateText(status) {
    if (status.state === "succeeded") {
      return `备份已完成，共 ${status.artifactCount} 个文件。`;
    }
    if (status.state === "canceled") return "备份已取消；如需重试，请重新提交相同目标，新请求会先检查受控暂存残留。";
    if (status.state === "needs_attention" && status.failureCode === "BACKUP_EXISTING_VERIFIED") {
      return "目标中已有完整可验证备份，但无法证明它由本次新请求创建；未将其冒充为新备份。请选择新的空目标创建当前快照。";
    }
    if (status.state === "needs_attention") return "备份需要检查。目标不会被覆盖或自动删除；请选择新的空目标重试。";
    if (status.state === "failed") return "备份未完成。请检查目标位置后重试，或在运行诊断中检查本地状态。";
    return status.cancelRequested ? "正在取消备份并安全收敛文件状态。" : "正在创建备份……";
  }

  function showBackupStatus(status) {
    byId("backup-status").textContent = backupStateText(status);
    const terminal = ["succeeded", "failed", "canceled", "needs_attention"].includes(status.state);
    byId("backup-destination").disabled = !backupAvailable || !terminal;
    byId("backup-cancel").hidden = terminal;
    byId("backup-cancel").disabled = status.cancelRequested === true;
    byId("backup-submit").disabled = !backupAvailable || !terminal;
    if (terminal) backupAttempt = null;
    return terminal;
  }

  async function pollBackup(operationID, generation) {
    const attempt = backupAttempt;
    if (!attempt || attempt.operationID !== operationID || attempt.polling) return;
    attempt.polling = true;
    try {
      for (;;) {
        if (generation !== backupGeneration || backupAttempt !== attempt || attempt.operationID !== operationID) return;
        let status;
        try {
          status = await api(`/api/v1/backups/status?operationId=${encodeURIComponent(operationID)}`);
        } catch (error) {
          if (generation !== backupGeneration || backupAttempt !== attempt) return;
          byId("backup-status").textContent = `${error.message}；可按同一目标再次提交，系统会安全地继续同一次备份。`;
          byId("backup-submit").disabled = !backupAvailable;
          return;
        }
        if (generation !== backupGeneration || backupAttempt !== attempt || attempt.operationID !== operationID) return;
        if (showBackupStatus(status)) return;
        await new Promise((resolve) => window.setTimeout(resolve, 700));
      }
    } finally {
      if (backupAttempt === attempt) attempt.polling = false;
    }
  }

  byId("backup-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    if (!backupAvailable) { setBackupCapability(false); return; }
    const destination = byId("backup-destination").value;
    if (!backupAttempt) backupAttempt = { key: crypto.randomUUID(), destination, operationID: "", polling: false };
    const attempt = backupAttempt;
    const generation = ++backupGeneration;
	byId("backup-destination").disabled = true;
    byId("backup-submit").disabled = true;
    byId("backup-status").textContent = "正在受理备份请求。";
    try {
      const status = await api("/api/v1/backups", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Idempotency-Key": attempt.key },
        body: JSON.stringify({ destination: attempt.destination })
      });
      if (generation !== backupGeneration || backupAttempt !== attempt) return;
      attempt.operationID = status.operationId;
      if (!showBackupStatus(status)) await pollBackup(status.operationId, generation);
    } catch (error) {
      if (generation !== backupGeneration || backupAttempt !== attempt) return;
      showToast(error);
      byId("backup-status").textContent = `${error.message}；响应不确定时，可按同一目标再次提交并继续这次备份。`;
	  if (Number.isInteger(error.status) && error.status < 500) {
		backupAttempt = null;
		byId("backup-destination").disabled = false;
	  }
      byId("backup-submit").disabled = !backupAvailable;
    }
  });

  byId("backup-destination").addEventListener("input", () => {
    if (!backupAvailable) { setBackupCapability(false); return; }
	if (backupAttempt) {
	  byId("backup-destination").value = backupAttempt.destination;
	  return;
	}
    ++backupGeneration;
    byId("backup-cancel").hidden = true;
    byId("backup-submit").disabled = !backupAvailable;
    byId("backup-status").textContent = "尚未创建备份。";
  });

  byId("backup-cancel").addEventListener("click", async () => {
    if (!backupAvailable || !backupAttempt || !backupAttempt.operationID) return;
    const attempt = backupAttempt;
    const generation = backupGeneration;
    try {
      const status = await api("/api/v1/backups/cancel", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ operationId: attempt.operationID })
      });
      if (generation !== backupGeneration || backupAttempt !== attempt) return;
      if (!showBackupStatus(status)) await pollBackup(attempt.operationID, generation);
    } catch (error) {
      showToast(error);
    }
  });

  async function pollJob(jobId) {
    const status = byId("upload-progress");
    for (;;) {
      const payload = await api(`/api/v1/jobs?id=${encodeURIComponent(jobId)}`);
      const job = payload.job;
      if (job.status === "succeeded") {
        status.textContent = "索引已安全激活，可以搜索。";
        await loadDocuments(true);
        return;
      }
      if (job.status === "failed" || job.status === "cancelled") {
        status.textContent = job.status === "cancelled" ? "导入已取消。" : "索引未能完成。请在资料列表中重试；如果问题持续，请检查运行诊断。";
        return;
      }
      status.replaceChildren();
      status.append(document.createTextNode("正在读取资料并建立索引。 "));
      const cancel = actionButton("取消导入", async () => {
        try {
          await api("/api/v1/jobs/cancel", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ id: jobId }) });
        } catch (error) { showToast(error); }
      });
      status.append(cancel);
      await new Promise((resolve) => window.setTimeout(resolve, 700));
    }
  }

  function updateUploadAttemptAvailability() {
    const locked = uploadAttempt !== null;
    byId("title").disabled = locked;
    byId("file").disabled = locked;
    byId("upload-form").querySelector("button[type=submit]").disabled = uploadInFlight;
  }

  function clearUploadAttempt() {
    uploadAttempt = null;
    updateUploadAttemptAvailability();
  }

  byId("upload-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    if (uploadInFlight) return;
    if (!uploadAttempt) {
      const file = byId("file").files[0];
      const title = byId("title").value;
      if (!file) return;
      if (file.size > maxUploadBytes) {
        showToast("文件超过 4 MiB 安全处理上限。");
        return;
      }
      uploadAttempt = Object.freeze({
        key: crypto.randomUUID(), title, filename: file.name, file
      });
    }
    const attempt = uploadAttempt;
    let admitted = false;
    uploadInFlight = true;
    updateUploadAttemptAvailability();
    byId("upload-progress").textContent = "正在发布不可变源文件……";
    try {
      const payload = await api("/api/v1/documents/upload", {
        method: "POST",
        headers: {
          "Idempotency-Key": attempt.key,
          "X-MindWeaver-Title-B64": encodeTextHeader(attempt.title),
          "X-MindWeaver-Filename-B64": encodeTextHeader(attempt.filename),
          "Content-Type": "application/octet-stream"
        },
        body: attempt.file
      });
      if (!payload || typeof payload.documentId !== "string" || payload.documentId.length === 0 ||
          typeof payload.revisionId !== "string" || payload.revisionId.length === 0 ||
          typeof payload.jobId !== "string" || payload.jobId.length === 0 ||
          typeof payload.created !== "boolean") {
        throw new Error("本地服务返回了无效的上传结果。");
      }
      admitted = true;
      byId("upload-progress").textContent = payload.created ? "上传完成，正在建立索引……" : "已识别重复请求，继续跟踪原任务……";
      await pollJob(payload.jobId);
      clearUploadAttempt();
    } catch (error) {
      if (!admitted && definiteMutationFailure(error)) clearUploadAttempt();
      const detail = uploadAttempt === attempt
        ? `${error.message}；结果不确定，再次提交会安全地继续同一次文件导入。`
        : error.message;
      byId("upload-progress").textContent = detail;
      showToast(detail);
    } finally {
      uploadInFlight = false;
      updateUploadAttemptAvailability();
    }
  });

  async function loadSearchPage(offset, append, generation) {
    if (!currentSearch) return;
    const search = currentSearch;
    const params = new URLSearchParams({ q: search.query, limit: "20", offset: String(offset) });
    if (search.collection) params.set("collection_id", search.collection);
    const results = byId("search-results");
    const more = byId("search-more");
    more.disabled = true;
    if (!append) {
      results.replaceChildren();
      byId("search-status").textContent = "正在查找原文……";
    }
    try {
      const payload = await api(`/api/v1/search?${params}`);
      if (generation !== searchGeneration) return;
      if (!append && !payload.hits.length) {
        results.append(emptyItem("没有找到这个连续短语。请缩短搜索词、检查原文用词，或切换查找范围。"));
      }
      for (const hit of payload.hits) {
        results.append(renderSearchHit(hit));
      }
      byId("search-status").textContent = payload.hits.length
        ? `找到 ${payload.hits.length} 条原文片段${append ? "，已继续加载" : ""}。`
        : "没有找到匹配的原文。";
      nextSearchOffset = Number.isInteger(payload.nextOffset) && payload.nextOffset > offset ? payload.nextOffset : null;
      more.hidden = nextSearchOffset === null;
    } catch (error) {
      if (generation !== searchGeneration) return;
      nextSearchOffset = null;
      more.hidden = true;
      byId("search-status").textContent = error.message;
      showToast(error);
    } finally {
      if (generation === searchGeneration) more.disabled = false;
    }
  }

  byId("search-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    currentSearch = {
      query: byId("query").value,
      collection: scopeCollectionID("search-collection")
    };
    nextSearchOffset = null;
    byId("search-more").hidden = true;
    const generation = ++searchGeneration;
    await loadSearchPage(0, false, generation);
  });

  byId("search-more").addEventListener("click", () => {
    if (nextSearchOffset !== null) loadSearchPage(nextSearchOffset, true, searchGeneration);
  });

  function resetSearchResults(message) {
    currentSearch = null;
    nextSearchOffset = null;
    ++searchGeneration;
    byId("search-results").replaceChildren();
    byId("search-more").hidden = true;
    byId("search-status").textContent = message;
  }

  byId("search-collection").addEventListener("change", () => {
    resetSearchResults("查找范围已改变，请重新查找。");
  });

  function renderCollection(collection) {
    const item = document.createElement("li");
    const name = collection.name || "资料集（未提供名称）";
    const title = document.createElement("div");
    title.className = "document-title";
    title.textContent = name;
    const meta = document.createElement("div");
    meta.className = "meta";
    meta.textContent = Number.isInteger(collection.memberCount)
      ? `${collection.memberCount} 份可查找资料`
      : "资料数量正在读取";
    const actions = document.createElement("div");
    actions.className = "actions";
    const select = actionButton(activeCollection === collection.id ? "正在管理" : "管理资料", () => selectCollection(collection));
    select.setAttribute("aria-pressed", String(activeCollection === collection.id));
    select.setAttribute("aria-label", `${activeCollection === collection.id ? "当前资料集" : "管理资料集"}：${name}`);
    actions.append(
      select,
      actionButton("改名", () => renameCollection(collection)),
      actionButton("删除", () => deleteCollection(collection), true)
    );
    item.append(title, meta, actions);
    return item;
  }

  function rememberCollection(collection) {
    const previous = collectionMetadata.get(collection.id);
    if (!previous || !Number.isInteger(previous.revision) || collection.revision >= previous.revision) {
      collectionMetadata.set(collection.id, { ...previous, ...collection });
    }
    const current = collectionMetadata.get(collection.id) || collection;
    collectionChoices.set(collection.id, current.name || "资料集（未提供名称）");
    return current;
  }

  function activateCollection(collection) {
    collection = rememberCollection(collection);
    // Selecting A again after B is a new library view, even though the ID is the same.
    ++collectionSelectionGeneration;
    const sameCollection = activeCollection === collection.id;
    activeCollection = collection.id;
    updateCollectionScopes();
    activeCollectionRevision = sameCollection && activeCollectionRevision !== null
      ? Math.max(activeCollectionRevision, collection.revision)
      : collection.revision;
    byId("active-library-collection").textContent = collection.name || "资料集（未提供名称）";
  }

  function updateActiveCollectionRevision(collection, selectionGeneration) {
    if (selectionGeneration !== collectionSelectionGeneration || collection.id !== activeCollection) return false;
    // Reads and mutations can finish in a different order from their requests.
    activeCollectionRevision = activeCollectionRevision === null
      ? collection.revision
      : Math.max(activeCollectionRevision, collection.revision);
    rememberCollection(collection);
    return true;
  }

  async function loadCollections(reset) {
    if (!reset && !collectionCursor) return;
    const generation = ++collectionGeneration;
    const selectionGeneration = collectionSelectionGeneration;
    const more = byId("collections-more");
    more.disabled = true;
    if (reset) {
      collectionCursor = "";
      loadedCollections = 0;
      byId("collections").replaceChildren();
    }
    const params = new URLSearchParams({ limit: "50" });
    if (collectionCursor) params.set("cursor", collectionCursor);
    try {
      const payload = await api(`/api/v1/collections?${params}`);
      if (generation !== collectionGeneration) return;
      if (reset) collectionChoices.clear();
      for (const collection of payload.collections) {
        const current = rememberCollection(collection);
        updateActiveCollectionRevision(current, selectionGeneration);
        byId("collections").append(renderCollection(current));
        loadedCollections += 1;
      }
      updateCollectionScopes();
      collectionCursor = payload.nextCursor || "";
      more.hidden = !collectionCursor;
      if (loadedCollections === 0) byId("collections").replaceChildren(emptyItem("还没有资料集。创建一个资料集后，可以按主题整理和限定查找范围。"));
    } finally {
      if (generation === collectionGeneration) more.disabled = false;
    }
  }

  async function selectCollection(collection) {
    activateCollection(collection);
    byId("collection-result").textContent = `正在管理：${collection.name || "未提供名称"}`;
    await Promise.all([loadCollections(true), loadMembers(true), loadDocuments(true)]).catch((error) => showToast(error));
  }

  async function renameCollection(collection) {
    const currentName = collection.name || "";
    const name = window.prompt("资料集的新名称", currentName);
    if (name === null || name === currentName) return;
    try {
      const payload = await api("/api/v1/collections", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ collectionId: collection.id, name, expectedRevision: collection.revision })
      });
      const updated = payload && payload.collection;
      if (!updated || updated.id !== collection.id || updated.name !== name || !Number.isInteger(updated.revision)) {
        throw new Error("本地服务返回了无效的资料集结果。");
      }
      rememberCollection(updated);
      if (activeCollection === updated.id) {
        activeCollectionRevision = Math.max(activeCollectionRevision ?? 0, updated.revision);
        byId("active-library-collection").textContent = updated.name;
      }
      byId("collection-result").textContent = payload.changed ? `已改名为：${updated.name}` : `名称未改变：${updated.name}`;
      await loadCollections(true);
    } catch (error) {
      showToast(error);
      await loadCollections(true).catch((refreshError) => showToast(refreshError));
    }
  }

  async function deleteCollection(collection) {
    const name = collection.name || "这个资料集";
    if (!window.confirm(`删除资料集“${name}”？资料不会被删除。`)) return;
    const searchScope = scopeCollectionID("search-collection");
    const askScope = scopeCollectionID("ask-collection");
    try {
      const payload = await api("/api/v1/collections", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ collectionId: collection.id, expectedRevision: collection.revision })
      });
      if (payload.deleted !== true) throw new Error("资料集尚未删除，请刷新后重试。");
      collectionChoices.delete(collection.id);
      collectionMetadata.delete(collection.id);
      const token = collectionTokensByID.get(collection.id);
      if (token) collectionIDsByToken.delete(token);
      collectionTokensByID.delete(collection.id);
      if (activeCollection === collection.id) {
        ++collectionSelectionGeneration;
        activeCollection = "";
        activeCollectionRevision = null;
        byId("active-library-collection").textContent = "尚未选择资料集。";
      }
      if (assistantCollection === collection.id) selectAssistantCollection("");
      updateScopeSelect("search-collection", searchScope === collection.id ? "" : searchScope);
      updateScopeSelect("ask-collection", !askReplayLocked() && askScope === collection.id ? "" : askReplayLocked() ? askAttempt.scope : askScope, !naturalQuestionMode());
      if (searchScope === collection.id) resetSearchResults("资料集已删除，查找范围已改为全部资料；请重新查找。");
      if (askScope === collection.id) invalidateAnswerPlan("资料集已删除，请重新选择范围。");
      byId("collection-result").textContent = `已删除资料集“${name}”，其中的资料仍保留在资料库。`;
      await Promise.all([loadCollections(true), loadMembers(true), loadDocuments(true)]);
    } catch (error) {
      showToast(error);
      await loadCollections(true).catch((refreshError) => showToast(refreshError));
    }
  }

  function updateCollectionAttemptAvailability() {
    byId("collection-name").disabled = collectionAttempt !== null;
    byId("collection-form").querySelector("button[type=submit]").disabled = collectionInFlight;
  }

  function clearCollectionAttempt() {
    collectionAttempt = null;
    updateCollectionAttemptAvailability();
  }

  byId("collection-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    if (collectionInFlight) return;
    if (!collectionAttempt) {
      const name = byId("collection-name").value;
      collectionAttempt = Object.freeze({
        key: crypto.randomUUID(), name, body: JSON.stringify({ name })
      });
    }
    const attempt = collectionAttempt;
    collectionInFlight = true;
    updateCollectionAttemptAvailability();
    try {
      const payload = await api("/api/v1/collections", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Idempotency-Key": attempt.key },
        body: attempt.body
      });
      const collection = payload && payload.collection;
      if (!collection || typeof collection.id !== "string" || collection.id.length === 0 ||
          !Number.isInteger(collection.revision) || collection.revision < 0 || collection.name !== attempt.name) {
        throw new Error("本地服务返回了无效的资料集结果。");
      }
      activateCollection(collection);
      byId("collection-name").value = "";
      byId("collection-result").textContent = `${payload.created ? "已创建" : "已识别重复请求"}：${collection.name}`;
      clearCollectionAttempt();
      await Promise.all([loadCollections(true), loadMembers(true), loadDocuments(true)]);
    } catch (error) {
      if (definiteMutationFailure(error)) clearCollectionAttempt();
      showToast(collectionAttempt === attempt
        ? `${error.message}；结果不确定，再次提交将精确重放同一资料集名称。`
        : error.message);
    } finally {
      collectionInFlight = false;
      updateCollectionAttemptAvailability();
    }
  });

  async function loadMembers(reset) {
    const collectionID = activeCollection;
    const selectionGeneration = collectionSelectionGeneration;
    if (!collectionID) {
      ++memberGeneration;
      byId("collection-members").replaceChildren(emptyItem("请先在上方选择一个资料集。"));
      byId("members-more").hidden = true;
      return;
    }
    if (!reset && !memberCursor) return;
    const generation = ++memberGeneration;
    const more = byId("members-more");
    more.disabled = true;
    if (reset) {
      memberCursor = "";
      loadedMembers = 0;
      byId("collection-members").replaceChildren();
    }
    const params = new URLSearchParams({ collection_id: collectionID, limit: "50" });
    if (memberCursor) params.set("cursor", memberCursor);
    try {
      const payload = await api(`/api/v1/collections/members?${params}`);
      if (generation !== memberGeneration || selectionGeneration !== collectionSelectionGeneration || collectionID !== activeCollection) return;
      updateActiveCollectionRevision(payload.collection, selectionGeneration);
      for (const member of payload.members) {
        const item = document.createElement("li");
        const title = document.createElement("div");
        title.className = "document-title";
        title.textContent = documentTitle(member.document.title);
        const meta = document.createElement("div");
        meta.className = "meta";
        meta.textContent = member.document.status === "active" ? "使用中" : "回收站";
        const actions = document.createElement("div");
        actions.className = "actions";
        actions.append(actionButton("移出资料集", () => removeDocumentFromCollection(member.document.id, collectionID)));
        item.append(title, meta, actions);
        byId("collection-members").append(item);
        loadedMembers += 1;
      }
      memberCursor = payload.nextCursor || "";
      more.hidden = !memberCursor;
      if (loadedMembers === 0) byId("collection-members").replaceChildren(emptyItem("这个资料集还没有可查找的资料。可从“全部资料”加入。"));
    } finally {
      if (generation === memberGeneration && selectionGeneration === collectionSelectionGeneration && collectionID === activeCollection) more.disabled = false;
    }
  }

  async function addDocumentToCollection(documentItem, collectionID) {
    if (collectionID !== activeCollection || activeCollectionRevision === null) {
      showToast("当前资料集已经改变，请刷新后重试。");
      return;
    }
    const selectionGeneration = collectionSelectionGeneration;
    try {
      const payload = await api("/api/v1/collections/members", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ collectionId: collectionID, documentId: documentItem.id, expectedRevision: activeCollectionRevision })
      });
      const currentSelection = updateActiveCollectionRevision(payload.collection, selectionGeneration);
      const destination = currentSelection ? "资料集" : "先前选择的资料集";
      showToast(payload.changed ? `已加入${destination}。` : `该资料已经在${destination}中。`);
    } catch (error) {
      showToast(error);
    } finally {
      await Promise.all([loadCollections(true), loadMembers(true)]).catch((error) => showToast(error));
    }
  }

  async function removeDocumentFromCollection(documentID, collectionID) {
    if (!activeCollection || collectionID !== activeCollection || activeCollectionRevision === null) {
      showToast("当前资料集已经改变，请刷新后重试。");
      return;
    }
    const selectionGeneration = collectionSelectionGeneration;
    try {
      const payload = await api("/api/v1/collections/members", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ collectionId: collectionID, documentId: documentID, expectedRevision: activeCollectionRevision })
      });
      const currentSelection = updateActiveCollectionRevision(payload.collection, selectionGeneration);
      const destination = currentSelection ? "资料集" : "先前选择的资料集";
      showToast(payload.changed ? `已移出${destination}。` : `该资料已不在${destination}中。`);
    } catch (error) {
      showToast(error);
    } finally {
      await Promise.all([loadCollections(true), loadMembers(true)]).catch((error) => showToast(error));
    }
  }

  function assistantCollectionIsEmpty() {
    const collection = collectionMetadata.get(assistantCollection);
    return !!collection && Number.isInteger(collection.memberCount) && collection.memberCount === 0;
  }

  function selectAssistantCollection(collectionID) {
    ++assistantCollectionSelectionGeneration;
    assistantCollection = collectionID;
    updateScopeSelect("assistant-collection", assistantCollection, false);
    invalidateAssistant(collectionID ? "资料集已切换，请重新整理搜索词。" : "请选择一个资料集。");
  }

  function assistantRequestMatches(binding) {
    return binding.generation === assistantGeneration &&
      binding.selectionGeneration === assistantCollectionSelectionGeneration &&
      binding.collectionId === assistantCollection && assistantConfiguration?.configured === true &&
      assistantIdentityMatches(binding, assistantConfiguration) &&
      binding.requestText === byId("assistant-request").value.trim();
  }

  function assistantIdentityMatches(left, right) {
    return !!left && !!right && ["provider", "model", "providerConfigVersion", "promptVersion", "promptSha256"]
      .every((field) => left[field] === right[field]);
  }

  function updateAssistantAvailability() {
    byId("assistant-preview").disabled = assistantInFlight || !assistantCollection || assistantCollectionIsEmpty() || assistantConfiguration?.configured !== true;
    byId("assistant-settings-link").hidden = assistantConfiguration?.configured === true;
    byId("assistant-execute").hidden = !assistantPlan || assistantPlan.action !== "search_collection";
    byId("assistant-execute").disabled = assistantInFlight || !assistantPlan ||
      assistantPlan.action !== "search_collection" || !assistantRequestMatches(assistantPlan.binding) ||
      Date.now() >= assistantPlan.expiresAtMilliseconds;
  }

  function invalidateAssistant(message) {
    ++assistantGeneration;
    if (assistantController) assistantController.abort();
    assistantController = null;
    if (assistantExpiryTimer !== null) window.clearTimeout(assistantExpiryTimer);
    assistantExpiryTimer = null;
    assistantInFlight = false;
    assistantPlan = null;
    byId("assistant-plan").textContent = "";
    byId("assistant-plan").hidden = true;
    byId("assistant-results").replaceChildren();
    byId("assistant-status").textContent = !assistantCollection
      ? "请先选择一个资料集。"
      : assistantCollectionIsEmpty() ? "这个资料集还没有可查找的资料。请先在资料库中加入资料，或切换资料集。"
      : !assistantConfiguration ? "助手配置尚未就绪，请稍后或刷新页面重试。"
      : !assistantConfiguration.configured ? "助手尚未配置模型。你仍可在上方直接输入原文关键词查找。" : message;
    updateAssistantAvailability();
  }

  function setModelConfigurationState(version, configured) {
    if (version !== modelConfigVersion || configured !== modelConfigured) invalidateAnswerPlan();
    modelConfigVersion = version;
    modelConfigured = configured;
    project?.setModel(configured);
  }

  function setAssistantConfigurationState(payload) {
    if (!payload || typeof payload.configured !== "boolean" ||
        !["ollama", "openai-compatible"].includes(payload.provider) ||
        typeof payload.model !== "string" || new TextEncoder().encode(payload.model).length > 255 ||
        !Number.isSafeInteger(payload.providerConfigVersion) || payload.providerConfigVersion < 0 ||
        typeof payload.promptVersion !== "string" || !payload.promptVersion || payload.promptVersion.length > 128 ||
        typeof payload.promptSha256 !== "string" || !/^[a-f0-9]{64}$/.test(payload.promptSha256) ||
        (payload.configured ? !payload.model.trim() || payload.providerConfigVersion < 1
          : payload.provider !== "ollama" || payload.model !== "" || payload.providerConfigVersion !== 0)) {
      throw new Error("助手配置响应无效，请刷新页面重试。");
    }
    const changed = !assistantIdentityMatches(payload, assistantConfiguration) || payload.configured !== assistantConfiguration?.configured;
    assistantConfiguration = Object.freeze({ ...payload });
    byId("assistant-model").textContent = payload.configured
      ? `助手模型：${payload.model} · ${payload.provider === "ollama" ? "Ollama" : "OpenAI 兼容服务"}；已配置，连接将在整理搜索词时验证。`
      : "助手尚未配置模型；资料库和原文查找仍可使用。";
    if (changed) {
      invalidateAssistant("助手配置已更新，请重新整理搜索词。");
      invalidateAnswerPlan();
    }
    else updateAssistantAvailability();
    updateAskAvailability();
  }

  function cancelAssistantConfigurationRead() {
    ++assistantConfigReadGeneration;
    if (assistantConfigController) assistantConfigController.abort();
    assistantConfigController = null;
  }

  async function loadAssistantConfiguration() {
    cancelAssistantConfigurationRead();
    const generation = assistantConfigReadGeneration;
    const controller = new AbortController();
    assistantConfigController = controller;
    try {
      const payload = await api("/api/v1/assistant/config", { signal: controller.signal });
      if (generation !== assistantConfigReadGeneration) return;
      setAssistantConfigurationState(payload);
    } catch (error) {
      if (generation !== assistantConfigReadGeneration || error.name === "AbortError") return;
      assistantConfiguration = null;
      byId("assistant-model").textContent = "无法读取助手配置，请刷新页面重试。";
      invalidateAssistant(error.message);
      throw error;
    } finally {
      if (generation === assistantConfigReadGeneration) assistantConfigController = null;
    }
  }

  async function refreshAssistantModelConfiguration() {
    assistantConfiguration = null;
    invalidateAssistant("助手配置已改变，正在读取最新配置……");
    await loadAssistantConfiguration().catch(() => {});
  }

  function validatedAssistantPlan(payload, binding) {
    const expiresAtMilliseconds = Date.parse(payload && payload.expiresAt);
    if (!payload || typeof payload.planId !== "string" || !/^[a-f0-9]{32}$/.test(payload.planId) ||
        payload.collectionId !== binding.collectionId || !Number.isInteger(payload.providerConfigVersion) ||
        !assistantIdentityMatches(payload, binding) ||
        !["search_collection", "clarify", "unsupported"].includes(payload.action) ||
        typeof payload.searchQuery !== "string" || typeof payload.message !== "string" ||
        payload.resultLimit !== 8 || typeof payload.model !== "string" || payload.model.length === 0 ||
        typeof payload.expiresAt !== "string" ||
        !Number.isFinite(expiresAtMilliseconds) || expiresAtMilliseconds <= Date.now()) {
      throw new Error("搜索词建议已失效或与当前设置不符，请重新整理。");
    }
    if (payload.action === "search_collection"
      ? payload.searchQuery !== payload.searchQuery.trim() || Array.from(payload.searchQuery).length < 3 || new TextEncoder().encode(payload.searchQuery).length > 1024 || payload.message !== ""
      : payload.searchQuery !== "" || !payload.message.trim()) {
      throw new Error("模型返回的搜索短语无效，请调整需求后重新整理。");
    }
    return Object.freeze({ ...payload, binding, expiresAtMilliseconds });
  }

  async function previewAssistant() {
    if (assistantInFlight) return;
    invalidateAssistant("正在整理搜索词……");
    const requestText = byId("assistant-request").value.trim();
    if (!assistantCollection || assistantCollectionIsEmpty() || assistantConfiguration?.configured !== true) return;
    if (!requestText || new TextEncoder().encode(requestText).length > 4096) {
      byId("assistant-status").textContent = "请输入想查找的资料，需求最多 4096 UTF-8 字节。";
      return;
    }
    const binding = Object.freeze({
      generation: assistantGeneration, selectionGeneration: assistantCollectionSelectionGeneration,
      collectionId: assistantCollection, requestText, ...assistantConfiguration
    });
    const controller = new AbortController();
    assistantController = controller;
    assistantInFlight = true;
    updateAssistantAvailability();
    try {
      const payload = await api("/api/v1/assistant/preview", {
        method: "POST", headers: { "Content-Type": "application/json" }, signal: controller.signal,
        body: JSON.stringify({ collectionId: binding.collectionId, requestText })
      });
      if (!assistantRequestMatches(binding)) return;
      if (payload && !assistantIdentityMatches(payload, binding)) {
        await refreshAssistantModelConfiguration();
        return;
      }
      const plan = validatedAssistantPlan(payload, binding);
      assistantPlan = plan;
      byId("assistant-plan").textContent = plan.action === "search_collection"
        ? `建议搜索词：“${plan.searchQuery}”\n范围：${collectionChoices.get(plan.collectionId) || "所选资料集"} · 最多显示 ${plan.resultLimit} 条原文片段。`
        : plan.message;
      byId("assistant-plan").hidden = false;
      byId("assistant-status").textContent = plan.action === "search_collection"
        ? "请检查搜索词，确认后点击“查找这个词”。"
        : plan.action === "clarify" ? "还需要一些信息。请修改需求后重新整理搜索词。" : "当前助手无法处理这项需求，请改为查找资料集里的原文。";
      assistantExpiryTimer = window.setTimeout(() => {
        if (assistantPlan !== plan || !assistantRequestMatches(binding)) return;
        assistantExpiryTimer = null;
        if (!assistantInFlight) byId("assistant-status").textContent = "搜索词建议已过期，请重新整理。";
        updateAssistantAvailability();
      }, Math.min(plan.expiresAtMilliseconds - Date.now(), 2147483647));
    } catch (error) {
      if (assistantRequestMatches(binding) && error.name !== "AbortError") {
        if (error.status === 409) await refreshAssistantModelConfiguration();
        else {
          byId("assistant-status").textContent = error.message;
          showToast(error);
        }
      }
    } finally {
      if (binding.generation === assistantGeneration) {
        assistantInFlight = false;
        assistantController = null;
        updateAssistantAvailability();
      }
    }
  }

  async function executeAssistant() {
    const plan = assistantPlan;
    if (assistantInFlight || !plan || plan.action !== "search_collection") return;
    if (!assistantRequestMatches(plan.binding) || Date.now() >= plan.expiresAtMilliseconds) {
      invalidateAssistant("搜索词建议已失效，请重新整理后再查找。");
      return;
    }
    const controller = new AbortController();
    assistantController = controller;
    assistantInFlight = true;
    byId("assistant-results").replaceChildren();
    byId("assistant-status").textContent = "正在查找资料集里的原文片段……";
    updateAssistantAvailability();
    try {
      const payload = await api("/api/v1/assistant/execute", {
        method: "POST", headers: { "Content-Type": "application/json" }, signal: controller.signal,
        body: JSON.stringify({ planId: plan.planId })
      });
      if (assistantPlan !== plan || !assistantRequestMatches(plan.binding)) return;
      if (!payload || payload.planId !== plan.planId || payload.collectionId !== plan.collectionId ||
          payload.searchQuery !== plan.searchQuery || !Array.isArray(payload.hits) || payload.hits.length > plan.resultLimit ||
          payload.hits.some((hit) => !hit || typeof hit.chunkId !== "string" || typeof hit.documentId !== "string" ||
            typeof hit.revisionId !== "string" || !Number.isInteger(hit.ordinal) || hit.ordinal < 0 ||
            typeof hit.snippet !== "string" || typeof hit.snippetTruncated !== "boolean" || !Number.isFinite(hit.rank))) {
        throw new Error("搜索结果与当前建议不符，请重新整理搜索词。");
      }
      for (const hit of payload.hits) {
        byId("assistant-results").append(renderSearchHit(hit));
      }
      byId("assistant-status").textContent = payload.hits.length
        ? `找到 ${payload.hits.length} 条原文片段。`
        : "没有找到该连续短语。请调整需求，或检查资料集里是否有相关资料。";
    } catch (error) {
      if (assistantPlan === plan && assistantRequestMatches(plan.binding) && error.name !== "AbortError") {
        if (error.status === 409) await refreshAssistantModelConfiguration();
        else if (error.status === 404) invalidateAssistant(error.message);
        else {
          byId("assistant-status").textContent = error.message;
          showToast(error);
        }
      }
    } finally {
      if (plan.binding.generation === assistantGeneration) {
        assistantInFlight = false;
        assistantController = null;
        updateAssistantAvailability();
      }
    }
  }

  byId("assistant-form").addEventListener("submit", (event) => {
    event.preventDefault();
    return previewAssistant();
  });
  byId("assistant-collection").addEventListener("change", () => selectAssistantCollection(scopeCollectionID("assistant-collection")));
  byId("assistant-request").addEventListener("input", () => invalidateAssistant("需求已修改，请重新整理搜索词。"));
  byId("assistant-execute").addEventListener("click", executeAssistant);

  function renderPurge(purge) {
    const item = document.createElement("li");
    const title = document.createElement("div");
    title.className = "document-title";
    title.textContent = purge.status === "failed" ? "资料清理未完成" : "正在永久清理资料";
    const meta = document.createElement("div");
    meta.className = "meta";
    meta.textContent = purge.status === "failed"
      ? `仍有 ${purge.remainingBlobCount} 个对象待处理，可安全重试。`
      : `仍有 ${purge.remainingBlobCount} 个对象待处理。`;
    const actions = document.createElement("div");
    actions.className = "actions";
    actions.append(
      actionButton("检查最新状态", () => checkPurgeStatus(purge.documentId)),
      actionButton("重试清理", () => retryPurge(purge.documentId), true)
    );
    item.append(title, meta, actions);
    return item;
  }

  async function loadPurges(reset) {
    if (!reset && !purgeCursor) return;
    const generation = ++purgeGeneration;
    const more = byId("purges-more");
    more.disabled = true;
    if (reset) {
      purgeCursor = "";
      loadedPurges = 0;
      byId("purges").replaceChildren();
    }
    const params = new URLSearchParams({ limit: "50" });
    if (purgeCursor) params.set("cursor", purgeCursor);
    try {
      const payload = await api(`/api/v1/documents/purges?${params}`);
      if (generation !== purgeGeneration) return;
      for (const purge of payload.purges) {
        byId("purges").append(renderPurge(purge));
        loadedPurges += 1;
      }
      purgeCursor = payload.nextCursor || "";
      more.hidden = !purgeCursor;
      if (loadedPurges === 0) byId("purges").replaceChildren(emptyItem("当前没有进行中的清理。"));
    } finally {
      if (generation === purgeGeneration) more.disabled = false;
    }
  }

  async function checkPurgeStatus(documentID) {
    const target = byId("purge-status-result");
    try {
      const payload = await api(`/api/v1/documents/purge-status?id=${encodeURIComponent(documentID)}`);
      const label = payload.status === "failed" ? "清理未完成" : "清理进行中";
      target.textContent = `${label}，仍有 ${payload.remainingBlobCount} 个对象待处理${payload.status === "failed" ? "；可以安全重试" : ""}。`;
    } catch (error) {
      if (error.status === 404) {
        target.textContent = "没有进行中的清理（该状态不能证明资料已经永久删除）。";
      } else {
        target.textContent = error.message;
      }
    }
    await loadPurges(true).catch((error) => showToast(error));
  }

  async function retryPurge(documentID) {
    try {
      const payload = await api("/api/v1/documents/purge", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        // An existing current operation is the durable authority; its retry
        // does not depend on a document row that has already been deleted.
        body: JSON.stringify({ documentId: documentID, expectedRevision: 0 })
      });
      if (payload.complete === true && payload.state === "complete") {
        showToast("重试后的永久清理已完整完成。");
      } else {
        showToast(payload.state === "failed" ? "清理重试仍未完成。" : "清理重试仍在进行中。");
      }
    } catch (error) {
      showToast(error);
    }
    await loadPurges(true).catch((error) => showToast(error));
  }

  function ollamaFormPayload() {
    const timeout = Number(byId("ollama-timeout").value);
    if (!Number.isInteger(timeout) || timeout < 1 || timeout > 60000) {
      throw new Error("问答模型超时必须是 1 到 60000 毫秒的整数。");
    }
    return {
      endpoint: byId("ollama-endpoint").value,
      model: byId("ollama-model").value,
      timeoutMilliseconds: timeout
    };
  }

  function askReplayLocked() {
    return askAttempt !== null && (askInFlight || askOutcomeUncertain ||
      (activeConversation !== null && activeConversation.pendingAnswer === true));
  }

  function naturalQuestionMode() {
    return askMode === "natural";
  }

  function restoreAskAttemptInputs(attempt) {
    askMode = attempt.mode || "keyword";
    byId("ask-mode").value = askMode;
    byId("ask-question").value = attempt.question;
    updateScopeSelect("ask-collection", attempt.scope, attempt.mode !== "natural");
  }

  function invalidateAnswerPlan(message = "") {
    ++answerPlanGeneration;
    if (answerPlanController) answerPlanController.abort();
    answerPlanController = null;
    if (answerPlanExpiryTimer !== null) window.clearTimeout(answerPlanExpiryTimer);
    answerPlanExpiryTimer = null;
    answerPlan = null;
    answerPlanInFlight = false;
    byId("ask-plan").replaceChildren();
    byId("ask-plan").hidden = true;
    byId("ask-confirm").hidden = true;
    byId("ask-confirm").disabled = true;
    if (message && !askReplayLocked()) byId("ask-status").textContent = message;
  }

  function currentAnswerPlan() {
    return answerPlan && naturalQuestionMode() && activeConversation &&
      answerPlan.conversationID === activeConversation.id &&
      answerPlan.question === byId("ask-question").value.trim() &&
      answerPlan.scopeCollectionId === scopeCollectionID("ask-collection") &&
      answerPlan.action === "search_collection" && answerPlan.expires > Date.now();
  }

  async function previewAnswerPlan() {
    if (askReplayLocked() || answerPlanInFlight || activeConversation?.pendingAnswer ||
        !naturalQuestionMode() || !activeConversation || !modelConfigured || !assistantConfiguration?.configured) {
      updateAskAvailability();
      return;
    }
    const question = byId("ask-question").value.trim();
    const scope = scopeCollectionID("ask-collection");
    invalidateAnswerPlan();
    if (Array.from(question).length < 3 || new TextEncoder().encode(question).length > 1024 ||
        /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/.test(question)) {
      byId("ask-status").textContent = "问题必须至少 3 个字符、最多 1024 UTF-8 字节，且不能含非法控制字符。";
      return;
    }
    if (!scope || !collectionChoices.has(scope)) {
      byId("ask-status").textContent = "请先选择一个名称已加载的资料集；不会自动扩大到全部资料。";
      return;
    }
    byId("ask-question").value = question;
    const conversationID = activeConversation.id;
    const scopeLabel = collectionChoices.get(scope);
    const generation = answerPlanGeneration;
    const controller = new AbortController();
    answerPlanController = controller;
    answerPlanInFlight = true;
    updateAskAvailability();
    try {
      const plan = await api("/api/v1/assistant/answer-plans", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ question, scopeCollectionId: scope }), signal: controller.signal
      });
      if (generation !== answerPlanGeneration || activeConversation?.id !== conversationID) return;
      const expires = Date.parse(plan?.expiresAt);
      if (!plan || typeof plan.planId !== "string" || !/^[a-f0-9]{32}$/.test(plan.planId) || plan.scopeCollectionId !== scope ||
          !["search_collection", "clarify", "unsupported"].includes(plan.action) ||
          typeof plan.searchQuery !== "string" || typeof plan.message !== "string" ||
          !Number.isFinite(expires) || expires <= Date.now() ||
          plan.provider !== assistantConfiguration.provider || plan.model !== assistantConfiguration.model ||
          plan.providerConfigVersion !== assistantConfiguration.providerConfigVersion ||
          typeof plan.promptVersion !== "string" || !plan.promptVersion ||
          typeof plan.promptSha256 !== "string" || !/^[a-f0-9]{64}$/.test(plan.promptSha256) ||
          (plan.action === "search_collection" ? !plan.searchQuery.trim() || plan.searchQuery !== plan.searchQuery.trim() ||
            Array.from(plan.searchQuery).length < 3 || new TextEncoder().encode(plan.searchQuery).length > 1024
            : plan.searchQuery !== "" || !plan.message.trim())) {
        throw new Error("搜索词建议与当前问题或资料集不匹配，请重新整理。");
      }
      answerPlan = Object.freeze({ ...plan, question, conversationID, expires });
      const target = byId("ask-plan");
      target.textContent = plan.action === "search_collection"
        ? `将在“${scopeLabel}”中查找：${plan.searchQuery}` : plan.message;
      target.hidden = false;
      byId("ask-status").textContent = plan.action === "search_collection"
        ? "核对搜索词与范围后，确认并回答。建议将在 5 分钟内有效。"
        : "请补充主题或调整问题后重新查看搜索词。";
      answerPlanExpiryTimer = window.setTimeout(() => {
        if (generation !== answerPlanGeneration) return;
        invalidateAnswerPlan("搜索词建议已过期，请重新查看搜索词。");
        updateAskAvailability();
      }, expires - Date.now());
    } catch (error) {
      if (generation !== answerPlanGeneration) return;
      invalidateAnswerPlan(error.message);
      showToast(error);
    } finally {
      if (generation === answerPlanGeneration) {
        answerPlanController = null;
        answerPlanInFlight = false;
      }
      updateAskAvailability();
    }
  }

  function updateConversationControls() {
    const askLocked = askReplayLocked();
    byId("conversation-title").disabled = conversationAttempt !== null || askLocked;
    byId("conversation-form").querySelector("button[type=submit]").disabled = conversationInFlight || askLocked;
    for (const control of conversationControls) {
      control.select.disabled = askLocked;
      control.select.title = askLocked ? "正在处理上次提问，请先等待结果或重试原问题。" : "";
    }
  }

  function updateAskAvailability() {
    const enabled = (modelConfigured || askAttempt !== null) && activeConversation !== null && activeConversation.pendingAnswer !== true && !askInFlight;
    const replayLocked = askReplayLocked();
    const natural = naturalQuestionMode();
    const editingLocked = replayLocked || activeConversation?.pendingAnswer === true;
    const plannerReady = assistantConfiguration?.configured === true;
    byId("ask-submit").disabled = !enabled || answerPlanInFlight || (natural && !askAttempt && !plannerReady);
    byId("ask-submit").textContent = askOutcomeUncertain ? "重试原问题"
      : natural ? (answerPlanInFlight ? "正在整理搜索词…" : "查看搜索词") : "根据资料回答";
    byId("ask-confirm").hidden = !currentAnswerPlan() || !!askAttempt;
    byId("ask-confirm").disabled = !enabled || !currentAnswerPlan();
    byId("ask-question").disabled = editingLocked;
    byId("ask-collection").disabled = editingLocked;
    byId("ask-mode").disabled = editingLocked;
    byId("ask-question-label").textContent = natural ? "你想了解什么" : "想了解的关键词或短语";
    byId("ask-question").placeholder = natural ? "例如：部署方案有哪些操作步骤和验收要求？" : "例如：项目验收标准";
    byId("ask-hint").textContent = natural
      ? "选择一个资料集，提出主题明确的问题。助手先整理一个搜索词，你确认后才会查找并回答。"
      : "按连续原文短语查找依据。请输入资料中出现的关键词或短语，至少 3 个字符；没有命中时不会生成回答。";
    if (!modelConfigured && !askAttempt) {
      byId("ask-status").textContent = "尚未配置问答模型；资料库、资料集与原文查找仍可正常使用。";
    } else if (!activeConversation) {
      byId("ask-status").textContent = "请先创建或选择会话。";
    } else if (activeConversation.pendingAnswer) {
      byId("ask-status").textContent = "当前会话正在查找资料或根据资料生成回答。";
    } else if (askInFlight) {
      byId("ask-status").textContent = "正在提交问题并等待回答。";
    } else if (askOutcomeUncertain) {
      byId("ask-status").textContent = "上次提交结果未能确认，请重试原问题。";
    } else if (natural && !plannerReady) {
      byId("ask-status").textContent = "查找助手尚未就绪，请检查模型设置；也可以切换到原文关键词模式。";
    } else if (answerPlanInFlight) {
      byId("ask-status").textContent = "正在整理搜索词；确认前不会检索或生成回答。";
    }
    updateConversationControls();
  }

  async function loadOllamaConfiguration() {
    const payload = await api("/api/v1/ollama");
    const version = payload.configured === true && payload.config !== null ? payload.config.version : 0;
    // A recovery read can arrive after a newer configuration was saved.
    if (version < modelConfigVersion) return;
    const timeoutValid = payload.configured === true && payload.config !== null &&
      Number.isInteger(payload.config.timeoutMilliseconds) && payload.config.timeoutMilliseconds >= 1 && payload.config.timeoutMilliseconds <= 60000;
    setModelConfigurationState(version, timeoutValid);
    if (payload.configured === true && payload.config !== null) {
      byId("ollama-endpoint").value = payload.config.endpoint;
      byId("ollama-model").value = payload.config.model;
      byId("ollama-timeout").value = String(timeoutValid ? payload.config.timeoutMilliseconds : 60000);
      if (timeoutValid) {
        byId("ollama-status").textContent = `问答模型 ${payload.config.model} 已配置`;
        byId("model-detail").textContent = `问答模型 ${payload.config.model} 已配置；按连续原文短语查找资料，回答中的引用可点击核对原文。`;
      } else {
        byId("ollama-status").textContent = "已有 问答模型配置超出 60 秒产品上限；请保存当前表单以修复，期间问答不可用。";
        byId("model-detail").textContent = "问答模型配置需要修复；导入、资料集管理和原文查找仍可正常使用。";
      }
    } else {
      byId("ollama-status").textContent = "尚未配置 问答模型；资料查找助手的模型状态见助手区域。";
    }
    updateAskAvailability();
  }

  byId("ollama-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    const submit = event.submitter || event.currentTarget.querySelector("button[type=submit]");
    let refreshFallbackAssistant = false;
    submit.disabled = true;
    try {
      const form = ollamaFormPayload();
      refreshFallbackAssistant = assistantConfiguration?.provider === "ollama";
      if (refreshFallbackAssistant) {
        cancelAssistantConfigurationRead();
        assistantConfiguration = null;
        invalidateAnswerPlan("正在保存模型配置，请稍后重新查看搜索词。");
        invalidateAssistant("正在保存问答模型配置，请稍后重新整理搜索词。");
      }
      const payload = await api("/api/v1/ollama", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ expectedVersion: modelConfigVersion, ...form })
      });
      if (payload.config.version < modelConfigVersion) return;
      setModelConfigurationState(payload.config.version, true);
      byId("ollama-status").textContent = `已保存 问答模型 ${payload.config.model}`;
      byId("model-detail").textContent = `问答模型 ${payload.config.model} 已配置；按连续原文短语查找资料，回答中的引用可点击核对原文。`;
      updateAskAvailability();
      await Promise.all([loadDiagnostics(), loadAssistantConfiguration()]);
    } catch (error) {
      byId("ollama-status").textContent = error.message;
      showToast(error);
      if (error.status === 409) await Promise.all([loadOllamaConfiguration(), loadAssistantConfiguration()]).catch((refreshError) => showToast(refreshError));
    } finally {
      if (refreshFallbackAssistant && !assistantConfiguration) await loadAssistantConfiguration().catch((error) => showToast(error));
      submit.disabled = false;
    }
  });

  byId("probe-ollama").addEventListener("click", async (event) => {
    event.currentTarget.disabled = true;
    try {
      const payload = await api("/api/v1/ollama/probe", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(ollamaFormPayload())
      });
      const models = payload.models.length ? payload.models.join("、") : "未报告模型";
      byId("ollama-status").textContent = `问答服务可用：${models}`;
    } catch (error) {
      byId("ollama-status").textContent = error.message;
      showToast(error);
    } finally {
      event.currentTarget.disabled = false;
    }
  });

  function renderConversation(conversation) {
    const item = document.createElement("li");
    const title = document.createElement("div");
    title.className = "document-title";
    title.textContent = conversation.title;
    const meta = document.createElement("div");
    meta.className = "meta";
    meta.textContent = conversation.pendingAnswer ? "正在生成回答" : "可继续提问";
    const actions = document.createElement("div");
    actions.className = "actions";
    const select = actionButton(activeConversation && activeConversation.id === conversation.id ? "当前会话" : "打开", () => selectConversation(conversation));
    select.setAttribute("aria-pressed", String(activeConversation && activeConversation.id === conversation.id));
    const remove = actionButton("删除并解除引用", () => deleteConversation(conversation), true);
    if (conversationDeleteBlocked(conversation)) {
      remove.disabled = true;
      remove.title = "会话中还有正在处理或结果未确认的提问，完成前不能删除。";
    }
    actions.append(select, remove);
    conversationControls.add({ conversation, select, remove });
    item.append(title, meta, actions);
    return item;
  }

  function conversationDeleteBlocked(conversation) {
    return conversation.pendingAnswer === true ||
      (activeConversation !== null && conversation.id === activeConversation.id && (askInFlight || askOutcomeUncertain));
  }

  function updateConversationDeleteAvailability() {
    for (const control of conversationControls) {
      if (!activeConversation || control.conversation.id !== activeConversation.id) continue;
      const blocked = conversationDeleteBlocked(activeConversation);
      control.remove.disabled = blocked;
      control.remove.title = blocked ? "会话中还有正在处理或结果未确认的提问，完成前不能删除。" : "";
    }
  }

  async function loadConversations(reset) {
    if (!reset && !conversationCursor) return;
    const generation = ++conversationGeneration;
    const more = byId("conversations-more");
    more.disabled = true;
    if (reset) {
      conversationCursor = "";
      loadedConversations = 0;
      conversationControls.clear();
      byId("conversations").replaceChildren();
    }
    const params = new URLSearchParams({ limit: "50" });
    if (conversationCursor) params.set("cursor", conversationCursor);
    try {
      const payload = await api(`/api/v1/conversations?${params}`);
      if (generation !== conversationGeneration) return;
      let activeSeen = activeConversation === null;
      for (const conversation of payload.conversations) {
        if (activeConversation && conversation.id === activeConversation.id) {
          activeConversation = conversation;
          activeSeen = true;
        }
        byId("conversations").append(renderConversation(conversation));
        loadedConversations += 1;
      }
      if (reset && activeConversation && !activeSeen && !payload.nextCursor) {
        activeConversation = null;
        invalidateAnswerPlan();
        askAttempt = null;
        askInFlight = false;
        askOutcomeUncertain = false;
        ++askGeneration;
        activeAnswerPoll = "";
        ++answerPollGeneration;
      }
      conversationCursor = payload.nextCursor || "";
      more.hidden = !conversationCursor;
      if (loadedConversations === 0) byId("conversations").replaceChildren(emptyItem("还没有会话。"));
      updateActiveConversationLabel();
      syncActiveConversationPoll();
    } finally {
      if (generation === conversationGeneration) more.disabled = false;
    }
  }

  function updateActiveConversationLabel() {
    byId("active-conversation").textContent = activeConversation
      ? `当前会话：${activeConversation.title}`
      : "请先创建或选择会话。";
    updateAskAvailability();
  }

  async function selectConversation(conversation) {
    if (askReplayLocked()) {
      showToast("正在处理上次提问，请先等待结果或重试原问题。");
      return;
    }
    activeConversation = conversation;
    invalidateAnswerPlan();
    askAttempt = null;
    askInFlight = false;
    askOutcomeUncertain = false;
    ++askGeneration;
    activeAnswerPoll = "";
    ++answerPollGeneration;
    updateActiveConversationLabel();
    syncActiveConversationPoll();
    await Promise.all([loadConversations(true), loadMessages(true)]).catch((error) => showToast(error));
  }

  function clearConversationAttempt() {
    conversationAttempt = null;
    updateConversationControls();
  }

  byId("conversation-form").addEventListener("submit", async (event) => {
    event.preventDefault();
    if (conversationInFlight || askReplayLocked()) {
      updateConversationControls();
      return;
    }
    if (!conversationAttempt) {
      const title = byId("conversation-title").value;
      conversationAttempt = Object.freeze({
        key: crypto.randomUUID(), title, body: JSON.stringify({ title })
      });
    }
    const attempt = conversationAttempt;
    conversationInFlight = true;
    updateConversationControls();
    try {
      const payload = await api("/api/v1/conversations", {
        method: "POST",
        headers: { "Content-Type": "application/json", "Idempotency-Key": attempt.key },
        body: attempt.body
      });
      const conversation = payload && payload.conversation;
      if (!conversation || typeof conversation.id !== "string" || conversation.id.length === 0 ||
          !Number.isInteger(conversation.revision) || conversation.revision < 0 || conversation.title !== attempt.title) {
        throw new Error("本地服务返回了无效的会话结果。");
      }
      activeConversation = conversation;
      invalidateAnswerPlan();
      clearConversationAttempt();
      askAttempt = null;
      askInFlight = false;
      askOutcomeUncertain = false;
      ++askGeneration;
      activeAnswerPoll = "";
      ++answerPollGeneration;
      byId("conversation-title").value = "";
      updateActiveConversationLabel();
      await Promise.all([loadConversations(true), loadMessages(true)]);
    } catch (error) {
      if (definiteMutationFailure(error)) clearConversationAttempt();
      showToast(conversationAttempt === attempt
        ? `${error.message}；结果不确定，再次提交会安全地继续创建同一会话。`
        : error.message);
    } finally {
      conversationInFlight = false;
      updateConversationControls();
    }
  });

  async function deleteConversation(conversation) {
    if (conversationDeleteBlocked(conversation)) {
      showToast("会话中还有正在处理或结果未确认的提问，完成前不能删除。");
      return;
    }
    if (!window.confirm(`删除会话“${conversation.title}”及其回答？这会解除回答对资料清理的阻断。`)) return;
    try {
      const payload = await api("/api/v1/conversations", {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ conversationId: conversation.id, expectedRevision: conversation.revision })
      });
      if (payload.deleted && activeConversation && activeConversation.id === conversation.id) {
        activeConversation = null;
        invalidateAnswerPlan();
        askAttempt = null;
        askInFlight = false;
        askOutcomeUncertain = false;
        ++askGeneration;
        activeAnswerPoll = "";
        ++answerPollGeneration;
      }
      await Promise.all([loadConversations(true), loadMessages(true), loadPurges(true)]);
    } catch (error) {
      showToast(error);
      await loadConversations(true).catch((refreshError) => showToast(refreshError));
    }
  }

  function answerStateText(answer) {
    if (answer.status === "pending") return "正在生成回答，请稍候。";
    if (answer.status === "refused" && answer.limitationCode === "NO_CONTEXT") return "未命中完整的连续原文短语；未调用回答模型。请核对查找词和资料范围。";
    if (["refused", "failed"].includes(answer.status) && answer.limitationCode === "SOURCE_CHANGED") {
      return "回答使用的资料已改变，本次未发布；请确认资料后重新提问。";
    }
    if (answer.status === "refused" && ["MISSING_CITATION", "MALFORMED_CITATION", "FOREIGN_CITATION", "MISSING_ANSWER_CONTENT"].includes(answer.limitationCode)) {
      return "模型没有给出完整且可核对的回答，本次未发布；可查看资料原文。";
    }
    if (answer.status === "refused") return "本次回答未发布，请查看资料原文或调整关键词后重试。";
    if (answer.status === "failed") {
      if (answer.limitationCode === "OUTCOME_UNCERTAIN") return "应用中断或调用超时，结果无法确认；为避免重复调用，本次不会自动重放模型。";
      return "回答未能完成，请检查问答模型连接后重试。";
    }
    return "回答已完成；可点击引用编号核对原文，内容是否支持结论仍需自行判断。";
  }

  function appendAnswerContent(container, content, sources, citations) {
    const sourceRows = Array.isArray(sources) ? sources : [];
    const sourceByPosition = new Map();
    const ambiguousPositions = new Set();
    for (const source of sourceRows) {
      if (!source || !Number.isSafeInteger(source.position) || source.position < 1 || typeof source.content !== "string") continue;
      if (sourceByPosition.has(source.position)) ambiguousPositions.add(source.position);
      sourceByPosition.set(source.position, source);
    }
    for (const position of ambiguousPositions) sourceByPosition.delete(position);
    const byOccurrence = new Map();
    for (const citation of Array.isArray(citations) ? citations : []) {
      if (!citation || !Number.isSafeInteger(citation.occurrence) || citation.occurrence < 1) continue;
      // Duplicate occurrence records are ambiguous, even if their positions agree.
      byOccurrence.set(citation.occurrence, byOccurrence.has(citation.occurrence) ? null : citation.position);
    }
    const markers = [];
    let occurrence = 0;
    const usedPositions = new Set();
    for (const match of content.matchAll(/\[([0-9]+)\]/g)) {
      ++occurrence;
      const position = Number(match[1]);
      if (String(position) !== match[1] || byOccurrence.get(occurrence) !== position || !sourceByPosition.has(position)) continue;
      markers.push({ index: match.index, text: match[0], position });
      usedPositions.add(position);
    }
    const text = document.createElement("div");
    text.className = "message-content";
    container.append(text);
    const details = document.createElement("details");
    details.className = "citations";
    const summary = document.createElement("summary");
    const validSources = sourceRows.filter((source) => source && typeof source.content === "string");
    summary.textContent = `资料来源（${usedPositions.size} 个引用来源，${validSources.length - usedPositions.size} 个参考资料）`;
    details.append(summary);
    const sourceTargets = new Map();
    for (const source of validSources) {
      const referenced = usedPositions.has(source.position) && sourceByPosition.get(source.position) === source;
      const block = document.createElement("details");
      block.className = "source-entry";
      block.id = `citation-source-${++citationTargetSequence}`;
      block.tabIndex = -1;
      const title = document.createElement("summary");
      title.textContent = `${referenced ? `[${source.position}] 引用原文` : "参考资料"} · ${documentTitle(source.documentTitle)}`;
      const meta = document.createElement("div");
      meta.className = "meta";
      meta.textContent = `本次回答使用的原文片段快照${Number.isInteger(source.chunkOrdinal) ? ` · 第 ${source.chunkOrdinal + 1} 段` : ""}，不是资料全文。`;
      const original = document.createElement("div");
      original.className = "source-content";
      original.textContent = source.content;
      block.append(title, meta, original);
      details.append(block);
      if (referenced) sourceTargets.set(source.position, block);
    }
    let cursor = 0;
    for (const marker of markers) {
      text.append(document.createTextNode(content.slice(cursor, marker.index)));
      const target = sourceTargets.get(marker.position);
      const link = actionButton(marker.text, () => {
        details.open = true;
        target.open = true;
        target.focus({ preventScroll: true });
        target.scrollIntoView({ block: "nearest", behavior: "smooth" });
      });
      link.className = "citation-link";
      link.setAttribute("aria-controls", target.id);
      link.setAttribute("aria-label", `查看引用 ${marker.position}：${documentTitle(sourceByPosition.get(marker.position).documentTitle)}`);
      text.append(link);
      cursor = marker.index + marker.text.length;
    }
    text.append(document.createTextNode(content.slice(cursor)));
    if (validSources.length) container.append(details);
  }

  function renderMessage(message) {
    const item = document.createElement("li");
    item.className = `${message.role} ${message.status}`;
    const meta = document.createElement("div");
    meta.className = "meta";
    const statusLabels = { completed: "已完成", pending: "生成中", refused: "暂无法回答", failed: "未完成" };
    meta.textContent = message.role === "user" ? "你" : `回答 · ${statusLabels[message.status] || "状态待确认"}`;
    if (message.role === "assistant") {
      const scope = message.scopeCollectionId === null ? "全部资料"
        : typeof message.scopeCollectionId === "string"
          ? collectionChoices.get(message.scopeCollectionId) || "指定资料集（名称暂不可用）"
          : "范围信息不可用";
      meta.textContent += ` · 依据范围：${scope}`;
    }
    item.append(meta);
    if (message.role === "assistant") appendAnswerContent(item, message.content, message.sources, message.citations);
    else {
      const content = document.createElement("div"); content.className = "message-content";
      content.textContent = message.content;
      item.append(content);
    }
    if (message.role === "assistant" && (message.status === "refused" || message.status === "failed" || message.status === "pending")) {
      const limitation = document.createElement("div");
      limitation.className = "limitation";
      limitation.textContent = answerStateText(message);
      item.append(limitation);
    }
    if (message.role === "assistant" && message.retrieval && typeof message.retrieval.searchQuery === "string") {
      const retrieval = document.createElement("div");
      retrieval.className = "retrieval-summary meta";
      retrieval.textContent = `本次使用的搜索词：${message.retrieval.searchQuery}`;
      item.append(retrieval);
    }
    if (project && message.role === "assistant" && message.status === "completed") {
      item.append(actionButton("整理为项目记忆", () => project.draft("note", "资料问答笔记", message.content)));
    }
    return item;
  }

  async function loadMessages(reset) {
    const conversation = activeConversation;
    if (!conversation) {
      ++messageGeneration;
      messageCursor = "";
      loadedMessages = 0;
      byId("messages").replaceChildren(emptyItem("选择会话后显示历史。"));
      byId("messages-more").hidden = true;
      return;
    }
    if (!reset && !messageCursor) return;
    const generation = ++messageGeneration;
    const more = byId("messages-more");
    more.disabled = true;
    if (reset) {
      messageCursor = "";
      loadedMessages = 0;
      byId("messages").replaceChildren();
    }
    const params = new URLSearchParams({ conversation_id: conversation.id, limit: "50" });
    if (messageCursor) params.set("cursor", messageCursor);
    try {
      const payload = await api(`/api/v1/conversations/messages?${params}`);
      if (generation !== messageGeneration || !activeConversation || conversation.id !== activeConversation.id) return;
      for (const message of payload.messages) {
        byId("messages").append(renderMessage(message));
        loadedMessages += 1;
      }
      messageCursor = payload.nextCursor || "";
      more.hidden = !messageCursor;
      if (loadedMessages === 0) byId("messages").replaceChildren(emptyItem("当前会话还没有消息。"));
    } finally {
      if (generation === messageGeneration && activeConversation && conversation.id === activeConversation.id) more.disabled = false;
    }
  }

  function resetAskAttempt() {
    if ((activeConversation && activeConversation.pendingAnswer) || askInFlight || askOutcomeUncertain) {
      if (askAttempt) restoreAskAttemptInputs(askAttempt);
      return;
    }
    askAttempt = null;
    invalidateAnswerPlan("问题或范围已改变，请重新查看搜索词。");
    updateAskAvailability();
    activeAnswerPoll = "";
    ++answerPollGeneration;
  }
  byId("ask-question").addEventListener("input", resetAskAttempt);
  byId("ask-collection").addEventListener("input", resetAskAttempt);
  byId("ask-collection").addEventListener("change", resetAskAttempt);

  byId("ask-mode").addEventListener("change", () => {
    if (askReplayLocked() || activeConversation?.pendingAnswer) {
      byId("ask-mode").value = askAttempt?.mode || askMode;
      updateAskAvailability();
      return;
    }
    askMode = byId("ask-mode").value === "natural" ? "natural" : "keyword";
    resetAskAttempt();
    updateScopeSelect("ask-collection", scopeCollectionID("ask-collection"), !naturalQuestionMode());
    updateAskAvailability();
  });

  function startAnswerPoll(answerID, conversationID) {
    const identity = `${conversationID}\u0000${answerID}`;
    if (activeAnswerPoll === identity) return;
    activeAnswerPoll = identity;
    const generation = ++answerPollGeneration;
    pollAnswer(answerID, conversationID, generation)
      .catch((error) => showToast(error))
      .finally(() => {
        if (generation === answerPollGeneration && activeAnswerPoll === identity) activeAnswerPoll = "";
      });
  }

  function syncActiveConversationPoll() {
    if (!activeConversation || activeConversation.pendingAnswer !== true ||
        typeof activeConversation.pendingAnswerId !== "string" || activeConversation.pendingAnswerId.length === 0) {
      if (activeAnswerPoll !== "") {
        activeAnswerPoll = "";
        ++answerPollGeneration;
      }
      return;
    }
    startAnswerPoll(activeConversation.pendingAnswerId, activeConversation.id);
  }

  async function pollAnswer(answerID, conversationID, generation) {
    for (;;) {
      if (generation !== answerPollGeneration || !activeConversation || activeConversation.id !== conversationID) return;
      await new Promise((resolve) => window.setTimeout(resolve, 1000));
      let payload;
      try {
        payload = await api(`/api/v1/answers?id=${encodeURIComponent(answerID)}`);
      } catch (error) {
        if (generation !== answerPollGeneration || !activeConversation || activeConversation.id !== conversationID) return;
        if (error.status === 400 || error.status === 404) throw error;
        byId("ask-status").textContent = "暂时无法读取回答状态，正在重试。";
        continue;
      }
      if (generation !== answerPollGeneration || !activeConversation || activeConversation.id !== conversationID) return;
      byId("ask-status").textContent = answerStateText(payload.answer);
      if (payload.answer.status !== "pending") {
        askAttempt = null;
        askInFlight = false;
        askOutcomeUncertain = false;
        activeConversation.revision = payload.answer.conversationRevision;
        activeConversation.pendingAnswer = false;
        activeConversation.pendingAnswerId = null;
        activeAnswerPoll = "";
        updateActiveConversationLabel();
        await Promise.all([loadMessages(true), loadConversations(true)]);
        return;
      }
    }
  }

  async function submitAskAnswer(event) {
    if (event) event.preventDefault();
    if (!activeConversation || (!modelConfigured && !askAttempt) || activeConversation.pendingAnswer || askInFlight) {
      updateAskAvailability();
      return;
    }
    if (!askAttempt) {
      const natural = naturalQuestionMode();
      if (natural && !currentAnswerPlan()) {
        invalidateAnswerPlan("请先查看并确认有效的搜索词。");
        updateAskAvailability();
        return;
      }
      const question = natural ? answerPlan.question : byId("ask-question").value;
      const questionBytes = new TextEncoder().encode(question).length;
      const questionCharacters = Array.from(question).length;
      if (questionCharacters < 3 || questionBytes > 1024 || question.trim() !== question) {
        byId("ask-status").textContent = "原文关键词或连续短语必须至少 3 个字符、最多 1024 UTF-8 字节，且首尾不能有空白。";
        return;
      }
      const scope = scopeCollectionID("ask-collection");
      const requestBody = {
        conversationId: activeConversation.id,
        expectedRevision: activeConversation.revision,
        question
      };
      if (natural) requestBody.planId = answerPlan.planId;
      else if (scope) requestBody.scopeCollectionId = scope;
      askAttempt = Object.freeze({
        mode: natural ? "natural" : "keyword",
        endpoint: natural ? "/api/v1/assistant/answers" : "/api/v1/ask",
        conversationID: activeConversation.id,
        key: crypto.randomUUID(),
        body: JSON.stringify(requestBody),
        question,
        scope
      });
    }
    const attempt = askAttempt;
    restoreAskAttemptInputs(attempt);
    invalidateAnswerPlan();
    const generation = ++askGeneration;
    askInFlight = true;
    askOutcomeUncertain = false;
    updateAskAvailability();
    updateConversationDeleteAvailability();
    let admittedAnswer = null;
    try {
      const payload = await api(attempt.endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json", "Idempotency-Key": attempt.key },
        body: attempt.body
      });
      if (generation !== askGeneration || !activeConversation || activeConversation.id !== attempt.conversationID) return;
      const answer = payload && payload.answer;
      if (!answer || typeof answer.id !== "string" || answer.id.length === 0 ||
          answer.conversationId !== attempt.conversationID || answer.question !== attempt.question ||
          !Number.isInteger(answer.conversationRevision) || answer.conversationRevision < 0 ||
          (answer.scopeCollectionId !== null && typeof answer.scopeCollectionId !== "string") ||
          (answer.scopeCollectionId === null ? "" : answer.scopeCollectionId) !== attempt.scope ||
          !["pending", "completed", "refused", "failed"].includes(answer.status)) {
        throw new Error("本地服务返回了无效的问答结果。");
      }
      admittedAnswer = answer;
      askInFlight = false;
      askOutcomeUncertain = false;
      activeConversation.revision = answer.conversationRevision;
      activeConversation.pendingAnswer = answer.status === "pending";
      activeConversation.pendingAnswerId = answer.status === "pending" ? answer.id : null;
      if (answer.status !== "pending") askAttempt = null;
      updateActiveConversationLabel();
      byId("ask-status").textContent = answerStateText(answer);
      if (answer.status === "pending") startAnswerPoll(answer.id, attempt.conversationID);
      await Promise.all([loadMessages(true), loadConversations(true)]);
    } catch (error) {
      if (generation !== askGeneration || !activeConversation || activeConversation.id !== attempt.conversationID) return;
      askInFlight = false;
      if (admittedAnswer !== null) {
        byId("ask-status").textContent = activeConversation.pendingAnswer
          ? "问题已提交；目录暂时无法刷新，仍在等待回答。"
          : answerStateText(admittedAnswer);
        showToast(error);
        return;
      }
      byId("ask-status").textContent = `${error.message}；提交结果未能确认时，请重试原问题。`;
      showToast(error);
      if (definiteMutationFailure(error)) {
        askAttempt = null;
        askOutcomeUncertain = false;
        if (error.status === 404 || error.status === 409) {
          await Promise.all([loadConversations(true), loadMessages(true)]).catch((refreshError) => showToast(refreshError));
        }
      } else {
        askOutcomeUncertain = true;
      }
    } finally {
      if (generation === askGeneration && activeConversation && activeConversation.id === attempt.conversationID) {
        updateAskAvailability();
        updateConversationDeleteAvailability();
      }
    }
  }

  byId("ask-form").addEventListener("submit", (event) => {
    event.preventDefault();
    return naturalQuestionMode() && !askAttempt ? previewAnswerPlan() : submitAskAnswer(event);
  });
  byId("ask-confirm").addEventListener("click", () => submitAskAnswer());

  byId("documents-more").addEventListener("click", () => loadDocuments(false).catch((error) => showToast(error)));
  byId("collections-more").addEventListener("click", () => loadCollections(false).catch((error) => showToast(error)));
  byId("members-more").addEventListener("click", () => loadMembers(false).catch((error) => showToast(error)));
  byId("purges-more").addEventListener("click", () => loadPurges(false).catch((error) => showToast(error)));
  byId("refresh-documents").addEventListener("click", () => loadDocuments(true).catch((error) => showToast(error)));
  byId("refresh-collections").addEventListener("click", () => loadCollections(true).catch((error) => showToast(error)));
  byId("refresh-purges").addEventListener("click", () => loadPurges(true).catch((error) => showToast(error)));
  byId("conversations-more").addEventListener("click", () => loadConversations(false).catch((error) => showToast(error)));
  byId("messages-more").addEventListener("click", () => loadMessages(false).catch((error) => showToast(error)));
  byId("refresh-conversations").addEventListener("click", () => loadConversations(true).catch((error) => showToast(error)));
  byId("refresh-messages").addEventListener("click", () => loadMessages(true).catch((error) => showToast(error)));
  byId("refresh-diagnostics").addEventListener("click", () => loadDiagnostics().catch((error) => showToast(error)));

  bootstrap().catch((error) => {
    setBadge("启动失败", "error");
    byId("startup-title").textContent = "无法打开工作台";
    byId("startup-detail").textContent = error.message;
    const spinner = document.querySelector(".spinner");
    if (spinner) spinner.remove();
  });
})();
