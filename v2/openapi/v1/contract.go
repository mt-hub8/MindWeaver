// Package v1 validates the checked-in, implementation-bound CORE HTTP and
// production-surface contracts. It is deliberately a build/test-time package;
// the desktop process does not parse its own OpenAPI document at runtime.
package v1

import (
	_ "embed"
	"fmt"
	"sort"
	"strings"
)

const (
	maxContractBytes  = 2 << 20
	maxContractRoutes = 64
	maxContractDepth  = 96
	maxContractTokens = 200000
)

var requiredForbiddenSegments = []string{
	"agent", "agents", "batch", "batches", "boundedinstr", "cache", "caches", "embedding",
	"embeddings", "evaluation", "evaluations", "expansion", "fusion", "hybrid",
	"kbhealth", "memories", "memory", "naturalquestion", "notification",
	"notifications", "profile", "profiles", "qdrant", "queryunderstanding",
	"reindex", "reindexing", "rerank", "reranker", "rrf", "storage", "storages",
	"termindex", "vector", "vectors",
}

var forbiddenLegacyBackendModuleSegments = []string{"flyway", "jdbc", "mariadb", "mysql"}

type operationShape struct {
	RequestSchema string
	RequestBinary bool
	Query         []string
	RequiredQuery []string
	ExtraHeaders  []string
	SuccessSchema map[int]string
}

