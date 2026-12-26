# MindWeaver developer guide

This directory is the complete Go module. Run the commands below from here or use the forwarding Makefile at the repository root. The [MCP guide](MCP.md) covers client registration, examples, limits and privacy. The [HTTP reference](openapi/v1/README.md) describes the local workspace contract.

## Build and run

Use an Apple silicon Mac and Go 1.27.0. The module declares Go 1.26. Use Node.js 20 or newer for client tests, and Codex CLI with app-server support for the optional MCP smoke test. The application has no Node runtime dependency. The first build downloads modules and verifies their checksums.

```sh
make run
```

This builds the two commands under `.build/` and serves the local project with `-no-browser -context-dir "$PWD/contexts"` from the module directory. The root Makefile forwards to this directory too. Use `make build` to compile without starting a server.

Open the one-use URL from the terminal. The bootstrap credential is exchanged for an in-memory session. Press Ctrl+C to shut down. A missing or incompatible PDF helper disables only text-PDF import. The main program runs without any model service.

## Where to change behavior

| Area | Start here | Important boundary |
| --- | --- | --- |
| Commands and startup | `cmd/mindweaver`, `internal/app/app.go` | `serve` owns the Vault. The stdio MCP process opens only its configured context directory. |
| Project memory | `internal/contexts`, `internal/store/sqlite/contexts.go` | HTTP and MCP share one service. Every update checks the last observed revision or turn. |
| Codex handoffs | `internal/app/codex*.go`, `internal/handoff`, `internal/store/sqlite/codex.go` | Project hooks receive bounded JSON. The handoff service selects a task and extracts short checkpoints. SQLite consumes the pending turn and advances its revision in one transaction. |
| Client adapters | `internal/app/api.go`, `api_contexts.go`, `mcp.go`, `mcp_tools.go` | Keep the route and tool catalogs explicit. HTTP requests use loopback session and CSRF checks. |
| Embedded workspace | `internal/webui/static`, `internal/webui/webui.go` | Go serves one hashed script and one stylesheet. The browser never receives a filesystem directory. |
| Document ingestion | `internal/workbench`, `internal/ingest`, `internal/blob`, `internal/app/worker.go` | Persist the job before work starts. Only an activated revision can be searched. |
| PDF parsing | `cmd/mindweaver-pdf`, `internal/pdfextract` | A versioned process probe keeps the parser out of the main executable. |
| Search and Ask | `internal/assistant`, `internal/rag`, `internal/store/sqlite/search.go` | The planner proposes one continuous source phrase. Retrieval is scoped. Answers bind immutable source snapshots before model invocation. |
| Lifecycle and recovery | `internal/lifecycle`, `internal/backup`, `internal/vault` | Purging, crash recovery and publishing backups have separate ownership checks. |
| API and build evidence | `openapi/v1`, `qualification`, `tests/browser` | Keep contracts, module inventory, artifact checks and executable behavior in sync. |

## How the pieces fit together

`internal/app/app.go` wires the process. Its startup helpers own the order of recovery, service construction and HTTP registration. When a step fails, `abortStartup` releases the resources already acquired. Once the listener and workers are live, `Shutdown` stops admission and waits for in-flight work before closing storage.

`internal/app/api.go` is the route catalog. Each `api_*.go` handler group translates wire data to a service call. Keep request validation in `api_request.go` and error mapping in `api_response.go`. Add a rule shared by HTTP and MCP to `internal/contexts`. `recall.go` owns ranking and character budgets, while `chat.go` handles model calls. SQLite keeps the authoritative revision and session checks.

The browser starts at `internal/webui/static/app.js`. Each sibling script declares a factory or navigation function. Keep mutable state inside its panel and pass cross-panel actions explicitly. Go bundles the scripts into a single hashed resource. Node tests load the same factories and inject controlled network, DOM and clock implementations. Run them alone with `node --test internal/webui/*.test.cjs` in a POSIX shell.

## Data invariants

- The configuration path anchors relative Vault paths. The first `serve` creates missing configuration. A single process owns a Vault. Multiple MCP processes and the workspace can share a separate project database through WAL. A memory revision guards against stale writes. Updating a note replaces its earlier text.
- Project recall ranks pinned notes, literal phrases, words and adjacent Han characters. It keeps complete notes and dialogue pairs within a character budget. A search result copied to memory survives removal of the original source.
- Document search uses FTS5 for one continuous phrase of at least three Unicode code points and at most 1,024 UTF-8 bytes. Ask requires a hit before generation. Natural-question plans require confirmation and expire after five minutes or a restart. A durable accepted request can be replayed independently of that plan.
- Repeated requests must preserve their original identity and scope. A pending model call interrupted by a restart is reconciled without replaying the model. Invalid, missing or citation-only results are withheld. A citation records the linked passage, without guaranteeing factual correctness.
- Both stores and backups are plaintext. Stop every process using the project before copying the entire context directory. Vault backups exclude project notes and dialogue. Never copy only the main SQLite file during writes.

