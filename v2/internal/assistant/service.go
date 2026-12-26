package assistant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

const (
	ResultLimit       = 8
	MaxRequestBytes   = 4096
	planTTL           = 5 * time.Minute
	maxCachedPlans    = 128
	maxOperations     = 2
	maxGenerationTime = 60 * time.Second
)

// Planner implements only plan generation and the version needed to reject
// previews made with a model configuration that has since changed.
type Planner interface {
	Plan(context.Context, string) (GeneratedPlan, error)
	CurrentVersion(context.Context) (int64, error)
}

type GeneratedPlan struct {
	Plan                  Plan
	ProviderConfigVersion int64
	Model                 string
	Provider              string
	PromptVersion         string
	PromptSHA256          string
}

type ScopedSearch interface {
	SearchCollection(context.Context, string, string, int) ([]store.ChunkHit, error)
}

type CollectionReader interface {
	GetCollection(context.Context, string) (store.Collection, error)
}

// Preview binds a validated model decision to application-owned scope and
// limits. Raw user requests are not retained in the plan cache.
type Preview struct {
	PlanID                string    `json:"planId"`
	CollectionID          string    `json:"collectionId"`
	Action                string    `json:"action"`
	SearchQuery           string    `json:"searchQuery"`
	Message               string    `json:"message"`
	ResultLimit           int       `json:"resultLimit"`
	ExpiresAt             time.Time `json:"expiresAt"`
	ProviderConfigVersion int64     `json:"providerConfigVersion"`
	Model                 string    `json:"model"`
	PromptVersion         string    `json:"promptVersion"`
	Provider              string    `json:"provider"`
	PromptSHA256          string    `json:"promptSha256"`
}

// Result contains source chunks from current collection data, not a snapshot
// captured at preview time. HTTP projection and snippet limits belong to app.
type Result struct {
	Preview Preview
	Hits    []store.ChunkHit
}

type Service struct {
	planner     Planner
	search      ScopedSearch
	collections CollectionReader
	shutdown    context.Context
	cancel      context.CancelFunc
	now         func() time.Time

	mu             sync.Mutex
	closed         bool
	active         int
	idle           chan struct{}
	plans          map[string]Preview
	questionMode   bool
	questionHashes map[string][32]byte
}

func New(planner Planner, search ScopedSearch, collections CollectionReader) (*Service, error) {
	if planner == nil || search == nil || collections == nil {
		return nil, errors.New("assistant: nil dependency")
	}
	ctx, cancel := context.WithCancel(context.Background())
	idle := make(chan struct{})
	close(idle)
	return &Service{
		planner: planner, search: search, collections: collections,
		shutdown: ctx, cancel: cancel, now: time.Now, idle: idle,
		plans: make(map[string]Preview),
	}, nil
}

// NewQuestionService keeps question plans in a separate bounded cache. Only
// their question digests are retained until a confirmed Ask is persisted.
func NewQuestionService(planner Planner, search ScopedSearch, collections CollectionReader) (*Service, error) {
	s, err := New(planner, search, collections)
	if err != nil {
		return nil, err
	}
	s.questionMode = true
	s.questionHashes = make(map[string][32]byte)
	return s, nil
}

