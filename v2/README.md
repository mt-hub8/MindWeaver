# MindWeaver developer guide

This directory is the complete Go module. Run the commands below from here or use the forwarding Makefile at the repository root. The [MCP guide](MCP.md) covers client registration, examples, limits and privacy. The [HTTP reference](openapi/v1/README.md) describes the local workspace contract.

## Build and run

Use Go 1.27.0. The module declares Go 1.26. Use Node.js 20 or newer for client tests, and Codex CLI with app-server support for the optional MCP smoke test. The application has no Node runtime dependency. The first build downloads modules and verifies their checksums.

```sh
make build
./.build/mindweaver serve -context-dir "$PWD/contexts" -no-browser
```

On Windows with PowerShell, run these commands instead.

```powershell
go mod download
go mod verify
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver.exe ./cmd/mindweaver
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver-pdf.exe ./cmd/mindweaver-pdf
.\.build\mindweaver.exe serve -no-browser -context-dir "$PWD\contexts"
```

Open the one-use URL from the terminal. The bootstrap credential is exchanged for an in-memory session. Press Ctrl+C to shut down. A missing or incompatible PDF helper disables only text-PDF import. The main program runs without any model service.

## Where to change behavior

| Area | Start here | Important boundary |
| --- | --- | --- |
| Commands and startup | `cmd/mindweaver`, `internal/app/app.go` | `serve` owns the Vault. The stdio MCP process opens only its configured context directory. |
| Project memory | `internal/contexts`, `internal/store/sqlite/contexts.go` | HTTP and MCP share one service. Every update checks the last observed revision or turn. |
| Client adapters | `internal/app/api.go`, `api_contexts.go`, `mcp.go`, `mcp_tools.go` | Keep the route and tool catalogs explicit. HTTP requests use loopback session and CSRF checks. |
| Embedded workspace | `internal/webui/static`, `internal/webui/webui.go` | Go serves one hashed script and one stylesheet. The browser never receives a filesystem directory. |
| Document ingestion | `internal/workbench`, `internal/ingest`, `internal/blob`, `internal/app/worker.go` | Persist the job before work starts. Only an activated revision can be searched. |
| PDF parsing | `cmd/mindweaver-pdf`, `internal/pdfextract` | A versioned process probe keeps the parser out of the main executable. |
| Search and Ask | `internal/assistant`, `internal/rag`, `internal/store/sqlite/search.go` | The planner proposes one continuous source phrase. Retrieval is scoped. Answers bind immutable source snapshots before model invocation. |
| Lifecycle and recovery | `internal/lifecycle`, `internal/backup`, `internal/vault` | Purging, crash recovery and publishing backups have separate ownership checks. |
| API and build evidence | `openapi/v1`, `qualification`, `tests/browser` | Keep contracts, module inventory, artifact checks and executable behavior in sync. |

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

### Vault recovery on Windows

Use a controlled local fixed volume and a new destination. Recovery runs as a standalone command with no active Vault. The UI reads `backupAvailable` from the server. Live backup creation is unavailable on non-Windows builds.

```powershell
.\.build\mindweaver.exe recovery verify -backup C:\absolute\backup
.\.build\mindweaver.exe recovery restore -backup C:\absolute\backup -vault C:\absolute\new-vault
```

## Verification

| Command | What it checks |
| --- | --- |
| `make test-fast` | Commands, application packages, platform code, OpenAPI and embedded client tests when Node is present |
| `make test` | Uncached full suite with native fuzz targets and Windows cross-builds |
| `make test-codex` | Two temporary Codex threads explicitly call MCP tools. No model call is made. Set `MW_CODEX` for a custom executable. |
| `make verify` | Toolchain, formatting, module verification, full tests, vet and both binaries |
| `make verify-standalone` | Repeat verification on the exact tracked files extracted by Git from a clean commit |

Use `make GO=/absolute/path/to/go test-fast` for a non-default Go binary. Direct Go test invocations with `-trimpath` should set `MW_GO` to that absolute path. On macOS resolve a symlinked temporary directory first, for example with `export TMPDIR=/private/tmp`. Tests start local loopback servers and disposable child processes.

Run the Windows amd64 release checks on a Windows host.

```powershell
$go = (Get-Command go).Source
./scripts/ci.ps1 -Go $go
./scripts/verify-standalone.ps1 -Go $go
./scripts/test-browser.ps1 -GoExecutable $go -SelfTest
```

The root GitHub workflow enters `v2/`. The nested workflow is for a standalone checkout of this module. The packaging checks require the pinned Windows toolchain, the Windows filesystem and PowerShell. The browser self-test uses fixtures. A successful development run does not establish real-browser, installer, signing, upgrade or clean-VM qualification. The committed supply-chain documents are test fixtures. Final licensing, release metadata and signed distribution remain separate work.