// implementationShapes freezes the request/response wire shape that is not
// expressible by method/path alone. Names are component schema names; an empty
// success schema means the implementation returns no body (204 or HEAD).
var implementationShapes = map[string]operationShape{
	"listContexts":              {RequestSchema: "ContextListRequest", SuccessSchema: map[int]string{200: "ContextList"}},
	"saveContext":               {RequestSchema: "ContextSaveRequest", SuccessSchema: map[int]string{200: "ContextEntry"}},
	"forgetContext":             {RequestSchema: "ContextDeleteRequest", SuccessSchema: map[int]string{200: "ContextDeleted"}},
	"recallContext":             {RequestSchema: "ContextRecallRequest", SuccessSchema: map[int]string{200: "ContextBundle"}},
	"listContextSessions":       {RequestSchema: "ContextPageRequest", SuccessSchema: map[int]string{200: "ContextSessions"}},
	"clearContextSession":       {RequestSchema: "ContextClearRequest", SuccessSchema: map[int]string{200: "ContextDeleted"}},
	"contextHistory":            {RequestSchema: "ContextHistoryRequest", SuccessSchema: map[int]string{200: "ContextHistory"}},
	"appendContextTurn":         {RequestSchema: "ContextAppendRequest", SuccessSchema: map[int]string{200: "ContextTurn"}},
	"contextChat":               {RequestSchema: "ContextChatRequest", SuccessSchema: map[int]string{200: "ContextChatResult"}},
	"addCollectionMember":       {RequestSchema: "CollectionMemberMutationRequest", SuccessSchema: map[int]string{200: "CollectionMutationResponse"}},
	"answerFromPlan":            {RequestSchema: "AnswerFromPlanRequest", SuccessSchema: map[int]string{200: "AnswerEnvelope", 202: "AnswerEnvelope"}},
	"ask":                       {RequestSchema: "AskRequest", SuccessSchema: map[int]string{200: "AnswerEnvelope", 202: "AnswerEnvelope"}},
	"cancelBackup":              {RequestSchema: "BackupCancelRequest", SuccessSchema: map[int]string{202: "BackupOperationStatus"}},
	"cancelJob":                 {RequestSchema: "JobCancelRequest", SuccessSchema: map[int]string{204: ""}},
	"configureOllama":           {RequestSchema: "OllamaConfigureRequest", SuccessSchema: map[int]string{200: "OllamaConfigResult"}},
	"createCollection":          {RequestSchema: "CollectionCreateRequest", SuccessSchema: map[int]string{200: "CollectionCreateResponse", 201: "CollectionCreateResponse"}},
	"createBackup":              {RequestSchema: "BackupCreateRequest", SuccessSchema: map[int]string{202: "BackupOperationStatus"}},
	"createConversation":        {RequestSchema: "ConversationCreateRequest", SuccessSchema: map[int]string{200: "ConversationCreateResponse", 201: "ConversationCreateResponse"}},
	"deleteCollection":          {RequestSchema: "CollectionDeleteRequest", SuccessSchema: map[int]string{200: "CollectionDeleteResponse"}},
	"deleteConversation":        {RequestSchema: "ConversationDeleteRequest", SuccessSchema: map[int]string{200: "ConversationDeleteResponse"}},
	"exchangeBootstrap":         {ExtraHeaders: []string{"X-MindWeaver-Bootstrap"}, SuccessSchema: map[int]string{200: "CSRFTokenResponse"}},
	"executeAssistant":          {RequestSchema: "AssistantExecuteRequest", SuccessSchema: map[int]string{200: "AssistantExecuteResponse"}},
	"getAnswer":                 {Query: []string{"id"}, RequiredQuery: []string{"id"}, SuccessSchema: map[int]string{200: "AnswerEnvelope", 202: "AnswerEnvelope"}},
	"getAssistantConfiguration": {SuccessSchema: map[int]string{200: "AssistantConfigResponse"}},
	"getBackupStatus":           {Query: []string{"operationId"}, RequiredQuery: []string{"operationId"}, SuccessSchema: map[int]string{200: "BackupOperationStatus"}},
	"getDiagnostics":            {SuccessSchema: map[int]string{200: "Diagnostics"}},
	"getHealth":                 {SuccessSchema: map[int]string{200: "Health"}},
	"getJob":                    {Query: []string{"id"}, RequiredQuery: []string{"id"}, SuccessSchema: map[int]string{200: "JobEnvelope"}},
	"getOllamaConfiguration":    {SuccessSchema: map[int]string{200: "OllamaConfigResponse"}},
	"getPurgeStatus":            {Query: []string{"id"}, RequiredQuery: []string{"id"}, SuccessSchema: map[int]string{200: "PurgeStatus"}},
	"getRuntime":                {SuccessSchema: map[int]string{200: "Runtime"}},
	"headHealth":                {SuccessSchema: map[int]string{200: ""}},
	"listCollectionMembers":     {Query: []string{"collection_id", "cursor", "limit"}, RequiredQuery: []string{"collection_id"}, SuccessSchema: map[int]string{200: "CollectionMembersPage"}},
	"listCollections":           {Query: []string{"cursor", "limit"}, SuccessSchema: map[int]string{200: "CollectionsPage"}},
	"listConversationMessages":  {Query: []string{"conversation_id", "cursor", "limit"}, RequiredQuery: []string{"conversation_id"}, SuccessSchema: map[int]string{200: "MessagesPage"}},
	"listConversations":         {Query: []string{"cursor", "limit"}, SuccessSchema: map[int]string{200: "ConversationsPage"}},
	"listDocuments":             {Query: []string{"cursor", "limit"}, SuccessSchema: map[int]string{200: "DocumentsPage"}},
	"listPurges":                {Query: []string{"cursor", "limit"}, SuccessSchema: map[int]string{200: "PurgesPage"}},
	"probeOllama":               {RequestSchema: "OllamaProbeRequest", SuccessSchema: map[int]string{200: "OllamaProbeResponse"}},
	"previewAnswerPlan":         {RequestSchema: "AnswerPlanPreviewRequest", SuccessSchema: map[int]string{200: "AnswerPlanPreviewResponse"}},
	"previewAssistant":          {RequestSchema: "AssistantPreviewRequest", SuccessSchema: map[int]string{200: "AssistantPreviewResponse"}},
	"purgeDocument":             {RequestSchema: "DocumentMutationRequest", SuccessSchema: map[int]string{200: "PurgeResult", 202: "PurgeResult"}},
	"refreshCSRF":               {SuccessSchema: map[int]string{200: "CSRFTokenResponse"}},
	"removeCollectionMember":    {RequestSchema: "CollectionMemberMutationRequest", SuccessSchema: map[int]string{200: "CollectionMutationResponse"}},
	"renameCollection":          {RequestSchema: "CollectionRenameRequest", SuccessSchema: map[int]string{200: "CollectionMutationResponse"}},
	"restoreDocument":           {RequestSchema: "DocumentMutationRequest", SuccessSchema: map[int]string{200: "LifecycleEnvelope"}},
	"retryDocumentIngestion":    {RequestSchema: "DocumentMutationRequest", SuccessSchema: map[int]string{200: "DocumentRetryResponse"}},
	"search":                    {Query: []string{"collection_id", "limit", "offset", "q"}, RequiredQuery: []string{"q"}, SuccessSchema: map[int]string{200: "SearchPage"}},
	"trashDocument":             {RequestSchema: "DocumentMutationRequest", SuccessSchema: map[int]string{200: "LifecycleEnvelope"}},
	"uploadDocument":            {RequestBinary: true, ExtraHeaders: []string{"X-MindWeaver-Filename-B64", "X-MindWeaver-Title-B64"}, SuccessSchema: map[int]string{200: "UploadResponse", 202: "UploadResponse"}},
}