### Local model configuration

Configure Ollama in the workspace for Ask and project chat. For a separate local OpenAI-compatible planner, create a private `assistant.json` next to its prompt file and pass `-assistant-config ./assistant.json`.

```json
{
  "endpoint": "http://127.0.0.1:8000",
  "model": "my-search-model",
  "timeoutMs": 60000,
  "promptFile": "search-prompt.txt"
}
```

The prompt is a UTF-8 prefix for the three-field collection search plan. The program reads the file once at startup. Without this configuration the planner falls back to saved Ollama settings. Endpoints must use a literal HTTP loopback IP address and explicit port. The MCP process has independent optional Ollama settings.

## macOS development package

Run `make package-mac` to create `dist/MindWeaver-macOS-arm64.zip`. The build uses a fresh directory so live data, local configuration and stale binaries cannot enter the archive. It checks the architecture, Go linker signatures and PDF probe. This is a development build without Developer ID signing or notarization.

After extraction, double-click `MindWeaver.command` to run in Terminal. Its data lives in `~/Library/Application Support/MindWeaver`, independently of the app folder. For an existing source checkout use `make run` or provide the original absolute `-config` and `-context-dir` paths to `mindweaver serve -no-browser`.

On macOS the workspace reports `backupAvailable: false`. Stop the service and all MCP clients before copying complete data directories. The Windows-specific backup and restore code remains in the repository.

## Verification

| Command | What it checks |
| --- | --- |
| `make test-fast` | Commands, application packages, platform code, OpenAPI and embedded client tests when Node is present |
| `make test` | Uncached full suite with native fuzz targets, Mach-O build checks and dependency inventory |
| `make test-mac-package` | Build and unpack the ZIP, check file names and digests, then start and cleanly stop twice under a disposable home |
| `make test-codex` | Two temporary Codex threads explicitly call MCP tools. No model call is made. Set `MW_CODEX` for a custom executable. |
| `make test-handoff` | Six ephemeral Codex sessions use a loopback Responses fixture. The test checks installed commands before each turn, interrupts one test child and verifies recovery in a fresh session. Requires a Codex CLI with project hooks. |
| `make verify` | Toolchain, formatting, module verification, full tests, vet and both binaries |
| `make verify-standalone` | Repeat verification on the exact tracked files extracted by Git from a clean commit |

Use `make GO=/absolute/path/to/go test-fast` for a non-default Go binary. Direct Go test invocations with `-trimpath` should set `MW_GO` to that absolute path. On macOS resolve a symlinked temporary directory first, for example with `export TMPDIR=/private/tmp`. Tests start local loopback servers and disposable child processes.

### When a source manifest changes

A change to compiled code or an embedded asset changes the command source hash, even for a file move. If the change is intentional, run `make refresh-fixtures` with Go 1.27.0 and review `git diff`. The first step builds both darwin/arm64 commands, inspects their packages, build metadata and symbols, and updates the command hashes and `qualification/internal/buildpins/pins.go`. The second refreshes only the build identities in the test inventory and derives its four documents. Review dependency changes, route changes and release decisions separately.

Run `make verify` afterward. It compares two builds from empty caches and checks the committed results. Normal tests never regenerate fixtures. A test-only Go library validates the SBOM against the pinned SPDX 2.3 schema offline. The committed inventory and notices are development fixtures. They do not attest to a release.

GitHub Actions checks the module policy in the repository, verifies a tracked-only export and starts the extracted Mac package. The root workflow enters `v2/`. The nested workflow supports a standalone checkout of the module. Both run only on Apple silicon.

### Checking recovery after a crash

The normal suite interrupts a blocked model call and a queued import, then checks the reopened databases. It also replays eight interrupted HTTP writes. The macOS PDF helper watches a private stdin pipe owned by the workspace. An unexpected workspace exit closes that pipe so a blocked helper can exit too. Standalone PDF invocations keep their usual stdin.

For the full 1,024-write campaign and the ten-run report, use the module directory and a clean commit. Both commands operate on disposable data. The report records the exact commit, executable hashes, state counts and hashed identifiers. Keep the existing report until the new one has been reviewed.

```sh
export MW_GO="$(command -v go)" TMPDIR=/private/tmp CGO_ENABLED=0
MW_REL001_HTTP_KILL_CAMPAIGN=RUN_1024_V2 go test -count=1 -timeout=45m \
  -run '^TestREL001DeterministicHTTPKillReplay$' ./qualification/runtime
report_dir="$(mktemp -d)"
MW_RUNTIME_QUALIFICATION_COUNT=10 MW_RUNTIME_QUALIFICATION_REPORT="$report_dir/evidence-v1.json" \
  go test -count=1 -run '^TestRuntimeInterruptionQualification$' ./qualification/runtime
```
