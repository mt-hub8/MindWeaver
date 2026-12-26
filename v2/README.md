# MindWeaver · Local context management

`v2/` provides a local project context service for coding agents and a
single-user Chinese web workspace. See the [Codex and MCP guide](MCP.md)
for project setup, examples, privacy boundaries and the client smoke test.

```sh
go build -mod=readonly -trimpath -buildvcs=false -o .build/mindweaver ./cmd/mindweaver
./.build/mindweaver serve -context-dir "$PWD/contexts" -no-browser
```

For the MCP client, use the absolute binary path with the arguments
`mcp -context-dir /absolute/path/to/contexts`. The client starts its own
stdio subprocess. No browser, model, credentials or HTTP listener are needed.
`-read-only` limits the catalog to four read operations. Add `-model NAME`
to a writable server to enable optional local Ollama chat.

Each context directory contains a separate SQLite database for project notes
and named conversations. The app uses `contexts` beside its config by default.
Use a distinct local directory per project. Keep it out of source control.
The workspace and multiple MCP processes share the database through WAL
and revision-checked writes. The document Vault remains single-owner.
Vault backup and restore do not include project contexts. Both stores are
plaintext. Back up the entire context directory with all clients stopped.

The workspace can save a selected excerpt or an answer as a separate note.
Deleting the original does not remove this copy. Only the project context
database is accessible through these MCP tools. Client-side models may receive
returned data, including when the client uses a cloud model. The server does
not monitor or import external conversations.

The rewrite follows a salvage-first rule: old Java behavior and already-written
Go code are retained only when they prove user value and close a real vertical
workflow. See the repository-level
[Go salvage review](../docs/rewrite/go-salvage-review.md).

## Current state

The `serve` command opens and exclusively locks one Vault, migrates SQLite,
reconciles stale staging files, expired jobs, and pending object cleanup, then
binds an ephemeral `127.0.0.1` port. Its dependency-free embedded Chinese UI
implements the local TXT/Markdown path from a bounded 4 MiB upload through a
durable ingestion job to scoped FTS5 search. Document and collection catalogs
use stable pagination; the current ingestion state survives restart and can be
explicitly retried after failure or cancellation. Real collection membership
and revision-checked trash, restore, and permanent-cleanup workflows are also
reachable from the UI.

The workspace opens on **项目上下文**, with **找原文**, **基于资料回答** and
**资料库** alongside it. **设置** is at the bottom of the sidebar. Collection
creation and membership management live in the Library; other pages use
collections only as human-readable search scopes. Collection, document,
revision, chunk, conversation, message, job, and plan identifiers remain in the
protocol for consistency checks but are never rendered in the ordinary UI.
Safe HTTP status, stable error code, and application request ID are available
only in explicit collapsed error details, while runtime diagnostics render an
allowlist of human-readable status and aggregate counts.

In Ask, citation numbers open the stored source-fragment snapshot for that
answer, including its document title. These snapshots and the conversation
history survive restart; they are not full-document views. Missing or invalid
citations and citation-only answers are not published. Explicitly
length-truncated Ollama responses are also rejected. A valid citation links a
source but does not by itself prove that the answer is correct.

Literal source search is the primary Find workflow and does not require a
model. An optional collapsed **帮我整理搜索词** helper can suggest one exact
source phrase for a selected non-empty collection. The user sees the proposed
phrase and collection name, then explicitly clicks **查找这个词**. Internally,
Go strictly validates and binds the suggestion to its collection and returns at
most eight original source snippets. Suggestions expire after five minutes and
are discarded on restart. Changing the request, selected collection, or model
configuration requires a new suggestion. This helper reuses literal collection
search; it does not generate a final answer or establish retrieval-quality
qualification.
The [HTTP contract](openapi/v1/README.md) documents the exact fields and limits.
Search results include the stored document title and bounded original-text
snippets, without exposing source identifiers. A snippet is not a full-document
reader; truncated content remains explicitly marked.
The planner can use a separately configured local OpenAI-compatible service,
including a running vLLM service, or fall back to the saved Ollama settings.
The UI reads the assistant's own configuration; changing Ask settings does not
disable a separately configured assistant. Configuration availability is shown
separately from connectivity, which is checked by actual generation. The
workbench does not install a model server or train an adapter.

A separately built `mindweaver-pdf` helper enables bounded text-PDF ingestion
only after it passes a versioned process probe. A missing, ordinary, or
incompatible file is reported as unavailable without disabling TXT/Markdown.

This is still a development build, not a qualified release. The implemented
paths above have automated evidence, but they have not passed the complete
release, durability, security, and platform qualification matrix. CORE Search
and keyword-mode Ask accept one literal continuous source phrase of at least
three Unicode code points and at most 1024 UTF-8 bytes. The complete trimmed
Search input, or the complete unpadded keyword-mode Ask input, is searched
unchanged; there is no word segmentation, term OR, synonym expansion, or
semantic search. Two-code-point queries are unsupported. Natural-question Ask
adds an explicit preview step that proposes one continuous source phrase inside
a selected collection; confirmation still uses the same literal retrieval path
and does not add semantic recall or conversational follow-up. Future qualified
natural-language retrieval and its recall/ranking/FDR/capacity budgets are
`RET-003` LATER; every previous candidate has `Selection=NONE`. Startup-only
standalone backup verification and
no-active-Vault restore/reopen have passed the `BKP-001` development
acceptance. Packaged clean-VM backup/restore lifecycle, long-running SQLite
stress, real browser qualification, packaging, and release qualification remain
incomplete. Live no-replace backup creation and startup-only verify/restore are
accepted CORE behavior, but their presence must not be read as an installed,
signed, or otherwise supported release promise.
The runtime API exposes `backupAvailable` from the server's compiled platform
and backup runtime. It is false on non-Windows builds; clients should display
that capability instead of guessing from the browser's operating system. This
flag is not a destination preflight or release-qualification result.
The product intentionally creates a fresh Vault and exposes no Java/MySQL data
import command or compatibility path.