func (s *Service) Preview(ctx context.Context, collectionID, requestText string) (Preview, error) {
	if len(requestText) > MaxRequestBytes || !utf8.ValidString(requestText) {
		return Preview{}, ErrInvalidRequest
	}
	requestText = strings.TrimSpace(requestText)
	if s.questionMode && (len(requestText) > 1024 || utf8.RuneCountInString(requestText) < 3) {
		return Preview{}, ErrInvalidRequest
	}
	if !validPrintable(collectionID, 255) || requestText == "" {
		return Preview{}, ErrInvalidRequest
	}
	ctx, done, err := s.admit(ctx)
	if err != nil {
		return Preview{}, err
	}
	defer done()
	if err := s.checkCapacity(); err != nil {
		return Preview{}, err
	}
	if _, err := s.collections.GetCollection(ctx, collectionID); err != nil {
		return Preview{}, err
	}
	generationCtx, cancel := context.WithTimeout(ctx, maxGenerationTime)
	generated, err := s.planner.Plan(generationCtx, requestText)
	generationErr := generationCtx.Err()
	cancel()
	if err != nil {
		return Preview{}, err
	}
	if generationErr != nil {
		return Preview{}, generationErr
	}
	identityValid := validGeneratedIdentity(generated)
	if s.questionMode {
		identityValid = validQuestionIdentity(generated)
	}
	if validatePlan(generated.Plan) != nil || generated.ProviderConfigVersion < 1 || !validPrintable(generated.Model, 255) || !identityValid {
		return Preview{}, ErrInvalidPlan
	}
	if s.questionMode && generated.Plan.Action == ActionSearchCollection && !strings.Contains(requestText, generated.Plan.SearchQuery) {
		return Preview{}, ErrInvalidPlan
	}
	version, err := s.planner.CurrentVersion(ctx)
	if err != nil {
		return Preview{}, err
	}
	if version != generated.ProviderConfigVersion {
		return Preview{}, ErrConfigChanged
	}
	var randomID [16]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return Preview{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Preview{}, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	now := s.now()
	s.pruneLocked(now)
	if len(s.plans) >= maxCachedPlans {
		return Preview{}, ErrBusy
	}
	preview := Preview{
		PlanID: hex.EncodeToString(randomID[:]), CollectionID: collectionID,
		Action: generated.Plan.Action, SearchQuery: generated.Plan.SearchQuery, Message: generated.Plan.Message,
		ResultLimit: ResultLimit, ExpiresAt: now.Add(planTTL).UTC(),
		ProviderConfigVersion: generated.ProviderConfigVersion, Model: generated.Model, PromptVersion: generated.PromptVersion,
		Provider: generated.Provider, PromptSHA256: generated.PromptSHA256,
	}
	s.plans[preview.PlanID] = preview
	if s.questionMode {
		s.questionHashes[preview.PlanID] = sha256.Sum256([]byte(requestText))
	}
	return preview, nil
}

func validGeneratedIdentity(generated GeneratedPlan) bool {
	if len(generated.PromptSHA256) != 64 || strings.ToLower(generated.PromptSHA256) != generated.PromptSHA256 {
		return false
	}
	if _, err := hex.DecodeString(generated.PromptSHA256); err != nil {
		return false
	}
	switch generated.Provider {
	case "ollama":
		return generated.PromptVersion == PromptVersion && generated.PromptSHA256 == PromptSHA256()
	case "openai-compatible":
		return generated.PromptVersion == "collection-search-sha256-"+generated.PromptSHA256
	default:
		return false
	}
}

func (s *Service) Execute(ctx context.Context, planID string) (Result, error) {
	ctx, done, err := s.admit(ctx)
	if err != nil {
		return Result{}, err
	}
	defer done()
	preview, err := s.resolve(ctx, planID)
	if err != nil {
		return Result{}, err
	}
	hits, err := s.search.SearchCollection(ctx, preview.CollectionID, preview.SearchQuery, preview.ResultLimit)
	if err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if len(hits) > ResultLimit {
		hits = hits[:ResultLimit:ResultLimit]
	}
	return Result{Preview: preview, Hits: hits}, nil
}

// ResolveQuestionPlan validates scope and question without performing retrieval.
// Durable Ask replay must be checked before consulting this ephemeral cache.
func (s *Service) ResolveQuestionPlan(ctx context.Context, planID, question string) (Preview, error) {
	if !s.questionMode {
		return Preview{}, ErrPlanNotExecutable
	}
	ctx, done, err := s.admit(ctx)
	if err != nil {
		return Preview{}, err
	}
	defer done()
	preview, err := s.resolve(ctx, planID)
	if err != nil {
		return Preview{}, err
	}
	s.mu.Lock()
	digest, found := s.questionHashes[planID]
	s.mu.Unlock()
	if !found {
		return Preview{}, ErrPlanExpired
	}
	if digest != sha256.Sum256([]byte(question)) {
		return Preview{}, ErrQuestionChanged
	}
	return preview, nil
}

func (s *Service) resolve(ctx context.Context, planID string) (Preview, error) {
	if len(planID) != 32 || strings.ToLower(planID) != planID {
		return Preview{}, ErrPlanExpired
	}
	if _, err := hex.DecodeString(planID); err != nil {
		return Preview{}, ErrPlanExpired
	}
	s.mu.Lock()
	s.pruneLocked(s.now())
	preview, found := s.plans[planID]
	s.mu.Unlock()
	if !found {
		return Preview{}, ErrPlanExpired
	}
	if preview.Action != ActionSearchCollection {
		return Preview{}, ErrPlanNotExecutable
	}
	version, err := s.planner.CurrentVersion(ctx)
	if err != nil {
		return Preview{}, err
	}
	if version != preview.ProviderConfigVersion {
		return Preview{}, ErrConfigChanged
	}
	if _, err := s.collections.GetCollection(ctx, preview.CollectionID); err != nil {
		return Preview{}, err
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	if !s.now().Before(preview.ExpiresAt) {
		return Preview{}, ErrPlanExpired
	}
	return preview, nil
}

func (s *Service) checkCapacity() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(s.now())
	if len(s.plans) >= maxCachedPlans {
		return ErrBusy
	}
	return nil
}

func (s *Service) pruneLocked(now time.Time) {
	for id, plan := range s.plans {
		if !now.Before(plan.ExpiresAt) {
			delete(s.plans, id)
			delete(s.questionHashes, id)
		}
	}
}

func (s *Service) admit(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, errors.New("assistant: nil context")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if s.active >= maxOperations {
		return nil, nil, ErrBusy
	}
	if s.active == 0 {
		s.idle = make(chan struct{})
	}
	s.active++
	operationCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.shutdown, cancel)
	return operationCtx, func() {
		stop()
		cancel()
		s.mu.Lock()
		s.active--
		if s.active == 0 {
			close(s.idle)
		}
		s.mu.Unlock()
	}, nil
}

// Quiesce closes admission and cancels active model and database operations.
// Wait must complete before the application's shared stores are closed.
func (s *Service) Quiesce() {
	s.mu.Lock()
	s.closed = true
	clear(s.plans)
	s.mu.Unlock()
	s.cancel()
}

func (s *Service) Wait(ctx context.Context) error {
	if ctx == nil {
		return errors.New("assistant: nil drain context")
	}
	s.mu.Lock()
	idle := s.idle
	s.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
