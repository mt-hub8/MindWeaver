package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/mt-hub8/MindWeaver/v2/internal/contexts"
	"github.com/mt-hub8/MindWeaver/v2/internal/lifecycle"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
)

const (
	apiPrefix           = "/api/v1"
	maxJSONBodyBytes    = int64(16 << 10)
	maxHeaderText       = 1024
	maxIdentifierText   = 255
	maxIdempotencyBytes = 256
	maxSearchWindow     = 100
	maxSnippetBytes     = 2 << 10
	maxSearchJSON       = 1 << 20
)

type workbenchAPI interface {
	Upload(context.Context, workbench.UploadRequest) (workbench.UploadResult, error)
	GetJob(context.Context, string) (store.Job, error)
	CancelJob(context.Context, string) error
	RetryDocumentIngestion(context.Context, string, int64) (store.Document, bool, error)
	ListDocumentsPage(context.Context, int, *store.DocumentCursor) (store.DocumentPage, error)
	Search(context.Context, string, int) ([]store.ChunkHit, error)
	SearchCollection(context.Context, string, string, int) ([]store.ChunkHit, error)
	CreateCollectionIdempotent(context.Context, string, string) (store.Collection, bool, error)
	ListCollectionsPage(context.Context, int, *store.CollectionCursor) (store.CollectionPage, error)
	RenameCollectionExpected(context.Context, string, string, int64) (store.Collection, bool, error)
	DeleteCollectionExpected(context.Context, string, int64) (bool, error)
	ListCollectionMembersPage(context.Context, string, int, *store.CollectionMemberCursor) (store.CollectionMemberPage, error)
	AddDocumentToCollectionExpected(context.Context, string, string, int64) (store.Collection, bool, error)
	RemoveDocumentFromCollectionExpected(context.Context, string, string, int64) (store.Collection, bool, error)
}

type lifecycleAPI interface {
	TrashExpected(context.Context, string, int64) (store.DocumentLifecycle, error)
	RestoreExpected(context.Context, string, int64) (store.DocumentLifecycle, error)
	PurgeExpected(context.Context, string, int64) (lifecycle.PurgeResult, error)
	PurgeStatus(context.Context, string) (store.DocumentPurgeStatus, error)
	ListPurges(context.Context, int, *store.DocumentPurgeCursor) (store.DocumentPurgePage, error)
}

type backupAPI interface {
	Start(context.Context, string, string) (backupOperationStatus, error)
	Status(string) (backupOperationStatus, error)
	Cancel(string) (backupOperationStatus, error)
}

type API struct {
	project         contexts.Service
	service         workbenchAPI
	lifecycle       lifecycleAPI
	worker          *ingestionWorker
	rag             *ragRuntime
	assistant       assistantAPI
	answerPlans     questionPlanAPI
	assistantConfig func(context.Context) (assistantConfigView, error)
	backups         backupAPI
	startup         StartupEvidence
	pdfReady        bool
}

// Register installs only fixed endpoint paths. IDs are query/body values, not
// path templates, so localhttp can seal and audit the complete route table.
func (api *API) Register(router *localhttp.Router) error {
	if api == nil || api.service == nil || api.lifecycle == nil || api.worker == nil || api.rag == nil || api.assistant == nil || api.backups == nil || router == nil {
		return errors.New("app: invalid API dependencies")
	}
	routes := []struct {
		method string
		path   string
		serve  http.HandlerFunc
	}{
		{http.MethodGet, apiPrefix + "/runtime", api.runtime},
		{http.MethodPost, apiPrefix + "/contexts/list", api.listContexts},
		{http.MethodPut, apiPrefix + "/contexts", api.saveContext},
		{http.MethodDelete, apiPrefix + "/contexts", api.forgetContext},
		{http.MethodPost, apiPrefix + "/contexts/recall", api.recallContext},
		{http.MethodPost, apiPrefix + "/contexts/sessions", api.listContextSessions},
		{http.MethodDelete, apiPrefix + "/contexts/sessions", api.clearContextSession},
		{http.MethodPost, apiPrefix + "/contexts/history", api.contextHistory},
		{http.MethodPost, apiPrefix + "/contexts/turns", api.appendContextTurn},
		{http.MethodPost, apiPrefix + "/contexts/chat", api.contextChat},
		{http.MethodGet, apiPrefix + "/diagnostics", api.diagnostics},
		{http.MethodPost, apiPrefix + "/backups", api.createBackup},
		{http.MethodGet, apiPrefix + "/backups/status", api.backupStatus},
		{http.MethodPost, apiPrefix + "/backups/cancel", api.cancelBackup},
		{http.MethodPost, apiPrefix + "/documents/upload", api.upload},
		{http.MethodGet, apiPrefix + "/documents", api.documents},
		{http.MethodPost, apiPrefix + "/documents/retry-ingestion", api.retryDocumentIngestion},
		{http.MethodPost, apiPrefix + "/documents/trash", api.trashDocument},
		{http.MethodPost, apiPrefix + "/documents/restore", api.restoreDocument},
		{http.MethodPost, apiPrefix + "/documents/purge", api.purgeDocument},
		{http.MethodGet, apiPrefix + "/documents/purge-status", api.purgeStatus},
		{http.MethodGet, apiPrefix + "/documents/purges", api.purges},
		{http.MethodGet, apiPrefix + "/jobs", api.job},
		{http.MethodPost, apiPrefix + "/jobs/cancel", api.cancelJob},
		{http.MethodGet, apiPrefix + "/search", api.search},
		{http.MethodPost, apiPrefix + "/assistant/preview", api.previewAssistant},
		{http.MethodPost, apiPrefix + "/assistant/execute", api.executeAssistant},
		{http.MethodGet, apiPrefix + "/assistant/config", api.assistantConfiguration},
		{http.MethodPost, apiPrefix + "/assistant/answer-plans", api.previewAnswerPlan},
		{http.MethodPost, apiPrefix + "/assistant/answers", api.answerFromPlan},
		{http.MethodPost, apiPrefix + "/collections", api.createCollection},
		{http.MethodGet, apiPrefix + "/collections", api.collections},
		{http.MethodPut, apiPrefix + "/collections", api.renameCollection},
		{http.MethodDelete, apiPrefix + "/collections", api.deleteCollection},
		{http.MethodPost, apiPrefix + "/collections/members", api.addCollectionMember},
		{http.MethodGet, apiPrefix + "/collections/members", api.collectionMembers},
		{http.MethodDelete, apiPrefix + "/collections/members", api.removeCollectionMember},
		{http.MethodGet, apiPrefix + "/ollama", api.ollamaConfiguration},
		{http.MethodPut, apiPrefix + "/ollama", api.configureOllama},
		{http.MethodPost, apiPrefix + "/ollama/probe", api.probeOllama},
		{http.MethodPost, apiPrefix + "/conversations", api.createConversation},
		{http.MethodGet, apiPrefix + "/conversations", api.conversations},
		{http.MethodDelete, apiPrefix + "/conversations", api.deleteConversation},
		{http.MethodGet, apiPrefix + "/conversations/messages", api.conversationMessages},
		{http.MethodPost, apiPrefix + "/ask", api.ask},
		{http.MethodGet, apiPrefix + "/answers", api.answer},
	}
	for _, route := range routes {
		if err := router.HandleFunc(route.method, route.path, route.serve); err != nil {
			return fmt.Errorf("app: register %s %s: %w", route.method, route.path, err)
		}
	}
	return nil
}
