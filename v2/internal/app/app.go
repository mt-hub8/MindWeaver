// Package app composes the concrete local MindWeaver runtime. Startup is
// intentionally staged: configuration, Vault ownership, filesystem cleanup,
// schema migration, and durable job recovery all finish before the loopback
// listener accepts ordinary work.
package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/mt-hub8/MindWeaver/v2/internal/assistant"
	"github.com/mt-hub8/MindWeaver/v2/internal/contexts"
	"github.com/mt-hub8/MindWeaver/v2/internal/localhttp"
	"github.com/mt-hub8/MindWeaver/v2/internal/ollama"
	store "github.com/mt-hub8/MindWeaver/v2/internal/store/sqlite"
	"github.com/mt-hub8/MindWeaver/v2/internal/vault"
	"github.com/mt-hub8/MindWeaver/v2/internal/webui"
)

const (
	defaultWorkerInterval          = 150 * time.Millisecond
	defaultWorkerLease             = 5 * time.Minute
	defaultAnswerReconcileInterval = 5 * time.Second
	startupSweepBatch              = 128
	shutdownGrace                  = 8 * time.Second
)

// RouteRegistrar appends exact routes before localhttp seals the router. It is
// the narrow composition point for another accepted vertical slice; runtime
// route mutation and wildcard registration remain impossible.
type RouteRegistrar func(*localhttp.Router) error

// Options contains only process bootstrap controls. FirstRunVaultRoot is used
// solely when ConfigPath does not exist; an existing versioned configuration is
// always authoritative.
type Options struct {
	ConfigPath              string
	ContextDir              string
	AssistantConfigPath     string
	FirstRunVaultRoot       string
	HTTP                    localhttp.Config
	ExtraRoutes             []RouteRegistrar
	WorkerInterval          time.Duration
	AnswerReconcileInterval time.Duration
	PDFHelperPath           string
}

// StartupEvidence records bounded, non-sensitive reconciliation outcomes.
type StartupEvidence struct {
	ConfigCreated            bool  `json:"configCreated"`
	RecoveredJobs            int64 `json:"recoveredJobs"`
	CleanedStagingFiles      int   `json:"cleanedStagingFiles"`
	SweptBlobCandidates      int   `json:"sweptBlobCandidates"`
	ReconciledPendingAnswers int64 `json:"reconciledPendingAnswers"`
}

// App owns every process-lifetime local resource in dependency order.
type App struct {
	vault       *vault.Vault
	contextDB   *store.ContextStore
	database    *store.Store
	server      *localhttp.Server
	worker      *ingestionWorker
	rag         *ragRuntime
	backups     *backupRuntime
	assistant   *assistant.Service
	answerPlans *assistant.Service

	bootstrap localhttp.BootstrapToken
	startup   StartupEvidence

	shutdownOnce  sync.Once
	shutdownDone  chan struct{}
	shutdownErr   error
	shutdownGrace time.Duration
}

// ErrShutdownIncomplete classifies a shutdown which reached its safety
// deadline before every database user had drained.
var ErrShutdownIncomplete = errors.New("app: shutdown incomplete")

// ShutdownIncompleteError is deliberately content-free: component failures
// must not escape through CLI diagnostics. It remains discoverable with
// errors.As, ErrShutdownIncomplete with errors.Is, and is deadline-classified.
type ShutdownIncompleteError struct{}

func (*ShutdownIncompleteError) Error() string { return ErrShutdownIncomplete.Error() }

func (*ShutdownIncompleteError) Is(target error) bool {
	return target == ErrShutdownIncomplete || target == context.DeadlineExceeded
}