//go:embed openapi.json
var openAPIDocument []byte

//go:embed core-surface.v1.json
var surfaceDocument []byte

// Documents returns defensive copies of the two canonical contract files.
func Documents() (openAPI, surface []byte) {
	return append([]byte(nil), openAPIDocument...), append([]byte(nil), surfaceDocument...)
}

// Snapshot is the small validated projection consumed by implementation
// contract tests and release tooling. It intentionally does not expose a
// general OpenAPI parser.
type Snapshot struct {
	Routes                []SurfaceRoute
	ProblemStatusByCode   map[string]int
	ProblemRecoveryByCode map[string]ProblemRecovery
	Surface               Surface
}

// ProblemRecovery is the stable, content-free client decision paired with a
// Problem code. Retryable never overrides an operation's idempotency or CAS
// contract.
type ProblemRecovery struct {
	Retryable  bool   `json:"retryable"`
	UserAction string `json:"userAction"`
}

type problemRecoveryWire struct {
	Retryable  *bool  `json:"retryable"`
	UserAction string `json:"userAction"`
}

var requiredProblemRecovery = map[string]ProblemRecovery{
	"CONFLICT":            {UserAction: "refresh_state"},
	"FORBIDDEN":           {UserAction: "restart_session"},
	"INTERNAL":            {UserAction: "inspect_diagnostics"},
	"INVALID_ARGUMENT":    {UserAction: "correct_request"},
	"NOT_FOUND":           {UserAction: "refresh_state"},
	"RESOURCE_LIMIT":      {UserAction: "review_limits"},
	"SERVICE_UNAVAILABLE": {Retryable: true, UserAction: "retry_later"},
	"UNAUTHENTICATED":     {UserAction: "restart_session"},
}

// ValidateEmbedded validates and cross-binds the checked-in documents.
func ValidateEmbedded() (Snapshot, error) {
	return Validate(openAPIDocument, surfaceDocument)
}

// Validate rejects non-canonical JSON, duplicate/unknown fields, unsupported
// methods, unbounded paths, duplicate operations, unresolved references, and
// any drift between OpenAPI operations and the versioned CORE surface.
func Validate(openAPIRaw, surfaceRaw []byte) (Snapshot, error) {
	var document openAPIDocumentWire
	if err := decodeCanonicalStrict(openAPIRaw, &document); err != nil {
		return Snapshot{}, fmt.Errorf("openapi: %w", err)
	}
	var surface Surface
	if err := decodeCanonicalStrict(surfaceRaw, &surface); err != nil {
		return Snapshot{}, fmt.Errorf("surface: %w", err)
	}
	if err := validateSurface(surface); err != nil {
		return Snapshot{}, fmt.Errorf("surface: %w", err)
	}
	problemMap, err := validateOpenAPI(document, surface)
	if err != nil {
		return Snapshot{}, fmt.Errorf("openapi: %w", err)
	}
	return Snapshot{
		Routes:                append([]SurfaceRoute(nil), surface.Routes...),
		ProblemStatusByCode:   problemMap,
		ProblemRecoveryByCode: cloneRecoveryMap(document.Components.Schemas["Problem"].RecoveryByCode),
		Surface:               surface,
	}, nil
}

func validPath(value string) error {
	if len(value) < 2 || len(value) > 160 || value[0] != '/' || strings.HasSuffix(value, "/") || strings.ContainsAny(value, "{}*%?#") {
		return fmt.Errorf("invalid or unbounded exact path %q", value)
	}
	for _, character := range value {
		if character < 0x21 || character > 0x7e {
			return fmt.Errorf("path is not printable ASCII %q", value)
		}
	}
	return nil
}

func validOperationID(value string) bool {
	if value == "" || len(value) > 64 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for _, character := range value[1:] {
		if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') && (character < '0' || character > '9') {
			return false
		}
	}
	return true
}

func sameInts(left, right []int) bool {
	left = append([]int(nil), left...)
	right = append([]int(nil), right...)
	sort.Ints(left)
	sort.Ints(right)
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func sortedUniqueInts(values []int) bool {
	if len(values) == 0 {
		return true
	}
	for index, value := range values {
		if value < 100 || value > 599 || (index > 0 && values[index-1] >= value) {
			return false
		}
	}
	return true
}

func sortedUniqueStrings(values []string) bool {
	for index, value := range values {
		if value == "" || (index > 0 && values[index-1] >= value) {
			return false
		}
	}
	return true
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func sortedMapKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func cloneStatusMap(source map[string]int) map[string]int {
	result := make(map[string]int, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
