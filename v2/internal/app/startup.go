package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/backup"
	"github.com/mt-hub8/MindWeaver/v2/internal/blob"
	"github.com/mt-hub8/MindWeaver/v2/internal/ingest"
	"github.com/mt-hub8/MindWeaver/v2/internal/lifecycle"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	pdfclient "github.com/mt-hub8/MindWeaver/v2/internal/pdfextract/client"
	"github.com/mt-hub8/MindWeaver/v2/internal/rag"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
	"github.com/mt-hub8/MindWeaver/v2/internal/workbench"
	"github.com/mt-hub8/MindWeaver/v2/platform/config"
)

// abortStartup releases only resources acquired before the listener opened.
// Once workers are running, Shutdown must drain them before closing storage.
func (app *App) abortStartup() {
	if app.contextDB != nil {
		_ = app.contextDB.Close()
	}
	if app.assistant != nil {
		app.assistant.Quiesce()
	}
	if app.answerPlans != nil {
		app.answerPlans.Quiesce()
	}
	if app.backups != nil {
		_ = app.backups.Close()
	}
	if app.database != nil {
		_ = app.database.Close()
	}
	if app.vault != nil {
		_ = app.vault.Close()
	}
}

func (options *Options) applyDefaults() error {
	if options.ConfigPath == "" {
		options.ConfigPath = config.DefaultFileName
	}
	if options.FirstRunVaultRoot == "" {
		options.FirstRunVaultRoot = "./vault"
	}
	if options.WorkerInterval == 0 {
		options.WorkerInterval = defaultWorkerInterval
	}
	if options.WorkerInterval < 10*time.Millisecond || options.WorkerInterval > 10*time.Second {
		return errors.New("app: worker interval must be between 10ms and 10s")
	}
	if options.AnswerReconcileInterval == 0 {
		options.AnswerReconcileInterval = defaultAnswerReconcileInterval
	}
	if options.AnswerReconcileInterval < 10*time.Millisecond || options.AnswerReconcileInterval > 10*time.Minute {
		return errors.New("app: answer reconciliation interval must be between 10ms and 10m")
	}
	if options.ContextDir == "" {
		options.ContextDir = filepath.Join(filepath.Dir(options.ConfigPath), "contexts")
	}
	return nil
}

func (app *App) openVault(ctx context.Context, options Options) (*blob.Store, error) {
	created, err := ensureConfig(ctx, options.ConfigPath, options.FirstRunVaultRoot)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(ctx, options.ConfigPath)
	if err != nil {
		return nil, err
	}
	vaultRoot, err := config.ResolveVault(options.ConfigPath, cfg)
	if err != nil {
		return nil, err
	}

	openedVault, err := vault.Open(vaultRoot)
	if err != nil {
		return nil, fmt.Errorf("app: open Vault: %w", err)
	}
	paths := openedVault.Paths()
	app.vault = openedVault
	blobs, err := blob.OpenStore(paths.Blobs)
	if err != nil {
		return nil, fmt.Errorf("app: open blob store: %w", err)
	}
	cleaned, err := blobs.CleanupStaging(ctx, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("app: reconcile blob staging: %w", err)
	}

	database, err := store.Open(ctx, filepath.Join(paths.Data, store.DatabaseFileName), store.Options{})
	if err != nil {
		return nil, fmt.Errorf("app: open database: %w", err)
	}
	app.database = database
	recovered, err := database.RecoverInterruptedAtStartup(ctx, 0)
	if err != nil {
		return nil, fmt.Errorf("app: recover durable jobs: %w", err)
	}
	app.startup.ConfigCreated = created
	app.startup.CleanedStagingFiles = cleaned
	app.startup.RecoveredJobs = recovered
	return blobs, nil
}

func (app *App) reconcile(ctx context.Context, blobs *blob.Store, interval time.Duration) (*lifecycle.Service, error) {
	database := app.database
	lifecycleService, err := lifecycle.New(database, blobs)
	if err != nil {
		return nil, err
	}
	swept, err := sweepLifecycleAtStartup(ctx, lifecycleService)
	if err != nil {
		return nil, fmt.Errorf("app: reconcile pending blob deletion: %w", err)
	}
	ragService, err := rag.New(database)
	if err != nil {
		return nil, err
	}
	reconciledAnswers, err := ragService.ReconcilePendingAnswersOnStartup(ctx)
	if err != nil {
		return nil, fmt.Errorf("app: reconcile pending answers: %w", err)
	}
	ragRuntime, err := newRAGRuntime(ragService, interval)
	if err != nil {
		return nil, err
	}
	app.rag = ragRuntime
	app.startup.SweptBlobCandidates = swept
	app.startup.ReconciledPendingAnswers = reconciledAnswers
	return lifecycleService, nil
}

func openWorkbench(ctx context.Context, database *store.Store, blobs *blob.Store, helper string) (*workbench.Service, error) {
	if helper == "" {
		helper = adjacentPDFHelper()
	}
	if client, err := pdfclient.New(helper, 30*time.Second); err == nil && client.Probe(ctx) == nil {
		return workbench.NewWithPDF(database, blobs, client)
	}
	return workbench.New(database, blobs)
}

