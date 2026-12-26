"use strict";

function createAssistant(
  { byId, api, showToast, getProject },
  { collectionChoices, collectionMetadata, scopeCollectionID, updateScopeSelect },
  { renderSearchHit, loadDiagnostics, invalidateAnswerPlan, updateAskAvailability }
) {
  let assistantCollection = "";
  let assistantCollectionSelectionGeneration = 0;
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
    getProject()?.setModel(configured);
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

  return {
    loadOllamaConfiguration, setModelConfigurationState, loadAssistantConfiguration, setAssistantConfigurationState,
    selectAssistantCollection, updateAssistantAvailability, previewAssistant, executeAssistant,
    get selectedID() { return assistantCollection; },
    get configuration() { return assistantConfiguration; },
    get modelState() { return { version: modelConfigVersion, configured: modelConfigured }; }
  };
}
