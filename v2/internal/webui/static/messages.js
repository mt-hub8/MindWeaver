"use strict";

function createMessages({ actionButton, documentTitle, getProject }, { collectionChoices }) {
  let citationTargetSequence = 0;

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
    const project = getProject();
    if (project && message.role === "assistant" && message.status === "completed") {
      item.append(actionButton("整理为项目记忆", () => project.draft("note", "资料问答笔记", message.content)));
    }
    return item;
  }

  return { answerStateText, renderMessage };
}
