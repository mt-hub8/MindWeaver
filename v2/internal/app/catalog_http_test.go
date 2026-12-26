package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCollectionRenameAndDeleteHTTP(t *testing.T) {
	root := t.TempDir()
	application := startTestApp(t, Options{
		ConfigPath: filepath.Join(root, "mindweaver.v1.json"), FirstRunVaultRoot: "./vault",
		WorkerInterval: 10 * time.Second, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	})
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)

	create := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Temporary"}`)
	create.Header.Set("Idempotency-Key", "collection-product-lifecycle")
	createdResult := do(t, client, create)
	var created struct {
		Collection collectionView `json:"collection"`
	}
	if createdResult.StatusCode != http.StatusCreated || json.Unmarshal(createdResult.body, &created) != nil ||
		created.Collection.ID == "" || created.Collection.MemberCount != 0 {
		t.Fatalf("create collection status/body = %d %q", createdResult.StatusCode, createdResult.body)
	}
	listed := listAllCollectionsHTTP(t, client, application, session, 10)
	if len(listed) != 1 || listed[0].ID != created.Collection.ID || listed[0].MemberCount != 0 {
		t.Fatalf("empty collection catalog = %#v", listed)
	}

	mutation := func(method, body string) httpResult {
		request := appRequest(t, application, session, method, "/api/v1/collections", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		return do(t, client, request)
	}
	staleRename := mutation(http.MethodPut, fmt.Sprintf(
		`{"collectionId":%q,"name":"Project notes","expectedRevision":%d}`,
		created.Collection.ID, created.Collection.Revision-1,
	))
	if staleRename.StatusCode != http.StatusConflict {
		t.Fatalf("stale rename status/body = %d %q", staleRename.StatusCode, staleRename.body)
	}
	renamedResult := mutation(http.MethodPut, fmt.Sprintf(
		`{"collectionId":%q,"name":"Project notes","expectedRevision":%d}`,
		created.Collection.ID, created.Collection.Revision,
	))
	var renamed struct {
		Collection collectionView `json:"collection"`
		Changed    bool           `json:"changed"`
	}
	if renamedResult.StatusCode != http.StatusOK || json.Unmarshal(renamedResult.body, &renamed) != nil ||
		!renamed.Changed || renamed.Collection.Name != "Project notes" || renamed.Collection.Revision <= created.Collection.Revision {
		t.Fatalf("rename collection status/body = %d %q", renamedResult.StatusCode, renamedResult.body)
	}
	createReplay := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Temporary"}`)
	createReplay.Header.Set("Idempotency-Key", "collection-product-lifecycle")
	createReplayResult := do(t, client, createReplay)
	if createReplayResult.StatusCode != http.StatusOK || !bytes.Contains(createReplayResult.body, []byte(`"created":false`)) ||
		!bytes.Contains(createReplayResult.body, []byte(`"name":"Project notes"`)) {
		t.Fatalf("create replay after rename status/body = %d %q", createReplayResult.StatusCode, createReplayResult.body)
	}
	changedCreate := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Project notes"}`)
	changedCreate.Header.Set("Idempotency-Key", "collection-product-lifecycle")
	if result := do(t, client, changedCreate); result.StatusCode != http.StatusConflict {
		t.Fatalf("changed create after rename status/body = %d %q", result.StatusCode, result.body)
	}
	staleDelete := mutation(http.MethodDelete, fmt.Sprintf(
		`{"collectionId":%q,"expectedRevision":%d}`,
		created.Collection.ID, created.Collection.Revision,
	))
	if staleDelete.StatusCode != http.StatusConflict {
		t.Fatalf("stale delete status/body = %d %q", staleDelete.StatusCode, staleDelete.body)
	}
	deletedResult := mutation(http.MethodDelete, fmt.Sprintf(
		`{"collectionId":%q,"expectedRevision":%d}`,
		created.Collection.ID, renamed.Collection.Revision,
	))
	var deleted struct {
		CollectionID string `json:"collectionId"`
		Deleted      bool   `json:"deleted"`
	}
	if deletedResult.StatusCode != http.StatusOK || json.Unmarshal(deletedResult.body, &deleted) != nil ||
		!deleted.Deleted || deleted.CollectionID != created.Collection.ID {
		t.Fatalf("delete collection status/body = %d %q", deletedResult.StatusCode, deletedResult.body)
	}
	replayResult := mutation(http.MethodDelete, fmt.Sprintf(
		`{"collectionId":%q,"expectedRevision":%d}`,
		created.Collection.ID, renamed.Collection.Revision,
	))
	if replayResult.StatusCode != http.StatusOK || !bytes.Contains(replayResult.body, []byte(`"deleted":false`)) {
		t.Fatalf("delete replay status/body = %d %q", replayResult.StatusCode, replayResult.body)
	}
}

