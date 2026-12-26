"use strict";

function createAnswers(
  { byId, api, showToast, emptyItem, actionButton, definiteMutationFailure },
  { collectionChoices, scopeCollectionID, updateScopeSelect },
  assistant, { answerStateText, renderMessage }, loadPurges
) {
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
  const conversationControls = new Set();
  let askMode = byId("ask-mode").value === "natural" ? "natural" : "keyword";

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
        !naturalQuestionMode() || !activeConversation || !assistant.modelState.configured || !assistant.configuration?.configured) {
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
          plan.provider !== assistant.configuration.provider || plan.model !== assistant.configuration.model ||
          plan.providerConfigVersion !== assistant.configuration.providerConfigVersion ||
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
    const enabled = (assistant.modelState.configured || askAttempt !== null) && activeConversation !== null && activeConversation.pendingAnswer !== true && !askInFlight;
    const replayLocked = askReplayLocked();
    const natural = naturalQuestionMode();
    const editingLocked = replayLocked || activeConversation?.pendingAnswer === true;
    const plannerReady = assistant.configuration?.configured === true;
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
    if (!assistant.modelState.configured && !askAttempt) {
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
        resetConversationRequests();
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

  function resetConversationRequests() {
    askAttempt = null;
    askInFlight = false;
    askOutcomeUncertain = false;
    ++askGeneration;
    activeAnswerPoll = "";
    ++answerPollGeneration;
  }

  function setConversation(conversation) {
    activeConversation = conversation;
    invalidateAnswerPlan();
    resetConversationRequests();
    updateActiveConversationLabel();
  }

  async function selectConversation(conversation) {
    if (askReplayLocked()) {
      showToast("正在处理上次提问，请先等待结果或重试原问题。");
      return;
    }
    setConversation(conversation);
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
      resetConversationRequests();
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
        resetConversationRequests();
      }
      await Promise.all([loadConversations(true), loadMessages(true), loadPurges(true)]);
    } catch (error) {
      showToast(error);
      await loadConversations(true).catch((refreshError) => showToast(refreshError));
    }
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
    if (!activeConversation || (!assistant.modelState.configured && !askAttempt) || activeConversation.pendingAnswer || askInFlight) {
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

  return {
    loadConversations, loadMessages, renderConversation, selectConversation, setConversation,
    updateAskAvailability, invalidateAnswerPlan, naturalQuestionMode, previewAnswerPlan, submitAskAnswer,
    get lockedScope() { return askReplayLocked() ? askAttempt.scope : null; }
  };
}
