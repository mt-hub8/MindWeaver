# MindWeaver HTTP and build contracts

This directory contains the versioned, implementation-bound HTTP and
production-surface contracts for the local Go workbench.

`openapi.json` is the canonical OpenAPI 3.1 document. It describes exactly the
46 fixed `/api/v1` operations registered by `internal/app`, plus the four
fixed transport operations implemented by `internal/localhttp` (bootstrap
exchange, CSRF refresh, and GET/HEAD health). Static UI assets are intentionally
outside OpenAPI. There are no path parameters, wildcard routes, SSE endpoints,
accounts, remote authentication, browser restore endpoints, or general
agent or vector protocols.

The nine `/api/v1/contexts` operations address one configured project. The
browser binds a session and CSRF token even for read-only POSTs, keeping
query text and conversation names out of URLs. JSON is limited to 128 KiB
for these routes. Lists use descending keyset pagination, with `next: 0`
at the end. An optional `kind` on `POST /api/v1/contexts/list` filters entries
before pagination. Use `handoff` to see both active and finished tasks.
A history page presents its turn pairs in chronological order.
Use `expectedRevision` for named notes and `expectedTurn` for conversation
writes. Zero creates a new note or starts a session. Read the current state
after any conflict or uncertain write before attempting another mutation.
Chat reads the web application's active local Ollama configuration and
rechecks the session head before committing a complete question and answer.
The separate [stdio MCP interface](../../MCP.md) shares this service but
never exposes the Vault or an HTTP listener. Its project database has its
own application ID and schema version, separate from the Vault migrations
and table inventory described below.

Search and `/api/v1/ask` use literal retrieval. Search trims its input and
keyword Ask requires unpadded input. Both then bind the complete value unchanged as
one FTS5 trigram continuous phrase. Inputs contain at least three Unicode code
points and at most 1024 UTF-8 bytes. Two-code-point queries, word segmentation,
term OR, query rewriting, synonym expansion, semantic search, and general
natural-question retrieval are unsupported by those two operations. Legacy Ask is a keyword/phrase-driven
grounded generation path and refuses without calling the model when that exact
phrase finds no scoped source chunks.

Ask persists its source-fragment snapshots and citation positions with the
answer, so the UI can reopen history and link each numbered citation to the
same saved source. This is not a full-document reader. Missing or malformed
citations, foreign source numbers, and answers containing only citations or
symbols are refused without publishing the model text. The latter uses
`MISSING_ANSWER_CONTENT`; an explicitly length-truncated Ollama response is
stored as `failed` with `MODEL_RESPONSE_INVALID`. Ask uses its own bounded
generation policy (`temperature: 0`, `seed: 42`, `num_predict: 384`); this does
not change literal retrieval or the separate assistant planner. Citation
validation is structural and does not establish semantic answer quality.

Both Search and assistant execution return the same `SearchHit` shape, including
the required `documentTitle` string read from the owning document in the scoped
search query. It is a source label, not model-generated text. Results remain
bounded snippets; `snippetTruncated` identifies a shortened excerpt. No document
reader or full-file download operation is introduced by this display field.

`Collection.memberCount` is the current active-document membership count.
Relationships retained for trashed or purge-pending documents are excluded,
because those documents cannot participate in Search or Ask; restoring such a
document makes it count again. Collection rename and deletion use the same
strict-body `expectedRevision` CAS boundary as membership writes. Deleting a
collection removes its membership relationships but never deletes documents,
revisions, source blobs, or chunks. An internal immutable creation-name binding
keeps the original create request replay-safe after a later rename.

`Runtime.backupAvailable` is a required boolean for the server process's live
backup capability. It is true only when the compiled platform is Windows and
the backup runtime exists. Clients must not infer it from their browser's OS.
It does not validate a destination, promise that an operation will succeed, or
establish Windows release qualification. It is independent of model connectivity.

