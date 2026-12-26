package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// OllamaConfig is one immutable concrete local-model configuration version.
// There is deliberately no credential field or generic provider registry.
type OllamaConfig struct {
	Version   int64
	Endpoint  string
	Model     string
	Timeout   time.Duration
	Active    bool
	CreatedAt time.Time
}

type SaveOllamaConfigParams struct {
	ExpectedVersion int64
	Endpoint        string
	Model           string
	Timeout         time.Duration
}

// SaveOllamaConfig appends one immutable version and atomically makes it the
// active concrete Ollama selection. ExpectedVersion is zero for first setup.
func (s *Store) SaveOllamaConfig(ctx context.Context, params SaveOllamaConfigParams) (OllamaConfig, error) {
	if err := validateOllamaConfig(params); err != nil {
		return OllamaConfig{}, err
	}
	var result OllamaConfig
	err := s.withTx(ctx, func(tx *sql.Tx) error {
		var activeVersion int64
		err := tx.QueryRowContext(ctx, `
			SELECT config_version FROM ollama_config_versions WHERE is_active = 1
		`).Scan(&activeVersion)
		if errors.Is(err, sql.ErrNoRows) {
			activeVersion = 0
		} else if err != nil {
			return fmt.Errorf("read active Ollama configuration: %w", err)
		}
		if activeVersion != params.ExpectedVersion {
			return ErrProviderConfigRevision
		}

		var nextVersion int64
		if err := tx.QueryRowContext(ctx, `
			SELECT COALESCE(max(config_version), 0) + 1 FROM ollama_config_versions
		`).Scan(&nextVersion); err != nil {
			return fmt.Errorf("allocate Ollama configuration version: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE ollama_config_versions SET is_active = 0 WHERE is_active = 1
		`); err != nil {
			return fmt.Errorf("deactivate Ollama configuration: %w", err)
		}
		now := s.nowMicros()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO ollama_config_versions(
				config_version, endpoint, model, timeout_milliseconds, is_active, created_at
			) VALUES (?, ?, ?, ?, 1, ?)
		`, nextVersion, params.Endpoint, params.Model, params.Timeout.Milliseconds(), now); err != nil {
			return fmt.Errorf("insert Ollama configuration: %w", err)
		}
		result = OllamaConfig{
			Version: nextVersion, Endpoint: params.Endpoint, Model: params.Model,
			Timeout: params.Timeout, Active: true, CreatedAt: time.UnixMicro(now).UTC(),
		}
		return nil
	})
	if err != nil {
		return OllamaConfig{}, err
	}
	return result, nil
}

func (s *Store) GetActiveOllamaConfig(ctx context.Context) (OllamaConfig, error) {
	config, err := scanOllamaConfig(s.db.QueryRowContext(ctx, ollamaConfigSelect+" WHERE is_active = 1"))
	if errors.Is(err, sql.ErrNoRows) {
		return OllamaConfig{}, ErrOllamaNotConfigured
	}
	if err != nil {
		return OllamaConfig{}, fmt.Errorf("sqlite: get active Ollama configuration: %w", err)
	}
	return config, nil
}

func (s *Store) GetOllamaConfig(ctx context.Context, version int64) (OllamaConfig, error) {
	if version < 1 {
		return OllamaConfig{}, errors.New("sqlite: Ollama configuration version must be positive")
	}
	config, err := scanOllamaConfig(s.db.QueryRowContext(ctx, ollamaConfigSelect+" WHERE config_version = ?", version))
	if errors.Is(err, sql.ErrNoRows) {
		return OllamaConfig{}, ErrNotFound
	}
	if err != nil {
		return OllamaConfig{}, fmt.Errorf("sqlite: get Ollama configuration: %w", err)
	}
	return config, nil
}

const ollamaConfigSelect = `
	SELECT config_version, endpoint, model, timeout_milliseconds, is_active, created_at
	FROM ollama_config_versions`

func scanOllamaConfig(row scanner) (OllamaConfig, error) {
	var config OllamaConfig
	var timeoutMillis, createdAt int64
	var active int
	if err := row.Scan(&config.Version, &config.Endpoint, &config.Model, &timeoutMillis, &active, &createdAt); err != nil {
		return OllamaConfig{}, err
	}
	config.Timeout = time.Duration(timeoutMillis) * time.Millisecond
	config.Active = active == 1
	config.CreatedAt = time.UnixMicro(createdAt).UTC()
	return config, nil
}

func validateOllamaConfig(params SaveOllamaConfigParams) error {
	if params.ExpectedVersion < 0 {
		return errors.New("sqlite: expected Ollama configuration version must not be negative")
	}
	if !validOpaqueText(params.Endpoint, maxOllamaEndpointBytes) {
		return fmt.Errorf("sqlite: Ollama endpoint must contain 1 to %d safe UTF-8 bytes", maxOllamaEndpointBytes)
	}
	if !validOpaqueText(params.Model, maxOllamaModelBytes) {
		return fmt.Errorf("sqlite: Ollama model must contain 1 to %d safe UTF-8 bytes", maxOllamaModelBytes)
	}
	if params.Timeout < time.Millisecond || params.Timeout > 10*time.Minute || params.Timeout%time.Millisecond != 0 {
		return errors.New("sqlite: Ollama timeout must be whole milliseconds between 1ms and 10m")
	}
	return nil
}
