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

	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

var ErrInvalidAnswerPlan = errors.New("rag: invalid resolved answer plan")

type PlannedAskRequest struct {
	ConversationID   string
	ExpectedRevision int64
	IdempotencyKey   string
	PlanID           string
	Question         string
}

// ResolvedAnswerPlan contains application-owned scope and immutable provenance.
// A resolver verifies expiry, configuration, action, and question binding; it
// does not perform retrieval or provider generation.
type ResolvedAnswerPlan struct {
	ScopeCollectionID string
	Retrieval         store.AnswerRetrieval
}

type AnswerPlanResolver interface {
	ResolveAnswerPlan(ctx context.Context, planID, normalizedQuestion string) (ResolvedAnswerPlan, error)
}

// NormalizePlannedQuestion is shared by preview and confirmation. The original
// keyword Ask deliberately retains its existing non-padded input contract.
func NormalizePlannedQuestion(question string) (string, error) {
	question = strings.TrimSpace(question)
	if err := validateQuestion(question); err != nil {
		return "", err
	}
	return question, nil
}

// AskFromPlan checks durable replay before resolving a temporary plan. Once a
// request is accepted, plan expiry, cache eviction, and restart never trigger
// a second retrieval or model invocation for the same request identity.
func (s *Service) AskFromPlan(ctx context.Context, request PlannedAskRequest, resolver AnswerPlanResolver) (store.Answer, error) {
	if ctx == nil {
		return store.Answer{}, errors.New("rag: nil context")
	}
	question, err := NormalizePlannedQuestion(request.Question)
	if err != nil {
		return store.Answer{}, err
	}
	request.Question = question
	if !validIdempotencyKey(request.IdempotencyKey) || request.ExpectedRevision < 0 ||
		len(request.PlanID) != 32 || !isLowerHex(request.PlanID) {
		return store.Answer{}, errors.New("rag: invalid planned Ask request identity")
	}
	requestHash, err := plannedAskRequestHash(request)
	if err != nil {
		return store.Answer{}, err
	}
	if answer, found, err := s.lookupPlannedReplay(ctx, request, requestHash); found || err != nil {
		return answer, err
	}
	if resolver == nil {
		return store.Answer{}, ErrInvalidAnswerPlan
	}
	plan, resolveErr := resolver.ResolveAnswerPlan(ctx, request.PlanID, question)
	if resolveErr != nil {
		// Another concurrent confirmation may have committed while this resolver
		// observed expiry. Its durable outcome takes precedence over cache state.
		if answer, found, err := s.lookupPlannedReplay(ctx, request, requestHash); found || err != nil {
			return answer, err
		}
		return store.Answer{}, resolveErr
	}
	if plan.Retrieval.PlanID != request.PlanID || plan.ScopeCollectionID == "" ||
		validateQuestion(plan.Retrieval.SearchQuery) != nil {
		return store.Answer{}, ErrInvalidAnswerPlan
	}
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
		UserMessageID: userID, AnswerMessageID: answerID, Question: question,
		ScopeCollectionID: &plan.ScopeCollectionID, Retrieval: &plan.Retrieval,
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
	return s.completeReservedAsk(ctx, AskRequest{
		ConversationID: request.ConversationID, Question: question,
		ScopeCollectionID: &plan.ScopeCollectionID,
	}, started, plan.Retrieval.SearchQuery, true)
}

func (s *Service) lookupPlannedReplay(ctx context.Context, request PlannedAskRequest, requestHash string) (store.Answer, bool, error) {
	answer, found, err := s.database.LookupAskReplay(ctx, request.ConversationID, request.IdempotencyKey, requestHash)
	if err != nil || !found {
		return answer, found, err
	}
	answer, err = replayAnswerResult(answer)
	return answer, true, err
}

func replayAnswerResult(answer store.Answer) (store.Answer, error) {
	if answer.Status == store.MessagePending {
		return answer, ErrAskInProgress
	}
	return answer, nil
}

func plannedAskRequestHash(request PlannedAskRequest) (string, error) {
	canonical := struct {
		Kind             string `json:"kind"`
		Version          int    `json:"version"`
		ConversationID   string `json:"conversation_id"`
		ExpectedRevision string `json:"expected_revision"`
		PlanID           string `json:"plan_id"`
		Question         string `json:"question"`
	}{
		Kind: "mindweaver.planned-answer", Version: 1,
		ConversationID:   request.ConversationID,
		ExpectedRevision: strconv.FormatInt(request.ExpectedRevision, 10),
		PlanID:           request.PlanID, Question: request.Question,
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("rag: encode planned request identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func isLowerHex(value string) bool {
	for _, character := range value {
		if !(character >= '0' && character <= '9') && !(character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}
