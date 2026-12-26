// Package rag implements the first release's concrete scoped lexical Ask path.
package rag

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/platform"
)

const (
	searchLimit           = 8
	maxPromptContextBytes = 16 << 10
	// The SQLite kernel's default busy timeout is 5s. Terminal persistence must
	// outlive that wait so transient writer contention cannot strand a message.
	terminalPersistenceTimeout = 15 * time.Second
	// MaxOllamaTimeout is the product-level provider budget. The lower-level
	// transport accepts wider values for qualification, but product Ask never
	// starts a call that can outlive this boundary.
	MaxOllamaTimeout = 60 * time.Second
	// MaxQuestionBytes matches the lexical search contract. Ask must reject a
	// question before reservation when the downstream search cannot accept it.
	MaxQuestionBytes = 1024

	NoContextText            = "当前范围内没有可用于回答的资料。"
	BadCitationText          = "模型返回的引用无法安全解析，本次未发布该回答。"
	MissingAnswerContentText = "模型只返回了引用或符号，没有可用的回答正文，本次未发布该回答。"
	ProviderFailureText      = "本地模型当前不可用，本次回答未完成。"
	InvalidResponseText      = "模型返回了无法安全处理的结果，本次回答未发布。"
)

var (
	ErrAskInProgress        = errors.New("rag: this Ask request is already pending")
	ErrQuestionTooShort     = errors.New("rag: question must contain at least three characters")
	ErrMissingCitation      = errors.New("rag: answer contains no citation")
	ErrMalformedCitation    = errors.New("rag: answer contains a malformed citation")
	ErrForeignCitation      = errors.New("rag: answer cites a source not supplied to the model")
	ErrMissingAnswerContent = errors.New("rag: answer contains no substantive text outside citations")
)

const maxIdempotencyKeyBytes = 256

type generatorFunc func(context.Context, store.OllamaConfig, string) (string, error)

// Service deliberately owns only the concrete Ollama path. generator is an
// unexported test seam, not a provider registry or production abstraction.
type Service struct {
	database *store.Store
	ids      platform.RandomIDGenerator
	generate generatorFunc
}

func New(database *store.Store) (*Service, error) {
	if database == nil {
		return nil, errors.New("rag: nil database")
	}
	return &Service{database: database, generate: generateWithOllama}, nil
}

func (s *Service) CreateConversation(ctx context.Context, title string) (store.Conversation, error) {
	if ctx == nil {
		return store.Conversation{}, errors.New("rag: nil context")
	}
	id, err := s.ids.New(ctx)
	if err != nil {
		return store.Conversation{}, fmt.Errorf("rag: generate conversation identifier: %w", err)
	}
	return s.database.CreateConversation(ctx, id.String(), title)
}

func (s *Service) CreateConversationIdempotent(ctx context.Context, key, title string) (store.Conversation, bool, error) {
	if ctx == nil {
		return store.Conversation{}, false, errors.New("rag: nil context")
	}
	if !validIdempotencyKey(key) {
		return store.Conversation{}, false, errors.New("rag: invalid conversation idempotency key")
	}
	digest := sha256.Sum256([]byte("mindweaver.conversation.v1\x00" + key))
	id := "conversation-" + hex.EncodeToString(digest[:])
	return s.database.CreateConversationIdempotent(ctx, id, title)
}

func (s *Service) GetConversation(ctx context.Context, id string) (store.Conversation, error) {
	return s.database.GetConversation(ctx, id)
}

func (s *Service) ListConversations(ctx context.Context, after *store.HistoryCursor, limit int) (store.ConversationPage, error) {
	return s.database.ListConversations(ctx, after, limit)
}

func (s *Service) ListConversationMessages(ctx context.Context, conversationID string, after *store.HistoryCursor, limit int) (store.ConversationMessagePage, error) {
	return s.database.ListConversationMessages(ctx, conversationID, after, limit)
}

func (s *Service) GetAnswer(ctx context.Context, id string) (store.Answer, error) {
	return s.database.GetAnswer(ctx, id)
}

func (s *Service) DeleteConversation(ctx context.Context, id string, expectedRevision int64) (bool, error) {
	return s.database.DeleteConversation(ctx, id, expectedRevision)
}

// ReconcilePendingAnswersOnStartup runs only after taking the Vault lock and
// before opening the ordinary write surface. It never replays provider I/O.
func (s *Service) ReconcilePendingAnswersOnStartup(ctx context.Context) (int64, error) {
	return s.database.ReconcileAllPendingAnswers(ctx)
}

