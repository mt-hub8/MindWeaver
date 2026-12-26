"use strict";

function createSearch({ byId, api, showToast, emptyItem, actionButton, documentTitle, getProject }, { scopeCollectionID }) {
  let currentSearch = null;
  let nextSearchOffset = null;
  let searchGeneration = 0;

  function renderSearchHit(hit) {
    const item = document.createElement("li");
    const title = document.createElement("div"); title.className = "document-title";
    title.textContent = documentTitle(hit.documentTitle);
    const meta = document.createElement("div"); meta.className = "meta";
    meta.textContent = `第 ${hit.ordinal + 1} 段${hit.snippetTruncated ? " · 原文节选" : " · 原文片段"}`;
    const snippet = document.createElement("div"); snippet.className = "snippet";
    snippet.textContent = hit.snippet;
    item.append(title, meta, snippet);
    const project = getProject();
    if (project) {
      item.append(actionButton("存为项目记忆", () => project.draft("source",
        documentTitle(hit.documentTitle) + " · 第 " + (hit.ordinal + 1) + " 段",
        meta.textContent + " · " + documentTitle(hit.documentTitle) + "\n" + hit.snippet)));
    }
    return item;
  }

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

  return { renderSearchHit, resetSearchResults };
}