The isolated `spikes/sqlite` module and its `run.ps1` are historical dependency
qualification evidence, not a production storage implementation or a CUT-002
delivery/standalone entry point. They are not invoked by the gates below.

## Run the local workbench

```powershell
$env:MW_GO = 'C:\path\to\go.exe'
& $env:MW_GO run ./cmd/mindweaver version
& $env:MW_GO run ./cmd/mindweaver serve -config mindweaver.v1.json -vault ./vault
```

The first `serve` creates the versioned configuration if it is absent. Open the
one-use loopback URL printed by the process; the bootstrap credential is held
only in the URL fragment and exchanged for an in-memory session. Press
`Ctrl+C` to stop cleanly. Running with no command is equivalent to `serve`.

To use a separate local OpenAI-compatible service for the collection-search
assistant, create an `assistant.json` file:

```json
{
  "endpoint": "http://127.0.0.1:8000",
  "model": "my-search-model",
  "timeoutMs": 60000,
  "promptFile": "search-prompt.txt"
}
```

The model name must match the running service. `promptFile` is a UTF-8 prompt
prefix, resolved relative to the configuration file; it should instruct the
model to produce the three-field search plan. The assistant appends the user's
request as a JSON string. Start with
`go run ./cmd/mindweaver serve -config mindweaver.v1.json -vault ./vault --assistant-config ./assistant.json`.
The dedicated configuration and prompt are read once at startup; restart to
apply changes. Omitting `--assistant-config` uses the saved Ollama fallback.
The original Ask model configuration and its behavior remain separate.

To exercise PDF ingestion from built artifacts, place both binaries together:

```powershell
& $env:MW_GO mod download
& $env:MW_GO mod verify
& $env:MW_GO build -mod=readonly -trimpath -buildvcs=false -o dist\mindweaver.exe ./cmd/mindweaver
& $env:MW_GO build -mod=readonly -trimpath -buildvcs=false -o dist\mindweaver-pdf.exe ./cmd/mindweaver-pdf
```

Relative Vault paths are resolved next to the configuration file so the same
configuration cannot silently select a different Vault when launched from a
shortcut or another working directory.

## Verify

Client asynchronous-state regressions execute the actual embedded JavaScript
with controlled DOM and network responses. `go test ./internal/webui` runs them
when Node is on `PATH` or `MW_NODE` names a Node executable; otherwise that test
explicitly skips. They can also be run from `v2/` with
`node --test internal/webui/collection_state.test.cjs internal/webui/assistant.test.cjs internal/webui/contexts.test.cjs`.
These tests do not substitute for real browser or Windows qualification.

```powershell
./scripts/ci.ps1 -Go C:\path\to\go.exe
./scripts/verify-standalone.ps1 -Go C:\path\to\go.exe
./scripts/test-browser.ps1 -GoExecutable C:\path\to\go.exe -SelfTest
```

```sh
MW_GO=/path/to/go ./scripts/ci.sh
MW_GO=/path/to/go ./scripts/verify-standalone.sh
```

The `.sh` entry points above target Windows Git Bash. They intentionally set
`GOOS=windows` and run the repository's Windows qualification; they are not a
claim that the application or its Windows tests run natively on Linux.

The scripts format-check, test, vet, and build with the exact Go 1.27.0
toolchain while `go.mod` retains its Go 1.26 language/module directive. They
freeze `GOAMD64=v1` with no optional Go experiments and FIPS mode off, run
`go mod download` plus `go mod verify`, and force `-mod=readonly` so gates
cannot rewrite dependency declarations. Module acquisition may use the
network and Go's module cache; `go.sum` binds downloaded content. Build and
temporary caches remain disposable. The browser self-test uses the same
readonly module policy and restores every Go environment variable it changes.

Standalone verification accepts either this `v2/` directory in the monorepo or
the root of an extracted repository. In both layouts it requires a clean
committed tree and builds a tracked-only `git archive` (`HEAD:v2` or `HEAD`),
which contains no `.git` metadata. It compares the archive's exact path set
with the Git tree and fails unless `scripts/ci.sh` and
`scripts/verify-standalone.sh` are the only `100755` entries. The nested
`.github/workflows/ci.yml` becomes active after extraction and pins Go 1.27.0
explicitly. A passing development gate is necessary evidence, not release
qualification.

In the monorepo, root `.github/workflows/go-ci.yml` is the only active
workflow and enters `v2/`; the retired Java/MySQL/Rabbit build is not run.
Both repository layouts pin checkout and Go setup actions to immutable commit
SHAs. GitHub downloads those actions, the pinned Go bootstrap, and missing Go
modules, and caches modules using `go.sum` as the dependency key. This is a
build-time supply-chain boundary, not runtime product traffic. Each workflow
declares its checked-out Git root explicitly; an extracted checkout validates
only its own workflow directory and never inspects a parent.

## Closed local workflow

```text
upload -> immutable blob -> durable ingestion job -> SQLite chunks/FTS5 -> search
                 |-> persistent status -> explicit retry/cancel
document -> collection M:N -> trash/restore -> durable permanent cleanup
```

The automated app and workbench tests prove this result survives process
restart, a second process cannot own the same Vault, and half-built revisions
never become searchable.