The fixed `/api/v1/assistant/config`, `/api/v1/assistant/preview`, and
`/api/v1/assistant/execute` operations provide a separate collection-search
assistant. Configuration reports the dedicated startup OpenAI-compatible
service snapshot, or the saved Ollama fallback. It does not probe connectivity
or expose endpoint, deployment paths, or prompt contents. All six fields are
present: `configured`, `provider`, `model`, `providerConfigVersion`,
`promptVersion`, and `promptSha256`. An unconfigured fallback has provider
`ollama`, an empty model, version zero, and the built-in prompt's version/hash.
Preview takes `collectionId` and `requestText`, invokes that assistant model,
and validates one of `search_collection`, `clarify`, or `unsupported`.
The application binds the collection and fixes `resultLimit` to eight. Only
the validated `searchQuery` is later passed to existing literal collection
search; neither existing Search nor Ask changes its retrieval semantics.
Execute accepts only the opaque `planId`, so a client cannot replace the
approved query or scope. Preview returns `provider`, `providerConfigVersion`,
`model`, `promptVersion`, and `promptSha256` for the configuration actually
used. Clients bind all five fields and discard mismatched or obsolete plans;
provider-specific version counters are not comparable across providers.
These fields do not prove a trained adapter is active. The existing Ask
workflow continues using its own saved Ollama settings.

The separate `/api/v1/assistant/answer-plans` endpoint takes `question` and one
required `scopeCollectionId`. It trims the question before enforcing at least
three Unicode code points and at most 1024 UTF-8 bytes; tabs and newlines remain
valid, while other control characters are rejected. The 16 KiB strict-JSON body
limit is distinct from this normalized byte limit. A dedicated question planner
proposes one search phrase appearing verbatim inside the original question, or
returns `clarify`/`unsupported`. Preview does not retrieve sources or persist a
conversation. The normalized question SHA-256 is retained only in the bounded
private plan cache and is never exposed. The returned planner prompt identity
is distinct from the search assistant prompt.

`/api/v1/assistant/answers` accepts only `conversationId`, `expectedRevision`,
`planId` and `question`, together with the required `Idempotency-Key`. The server
binds scope and search text from the retained plan; client-supplied replacements
are rejected. The normalized original question must match its private binding.
Accepted-request replay is checked before temporary plan validation and survives
expiry, cache eviction, configuration changes and restart without repeating
retrieval or model generation. Changed same-key request identity returns 409.
New requests with missing/expired plans return 404; non-search actions return
400; changed configuration or question returns 409. New questions require a
usable saved answer-model configuration, but accepted replay does not.

Confirmation persists retrieval provenance in the same transaction as the Ask
reservation, retrieves at most eight current source fragments once, and supplies
the original question plus those complete fragments to the answer model. It
does not feed a display snippet back through HTTP or expand the scope. No hits
produce `NO_CONTEXT` without an answer-model call. The existing source checks,
immutable citation snapshots, shutdown cancellation, pending polling and recovery
lifecycle apply. `Answer.retrieval` and `Message.retrieval` are present and nullable:
keyword answers and user messages remain null; an accepted planned answer
records its search phrase and planner metadata even if pending or later refused.
No metadata is fabricated for old history. These fields describe retrieval,
not whether an answer is factually justified or a LoRA adapter improved it.

Each planner service retains at most 128 plans for five minutes in bounded
process memory and admits at most two active operations without a waiting queue.
Unaccepted plans are discarded on process shutdown; preview requests and prompts
are not logged or persisted. Accepted planned answers retain their separate
question and retrieval records described above. Missing/expired plans return 404, non-executable actions return
400, and absent or changed model configuration returns 409. Execute searches
the current corpus rather than a preview-time snapshot and returns at most
eight source hits, with bounded original-text snippets near a literal match
when possible. Legacy assistant execution has no pagination or synthesized answer. The new
confirmed-answer operation adds grounded generation only; neither flow exposes
write tools, an autonomous loop, vector retrieval, or a training/evaluation
endpoint. These operations do not establish general AGT/RET qualification.

The local transport has two distinct error boundaries:

- An authenticated business handler returns the versioned RFC 9457-shaped
  `Problem` body with a stable code/status mapping and
  `application/problem+json`.
- Host, Origin, loopback-peer, Fetch Metadata, session, CSRF, body-limit, and
  method rejection happens before a business handler and returns only the
  content-free `{"error":"request rejected"}` transport body. The OpenAPI
  `Rejected*` responses preserve that distinction.