func openBackups(database *store.Store, blobs *blob.Store, vaultRoot string) (*backupRuntime, error) {
	backupCoordinator, err := backup.New(database, blobs, vaultRoot)
	if err != nil {
		return nil, fmt.Errorf("app: initialize backup coordinator: %w", err)
	}
	backupRuntime, err := newBackupRuntime(
		coordinatorBackupEngine{backupCoordinator},
		func(source string) (string, error) {
			return backup.PrepareLiveBackupVerifyScratch(vaultRoot, source)
		},
	)
	if err != nil {
		_ = backupCoordinator.Close()
		return nil, err
	}
	return backupRuntime, nil
}

func (app *App) bindAssistants(api *API, customPlanner *openAIPlanner) error {
	database := app.database
	fallbackPlanner := ollamaPlanner{configs: database}
	var planner assistant.Planner = fallbackPlanner
	readAssistantConfig := fallbackPlanner.Configuration
	if customPlanner != nil {
		planner, readAssistantConfig = customPlanner, customPlanner.Configuration
	}
	assistantService, err := assistant.New(planner, api.service, database)
	if err != nil {
		return err
	}
	app.assistant = assistantService
	var questionPlanner assistant.Planner = ollamaPlanner{configs: database, questionMode: true}
	if customPlanner != nil {
		questionPlanner = &openAIPlanner{config: customPlanner.config, prompt: assistant.QuestionPromptPrefix(), identity: assistantConfigView{
			Configured: true, Provider: "openai-compatible", Model: customPlanner.config.Model, ProviderConfigVersion: 1,
			PromptVersion: "question-search-sha256-" + assistant.QuestionPromptSHA256(), PromptSHA256: assistant.QuestionPromptSHA256(),
		}}
	}
	answerPlans, err := assistant.NewQuestionService(questionPlanner, api.service, database)
	if err != nil {
		return err
	}
	app.answerPlans = answerPlans
	api.assistant = assistantService
	api.answerPlans = answerPlans
	api.assistantConfig = readAssistantConfig
	return nil
}

func (app *App) startHTTP(router *localhttp.Router, options Options) error {
	for index, register := range options.ExtraRoutes {
		if register == nil {
			return fmt.Errorf("app: extra route registrar %d is nil", index)
		}
		if err := register(router); err != nil {
			return fmt.Errorf("app: register extra routes %d: %w", index, err)
		}
	}

	httpConfig := options.HTTP
	if httpConfig.MaxBodyBytes == 0 {
		httpConfig.MaxBodyBytes = ingest.MaxTextSourceBytes
	}
	if httpConfig.RequestTimeout == 0 {
		httpConfig.RequestTimeout = 2 * time.Minute
	}
	if httpConfig.RequestTimeout < 2*time.Minute {
		return errors.New("app: HTTP request timeout must be at least 120s for durable Ask convergence")
	}
	if httpConfig.ReadTimeout == 0 {
		httpConfig.ReadTimeout = 2 * time.Minute
	}
	if httpConfig.WriteTimeout == 0 {
		httpConfig.WriteTimeout = 2 * time.Minute
	}
	if httpConfig.WriteTimeout < 2*time.Minute {
		return errors.New("app: HTTP write timeout must be at least 120s for durable Ask convergence")
	}
	server, bootstrap, err := localhttp.Start(router, httpConfig)
	if err != nil {
		return fmt.Errorf("app: start loopback server: %w", err)
	}
	app.server, app.bootstrap = server, bootstrap
	return nil
}

type lifecycleSweeper interface {
	Sweep(context.Context, int) (lifecycle.SweepResult, error)
}

// sweepLifecycleAtStartup drains the durable cleanup queue before any listener
// or ordinary-work worker becomes reachable. A failed or still-pending batch is
// a startup failure: accepting new writes would conceal an incomplete purge.
func sweepLifecycleAtStartup(ctx context.Context, sweeper lifecycleSweeper) (int, error) {
	if ctx == nil {
		return 0, errors.New("app: nil startup sweep context")
	}
	if sweeper == nil {
		return 0, errors.New("app: nil startup lifecycle sweeper")
	}
	total := 0
	for {
		result, err := sweeper.Sweep(ctx, startupSweepBatch)
		total += result.ProcessedCandidates
		if err != nil {
			return total, err
		}
		if len(result.PendingBlobIDs) != 0 {
			return total, errors.New("app: startup lifecycle sweep left pending candidates")
		}
		if result.ProcessedCandidates == 0 {
			return total, nil
		}
	}
}

func adjacentPDFHelper() string {
	executable, err := os.Executable()
	if err != nil {
		return filepath.Join(".", pdfHelperName())
	}
	return filepath.Join(filepath.Dir(executable), pdfHelperName())
}

func pdfHelperName() string {
	if runtime.GOOS == "windows" {
		return "mindweaver-pdf.exe"
	}
	return "mindweaver-pdf"
}

func ensureConfig(ctx context.Context, path, firstVault string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return false, nil
	case !errors.Is(err, os.ErrNotExist):
		return false, fmt.Errorf("app: inspect configuration: %w", err)
	}
	if err := config.WriteNew(ctx, path, config.Default(firstVault)); err != nil {
		// Another simultaneous launcher may have won creation; Load will validate
		// the complete file. Any other failure remains authoritative.
		if _, statErr := os.Lstat(path); statErr != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}
