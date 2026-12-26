"use strict";

function createBackups({ byId, api, showToast }) {
  let backupAttempt = null;
  let backupGeneration = 0;
  let backupAvailable = false;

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

  return { setBackupCapability, showBackupStatus };
}