The browser session cookie name contains process-random entropy and therefore
cannot truthfully be represented as a fixed OpenAPI cookie security-scheme
name. The top-level `x-mindweaver-auth` contract instead freezes the actual
bootstrap header, random cookie shape, process-memory lifetime, CSRF header,
refresh route, and same-origin enforcement. Every business write requires the
CSRF header. Six create operations additionally require
`Idempotency-Key`.

The production API does not implement ETag or `If-Match`. Optimistic
concurrency is carried by `expectedRevision` or `expectedVersion` in strict
JSON bodies. The contract explicitly marks ETag unsupported, and the validator
rejects an invented ETag/`If-Match` parameter or response header.

`core-surface.v1.json` is the fail-closed CORE allowlist. It covers production
Go library packages, HTTP operations, migration filenames, application-declared
final SQLite tables, and executable command surfaces. Package discovery runs
the frozen Go tool with checksum-verified readonly modules for macOS on Apple silicon
with CGO disabled and derives the
actual transitive closure of the two shipped commands. Every module-local
dependency must be in the exact `internal/` or `platform/` allowlist; excluded
evidence/tooling roots cannot enter either command. The same closure freezes
the exact external module version and h1 set, so a MySQL/JDBC/Flyway module or
any other undeclared dependency fails the contract. Target-aware inspection of
the primary and nested Go modules is paired with an all-source package-clause
scan (including Go-ignored dot, underscore, and `testdata` directories); both
permit only the two shipped main packages and the three named
qualification and browser helpers. `cmd/` itself cannot contain files or a third
command.

External modules with `mysql`, `mariadb`, `jdbc`, or `flyway` path segments are
unconditionally forbidden. They cannot be admitted by merely updating an
allowlist; this preserves the fresh-Vault decision while leaving normal Go
SQLite schema migrations intact.

Each shipped command also binds a canonical `mindweaver.command-source.v1`
manifest. It covers every transitive first-party source and embedded file
selected by that command's darwin/arm64 build (including `browser_other.go`,
SQLite migrations, and WebUI assets), its owning import path,
module-relative path, byte size, and SHA-256. Each command separately binds its
first-party package and external module closure before their exact union is
compared with the global surface. Textual source normalizes uniform CRLF to LF solely for
cross-platform checkout stability; mixed line endings fail closed, while
embedded and binary inputs remain byte exact. Adding, removing, moving, or
changing compiled command code changes the checked-in manifest digest.
The contract test separately requires the legacy migration root, importer
package, migration command, SQLite adapter, `007_legacy_import.sql`, and stable
legacy-import production tokens to be absent using ASCII case-insensitive
matching. `internal/backup` is reachable only from the public `mindweaver`
startup recovery command; the PDF helper must not link it. The exact closure
and source manifest therefore change whenever recovery wiring changes. Final
PE and installer contents still require the release artifact gate.
The SQLite list is read from a real freshly migrated database and covers every
application-declared table, including the migration ledger and FTS virtual
table, but not the exact SQLite-owned internal set or the four FTS5-managed
storage tables (`config`, `data`, `docsize`, and `idx`). The bundled runtime
reports those four as `table` and `chunks_fts` as `virtual`; the gate freezes
that exact shape and runs the FTS external-content integrity check. A missing
storage table, type drift, or an extra `chunks_fts_content` table fails closed.
The forbidden package and identifier segments live in `contract.go`. Matching
complete tokens keeps these limits separate from the supported project
context routes and ordinary document processing.

## Maintaining the contract

`contract.go` validates the embedded documents. `wire.go` defines their
types. The validators in `json.go`, `operations.go`, `schemas.go` and
`surface.go` check canonical encoding, references, operation IDs, session
requirements, CSRF, idempotency and response shapes.

| Verification | Test file |
| --- | --- |
| HTTP method, path and transport registration | `route_surface_test.go` |
| Command switches and package boundaries | `package_surface_test.go` |
| Transitive macOS build inputs and module identities | `production_surface_test.go` |
| Migrations and declared tables | `database_surface_test.go` |
| Rejection of invalid contract edits | `contract_mutations_test.go` |

Run `go test ./openapi/v1` from the module root after a change. For intentional
source changes, follow the [manifest refresh steps](../../README.md#when-a-source-manifest-changes).
These checks cover implementation consistency. Browser and release verification
run separately.
