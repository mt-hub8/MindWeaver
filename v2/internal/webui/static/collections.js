"use strict";

function createCollections(
  { byId, api, showToast, emptyItem, actionButton, documentTitle, definiteMutationFailure },
  { loadDocuments, updateCollectionScopes, onScopeDeleted }
) {
  let collectionAttempt = null;
  let collectionInFlight = false;
  let activeCollection = "";
  let activeCollectionRevision = null;
  let collectionSelectionGeneration = 0;
  let collectionCursor = "";
  let collectionGeneration = 0;
  let loadedCollections = 0;
  let memberCursor = "";
  let memberGeneration = 0;
  let loadedMembers = 0;
  const collectionChoices = new Map();
  const collectionMetadata = new Map();
  const collectionTokensByID = new Map();
  const collectionIDsByToken = new Map();
  let collectionTokenSequence = 0;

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
      onScopeDeleted(collection.id, searchScope, askScope);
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

  function addDocumentToCollection(documentItem, collectionID) {
    return changeMembership("POST", documentItem.id, collectionID);
  }

  function removeDocumentFromCollection(documentID, collectionID) {
    return changeMembership("DELETE", documentID, collectionID);
  }

  async function changeMembership(method, documentID, collectionID) {
    if ((method === "DELETE" && !activeCollection) || collectionID !== activeCollection || activeCollectionRevision === null) {
      showToast("当前资料集已经改变，请刷新后重试。");
      return;
    }
    const selectionGeneration = collectionSelectionGeneration;
    try {
      const payload = await api("/api/v1/collections/members", {
        method,
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ collectionId: collectionID, documentId: documentID, expectedRevision: activeCollectionRevision })
      });
      const currentSelection = updateActiveCollectionRevision(payload.collection, selectionGeneration);
      const destination = currentSelection ? "资料集" : "先前选择的资料集";
      if (method === "POST") {
        showToast(payload.changed ? `已加入${destination}。` : `该资料已经在${destination}中。`);
      } else {
        showToast(payload.changed ? `已移出${destination}。` : `该资料已不在${destination}中。`);
      }
    } catch (error) {
      showToast(error);
    } finally {
      await Promise.all([loadCollections(true), loadMembers(true)]).catch((error) => showToast(error));
    }
  }

  return {
    loadCollections, loadMembers, renderCollection, activateCollection, selectCollection, deleteCollection,
    addDocumentToCollection, removeDocumentFromCollection, scopeCollectionID, updateScopeSelect,
    collectionChoices, collectionMetadata,
    get activeID() { return activeCollection; },
    get activeRevision() { return activeCollectionRevision; }
  };
}