func TestCatalogMembershipLifecycleAndRestartHTTP(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "configuration", "mindweaver.v1.json")
	options := Options{
		ConfigPath: configPath, FirstRunVaultRoot: "../vault",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	}
	application := startTestApp(t, options)
	client := newHTTPClient(t)
	session := exchangeApp(t, client, application)

	type acceptedUpload struct {
		DocumentID string `json:"documentId"`
		JobID      string `json:"jobId"`
	}
	uploads := make([]acceptedUpload, 0, 105)
	for index := range 105 {
		request := appRequest(t, application, session, http.MethodPost, "/api/v1/documents/upload",
			strings.NewReader(fmt.Sprintf("catalog content %03d", index)))
		request.Header.Set("Content-Type", "application/octet-stream")
		request.Header.Set("Idempotency-Key", fmt.Sprintf("catalog-upload-%03d", index))
		setUploadMetadata(request, fmt.Sprintf("Catalog %03d", index), fmt.Sprintf("catalog-%03d.txt", index))
		result := do(t, client, request)
		if result.StatusCode != http.StatusAccepted {
			t.Fatalf("upload %d status/body = %d %q", index, result.StatusCode, result.body)
		}
		var accepted acceptedUpload
		if err := json.Unmarshal(result.body, &accepted); err != nil || accepted.DocumentID == "" || accepted.JobID == "" {
			t.Fatalf("upload %d response = %#v, %v", index, accepted, err)
		}
		uploads = append(uploads, accepted)
	}
	// Once this job succeeds its document revision can no longer race the
	// lifecycle checks below. The remaining queued jobs do not affect catalog
	// membership or pagination semantics.
	waitForJob(t, client, application, session, uploads[0].JobID, "succeeded")

	documents := listAllDocumentsHTTP(t, client, application, session, 17)
	if len(documents) != len(uploads) {
		t.Fatalf("document catalog returned %d rows, want %d", len(documents), len(uploads))
	}
	first := requireDocumentView(t, documents, uploads[0].DocumentID)
	second := requireDocumentView(t, documents, uploads[1].DocumentID)

	collectionRequest := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Restart M:N"}`)
	collectionRequest.Header.Set("Idempotency-Key", "restart-collection-command")
	collectionResult := do(t, client, collectionRequest)
	if collectionResult.StatusCode != http.StatusCreated {
		t.Fatalf("create collection status/body = %d %q", collectionResult.StatusCode, collectionResult.body)
	}
	var created struct {
		Collection collectionView `json:"collection"`
		Created    bool           `json:"created"`
	}
	if err := json.Unmarshal(collectionResult.body, &created); err != nil || !created.Created || created.Collection.ID == "" {
		t.Fatalf("create collection = %#v, %v", created, err)
	}
	replayRequest := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Restart M:N"}`)
	replayRequest.Header.Set("Idempotency-Key", "restart-collection-command")
	replayResult := do(t, client, replayRequest)
	var replay struct {
		Collection collectionView `json:"collection"`
		Created    bool           `json:"created"`
	}
	if replayResult.StatusCode != http.StatusOK || json.Unmarshal(replayResult.body, &replay) != nil || replay.Created || replay.Collection.ID != created.Collection.ID {
		t.Fatalf("collection replay status/body = %d %q", replayResult.StatusCode, replayResult.body)
	}
	missingMembershipRevision := appJSONRequest(t, application, session, "/api/v1/collections/members",
		fmt.Sprintf(`{"collectionId":%q,"documentId":%q}`, created.Collection.ID, first.ID))
	if result := do(t, client, missingMembershipRevision); result.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing membership revision status/body = %d %q", result.StatusCode, result.body)
	}
	missingLifecycleRevision := appJSONRequest(t, application, session, "/api/v1/documents/trash",
		fmt.Sprintf(`{"documentId":%q}`, first.ID))
	if result := do(t, client, missingLifecycleRevision); result.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing lifecycle revision status/body = %d %q", result.StatusCode, result.body)
	}

	collection := created.Collection
	collection, changed := mutateMembershipHTTP(t, client, application, session, http.MethodPost, collection.ID, first.ID, collection.Revision, http.StatusOK)
	if !changed || collection.MemberCount != 1 {
		t.Fatalf("first membership = changed %t, memberCount %d", changed, collection.MemberCount)
	}
	collection, changed = mutateMembershipHTTP(t, client, application, session, http.MethodPost, collection.ID, second.ID, collection.Revision, http.StatusOK)
	if !changed || collection.MemberCount != 2 {
		t.Fatalf("second membership = changed %t, memberCount %d", changed, collection.MemberCount)
	}
	members := listAllMembersHTTP(t, client, application, session, collection.ID, 1)
	if len(members) != 2 || !hasDocument(members, first.ID) || !hasDocument(members, second.ID) {
		t.Fatalf("two-page member catalog = %#v", members)
	}

	collection, changed = mutateMembershipHTTP(t, client, application, session, http.MethodDelete, collection.ID, first.ID, collection.Revision, http.StatusOK)
	if !changed {
		t.Fatal("remove membership reported no change")
	}
	removedRevision := collection.Revision
	_, changed = mutateMembershipHTTP(t, client, application, session, http.MethodDelete, collection.ID, first.ID, created.Collection.Revision, http.StatusOK)
	if changed {
		t.Fatal("replayed remove of absent membership reported a change")
	}
	collection, changed = mutateMembershipHTTP(t, client, application, session, http.MethodPost, collection.ID, first.ID, removedRevision, http.StatusOK)
	if !changed {
		t.Fatal("re-add membership reported no change")
	}
	mutateMembershipHTTP(t, client, application, session, http.MethodDelete, collection.ID, first.ID, removedRevision, http.StatusConflict)
	if members = listAllMembersHTTP(t, client, application, session, collection.ID, 10); !hasDocument(members, first.ID) {
		t.Fatal("stale remove deleted the re-added membership")
	}

	trashed := mutateDocumentHTTP(t, client, application, session, "trash", first.ID, first.Revision, http.StatusOK)
	mutateMembershipHTTP(t, client, application, session, http.MethodPost, collection.ID, first.ID, collection.Revision, http.StatusConflict)
	mutateDocumentHTTP(t, client, application, session, "restore", first.ID, first.Revision, http.StatusConflict)
	restored := mutateDocumentHTTP(t, client, application, session, "restore", first.ID, trashed.Revision, http.StatusOK)
	trashed = mutateDocumentHTTP(t, client, application, session, "trash", first.ID, restored.Revision, http.StatusOK)
	purgeRequest := appJSONRequest(t, application, session, "/api/v1/documents/purge",
		fmt.Sprintf(`{"documentId":%q,"expectedRevision":%d}`, first.ID, trashed.Revision))
	purgeResult := do(t, client, purgeRequest)
	var purge purgeResultView
	if purgeResult.StatusCode != http.StatusOK || json.Unmarshal(purgeResult.body, &purge) != nil || !purge.Complete || purge.State != "complete" {
		t.Fatalf("purge status/body = %d %q", purgeResult.StatusCode, purgeResult.body)
	}
	statusResult := do(t, client, appRequest(t, application, session, http.MethodGet,
		"/api/v1/documents/purge-status?id="+url.QueryEscape(first.ID), nil))
	if statusResult.StatusCode != http.StatusNotFound || !bytes.Contains(statusResult.body, []byte("没有进行中的清理")) || !bytes.Contains(statusResult.body, []byte("这不代表永久删除已经成功")) {
		t.Fatalf("completed purge lookup status/body = %d %q", statusResult.StatusCode, statusResult.body)
	}

	shutdownTestApp(t, application)
	application = startTestApp(t, Options{
		ConfigPath: configPath, FirstRunVaultRoot: "ignored",
		WorkerInterval: 10 * time.Millisecond, PDFHelperPath: filepath.Join(root, "missing-pdf-helper"),
	})
	session = exchangeApp(t, client, application)
	documents = listAllDocumentsHTTP(t, client, application, session, 19)
	if len(documents) != len(uploads)-1 || hasDocument(documents, first.ID) || !hasDocument(documents, second.ID) {
		t.Fatalf("restart document catalog count/content = %d, first=%v, second=%v", len(documents), hasDocument(documents, first.ID), hasDocument(documents, second.ID))
	}
	collections := listAllCollectionsHTTP(t, client, application, session, 1)
	if len(collections) != 1 || collections[0].ID != collection.ID || collections[0].Revision <= collection.Revision || collections[0].MemberCount != 1 {
		t.Fatalf("restart collection catalog = %#v, pre-purge revision=%d", collections, collection.Revision)
	}
	members = listAllMembersHTTP(t, client, application, session, collection.ID, 1)
	if len(members) != 1 || members[0].ID != second.ID {
		t.Fatalf("restart membership catalog = %#v", members)
	}
	restartReplay := appJSONRequest(t, application, session, "/api/v1/collections", `{"name":"Restart M:N"}`)
	restartReplay.Header.Set("Idempotency-Key", "restart-collection-command")
	restartReplayResult := do(t, client, restartReplay)
	if restartReplayResult.StatusCode != http.StatusOK || !bytes.Contains(restartReplayResult.body, []byte(`"created":false`)) || !bytes.Contains(restartReplayResult.body, []byte(collection.ID)) {
		t.Fatalf("restart collection replay status/body = %d %q", restartReplayResult.StatusCode, restartReplayResult.body)
	}
}