// Start opens the complete local runtime. No listener is created until every
// migration and recovery step has returned successfully.
func Start(ctx context.Context, options Options) (*App, error) {
	if ctx == nil {
		return nil, errors.New("app: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var customPlanner *openAIPlanner
	if options.AssistantConfigPath != "" {
		var err error
		customPlanner, err = loadAssistantPlanner(ctx, options.AssistantConfigPath)
		if err != nil {
			return nil, err
		}
	}
	if err := options.applyDefaults(); err != nil {
		return nil, err
	}

	app := &App{shutdownDone: make(chan struct{}), shutdownGrace: shutdownGrace}
	ready := false
	defer func() {
		if !ready {
			app.abortStartup()
		}
	}()

	blobs, err := app.openVault(ctx, options)
	if err != nil {
		return nil, err
	}
	lifecycleService, err := app.reconcile(ctx, blobs, options.AnswerReconcileInterval)
	if err != nil {
		return nil, err
	}
	service, err := openWorkbench(ctx, app.database, blobs, options.PDFHelperPath)
	if err != nil {
		return nil, err
	}
	app.worker = newIngestionWorker(service, app.database, options.WorkerInterval, defaultWorkerLease)
	app.backups, err = openBackups(app.database, blobs, app.vault.Paths().Root)
	if err != nil {
		return nil, err
	}

	router := localhttp.NewRouter()
	if err := webui.Register(router); err != nil {
		return nil, err
	}
	api := &API{
		service:   service,
		lifecycle: lifecycleService,
		worker:    app.worker,
		rag:       app.rag,
		backups:   app.backups,
		startup:   app.startup,
		pdfReady:  service.SupportsPDF(),
	}
	if err := app.bindAssistants(api, customPlanner); err != nil {
		return nil, err
	}
	project, err := store.OpenContextStore(ctx, options.ContextDir)
	if err != nil {
		return nil, fmt.Errorf("app: open project contexts: %w", err)
	}
	app.contextDB = project
	api.project = contexts.Service{DB: project, Origin: "web", Model: func(ctx context.Context) (ollama.Options, error) {
		cfg, err := app.database.GetActiveOllamaConfig(ctx)
		return ollama.Options{BaseURL: cfg.Endpoint, Model: cfg.Model, Timeout: cfg.Timeout}, err
	}}
	if err := api.Register(router); err != nil {
		return nil, err
	}
	if err := app.startHTTP(router, options); err != nil {
		return nil, err
	}
	app.worker.Start()
	app.rag.Start()
	ready = true
	return app, nil
}

// Origin is the exact loopback origin selected for this process.
func (app *App) Origin() string {
	if app == nil || app.server == nil {
		return ""
	}
	return app.server.Origin()
}

// LaunchURL carries the one-use bootstrap token only in a URL fragment, which
// browsers do not send in the HTTP request or Referer.
func (app *App) LaunchURL() string {
	if app == nil || app.server == nil {
		return ""
	}
	return app.server.Origin() + "/#bootstrap=" + app.bootstrap.HeaderValue()
}

// Startup returns a copy of non-sensitive startup evidence.
func (app *App) Startup() StartupEvidence {
	if app == nil {
		return StartupEvidence{}
	}
	return app.startup
}

// Done reports an unexpected or requested HTTP serving stop.
func (app *App) Done() <-chan error {
	if app == nil || app.server == nil {
		closed := make(chan error)
		close(closed)
		return closed
	}
	return app.server.Done()
}

// Shutdown quiesces every admission boundary before draining them under one
// absolute deadline. If any database user remains, lower resources stay open
// for the OS to reclaim; the next startup performs durable reconciliation. A
// caller context bounds only that caller's wait for the app-owned shutdown.
func (app *App) Shutdown(ctx context.Context) error {
	if app == nil {
		return nil
	}
	if ctx == nil {
		return errors.New("app: shutdown context is required")
	}
	app.shutdownOnce.Do(func() { go app.shutdown() })
	select {
	case <-app.shutdownDone:
		return app.shutdownErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (app *App) shutdown() {
	defer close(app.shutdownDone)
	grace := app.shutdownGrace
	if grace <= 0 {
		grace = shutdownGrace
	}
	drainContext, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()

	// Complete every quiesce transition before waiting on any component. This
	// makes the shared deadline a drain bound rather than serial grace periods.
	serverErr := app.server.Quiesce()
	app.backups.Quiesce()
	app.rag.Quiesce()
	app.assistant.Quiesce()
	if app.answerPlans != nil {
		app.answerPlans.Quiesce()
	}
	app.worker.Quiesce()
	// Fenced ingestion is durable and startup recovery is authoritative. Cancel
	// current execution immediately after every admission boundary is quiesced,
	// then use the common deadline to prove it actually stopped.
	app.worker.Stop()

	serverErr = errors.Join(serverErr, app.server.Shutdown(drainContext))
	backupErr := app.backups.Wait(drainContext)
	ragErr := app.rag.Wait(drainContext)
	assistantErr := app.assistant.Wait(drainContext)
	if app.answerPlans != nil {
		assistantErr = errors.Join(assistantErr, app.answerPlans.Wait(drainContext))
	}
	workerErr := app.worker.Wait(drainContext)
	if errors.Join(serverErr, backupErr, ragErr, assistantErr, workerErr) != nil {
		app.shutdownErr = &ShutdownIncompleteError{}
		return
	}

	// backupRuntime.Close contains an unbounded Wait by contract, so it is only
	// legal after the bounded drain above proved the retained operation stopped.
	if err := app.backups.Close(); err != nil {
		app.shutdownErr = err
		return
	}
	if err := errors.Join(app.contextDB.Close(), app.database.Close()); err != nil {
		app.shutdownErr = err
		return
	}
	app.shutdownErr = app.vault.Close()
}