// ReconcileExpiredPendingAnswers is safe for periodic same-process use: it
// touches only a bounded page whose persisted provider deadline has elapsed.
func (s *Service) ReconcileExpiredPendingAnswers(ctx context.Context, limit int) (int64, error) {
	return s.database.ReconcileExpiredPendingAnswers(ctx, limit)
}

type AskRequest struct {
	ConversationID    string
	ExpectedRevision  int64
	IdempotencyKey    string
	Question          string
	ScopeCollectionID *string
}

// Ask first reserves a durable pending message and provider configuration,
// then passes the complete input unchanged to the shared scoped literal-phrase
// FTS path, freezes final sources, calls concrete Ollama outside a transaction,
// and atomically publishes a structurally cited result. It does not implement
// natural-question query understanding, rewriting, or expansion.
func (s *Service) Ask(ctx context.Context, request AskRequest) (store.Answer, error) {
	if ctx == nil {
		return store.Answer{}, errors.New("rag: nil context")
	}
	if err := validateQuestion(request.Question); err != nil {
		return store.Answer{}, err
	}
	requestHash, err := askRequestHash(request)
	if err != nil {
		return store.Answer{}, err
	}
	return s.reserveAndComplete(ctx, request, requestHash, nil)
}

func replayAnswerResult(answer store.Answer) (store.Answer, error) {
	if answer.Status == store.MessagePending {
		return answer, ErrAskInProgress
	}
	return answer, nil
}

// reserveAndComplete is the shared write boundary for direct and planned
// requests. Only the caller that created the reservation may invoke a model.
func (s *Service) reserveAndComplete(ctx context.Context, request AskRequest, requestHash string, retrieval *store.AnswerRetrieval) (store.Answer, error) {
	userID, err := s.newID(ctx)
	if err != nil {
		return store.Answer{}, err
	}
	answerID, err := s.newID(ctx)
	if err != nil {
		return store.Answer{}, err
	}
	started, err := s.database.BeginAsk(ctx, store.BeginAskParams{
		ConversationID: request.ConversationID, ExpectedRevision: request.ExpectedRevision,
		IdempotencyKey: request.IdempotencyKey, RequestHash: requestHash,
		UserMessageID: userID, AnswerMessageID: answerID, Question: request.Question,
		ScopeCollectionID: cloneString(request.ScopeCollectionID), Retrieval: retrieval,
	})
	if err != nil {
		return store.Answer{}, err
	}
	if !started.Created {
		answer, err := s.database.GetAnswer(ctx, started.AnswerMessageID)
		if err != nil {
			return store.Answer{}, err
		}
		return replayAnswerResult(answer)
	}
	searchQuery := request.Question
	if retrieval != nil {
		searchQuery = retrieval.SearchQuery
	}
	return s.completeReservedAsk(ctx, request, started, searchQuery, retrieval != nil)
}

