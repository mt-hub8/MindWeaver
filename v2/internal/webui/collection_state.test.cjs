"use strict";

// Run with: node --test internal/webui/collection_state.test.cjs (from v2).
// Exercise the embedded client itself; only DOM/network/startup are replaced.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

function element() {
  return {
    children: [],
    dataset: {},
    addEventListener() {},
    setAttribute() {},
    querySelector() { return element(); },
    append(...children) { this.children.push(...children); },
    replaceChildren(...children) { this.children = children; }
  };
}

function client() {
  const source = fs.readFileSync(path.join(__dirname, "static/app.js"), "utf8");
  const startup = "  bootstrap().catch((error) => {";
  assert.equal(source.split(startup).length, 2, "one startup hook is required");
  const elements = new Map();
  const context = vm.createContext({
    URLSearchParams,
    document: {
      getElementById(id) {
        if (!elements.has(id)) elements.set(id, element());
        return elements.get(id);
      },
      createElement: element
    }
  });
  vm.runInContext(source.replace(startup, `
  globalThis.client = {
    activateCollection, addDocumentToCollection, removeDocumentFromCollection,
    loadCollections, loadMembers,
    get state() { return { id: activeCollection, revision: activeCollectionRevision,
      memberCount: collectionMetadata.get(activeCollection)?.memberCount }; },
    configure(network, toast) { api = network; showToast = toast; }
  };
  return;
${startup}`), context, { filename: "app.js" });

  const ui = context.client;
  const mutations = [];
  const reads = [];
  const toasts = [];
  let deferReads = false;
  ui.configure((url, options = {}) => {
    if (options.method) {
      const request = { url, method: options.method, body: JSON.parse(options.body), ...deferred() };
      mutations.push(request);
      return request.promise;
    }
    if (deferReads) {
      const request = { url, ...deferred() };
      reads.push(request);
      return request.promise;
    }
    if (url.startsWith("/api/v1/collections/members?")) {
      return Promise.resolve({ collection: { id: ui.state.id, revision: ui.state.revision }, members: [] });
    }
    if (url.startsWith("/api/v1/collections?")) return Promise.resolve({ collections: [] });
    throw new Error(`Unexpected request: ${url}`);
  }, (message) => toasts.push(message));
  return { ui, mutations, reads, toasts, elements, deferReads() { deferReads = true; } };
}

const operations = [
  ["add", "POST", (ui, id) => ui.addDocumentToCollection({ id: "document-1" }, id)],
  ["remove", "DELETE", (ui, id) => ui.removeDocumentFromCollection("document-1", id)]
];

for (const [name, method, mutate] of operations) {
  test(`${name}: successful response advances the selected collection revision`, async () => {
    const { ui, mutations } = client();
    ui.activateCollection({ id: "A", revision: 2 });
    const pending = mutate(ui, "A");
    assert.equal(mutations[0].method, method);
    assert.deepEqual(mutations[0].body, { collectionId: "A", documentId: "document-1", expectedRevision: 2 });
    mutations[0].resolve({ collection: { id: "A", revision: 3 }, changed: true });
    await pending;
    assert.equal(ui.state.revision, 3);
  });

  test(`${name}: a response from A cannot overwrite B`, async () => {
    const { ui, mutations, toasts } = client();
    ui.activateCollection({ id: "A", revision: 2 });
    const pending = mutate(ui, "A");
    ui.activateCollection({ id: "B", revision: 20 });
    mutations[0].resolve({ collection: { id: "A", revision: 3 }, changed: true });
    await pending;
    assert.equal(ui.state.id, "B");
    assert.equal(ui.state.revision, 20);
    assert.match(toasts[0], /先前选择的资料集/, "completion must not suggest that B was changed");
  });

  test(`${name}: A → B → A does not revive a response from the first selection`, async () => {
    const { ui, mutations } = client();
    ui.activateCollection({ id: "A", revision: 2 });
    const pending = mutate(ui, "A");
    ui.activateCollection({ id: "B", revision: 20 });
    ui.activateCollection({ id: "A", revision: 2 });
    mutations[0].resolve({ collection: { id: "A", revision: 3 }, changed: true });
    await pending;
    assert.equal(ui.state.id, "A");
    assert.equal(ui.state.revision, 2);
  });

  test(`${name}: an earlier unchanged response cannot roll back a later mutation`, async () => {
    const { ui, mutations } = client();
    ui.activateCollection({ id: "A", revision: 2 });
    const earlier = mutate(ui, "A");
    const later = mutate(ui, "A");
    mutations[1].resolve({ collection: { id: "A", revision: 3 }, changed: true });
    await later;
    mutations[0].resolve({ collection: { id: "A", revision: 2 }, changed: false });
    await earlier;
    assert.equal(ui.state.revision, 3);
    const next = mutate(ui, "A");
    assert.equal(mutations[2].body.expectedRevision, 3);
    mutations[2].resolve({ collection: { id: "A", revision: 4 }, changed: true });
    await next;
  });

  test(`${name}: a stale collection button does not send a mutation`, async () => {
    const { ui, mutations } = client();
    ui.activateCollection({ id: "B", revision: 20 });
    await mutate(ui, "A");
    assert.equal(mutations.length, 0);
  });
}

for (const older of ["collections", "members"]) {
  test(`a delayed ${older} read cannot roll back the other view's newer revision`, async () => {
    const { ui, reads, deferReads } = client();
    ui.activateCollection({ id: "A", revision: 2 });
    deferReads();
    const collections = ui.loadCollections(true);
    const members = ui.loadMembers(true);
    const collectionRead = reads.find((request) => request.url.startsWith("/api/v1/collections?"));
    const memberRead = reads.find((request) => request.url.startsWith("/api/v1/collections/members?"));
    const collectionPayload = (revision) => ({ collections: [{ id: "A", name: "A", revision }] });
    const memberPayload = (revision) => ({ collection: { id: "A", revision }, members: [] });
    if (older === "collections") {
      memberRead.resolve(memberPayload(3));
      await members;
      collectionRead.resolve(collectionPayload(2));
    } else {
      collectionRead.resolve(collectionPayload(3));
      await collections;
      memberRead.resolve(memberPayload(2));
    }
    await Promise.all([collections, members]);
    assert.equal(ui.state.revision, 3);
  });
}

test("selecting the current collection from an older list preserves its newer revision", () => {
  const { ui } = client();
  ui.activateCollection({ id: "A", revision: 3 });
  ui.activateCollection({ id: "A", revision: 2 });
  assert.equal(ui.state.revision, 3);
});

test("a newer revision owns member count even when the count decreases", async () => {
  const { ui, reads, deferReads } = client();
  ui.activateCollection({ id: "A", revision: 2, memberCount: 9 });
  deferReads();
  const newest = ui.loadMembers(true);
  reads[0].resolve({ collection: { id: "A", revision: 3, memberCount: 0 }, members: [] });
  await newest;
  assert.equal(ui.state.revision, 3);
  assert.equal(ui.state.memberCount, 0);

  const stale = ui.loadCollections(true);
  reads[1].resolve({ collections: [{ id: "A", name: "A", revision: 2, memberCount: 9 }] });
  await stale;
  assert.equal(ui.state.revision, 3);
  assert.equal(ui.state.memberCount, 0);
});
