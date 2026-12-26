"use strict";

const assert = require("node:assert/strict");
const test = require("node:test");
const { client } = require("./client_fixture.cjs");

const submit = (c, id) => c.byId(id).events.get("submit")({ preventDefault() {} });

test("an uncertain upload retries the original bytes, metadata and key", async () => {
  const c = client();
  const sent = [];
  const original = { name: "约束.md", size: 15 };
  c.byId("title").value = "原始标题";
  c.byId("file").files = [original];
  c.ui.configure(async (url, options) => {
    if (url === "/api/v1/documents/upload") {
      sent.push(options);
      if (sent.length === 1) throw new Error("reply lost");
      return { documentId: "d", revisionId: "r", jobId: "j", created: false };
    }
    if (url === "/api/v1/jobs?id=j") return { job: { status: "succeeded" } };
    if (url.startsWith("/api/v1/documents?")) return { documents: [] };
    throw new Error("unexpected path: " + url);
  });
  await submit(c, "upload-form");
  assert.equal(c.byId("file").disabled, true);
  c.byId("title").value = "另一个标题";
  c.byId("file").files = [{ name: "different.txt", size: 1 }];
  await submit(c, "upload-form");
  assert.equal(sent.length, 2);
  assert.equal(sent[1].body, original);
  assert.ok(sent[0].headers["Idempotency-Key"]);
  assert.deepEqual(sent[1].headers, sent[0].headers);
  assert.equal(sent[1].headers["X-MindWeaver-Title-B64"], Buffer.from("原始标题").toString("base64url"));
  assert.equal(c.byId("file").disabled, false);
  assert.match(c.byId("upload-progress").textContent, /索引已安全激活/);
});

test("a definitive upload rejection frees the form for a new attempt", async () => {
  const c = client();
  const keys = [];
  c.byId("file").files = [{ name: "a.txt", size: 1 }];
  c.ui.configure(async (_, options) => {
    keys.push(options.headers["Idempotency-Key"]);
    throw Object.assign(new Error("file rejected"), { code: "INVALID_ARGUMENT", status: 400 });
  });
  await submit(c, "upload-form");
  assert.equal(c.byId("title").disabled, false);
  await submit(c, "upload-form");
  assert.equal(keys.length, 2);
  assert.notEqual(keys[0], keys[1]);
});

test("an interrupted backup status check keeps the original destination and key until a terminal response", async () => {
  const c = client();
  const sent = [];
  let polls = 0;
  c.ui.setBackupCapability(true);
  const destination = c.byId("backup-destination");
  destination.value = "first";
  c.ui.configure(async (url, options) => {
    if (url === "/api/v1/backups") {
      sent.push(options);
      return { operationId: "test-op", state: "running" };
    }
    if (url !== "/api/v1/backups/status?operationId=test-op") throw new Error("unexpected path: " + url);
    if (++polls === 1) throw new Error("status unavailable");
    return { state: "succeeded", artifactCount: 3 };
  });
  await submit(c, "backup-form");
  assert.equal(destination.disabled, true);
  destination.value = "second";
  destination.events.get("input")();
  assert.equal(destination.value, "first");
  await submit(c, "backup-form");
  assert.equal(sent.length, 2);
  assert.equal(polls, 2);
  assert.equal(JSON.parse(sent[1].body).destination, "first");
  assert.ok(sent[0].headers["Idempotency-Key"]);
  assert.equal(sent[1].headers["Idempotency-Key"], sent[0].headers["Idempotency-Key"]);
  assert.match(c.byId("backup-status").textContent, /备份已完成/);
  assert.equal(destination.disabled, false);
  await submit(c, "backup-form");
  assert.notEqual(sent[2].headers["Idempotency-Key"], sent[1].headers["Idempotency-Key"]);
});