// completeReservedAsk is shared after durable acceptance. Retrieval receives a
// search phrase, while prompt construction always receives the original question.
func (s *Service) completeReservedAsk(ctx context.Context, request AskRequest, started store.AskStart, searchQuery string, naturalQuestion bool) (store.Answer, error) {
	answerID := started.AnswerMessageID
	searchRequest := request
	searchRequest.Question = searchQuery
	hits, err := s.search(ctx, searchRequest)
	if err != nil {
		return s.failAndRead(ctx, answerID, InvalidResponseText, "RETRIEVAL_FAILED", "RETRIEVAL_FAILED", err)
	}
	finalHits := boundedFinalHits(hits)
	if len(finalHits) == 0 {
		return s.refuseAndRead(ctx, answerID, NoContextText, "NO_CONTEXT", nil)
	}
	sources, err := s.database.BindAnswerSources(ctx, answerID, finalHits)
	if err != nil {
		code := "SOURCE_BIND_FAILED"
		text := InvalidResponseText
		if errors.Is(err, store.ErrAnswerSourceChanged) {
			code = "SOURCE_CHANGED"
			text = store.SourceChangedText
		}
		return s.failAndRead(ctx, answerID, text, code, code, err)
	}
	prompt, err := buildSourcePrompt(request.Question, finalHits, sources, naturalQuestion)
	if err != nil {
		return s.refuseAndRead(ctx, answerID, NoContextText, "CONTEXT_LIMIT", err)
	}
	if err := validateProductOllamaTimeout(started.ProviderConfig.Timeout); err != nil {
		return s.failAndRead(ctx, answerID, ProviderFailureText,
			"MODEL_CONFIG_INVALID", "MODEL_CONFIG_INVALID", err)
	}
	if _, err := s.database.ArmAnswerInvocation(ctx, answerID); err != nil {
		return s.failAndRead(ctx, answerID, InvalidResponseText,
			"INVOCATION_NOT_STARTED", "INVOCATION_NOT_STARTED", err)
	}
	modelAnswer, err := s.generate(ctx, started.ProviderConfig, prompt)
	if err != nil {
		limitation, code, text := classifyProviderFailure(err)
		return s.failAndRead(ctx, answerID, text, limitation, code, err)
	}
	modelAnswer = strings.TrimSpace(modelAnswer)
	positions, citationErr := parseCitations(modelAnswer, len(sources))
	if citationErr != nil {
		code := "MALFORMED_CITATION"
		text := BadCitationText
		switch {
		case errors.Is(citationErr, ErrMissingCitation):
			code = "MISSING_CITATION"
		case errors.Is(citationErr, ErrForeignCitation):
			code = "FOREIGN_CITATION"
		case errors.Is(citationErr, ErrMissingAnswerContent):
			code, text = "MISSING_ANSWER_CONTENT", MissingAnswerContentText
		}
		return s.refuseAndRead(ctx, answerID, text, code, citationErr)
	}
	if err := s.database.CompleteAnswer(ctx, answerID, modelAnswer, positions); err != nil {
		if errors.Is(err, store.ErrAnswerSourceChanged) {
			readContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalPersistenceTimeout)
			defer cancel()
			answer, readErr := s.database.GetAnswer(readContext, answerID)
			return answer, errors.Join(err, readErr)
		}
		return s.failAndRead(ctx, answerID, store.OutcomeUncertainText,
			"OUTCOME_UNCERTAIN", "OUTCOME_UNCERTAIN", err)
	}
	readContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalPersistenceTimeout)
	defer cancel()
	return s.database.GetAnswer(readContext, answerID)
}

func (s *Service) search(ctx context.Context, request AskRequest) ([]store.ChunkHit, error) {
	if request.ScopeCollectionID == nil {
		return s.database.Search(ctx, request.Question, searchLimit)
	}
	return s.database.SearchCollection(ctx, *request.ScopeCollectionID, request.Question, searchLimit)
}

func (s *Service) failAndRead(ctx context.Context, answerID, text, limitation, code string, cause error) (store.Answer, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalPersistenceTimeout)
	defer cancel()
	failErr := s.database.FailAnswer(cleanup, answerID, text, limitation, code)
	answer, readErr := s.database.GetAnswer(cleanup, answerID)
	return answer, errors.Join(cause, failErr, readErr)
}

func (s *Service) refuseAndRead(ctx context.Context, answerID, text, limitation string, cause error) (store.Answer, error) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), terminalPersistenceTimeout)
	defer cancel()
	refuseErr := s.database.RefuseAnswer(cleanup, answerID, text, limitation)
	answer, readErr := s.database.GetAnswer(cleanup, answerID)
	return answer, errors.Join(cause, refuseErr, readErr)
}

func (s *Service) newID(ctx context.Context) (string, error) {
	id, err := s.ids.New(ctx)
	if err != nil {
		return "", fmt.Errorf("rag: generate identifier: %w", err)
	}
	return id.String(), nil
}

func validateQuestion(value string) error {
	if !utf8.ValidString(value) || len(value) == 0 || len(value) > MaxQuestionBytes || strings.TrimSpace(value) != value {
		return fmt.Errorf("rag: question must contain 1 to %d non-padded UTF-8 bytes", MaxQuestionBytes)
	}
	for _, character := range value {
		if character == 0 || (unicode.IsControl(character) && character != '\t' && character != '\n') {
			return errors.New("rag: question contains a control character")
		}
	}
	if utf8.RuneCountInString(value) < 3 {
		return ErrQuestionTooShort
	}
	return nil
}

func validIdempotencyKey(value string) bool {
	if value == "" || len(value) > maxIdempotencyKeyBytes || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}

func askRequestHash(request AskRequest) (string, error) {
	canonical := struct {
		Version           int     `json:"version"`
		ConversationID    string  `json:"conversation_id"`
		ExpectedRevision  string  `json:"expected_revision"`
		Question          string  `json:"question"`
		ScopeCollectionID *string `json:"scope_collection_id"`
	}{
		Version: 1, ConversationID: request.ConversationID,
		ExpectedRevision: strconv.FormatInt(request.ExpectedRevision, 10),
		Question:         request.Question, ScopeCollectionID: cloneString(request.ScopeCollectionID),
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("rag: encode request identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
