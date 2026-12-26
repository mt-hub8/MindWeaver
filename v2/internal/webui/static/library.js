"use strict";

function createLibrary({ byId, api, showToast, emptyItem, actionButton, documentTitle, definiteMutationFailure }, collections) {
  let uploadAttempt = null;
  let uploadInFlight = false;
  let documentCursor = "";
  let documentGeneration = 0;
  let loadedActiveDocuments = 0;
  let loadedTrashedDocuments = 0;
  let purgeCursor = "";
  let purgeGeneration = 0;
  let loadedPurges = 0;
  const maxUploadBytes = 4 * 1024 * 1024;

  const { addDocumentToCollection, loadMembers } = collections;

  function encodeTextHeader(value) {
    const bytes = new TextEncoder().encode(value);
    let binary = "";
    for (const byte of bytes) binary += String.fromCharCode(byte);
    return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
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
      if (collections.activeID) {
        const intendedCollection = collections.activeID;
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
        if (collections.activeID) await loadMembers(true);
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
      if (collections.activeID) await loadMembers(true).catch((error) => showToast(error));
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
        collections.activeID ? loadMembers(true).catch((error) => showToast(error)) : Promise.resolve()
      ]);
    }
  }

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

  return { loadDocuments, loadPurges, renderDocument, renderPurge, checkPurgeStatus };
}
