package rag

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
)

// ConfigureOllama validates the concrete transport policy before appending a
// configuration version. It does not probe the model or persist credentials.
func (s *Service) ConfigureOllama(ctx context.Context, expectedVersion int64, options ollama.Options) (store.OllamaConfig, error) {
	if ctx == nil {
		return store.OllamaConfig{}, errors.New("rag: nil context")
	}
	if err := validateProductOllamaTimeout(options.Timeout); err != nil {
		return store.OllamaConfig{}, err
	}
	client, err := ollama.New(options)
	if err != nil {
		return store.OllamaConfig{}, err
	}
	client.CloseIdleConnections()
	return s.database.SaveOllamaConfig(ctx, store.SaveOllamaConfigParams{
		ExpectedVersion: expectedVersion,
		Endpoint:        options.BaseURL,
		Model:           options.Model,
		Timeout:         normalizedTimeout(options.Timeout),
	})
}

func (s *Service) GetActiveOllamaConfig(ctx context.Context) (store.OllamaConfig, error) {
	if ctx == nil {
		return store.OllamaConfig{}, errors.New("rag: nil context")
	}
	return s.database.GetActiveOllamaConfig(ctx)
}

// ProbeOllama checks one prospective concrete Ollama endpoint without reading
// or changing the active configuration. The Ollama client owns the loopback,
// redirect, timeout, protocol, and response-size policy used by Ask as well.
func (s *Service) ProbeOllama(ctx context.Context, options ollama.Options) ([]string, error) {
	if ctx == nil {
		return nil, errors.New("rag: nil context")
	}
	if err := validateProductOllamaTimeout(options.Timeout); err != nil {
		return nil, err
	}
	client, err := ollama.New(options)
	if err != nil {
		return nil, err
	}
	defer client.CloseIdleConnections()
	return client.Probe(ctx)
}

func generateWithOllama(ctx context.Context, config store.OllamaConfig, prompt string) (string, error) {
	if err := validateProductOllamaTimeout(config.Timeout); err != nil {
		return "", err
	}
	client, err := ollama.New(ollama.Options{
		BaseURL: config.Endpoint, Model: config.Model, Timeout: config.Timeout,
	})
	if err != nil {
		return "", err
	}
	defer client.CloseIdleConnections()
	return client.GenerateGrounded(ctx, prompt)
}

func normalizedTimeout(value time.Duration) time.Duration {
	if value == 0 {
		return MaxOllamaTimeout
	}
	return value
}

func validateProductOllamaTimeout(value time.Duration) error {
	normalized := normalizedTimeout(value)
	if normalized < time.Millisecond || normalized > MaxOllamaTimeout {
		return fmt.Errorf("%w: product timeout must be between 1ms and %s", ollama.ErrInvalidConfig, MaxOllamaTimeout)
	}
	return nil
}

func classifyProviderFailure(err error) (limitation, code, text string) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, ollama.ErrOutcomeUncertain):
		return "OUTCOME_UNCERTAIN", "OUTCOME_UNCERTAIN", store.OutcomeUncertainText
	case errors.Is(err, ollama.ErrProtocol), errors.Is(err, ollama.ErrResponseTooLarge),
		errors.Is(err, ollama.ErrInvalidRequest), errors.Is(err, ollama.ErrRequestTooLarge):
		return "MODEL_RESPONSE_INVALID", "MODEL_RESPONSE_INVALID", InvalidResponseText
	case errors.Is(err, ollama.ErrUnavailable):
		return "MODEL_UNAVAILABLE", "MODEL_UNAVAILABLE", ProviderFailureText
	case errors.Is(err, ollama.ErrInvalidConfig):
		return "MODEL_CONFIG_INVALID", "MODEL_CONFIG_INVALID", ProviderFailureText
	default:
		return "MODEL_UNAVAILABLE", "MODEL_UNAVAILABLE", ProviderFailureText
	}
}
