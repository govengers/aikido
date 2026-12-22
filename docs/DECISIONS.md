# Architecture Decisions

Numbered, dated ADRs. Each one paragraph context, one paragraph decision, one paragraph consequences. New decisions append; superseded decisions are marked but not deleted.

Older ADRs name planning documents (`docs/v1/`, `docs/v2/`, `ARCHITECTURE.md`, `PATTERNS.md`, `ROADMAP.md`) and the `github.com/mxcd/aikido` module path. Those documents were removed before v1.0.0; the repository history keeps them. Where an ADR names "an earlier application" or "the first consumer", it once named the project the decision came from; the reasoning is unchanged. Current behaviour is in [docs/wiki](wiki/Home.md).

---

## ADR-001 - Single Go module, multiple packages

**Date:** 29.04.2026
**Status:** Accepted

**Context.** aikido is a library plus, eventually, a CLI binary. A multi-module repo (separate `go.mod` for `cmd/aikido`) avoids forcing library consumers to download cobra and friends. A single-module repo halves release friction.

**Decision.** Single `go.mod` at the repo root. The CLI binary, when it lands in v2, lives under `cmd/aikido/`. Go's per-package dependency tracking ensures library consumers who only import `github.com/govengers/aikido/llm` (etc.) do not transitively pull cobra.

**Consequences.** One version tag covers everything. The `cmd/aikido` directory is built only by `go build ./cmd/aikido`; library users never see it. If we ever publish the CLI separately (e.g., via Homebrew with its own version cadence), we can split into multi-module then - Go modules handle this gracefully.

---

## ADR-002 - OpenRouter as the v1 provider

**Date:** 29.04.2026
**Status:** Accepted (supplemented by ADR-016: paper-mapping pass against direct Anthropic before W1 freeze validates the abstraction shape)

**Context.** Direct provider clients (Anthropic, OpenAI, Mistral) give cache-control fidelity and provider-native features. OpenRouter is one HTTP API surface that fronts dozens of models with a stable OpenAI-compatible shape. v1 needs to ship; supporting multiple direct providers in v1 multiplies the surface area without proportional value.

**Decision.** v1 ships exactly one provider: `llm/openrouter`. Direct provider packages (`llm/anthropic`, `llm/openai`) are v2.

**Consequences.** v1 callers get model portability for free - `Model: "anthropic/claude-sonnet-4-6"` to `Model: "openai/gpt-4o"` is one string change. Callers who need provider-specific features (Anthropic's full prompt caching API, OpenAI's structured outputs) wait for v2. The `llm.Client` interface is provider-agnostic; v2 packages slot in without breaking v1 callers. **Watch out:** OpenRouter forwards Anthropic `cache_control` blocks but other providers may silently ignore them. v1 passes `Message.CacheHint` through and tolerates silent ignores; v2's `llm/anthropic` is the fallback when caching fidelity matters.

---

## ADR-003 - Custom Go agent loop, not Claude Agent SDK

**Date:** 29.04.2026
**Status:** Accepted

**Context.** The Claude Agent SDK is a Node-based loop with battle-tested streaming and reliability. Adopting it would mean shipping a Node sidecar next to a single-binary Go deployment. A custom Go loop is roughly 200–300 LOC and gives full control over caching, metering, and concurrency - but loses the SDK's tested edge cases.

**Decision.** Custom Go agent loop in `agent/`. Rationale: single-binary deploy with no Node sidecar, specialized tool set (VFS-aware), full control over prompt caching and metering, and per-project transaction semantics that the SDK does not model.

**Consequences.** aikido owns its loop's correctness. Tests must cover error paths the SDK normally covers: provider mid-stream errors, tool dispatch errors, max-turn exhaustion, concurrent turn rejection. A reference loop already runs in production in an earlier application - aikido generalizes that, it does not invent.

---

## ADR-004 - Interface-based Storage, not callback functions

**Date:** 29.04.2026
**Status:** Accepted (capability-pattern idiom retained; specific `TxStorage` capability dropped from v1 per ADR-019; scoping capability `ScopedStorage` added per ADR-013)

**Context.** The user's spec said "callback system like in go-basicauth." On inspection, `github.com/mxcd/go-basicauth` is interface-based, not callback-based: users implement a `Storage` interface and inject the value via an `Options` struct. Callback-style (`StoreUser func(...) error`, `GetUser func(...) (*User, error)`) gives marginal flexibility and trades away type-safety, discoverability via godoc, and grouped-method semantics.

**Decision.** Mirror the go-basicauth idiom: aikido defines a `vfs.Storage` interface; users implement it; users inject the implementation via `agent.Options.Storage`. Optional capabilities (transactions) extend the base interface as separate interfaces (`vfs.TxStorage`) detected via Go interface assertion.

**Consequences.** Users get compile-time guarantees that their backend satisfies the contract. godoc lists the methods together with their docs. Test mocks are easy. The capability-interface pattern (`TxStorage`, future `vfs.Searchable`, etc.) lets the library grow without breaking existing implementations.

---

## ADR-005 - JSON Schema for tools: explicit primary, reflection optional

**Date:** 29.04.2026
**Status:** Superseded in part by ADR-018 - v1 ships explicit-only; reflective `SchemaFromType[T]()` is removed and the `invopop/jsonschema` dependency is dropped. Reflection may return additively in v1.x.

**Context.** Tool registration needs a parameter schema. Two options: explicit JSON Schema literals (verbose, type-loose, full control) or reflection from Go struct tags (terse, type-safe-ish, brittle for unions/optional/enum). The existing tool registrations of the first consumer use explicit literals.

**Decision.** Both. Explicit helpers (`tools.Object`, `tools.String`, `tools.Enum`, ...) are the primary path and match existing code. A generic `tools.SchemaFromType[T]() json.RawMessage` helper, backed by `invopop/jsonschema`, is shipped as an opt-in alternative for users who prefer struct-driven schemas for simple tools.

**Consequences.** The library covers both ergonomics styles without forcing one. The reflection helper carries a third-party dep (`invopop/jsonschema`) but it is only pulled in when users actually call `SchemaFromType`. Documentation makes the explicit form the recommended default; reflection is documented as "use when your input shape is genuinely a flat Go struct."

---

## ADR-006 - Streaming-first LLM client

**Date:** 29.04.2026
**Status:** Accepted

**Context.** Provider APIs offer both streaming and non-streaming responses. A library could make non-streaming the default and offer streaming as a separate method; or make streaming the only mode and expose a `Collect` helper that drains a stream into a final result.

**Decision.** Streaming is the only mode. `llm.Client.Stream(ctx, req)` returns `<-chan llm.Event`. A `llm.Collect` helper drains a stream into a `(text, calls, usage)` triple for callers who don't need streaming.

**Consequences.** All consumers - including non-streaming callers - flow through the same code path. There is no second non-streaming path to keep in sync. Streaming use cases (TTS pipelines, live UI updates) are first-class. Non-streaming callers pay a tiny channel-overhead cost that is dwarfed by network latency.

---

## ADR-007 - Notes as a first-class library construct

**Date:** 29.04.2026
**Status:** Superseded for v1 by ADR-015 - notes package is deferred to v1.x. The pattern is documented as a recipe in `PATTERNS.md` until N≥2 production validations exist outside the first application that used it.

**Context.** The user identified a load-bearing pattern: agents work better when they write atomic short notes during interactions and consolidate them into a target document on demand, rather than rewriting the full document every turn. This pattern can live in user code (with documentation) or in the library (with a dedicated package).

**Decision.** First-class. The `notes` package ships a `Notebook` type plus three pre-built tools (`add_note`, `list_notes`, `consolidate_notes_into_doc`). Notes are stored as VFS files under `_notes/{turn-uuid}.md`. Consolidation reads all notes, asks the LLM to merge them into a target document, writes back, and clears the consumed notes.

**Consequences.** The friction the library is meant to remove (wiring boilerplate) is gone with one `notes.RegisterTools(registry, notebook)` call. Notes share a storage backend with documents, so snapshots cover them and users can browse them. The default consolidation prompt is opinionated; users override via the `instructions` argument.

---

## ADR-008 - v1 ships memory VFS only

**Date:** 29.04.2026
**Status:** Accepted

**Context.** Bundled VFS backends (`vfs/memory`, `vfs/local`, `vfs/postgres`) lower the barrier to entry but expand the v1 surface and pull dependencies into CI. Users running aikido in production will supply their own Ent-based storage anyway.

**Decision.** v1 ships exactly one backend: `vfs/memory`. It satisfies both `Storage` and `TxStorage` (memory transactions are trivial). Users implement the `Storage` interface for their production backend.

**Consequences.** Smallest possible v1 surface. The conformance test suite (`vfs/conformance_test.go`) is reusable by user backends. Anyone wanting to play with the agent locally without a database has the memory backend; anyone wanting persistence wires their own. v2 may add reference backends if user demand justifies it.

---

## ADR-009 - Per-project mutex, in-process; defer multi-instance to v3

**Date:** 29.04.2026
**Status:** Superseded by ADR-012 - concurrency control moves from "per-project mutex" to "per-Session mutex." Two `Session.Run` calls on the same `Session` serialize; different sessions run in parallel. Multi-instance coordination remains a v3 concern (now session-scoped, not project-scoped).

**Context.** Concurrency is bounded per projectID: one turn at a time prevents partial-state corruption. The mutex can be in-process (`sync.Map[uuid.UUID]*sync.Mutex`) or distributed (Redis-backed via `redislock`). In-process is simpler and works for single-instance deployments; distributed is required for horizontal scaling.

**Decision.** v1 uses an in-process per-project mutex. The agent does not expose a `Locker` interface in v1. v3 introduces `agent.Options.Locker` as an additive option and ships a Redis-backed default; in-process mutex remains the default if `Locker` is nil.

**Consequences.** v1 deployments are explicitly single-instance. Documentation says so. Horizontally-scaled deployments wait for v3, or implement their own coordination outside aikido in the meantime.

---

## ADR-010 - Library only in v1; CLI joins v2

**Date:** 29.04.2026
**Status:** Accepted

**Context.** The user said "image generation is the first thing for the CLI" and also "image gen is v2." v1 could ship a chat/agent CLI now and add image gen in v2, or skip the CLI entirely until v2.

**Decision.** No CLI in v1. The `cmd/aikido` directory does not exist until v2.

**Consequences.** v1 has zero CLI-related dependencies (cobra etc.) anywhere in the module. v2 adds the CLI as a single new directory; all existing v1 packages are imported as-is. The user's framing - image gen as the headline CLI use case - is honored without the v1 scope creeping.

---

## ADR-011 - Stateless agent turns; caller maintains history

**Date:** 29.04.2026
**Status:** Superseded by ADR-012 (Session model) and ADR-014 (History as pluggable interface). Reason: forcing every caller to write the same `messages`-table adapter, the same turn-ID issuance, and the same pruning logic is exactly the boilerplate the library is meant to remove. v1 ships a `History` interface with a bundled memory backend, parallel to the `vfs.Storage` idiom. `RunWithMessages` is retained as an escape hatch for callers needing full control of what the LLM sees per turn.

**Context.** An agent loop must work with conversation history. The library could persist history itself (forcing a `messages` table or equivalent on every storage backend) or expect callers to maintain history and pass it in.

**Decision.** Stateless. `agent.Run(ctx, projectID, userText)` creates a one-turn conversation (system prompt + user message). For multi-turn, callers use `agent.RunWithMessages(ctx, projectID, history)` where `history` is a `[]llm.Message` they manage themselves.

**Consequences.** The `vfs.Storage` interface stays clean: it deals with files only, not message history. Callers who already have a `messages` table (typical in production) reuse it. Callers who do not get to choose where history lives. The agent's surface area stays minimal in v1; agent-managed history is a v1.5+ concern with its own storage interface.

---

## ADR-012 - Session as the multi-turn unit; `Scope` opaque and optional; `projectID` removed

**Date:** 29.04.2026
**Status:** Accepted

**Context.** The locked surface keyed on `projectID uuid.UUID` everywhere - `agent.Run(ctx, projectID, userText)`, `Storage.WriteFile(ctx, projectID, ...)`, the per-project mutex, the snapshot key, the notes scope key. A single typed parameter was doing four jobs at once with no single coherent meaning, and the term "project" leaked from the first consumer's domain model. In aikido, callers' domain identifiers vary: a multi-tenant app uses business UIDs, a document generator uses its session IDs, a chatbot over a shared knowledge base has no boundary at all.

**Decision.** Two orthogonal concepts replace `projectID`:

- **`Session`** - the unit of multi-turn interaction. A Session bundles a session ID (opaque string), a model + system prompt, a tool registry, and a `History` plug-in (ADR-014). Multiple `Run` calls on the same Session share its history. This is the OpenAI-Assistants/Thread shape. The per-project mutex becomes a per-session mutex on the `Session` struct.
- **`Scope`** - an opaque caller-defined string used only by tools that need a tenant or namespace boundary. Library never interprets it. Callers map it to whatever domain term they have. Scope is orthogonal to session: a session may have no scope, one scope, or different scopes per scoped tool.

The `projectID uuid.UUID` parameter is removed from every public surface. Each of its four old jobs either moves to its rightful owner or disappears.

**Consequences.** `agent.Agent` / `NewAgent` / `Run(ctx, projectID, userText)` / `RunWithMessages` are restructured into `agent.Session` / `NewSession` / `Session.Run`. `vfs.Storage.CreateProject` and `ProjectExists` are removed. The `tools.Env.Project uuid.UUID` field is removed. `agent/safety.go` per-project mutex map disappears (mutex lives on the `Session` struct). Supersedes ADR-009 and ADR-011.

---

## ADR-013 - Storage scoping is a capability, not a parameter

**Date:** 29.04.2026
**Status:** Accepted

**Context.** Two real shapes coexist: (a) shared knowledge bases with no tenant boundary (chatbot reading company mission docs), and (b) multi-tenant backends scoped by external identifiers (an app writing per-business files). Forcing (a) to invent a fake "global" scope on every method is ergonomic theatre; forcing (b) to embed scope inside path strings loses the boundary.

**Decision.** The `vfs.Storage` interface is scope-agnostic. Backends that multiplex tenants implement an additional capability interface, `vfs.ScopedStorage`, with a single method `Scope(scope string) Storage` returning a scope-bound view of the backend. Callers wire scope at registration time, then hand the resulting plain `Storage` to `agent.RegisterVFSTools`. The library never sees a scope parameter on any storage method.

**Consequences.** Every `Storage` method signature loses its scope/projectID parameter. `Scope(scope string)` is documented as expected to be cheap (a thin wrapper / view, not a connection or setup call). VFS tool implementations always call `storage.WriteFile(ctx, path, content, ct)` regardless of whether the backend is scoped. Mirrors the `TxStorage` capability pattern from ADR-004; same idiom, different capability.

---

## ADR-014 - History is a pluggable interface; v1 bundles a memory backend

**Date:** 29.04.2026
**Status:** Accepted (amended 30.04.2026 - variadic `Append`, single flush at end of turn, History required, narrow contract honestly named)

**Context.** ADR-011 made callers own history. Every realistic caller would write a `messages`-table adapter, the same turn-ID issuance, and the same pruning logic. Some of that - the messages-table adapter shape and turn-ID issuance - is real boilerplate the library should remove. Pruning policy, on closer read, is *not* - it varies fundamentally per app (token-budget vs semantic-importance vs sliding-window vs LLM-summarize), and the library has neither the information nor the right to pick one.

**Decision.** Library defines:

```go
type History interface {
    Append(ctx context.Context, sessionID string, msgs ...llm.Message) error
    Read(ctx context.Context, sessionID string) ([]llm.Message, error)
}
```

`sessionID` is opaque; the implementation uses it as a key. The `Session` reads history at turn start, calls the LLM with that history plus the new user message, accumulates the turn's produced messages (assistant + tool results) in a local slice, and flushes them all in **one variadic `Append` call** at end of turn. v1 ships an in-memory backend under `agent/history/memory`. `History` is **required** in `SessionOptions` - no nil-fallback. `agent.NewLocalSession` auto-supplies the in-memory backend for single-replica use. `RunWithMessages` is retained as an escape hatch for callers needing full control of what the LLM sees per turn (trimming, branched conversations, agent-as-subroutine); it does not append to History - the caller drains the resulting events via `agent.Drain` and stores the messages on their own.

**What this buys callers (honestly):**
- The canonical `[]llm.Message` shape and a sessionID-keyed contract - so every caller's persistence adapter looks the same.
- An in-memory backend and conformance suite for tests.
- One backend round-trip per turn instead of K+2 (variadic Append).

**What it does NOT buy callers:** pruning is still implemented by each caller's `History.Read` (a Postgres-backed History trims to its own policy before returning). The library cannot remove that work - every app's policy differs. The `History` interface is genuinely narrow.

**On error.** Any `History.Read` or `History.Append` failure is terminal for the current `Run`; see ADR-023.

**Consequences.** New `agent.History` interface and bundled memory implementation. Conformance suite (same shape as `vfs/conformance.go`). Supersedes ADR-011. The "we removed all the boilerplate" framing of the original ADR-014 was an overclaim - corrected here.

---

## ADR-015 - Notes deferred to v1.x

**Date:** 29.04.2026
**Status:** Accepted

**Context.** ADR-007 promoted note-then-consolidate to a first-class library construct. The pattern is real and the efficiency win is real, but it is N=1 - proven only in one document-generation application. Generalizing N=1 patterns into a library tends to bake in incidental decisions of the original use case (default consolidation prompt, `_notes/{turn-uuid}.md` path layout, atomic-note-per-turn assumption).

**Decision.** Cut the `notes` package from v1. v1 ships waves W0–W7 (no W8). Notes lands as additive in v1.x once aikido has 2+ production validations that justify a generalized shape. The pattern is documented as a recipe in `docs/PATTERNS.md` so callers can hand-roll it on top of `tools.Registry` + `vfs.Storage` + `llm.Client`.

**Consequences.** W8 deleted from `v1/PLAN.md`. `notes` package, `examples/notes-consolidate/`, default consolidation prompt all deferred. `docs/PATTERNS.md` gains a "Note-then-consolidate" recipe section. Supersedes ADR-007 for v1.

---

## ADR-016 - Provider abstraction validated by paper-mapping pass before W1 freeze

**Date:** 29.04.2026
**Status:** Accepted; gate closed 30.04.2026 - paper-mapping pass produced concrete v1 surface changes, all folded into `v1/API.md`.

**Context.** ADR-002 ships only OpenRouter in v1. The `llm.Client` surface is locked at v1.0 per the versioning policy. The locked surface was originally designed against exactly one provider (OpenAI-compatible-shaped). Three fields predicted to fail when v2's direct Anthropic lands: `Message.CacheHint bool` (too coarse for per-message breakpoints with TTL), `Request.ThinkingEffort string` (loses Anthropic's explicit `thinking: { budget_tokens: N }` variant), and the absence of an `EventThinking` variant (silently discards reasoning tokens - lossy for observability).

**Decision.** Produce `docs/v1/planning/ANTHROPIC-MAPPING.md` before W1 begins. Walk every field of `llm.Request`, `llm.Message`, `llm.Event`, `llm.Usage` through the direct-Anthropic mapping. Land all surface changes derived from the walk in one composite pre-W1 doc PR.

**Resolution (30.04.2026).** Five changes folded into `v1/API.md`:

1. `Message.CacheHint bool` → `Message.Cache *CacheBreakpoint` with a typed-string `CacheTTL` enum (`CacheTTL5Min`, `CacheTTL1Hour`). `nil` = no breakpoint; empty TTL on a non-nil breakpoint defaults to 5m.
2. `Request.ThinkingEffort string` → `Request.Thinking *ThinkingConfig` with unexported fields and constructor union `ThinkingByEffort(ThinkingEffort) / ThinkingByBudget(int)`. Effort values are typed (`ThinkingEffortLow/Medium/High`). Provider precedence is encoded in the constructor choice, not at the call site.
3. `EventThinking` added to `EventKind` so providers that surface reasoning fragments (Anthropic) emit them in-band.
4. `EventKind` (in both `llm` and `agent`) switched from `iota` to typed string. Order-independent additions; clean log serialization.
5. `Request.Temperature float32` → `Request.Temperature *float32` with `llm.Float32` helper. Eliminates the zero-value foot-gun for deterministic-output callers.

**Consequences.** ADR-016's resolution checklist is closed. The composite pre-W1 doc PR also raised `MaxTokens` default to 16384 (Grill #12a - independent of the Anthropic mapping but bundled for one frozen surface) and added `RunTimeout` + `LLMCallTimeout` (Grill #3 - split of the old single `TurnTimeout`). Supplements ADR-002.

---

## ADR-017 - `Storage` reduced to four methods; Snapshot/Restore/HashState removed

**Date:** 29.04.2026
**Status:** Accepted

**Context.** Tracing call sites in the locked design: `Restore` and `HashState` are never called by aikido - they are caller-facing utilities the locked surface forced every backend to implement. `Snapshot` is called by the agent loop after a successful turn but the returned `SnapshotID` is never used by aikido (no public API surfaced it). Forcing backend authors to implement three methods aikido itself does not consume is a tax with no return.

**Decision.** The `vfs.Storage` interface is reduced to four methods:

```go
type Storage interface {
    ListFiles(ctx context.Context) ([]FileMeta, error)
    ReadFile(ctx context.Context, path string) ([]byte, FileMeta, error)
    WriteFile(ctx context.Context, path string, content []byte, contentType string) error
    DeleteFile(ctx context.Context, path string) error
}
```

`Snapshot`, `Restore`, `HashState` are dropped from the library. The `SnapshotID` type is removed. Callers wanting audit-trail or undo-this-turn semantics build them on top: wrap their `Storage` in a snapshot-recording adapter, or expose a tool that records snapshots, or rely on their DB's own tx history.

**Consequences.** Storage backend authors implement a 4-method contract. The `vfs/conformance.go` suite shrinks. `vfs/memory` simplifies. Combined with ADR-019 (no `Tx` in v1), the entire `vfs.Storage` family becomes minimal: base `Storage` (four methods), capability `ScopedStorage` (one method), capability `Searchable` (two methods).

---

## ADR-018 - One canonical schema style: explicit only

**Date:** 29.04.2026
**Status:** Accepted

**Context.** ADR-005 shipped both explicit helpers and reflective `SchemaFromType[T]()`. Two ways to do the same thing in the same v1 surface costs more than it gives: a third-party dependency (`invopop/jsonschema`), a doc burden ("which style?" in every example), reflective edge cases (unions, pointer-as-optional, enum tags) leaking back as aikido issues, and inconsistent registries when users mix the two styles. The reflective wrapper is essentially a one-line convenience over invopop, not a feature.

**Decision.** v1 ships one tool-schema style: explicit helpers (`tools.Object`, `tools.String`, `tools.Integer`, `tools.Number`, `tools.Boolean`, `tools.Enum`, `tools.Array`). The reflective `tools.SchemaFromType[T] json.RawMessage` is removed. Users who prefer struct-driven schemas call `invopop/jsonschema` directly. The pattern is documented as a recipe in `tools/doc.go`.

**Consequences.** `tools/schema_reflect.go` removed from W4 deliverables. `invopop/jsonschema` removed from v1 dependencies. W4 unit test for `SchemaFromType[FooArgs]` removed. INDEX.md Open Questions 7 (version pin) and 8 (panic-on-unsupported-types) become moot. Reconsider in v1.x if there is concrete demand and a clearly-better shape than the invopop one-liner.

---

## ADR-019 - `Tx` dropped from v1; agent loop has no transactional wrap

**Date:** 29.04.2026
**Status:** Accepted

**Context.** ADR-017 already removed `Snapshot` from the library. With snapshots gone, the only remaining job for the per-turn `Tx` wrap was rollback-on-tool-error - a semantic that discards successful writes from the same turn, forcing the model to redo work, while the model's natural self-correction loop would simply retry the failed call. Without rollback, model and storage state stay in sync; with rollback, they diverge until the model regenerates the lost writes. Each individual `WriteFile` / `DeleteFile` is already atomic at the backend level.

**Decision.** Remove the `vfs.TxStorage` capability and the `vfs.Tx` interface from v1. The agent loop never calls `BeginTx`. Use cases that genuinely need atomic multi-write semantics ship the multi-write as a single tool (`write_files` taking `[]File`), not a hidden tx wrap around the whole turn. Backends that want internal write-batching for efficiency do it without library coordination.

**Consequences.** Agent loop pseudocode in `ARCHITECTURE.md` simplifies - no `BeginTx` / `Commit` / `Rollback` / `anyErr` branches. W5 conformance sub-tests for tx behavior removed. W6 test scenarios for "TxStorage detection" removed. `vfs/memory` no longer implements `TxStorage`. `TxStorage` is a candidate for v1.x re-introduction if a second use case proves the abstraction is real. INDEX.md Open Question 16 (`BeginTx` mid-turn error) becomes moot.

---

## ADR-020 - Search via `Searchable` capability; semantic search and summary search deferred

**Date:** 29.04.2026
**Status:** Accepted

**Context.** A built-in `search_files` tool implemented as "ListFiles → ReadFile → grep" is correct only against the bundled memory backend; against any production backend (Postgres, S3, anything network-bound) it round-trips every file per search and is unusable on real data. Shipping it as a uniformly-available built-in advertises a feature that breaks under real load. Backend-shaped search needs a backend-shaped contract.

**Decision.** v1 ships a built-in tool named `search` (renamed from `search_files`) backed by a new optional capability:

```go
type Searchable interface {
    Search(ctx context.Context, query string) (paths []string, err error)
    SearchSyntax() string  // human-readable syntax docs, used in tool description
}
```

Input is a single `query string`; the backend interprets it (substring, glob, regex, full-text - whatever it supports). Output is a list of file paths. The tool description embeds `Searchable.SearchSyntax()` so the model knows what it can send. `agent.RegisterVFSTools` registers `search` only when the supplied storage satisfies `Searchable`.

Two related features deferred: `semantic_search` (RAG/vector retrieval, v1.x or v2) and document-summary search (returns summary text, not full content; v1.x once the summary shape is designed).

**Consequences.** Memory backend implements `Searchable` as case-insensitive substring (with optional glob filter). Production backends implement it natively. Built-in tool list becomes 5 tools: `read_file`, `write_file`, `list_files`, `delete_file`, `search`. INDEX.md regex-vs-substring open question is moot.

---

## ADR-021 - `tools.Env` slimmed to dynamic-only fields

**Date:** 29.04.2026
**Status:** Accepted

**Context.** The locked `tools.Env` carried `Storage`, `Project`, `TurnID`, `Logger`, and `Now`. ADR-012 removed `Project`. ADR-013 made `Storage` registration-time-bound (closure capture in scoped tools), so the agent has no canonical storage to inject - different tools register with different storage handles. `Logger` and `Now` are convenience fields most tools ignore.

**Decision.** Slim `tools.Env` to fields that genuinely change per dispatch:

```go
type Env struct {
    SessionID string
    TurnID    uuid.UUID
}
```

Tools that need a logger, a clock, or a storage handle capture them at registration via closure.

**Consequences.** VFS tool implementations register with their (scope-bound) `Storage` in closure rather than reading from `env`. Identical clarity at the call site, smaller library surface. W4 / W6 / W7 implementations adjust.

---

## ADR-022 - Public/internal split: `retry` internal, `sseparse` un-extracted, `llmtest` public

**Date:** 29.04.2026
**Status:** Accepted (point 1 superseded by ADR-027, `retry` is public; point 2 by ADR-051, the SSE data-line reader is `internal/sse`)

**Context.** v1 should commit to public API surface only for packages with actual external consumers. The locked design had `retry` public (for "users implementing custom providers" - none exist in v1), `internal/sseparse/` extracted (for "future providers" - v2's direct Anthropic uses a different SSE format entirely), and `internal/testutil.StubClient` hidden (despite being directly useful to every aikido consumer testing their own integrations).

**Decision.** Three calls:

1. `retry/` moves to `internal/retry/`. Used only by `llm/openrouter` in v1 (and future direct providers in v2). v2 may promote back to public if external provider authors materialize.
2. `internal/sseparse/` is not extracted. The SSE line parser stays inline in `llm/openrouter/`. Extract when a second provider validates the abstraction, not before.
3. `StubClient` and its scriptable script types are promoted from `internal/testutil/` to a public package - `llm/llmtest/` (or similar; naming TBD). Same shape as Go stdlib `httptest`. Library users testing their own integrations get a stub `llm.Client` out of the box.

**Consequences.** `retry` removed from v1 public godoc. `internal/sseparse/` package never created - W3 deliverable list shrinks. New public `llm/llmtest/` package. Reduces the v1 stable-API commitment surface to APIs with actual users.

---

## ADR-023 - `History` errors are terminal for the current `Run`

**Date:** 30.04.2026
**Status:** Accepted

**Context.** ADR-014 made `History` a pluggable interface returning `error` from `Read` and `Append`. Neither the ADR nor `ARCHITECTURE.md` specified what the agent does with those errors. The hot path has multiple Append points (one per turn after Grill #8 / the ADR-014 amendment). Drift between the in-memory `msgs` slice the LLM sees and the durable `History` log is an invisible failure mode in development (memory backend never errors) and a haunting one in production (transient DB blip → silently drifted transcript → next turn's model sees holes and behaves erratically).

**Decision.** Any `History.Read` or `History.Append` failure inside a `Run` is **terminal**: the agent emits `EventError` (with the wrapped History error) followed by `EventEnd(EndReasonError)` and the channel closes. The agent does **not** retry History calls - retry budget belongs to the `History` impl. On `EndReasonError` the durable transcript is **not** updated for this turn (the variadic flush is the last step of a successful turn; if it fails, History stays in its pre-turn state).

This applies symmetrically to `Locker` errors: `Lock` failures (including acquire-timeout) emit `EventError + EventEnd(EndReasonError)`. No separate `EndReasonLockTimeout` - the existing `EndReasonError` carries the wrapped error.

**Rationale.** Lenient ("log and continue") creates a correctness bug class invisible in tests and impossible to reproduce in prod. Consistent with the no-transactional-rollback stance from ADR-019: each storage / History op is atomic at the backend level; if it fails, the agent fails. Flaky backends are the backend's responsibility to make resilient (retry-with-backoff in the Postgres adapter), not the agent's.

**Consequences.** `ARCHITECTURE.md` pseudocode wraps every `History.Read`, `History.Append`, and `Locker.Lock` call in a strict-error branch. W6 tests include "stub History returns error on Nth Append → assert `EventError` + `EventEnd(EndReasonError)` + channel closes." Documentation in `agent.History` godoc names the contract: errors are terminal; retry inside the impl if you need it.

---

## ADR-024 - `Locker` is a pluggable interface in v1; in-memory implementation ships now, Redis ships in v1.1

**Date:** 30.04.2026
**Status:** Accepted; supersedes the v3 deferral in ADR-009 / ADR-012.

**Context.** ADR-012 moved concurrency control from a per-project mutex to a per-Session struct mutex. The premise was "v1 single-instance, struct mutex is fine; v3 swaps in a Redis-backed `agent.Locker`." On review, the per-Session struct mutex only works when callers cache one `*Session` instance per logical session ID across requests. That invariant was undocumented. Naive callers - webapps that build a fresh `*Session` per HTTP request - get two distinct mutexes for the same session ID and silently lose concurrency control. The bug is invisible in dev (one Session per test) and lethal in prod (split-brained transcripts under concurrent same-session traffic).

**Decision.** `agent.Locker` is a pluggable interface in **v1**, not v3:

```go
type Locker interface {
    Lock(ctx context.Context, sessionID string) (unlock func(), err error)
}
```

`Locker` is **required** in `SessionOptions` (no nil-fallback, no package-level default - symmetric with every other v1 plug-in). v1 ships `agent.NewLocalLocker()` returning an in-process `*LocalLocker` (per-id `sync.Mutex` map, with a `Forget(id)` method for long-running services). It is production-grade for single-replica deployments, not just tests. `agent.NewLocalSession` auto-supplies it.

For multi-replica deployments, the implementing application provides the backend by implementing `agent.Locker` - typically Redis-backed, but anything with mutual-exclusion-by-key works (etcd, Postgres advisory locks, Consul, etc.). v1.1 ships `agent/locker/redis` with an abstract `Client` interface (two methods: `SetNX` + `Eval`) so aikido does not import any specific Redis client library; callers wire their existing `go-redis` / `redigo` / `rueidis` client through a small adapter.

**Lock scope is the entire `Run`.** Acquired before `History.Read` at turn-start, released after `EventEnd`. Anything narrower allows two concurrent `Run`s on the same ID to interleave their History reads/writes between turns and split-brain the conversation.

**On error.** Any `Lock` failure (including acquire-timeout) is terminal for the current `Run`: `EventError + EventEnd(EndReasonError)`. See ADR-023.

**Consequences.** Per-Session struct mutex removed from the `Session` struct (no `mu sync.Mutex` field). Pseudocode in `ARCHITECTURE.md` wraps `runLoop` in `unlock, _ := s.opts.Locker.Lock(ctx, s.id); defer unlock()`. Webapp shape - fresh `*Session` per request, shared `Locker` from app startup - works correctly for free. v3's "Locker arrives later" promise is honored two milestones early. `vfs/postgres`-style "no production backends bundled" posture (ADR-008, ADR-014) deliberately broken for `agent/locker/redis` in v1.1, because the Redis lock algorithm (token-matched Lua-script unlock, refresh-on-tick) is a correctness primitive aikido owns better than each caller does. Supersedes ADR-009 and the multi-replica deferral in ADR-012.

---

## ADR-025 - v1 ships no model catalog; tokens and cost tracking are caller-side

**Date:** 30.04.2026
**Status:** Accepted

**Context.** The original `llm/catalog.go` (W1 deliverable) shipped a `Model` struct + `Catalog()` + `FindModel()` with a hardcoded seed list of model IDs, family classifications, capability booleans (`SupportsTools`, `SupportsCaching`), and pricing in USD per million tokens. Tracing call sites across the post-grilling design: nothing in the agent loop, the OpenRouter client, or the tools package consumes the catalog. It is purely caller-facing. Hardcoded model lists rot fast (model lineups change every few weeks; pricing changes more often). The shape is OpenAI-pricing-shaped and cannot represent Anthropic's per-cache-tier rates without a v2 breaking change. Self-hosted, fine-tuned, and routing-variant models cannot appear in a static seed at all.

**Decision.** v1 ships **no** model catalog. `llm.Catalog`, `llm.FindModel`, `llm.Model`, `llm.ErrUnknownModel`, the `llm/catalog.go` deliverable, and the seed-pricing table are all dropped. Callers using `Model` strings as literals from provider docs already had what they needed; the catalog wrapper added rot risk without capability.

The dot-to-hyphen `normalizeModelID` helper was kept in v0.1/v0.2 but **removed in v0.2.1** - see ADR-026 below.

**Token consumption + cost tracking is a tracked future requirement** owned by v1.x or v2. The natural home is per-provider: each direct provider package ships its internal pricing table for cost computation. v1's single provider is OpenRouter, which returns `usage.cost` natively in every response - `llm.Usage.CostUSD` carries it through. Production callers wanting cost dashboards in v1 read it directly from `Usage`. v2's `llm/anthropic` and `llm/openai` packages will compute cost per-call from per-provider catalogs.

**Consequences.** `W1` deliverable list shrinks (no `llm/catalog.go`, no seed table, no `FindModel` helpers). `v1/API.md`'s `llm` package section drops the catalog block. INDEX.md Q23 (catalog seed pricing drift) becomes moot. PATTERNS.md gains a "bring your own catalog" recipe section if/when callers demonstrate they need one.

---

## ADR-026 - Drop blanket dot→hyphen model-ID normalization

**Date:** 07.05.2026
**Status:** Accepted (v0.2.1)

**Context.** v0.1 / v0.2 shipped `llm/openrouter/modelid.go` with `normalizeModelID(id string) string` that did `strings.ReplaceAll(id, ".", "-")` on every outbound request. The intent (per ADR-025 and the matching pattern note) was to absorb a perceived OpenRouter quirk where catalog model IDs were hyphenated even when human/marketing names used dots (e.g. `claude-sonnet-4.6` → `claude-sonnet-4-6`).

In practice OpenRouter's catalog is **not** uniformly hyphenated. Newer image-capable models like `google/gemini-2.5-flash-image-preview` are rejected with `400 "is not a valid model ID"` when sent in the dashed form `google/gemini-2-5-flash-image-preview`. Older models with `2.0` accepted both forms, so the gotcha looked stable until 2.5+ landed. The blanket conversion silently broke any caller that picked a newer model.

**Decision.** Drop `normalizeModelID` entirely (v0.2.1). The OpenRouter client now sends `req.Model` verbatim. `llm/openrouter/modelid.go` and its test are deleted. The PATTERNS.md entry is removed. Callers pass the canonical OpenRouter model ID - exactly the string from OpenRouter's catalog page - and we don't second-guess it.

**Consequences.** Callers that relied on the dot form being silently converted will get a 400 from OpenRouter on first request - clear, immediate, fixable in the caller. The one downstream application had to update its image model default to the catalog-canonical `google/gemini-2.5-flash-image-preview`. No other callers exist; this is a non-breaking-in-practice change for the only known consumer. Future provider quirks should be solved per-model in a documented helper rather than a blanket transformation.

---

## ADR-027 - Promote retry to a public package + add llm.CollectWithRetry

**Date:** 07.05.2026
**Status:** Accepted (v0.2.2)

**Context.** ADR-022 made `retry` deliberately internal - the retry surface was an implementation detail of `llm/openrouter` for stream-start failures. Mid-stream failures (e.g. SSE RST during image generation against preview models) are not retried at the library level: once `Stream` returns a channel and SSE bytes start flowing, a transport drop surfaces as `EventError{Err: ErrServerError}` and the channel closes. Callers that want to recover have to call `Stream` (or `Collect`) again themselves - but they had no shared retry policy to lean on, since `retry` was internal.

Real-world traces from a production application show ~20% per-attempt failure rate on `google/gemini-3.1-flash-image-preview` due to upstream Google flake. End-user-facing image generation requires a retry policy.

**Decision.** Promote `internal/retry` → `retry`. The package surface (`Policy`, `Do`, `RetryAfterError`, `DefaultPolicy`) is unchanged. Add `llm.CollectWithRetry(ctx, client, req, retry.Policy)` and `llm.IsTransientServerError(err)` to give callers a one-line retry wrapper around `llm.Collect`. Add `llm.DefaultStreamingRetryPolicy()` returning a 5-attempt 2s-base 30s-cap policy tuned for image-gen preview models. The OpenRouter client's existing internal use of `retry.Do` continues unchanged - same package, just at the public path.

**Consequences.** Callers wrapping streaming operations get the same retry primitives provider clients already use. The retry surface is now part of the v1 API and follows the v1 stability promise (additive changes only until v2). Cost note: failures still bill for partial tokens emitted before the abort; tune `MaxAttempts` with that in mind. Per-model retry policies (e.g., disable retry for non-preview models that are reliable) remain a caller-side concern.

---

## ADR-028 - Surface content-filter signals as a distinct error sentinel

**Date:** 07.05.2026
**Status:** Accepted (v0.2.3)

**Context.** Provider safety policies (Google Gemini's image-gen classifier in particular) reject some prompts and signal it on the wire in two distinct shapes:

1. **`finish_reason: "content_filter"`** on a `choices[].delta` chunk in an otherwise normal SSE stream.
2. **A top-level `error` envelope** whose `code`/`message` indicates content filtering.

Both shapes are deterministic per (prompt, model) pair. Until v0.2.3 the openrouter client lumped (1) in with normal `stop`/`tool_calls`/`length` finish reasons (silent - no signal to the caller) and flattened (2) into `ErrServerError` (indistinguishable from genuine 5xx flake). Callers that wrapped `Collect` with retry would burn the full retry budget on guaranteed-failing requests, and there was no clean way to render a "try a different prompt" error to end users.

There's a third shape - **silent mid-stream RST** - where the provider just kills the connection without any structured chunk. We cannot detect this at the wire level; it surfaces as `ErrServerError` (still). Callers can heuristically classify "all retries failed identically" as content-filter at the call site, but the protocol gives us nothing there.

**Decision.**
- Add `llm.ErrContentFiltered` sentinel + `llm.IsContentFilter(err)` helper.
- Detect `finish_reason: "content_filter"` and emit `EventError{Err: fmt.Errorf("...: %w", ErrContentFiltered)}` followed by the closing `EventEnd{FinishReason: "content_filter"}`.
- Detect content-filter signals in the structured error envelope (string codes `"content_filter"`, `"content_policy_violation"`, `"safety"`, plus message-substring fallback) and emit the same `EventError` shape.
- Add `Event.FinishReason string` (always populated on the closing `EventEnd` when the provider reported one) so callers can inspect the reason post-hoc without parsing strings.
- Existing `IsTransientServerError` continues to match only `ErrServerError` - content-filter errors are correctly excluded from retry by default.

**Consequences.** Callers can branch cleanly: skip retry on `IsContentFilter(err)`, render user-actionable "try different wording" copy, save the typically-multiple-cents per request that retrying a flagged prompt would otherwise burn. The `EventEnd.FinishReason` field is additive and safe under the v1 stability promise. Silent-RST content aborts remain unsolved at the protocol level - the caller-side "all-retries-identical" heuristic is the only signal there.

---

## ADR-029 - Images endpoint as an optional `ImageGenerator` capability

**Date:** 10.09.2026
**Status:** Accepted

**Context.** OpenRouter serves some image models only through `POST /api/v1/images`:
`openai/gpt-image-2.5-flare` (the human-ranked winner for product shots in an
earlier image-model comparison, and now aikido's default image model), `openai/gpt-image-2.5-sunburst`,
`openai/gpt-image-2`, `meta/muse-image`. They never answer on chat completions
and are missing from a plain `GET /models` listing, so the 404 a caller gets
reads like a typo rather than an endpoint mismatch. The endpoint's request
shape is not a chat request: a bare `prompt` instead of a message list, no
system role, `resolution` instead of `image_config.image_size` (its own `size`
field wants `WxH` pixels and rejects the `1K`/`2K`/`4K` tiers), a `quality`
knob chat completions has no equivalent for, and `input_references[]` for
input images. Models that accept both endpoints (the Gemini image family,
`openai/gpt-5.4-image-2`) still belong on chat completions, which is the only
path that carries a conversation.

**Decision.**
- Model the endpoint as an **optional capability interface**, `llm.ImageGenerator`,
  the pattern ADR-020 already uses for `vfs.ScopedStorage` and `vfs.Searchable` -
  not a third method on `llm.Client`, which every provider would then have to
  implement whether or not it has such an endpoint. `openrouter.Client` and
  `llmtest.StubClient` implement it; callers type-assert.
- `llm.ImageRequest` / `llm.ImageResponse` are their own types rather than a
  flag on `Request`. The wire shapes have almost nothing in common, and a
  message list that is silently ignored is worse than no field at all.
- Extract `Client.postJSON(ctx, path, body)` so both non-streaming endpoints
  share one retry loop, one header set (`Accept: application/json` overriding
  the SSE default) and one error classification. JSON parsing stays outside
  the retry loop: a 200 carrying a top-level `error` envelope is a decode-time
  failure, and retrying it would bill the caller for a deterministic error.
- **Keep `Complete`'s 200-only rule on the new endpoint.** The earlier
  application where the wire contract was verified accepts any 2xx. aikido does not: anything
  other than 200 goes through `classifyHTTPError`, so a hypothetical 201 shows
  up as a retried `ErrServerError` rather than being parsed as success. One
  status code is the contract we can test; a 2xx range invites a body shape
  nobody has seen.
- Routing lives in the CLI, not the library: `--images-api-models`
  (`OPENROUTER_IMAGES_API_MODELS`) is a comma-separated list of ids, matched
  after trimming whitespace and dropping a `:variant` suffix. A value replaces
  the built-in list; `none` disables the routing. The library stays free of a
  model catalog, per ADR-025.

**Consequences.** The public surface grows by `ImageRequest`, `ImageResponse`,
`ImageGenerator`, `Client.GenerateImage` and three `StubClient` methods, all
additive under the v1 promise. `aikido image` defaults to
`openai/gpt-image-2.5-flare`, which changes cost and latency for every skill
user: roughly 0.005 to 0.01 USD and 10 to 18 s per image at `quality=auto`,
against the Gemini model's faster and cheaper draft. Gemini stays one `-m`
flag away and the bundled SKILL.md names it as the fast-iteration choice.
Model-id drift is the standing risk: OpenRouter renames and delists without
notice, so a wrong entry in the built-in list is one env var away from fixed,
and the images-endpoint hint on a 404 tells users which var to set. Not
covered here: pixel-exact `size` (`WxH`), reference-image downscaling, catalog
auto-detection via `GET /models?output_modalities=image`, and streaming for
images. `postJSON` has no read cap and retries 5xx and read failures exactly
as `Complete` did before, so a large body still costs what it costs.

## ADR-030 - Always request OpenRouter usage accounting, and never drop a price

**Context.** ADR-025 leaves token and cost tracking to the caller, and
`llm.Usage.CostUSD` has existed since then - but it was always zero. OpenRouter
only returns `usage.cost` when the request body asks for it with
`"usage": {"include": true}`, and aikido never sent that block. A caller that
wants to meter money therefore had to price calls itself from a model price
table it has to keep in sync, which is exactly the catalog ADR-025 says the
library will not own. The provider knows the price; it just was not asked.

Two further holes threw away a price that did arrive. `Complete` returned an
empty `llm.Response` when the body carried a top-level error envelope, and the
SSE scanner stopped reading on the error envelope or a `content_filter` finish
reason. A filtered or failed turn is still billed, and OpenRouter reports that
price on the aborting chunk or on the one after it.

**Decision.** `buildBody` sets `usage.include` on every chat-completions
request, streaming and non-streaming alike. `parseCompleteResponse` returns the
mapped usage together with the error envelope. `processStream` emits the usage
of an error-envelope chunk before the `EventError`, and keeps scanning past an
error until `[DONE]` or EOF so a trailing usage chunk is still emitted, once,
before the closing `EventEnd`.

**Consequences.** Every OpenRouter response now carries a cost, so a caller can
account exactly instead of estimating. The request body grows by one object;
there is no rate or quota cost to asking. Usage is emitted at most once per
stream, so a provider that switched to cumulative snapshots would be visible as
a missing second event rather than as double counting. An abort no longer
truncates the read, which means the scanner may consume a few more chunks after
an error; it is bounded by `[DONE]`, EOF, the per-line cap and the caller's
context, as before.

## ADR-031 - Text-to-speech as an optional `SpeechGenerator` capability

**Date:** 11.10.2026
**Status:** Accepted

**Context.** OpenRouter serves text-to-speech models (ElevenLabs v4 and v4
Turbo, OpenAI TTS, Gemini TTS, Voxtral, ...) on `POST /api/v1/audio/speech`,
an OpenAI audio/speech compatible endpoint: `model`, `input`, `voice`,
`response_format` (`mp3` or the default `pcm`), `speed`. The 200 body is raw
audio, not JSON, with the generation id in `X-Generation-Id`. It carries no
usage or cost, and `GET /api/v1/generation?id=` answers 404 for some seconds
after the call. Verified live on 11.10.2026 with `elevenlabs/eleven-v4-turbo`
(voice `sarah`, mp3): 4.6 s of 44.1 kHz mono mp3 for 71 characters in about
1 s, billed 0.00142 USD, the listed 0.00002 USD per character. The generation
record reports `streamed: false`, and the endpoint has no `stream` parameter.

**Decision.**
- `llm.SpeechGenerator` with `Speak(ctx, SpeechRequest) (SpeechResponse, error)`,
  optional like `ImageGenerator` (ADR-029). `openrouter.Client` and
  `llmtest.StubClient` implement it.
- `postJSON` grows a sibling `post` that takes the `Accept` header and returns
  the response headers; retry and error classification stay shared. A 200
  whose `Content-Type` is JSON is a provider error, not audio.
- **No `Usage` on `SpeechResponse`** and no follow-up generation lookup: a field
  that is always nil misleads, and a lookup that has to poll for seconds does
  not belong in a call meant for interactive answers. `GenerationID` is
  returned so a caller can reconcile later; per-turn cost in `voice` is the
  caller's price per character (ADR-025 keeps prices out of the library).
- **No `SpeakStream`.** The response arrives in one piece; early playback comes
  from speaking sentence by sentence, which `voice` does.

**Consequences.** Additive surface: `SpeechRequest`, `SpeechResponse`,
`SpeechGenerator`, `Client.Speak`, `StubClient.ScriptSpeech` and
`SpeechRequests`. There is no language field (ElevenLabs detects it from the
text) and `instructions` is not exposed because the ElevenLabs models ignore
it; both are one field away if a model needs them.

## ADR-032 - A `voice` package on top of `agent`

**Date:** 11.10.2026
**Status:** Accepted

**Context.** Every voice app built on aikido (three earlier projects so far)
repeats the same glue: transcribe an upload, run the agent,
turn the reply into speech, stream it to a browser, add the costs. Speaking
the whole reply after the model finishes adds the full generation time to the
first audible word.

**Decision.**
- `voice.Pipeline.Run(ctx, Runner, Input) (<-chan Event, error)` runs one turn
  for all four combinations of text or audio in and text or speech out.
  `Runner` is the one method it needs from `*agent.Session`
  (`RunWithOptions`), so callers can wrap a session.
- Speech output is synthesized **per sentence while the model writes**: a
  splitter cuts complete sentences off the text deltas (a 12-rune minimum keeps
  "Ja." with the next one), a tool call flushes the pending text, synthesis
  runs with bounded parallelism and one emitter forwards chunks in `Seq`
  order. A failed chunk is an `EventError` carrying the chunk, not the end of
  the turn. `Speakable` strips markdown and URLs before synthesis.
- The spoken reply style is a per-run system prompt suffix, which needed
  `agent.Session.RunWithOptions` with `RunOptions.SystemSuffix`: it reaches the
  model for that run only and never History.
- `Usage` sums transcription, the agent's model calls and speech, the last
  priced as characters times `Options.SpeechUSDPerChar` (ADR-031).
- `voice.Handler` is plain `net/http`: NDJSON over POST, JSON or multipart or
  raw audio in, audio base64 in the lines. The turn runs under
  `context.WithoutCancel(r.Context())` with its own timeout, and the handler
  keeps draining after a failed write, so a closed tab still gets its reply
  into History.
- `Run` always delivers exactly one terminal `EventDone` with the usage
  accrued so far, also once `ctx` is over (`EndReason` cancelled or timeout
  in place of stop or error), so callers keep the cost of a timed-out turn.
  Other events are dropped after `ctx` ends; with a full buffer the done
  event is given up after a 5 s grace instead of blocking forever (v0.6.2).
- `HandlerOptions.ToolResult` opts in to forwarding tool result content on
  `tool_result` lines (private by default); the handler restores a JSON body
  so `Session` can decode request fields beyond text/output/language
  (v0.6.2).
- `llm.Vocabulary` (prompt biasing plus deterministic correction) lives in
  `llm` next to `Transcribe`, not in `voice`, so a plain transcription
  endpoint gets it too.

**Consequences.** `voice` depends on `agent` and `llm` and nothing depends on
it. The NDJSON shape is part of the public surface (documented on `Handler`).
Not covered: barge-in, realtime streaming STT, per-request voice or model
override (build a second Pipeline), abbreviation-aware sentence splitting.

## ADR-033 - grep, glob and edit_file as default VFS tools; `vfs/osfs`

**Date:** 22.10.2026
**Status:** Accepted (amended 01.11.2026 - numbered `read_file` output). Supersedes the "no brute-force grep" part of ADR-020.

**Context.** Agents working on files want the tool shapes models are trained
on (Claude Code, Codex): regex search, path globbing, exact-string edits and
ranged reads. With only read/write/list/delete/search, a one-line change means
rewriting the whole file and `read_file` returns unbounded content. There was
also no backend for a real directory on disk.

**Decision.**
- `RegisterVFSTools` registers `grep`, `glob` and (unless `ReadOnly`)
  `edit_file` by default; `VFSToolOptions.DisableExtended` opts out. The
  caller already opted in to file tools by calling it, so aikido still forces
  no tools on anyone.
- All tools are pure Go over `vfs.Storage`, no exec: they work on any backend
  and inherit its scoping. No `sed`: models misquote its escaping;
  `edit_file` takes `old_string`/`new_string`, fails on zero or ambiguous
  matches unless `replace_all`, refuses binary files, keeps the content type
  and enforces `MaxFileBytes`.
- `grep` (RE2, `path_glob`, `case_insensitive`, `context` 0-5, `output_mode`
  content / files_with_matches / count) brute-forces `ListFiles` + `ReadFile`.
  ADR-020 rejected that for network backends; the cost is now bounded instead:
  at most 200 entries, lines cut at 500 runes, and the scan stops after 32 MiB
  read, each reported as `truncated: true`. A `vfs.Greppable` capability is
  deferred until a backend needs native grep. Binary files (NUL in the first
  8 KiB or invalid UTF-8) are skipped.
- `glob` supports `*`, `**`, `?`, `{a,b}` via an in-house glob-to-regexp
  converter (no dependency), sorted, at most 500 paths.
- `read_file` takes `offset`/`limit` (lines, default limit 2000) and returns
  `total_lines` and `truncated`. Content stays raw (no line-number prefixes),
  so `edit_file` strings can be copied from it.
- `list_files`, `search`, `grep` and `glob` all filter by `HideHiddenPaths`
  and `AllowedExtensions` (list_files and search used to ignore the latter).
- `vfs/osfs.New(dir)` implements `vfs.Storage` over `os.Root` (Go 1.25):
  no symlink or `..` escapes, atomic temp-file-plus-rename writes, parent
  directories created on write, `.git` skipped when listing, content type
  inferred from the extension (`vfs.ContentTypeFor`, now shared by embedfs and
  the agent tools). It is not `Searchable`.

**Consequences.** Callers that bump to v0.7.0 get three more tools in their
tool list (more prompt tokens) and a 2000-line default on `read_file`.
Consumers that pin the tool name list (a drift guard in a consumer's tests) must
add `grep`, `glob`, `edit_file` or set `DisableExtended`. `go.mod` requires Go
1.25.

**Amendment (01.11.2026) - numbered `read_file` output.** `read_file` no
longer returns raw content: every line is prefixed with its 1-based number and
a tab, which are not part of the file, so a model can cite lines and continue
a cut read at the next line number (ADR-039). `edit_file` and `multi_edit`
take `old_string` without that prefix, and their descriptions say so. The
window stops at 2000 lines or 40 KiB of `content` measured as JSON-encoded
bytes, so the whole result fits the default 64 KiB tool result cap. A single
line longer than that is cut and ends in a notice with the `offset` and the
new optional `column` argument (1-based byte in that line) to read on from.

## ADR-034 - Provider routing, model catalogue and per-call performance

**Date:** 22.10.2026
**Status:** Accepted

**Context.** Callers want to pin the upstream provider behind an OpenRouter
model, pick providers by measured speed, and see for every call who served it
and how fast. `Options.ProviderOrder` covered only `order` and was fixed per
client; no call reported its provider, latency or throughput.

**Decision.**
- `openrouter.ProviderPrefs` mirrors OpenRouter's `provider` block (order,
  allow_fallbacks, only, ignore, sort, quantizations, require_parameters,
  data_collection, max_price; zdr was added later) and is the wire type itself. `Options.Provider`
  sets the client default; `openrouter.WithProvider(ctx, p)` replaces it for
  the calls made with ctx, so agent runs, voice turns and Transcribe get
  per-call routing without new fields on `llm.Request` (which stays
  provider-agnostic). `ProviderOrder` stays as shorthand.
- `llm.Usage` gains `Provider`, `Latency`, `Duration`, `TokensPerSecond`.
  Timing is measured client-side from the call (retries included): latency to
  the first output delta (text, reasoning, tool-call fragment, image; a
  role-only opening chunk does not count), throughput as completion tokens
  over the time after it. `Complete` and the images endpoint report the whole
  call as latency and the rate over it. Below 250 ms of generation there is no
  rate: buffering providers (Bedrock) deliver short replies in a few chunks
  and the number would measure chunking (seen: 83 tokens "at" 1300 tok/s).
  Over longer outputs the measurement matches OpenRouter's /endpoints p50.
  OpenRouter's `GET /generation` (server-side timing) was rejected: one extra
  request per call, and the record lands seconds after the call.
- The provider comes from the `provider` field OpenRouter puts on every chunk.
  `llm/codex` reports timing too, without a provider.
- Agent runs already emit one `EventUsage` per model call; voice keeps the
  summed `Usage.LLM` and adds `Usage.LLMCalls`, sent on the NDJSON done line
  as `usage.llm_calls` (and `usage.transcription`) with latency_ms,
  duration_ms and tokens_per_second.
- `Client.Models` and `Client.ModelEndpoints` (GET /models,
  /models/{author}/{slug}/endpoints) are OpenRouter-only methods, not an `llm`
  interface: no other client has a catalogue. Prices decode from OpenRouter's
  decimal strings into `openrouter.USD`.
- CLI: `aikido models [filter | author/slug]`, `--provider` on chat and agent,
  and the usage line prints provider, latency, duration and throughput.

**Consequences.** `llm.Usage` is no longer only accounting; summing code that
copies it field by field (voice) must not add up timing. Speech
(`/audio/speech`) has no Usage and gets no timing. Provider prefs apply to
chat completions only, not to the images or speech endpoints.

## ADR-035 - Video generation as an optional `VideoGenerator` capability

**Date:** 22.10.2026
**Status:** Accepted

**Context.** OpenRouter serves video models (Veo 3.1, Kling 3.0, Seedance 2,
Wan 3, Grok Imagine, Hailuo, ...) on a job API: `POST /api/v1/videos` answers
202 with a job id, `GET /videos/{id}` reports `pending`, `in_progress`,
`completed` or `failed` with `usage.cost`, and `GET /videos/{id}/content?index=0`
serves the mp4 under the same bearer token. `GET /videos/models` (not part of
`/models`) lists per model the closed sets of durations, resolutions, ratios,
sizes and frame types, and whether `generate_audio` exists. An earlier project
ran a client in this shape since 15.09.2026, written to be lifted into aikido.
Verified live on 22.10.2026: `google/veo-3.1-lite`, 4 s 720p 16:9 without
audio, 0.12 USD, 38 s wall clock.

**Decision.**
- `llm.VideoGenerator` with `GenerateVideo(ctx, VideoRequest) (VideoResponse, error)`,
  optional like `ImageGenerator` (ADR-029) and `SpeechGenerator` (ADR-031).
  `openrouter.Client` and `llmtest.StubClient` implement it.
- **One blocking call** (submit, poll every `Options.VideoPollInterval`,
  default 3 s, download), bounded by ctx. A submit/poll split was rejected:
  no caller needs to persist a running job yet. `VideoResponse.JobID` is kept
  on every error after the submit, so a paid job is traceable.
- Every optional field is off the wire when unset, `GenerateAudio` and `Seed`
  as pointers: providers reject fields they do not know instead of ignoring
  them. No snapping of durations or ratios to the model's lists in the
  library; `Client.VideoModels` exposes them and the caller decides.
- `do` takes the expected status: the submit wants 202, every other path stays
  200-only (ADR-029). Each submit, poll and download request retries per
  `MaxAttempts`.
- Refusals map onto `ErrContentFiltered`: a failed job or a 400 whose message
  reads like moderation (no provider sends a code), and a `completed` job
  without `unsigned_urls` or `urls`, which is how Veo reports a silent safety
  rejection.
- `Usage` carries `CostUSD` and the job's wall clock as `Latency`/`Duration`,
  no tokens.
- CLI: `aikido video` (default `google/veo-3.1-lite`, `OPENROUTER_VIDEO_MODEL`)
  and `aikido models --video [filter]`.

**Consequences.** Additive surface: `VideoRequest`, `VideoResponse`,
`VideoGenerator`, `Client.GenerateVideo`, `Client.VideoModels`,
`Options.VideoPollInterval`, `StubClient.ScriptVideos` and `VideoRequests`.
Not covered: `callback_url` webhooks, provider passthrough options, multiple
outputs per job (only index 0 is downloaded), video input (FLUX Video Edit),
and a download size cap. That earlier project can drop its own video client
for this.

## ADR-036 - Decision models as an optional `Decider` capability

**Date:** 22.10.2026
**Status:** Accepted

**Context.** OpenRouter serves decision models (typesafe/jev-1.14 and
`~typesafe/jev-latest`, perplexity/pplx-decider, openai/gpt-6-luna-decisions,
cloudflare/clef, liquid/d1, inception/mercury-decide, ...) on an alpha
Decisions API, `POST /api/alpha/decisions`, which sits outside `/api/v1`.
Chat completions rejects them, and they are missing from the plain
`GET /models` list (`?output_modalities=decisions` lists them). A request is
`model`, `state` (string, object or array; images as
`{image_url: {url}}` items), `questions` keyed by name with a `type` of
`noul` (optional criteria `true`/`false`), `choice` (criteria map, required),
`score` (ordered criteria list, required) or `box` (no criteria, Jev 1.14+),
plus the usual `provider` block. Answers come keyed by the same names:
noul probability, choice with per-option probabilities and confidence, score
as a probability-weighted index with legend, box as fractions of the image.
Usage has input/output tokens and cost; output tokens are free. Verified live
on 22.10.2026 with jev-1.14 (choice/noul/score/box, image state) and
pplx-decider-flash-v1.2: about 0.4-0.9 s and 0.00002 USD per call. A 422 from
the provider (empty criteria) arrives as a JSON error envelope.

**Decision.**
- `llm.Decider` with `Decide(ctx, DecisionRequest) (DecisionResponse, error)`,
  optional like `ImageGenerator` (ADR-029). `openrouter.Client` and
  `llmtest.StubClient` implement it.
- `DecisionQuestion` is one struct with `Kind`, `Instructions`, `Options`
  (choice, noul) and `Levels` (score), built through `NoulQuestion`,
  `ChoiceQuestion`, `ScoreQuestion` and `BoxQuestion`. Instructions and
  criteria are strings; the API's structured (object/array) guidance is not
  exposed until a caller needs it. Per-kind rules are checked before the call.
- `State` is `any`; ImagePart items in a `[]any` state become the wire image
  object, so images need no OpenRouter type in caller code.
- `DecisionAnswer` is one flat struct per answer with the API's names (`Noul`
  is the probability of yes). A question without an answer is an
  ErrServerError rather than a zero value the caller would branch on.
- `Usage`: tokens, cost, provider, call duration; no TokensPerSecond, a few
  answer tokens over the call is not a rate.
- `Client.do` now takes the full URL, so the alpha path is built from the API
  root (`BaseURL` minus `/v1`); provider routing (ADR-034) applies.
- `Client.DecisionModels` (OpenRouter-only, like `Models`). CLI:
  `aikido decide` (default `~typesafe/jev-latest`, `OPENROUTER_DECISION_MODEL`)
  and `aikido models --decisions`.

**Consequences.** Additive surface. The endpoint is alpha: a contract change
lands here first. Not covered: `session_id`, `user`, `trace`, the TypeSafe
compatible `/api/v1/systemone` endpoint, and decision questions as an agent
tool.

## ADR-037 - govengers standards and the module move to github.com/govengers/aikido

**Date:** 01.11.2026
**Status:** Accepted

**Context.** aikido grew from v0.1 to v0.12 under `github.com/mxcd/aikido` with
abbreviated names (`Max*`, `ToolDef`, `Env`, `FileMeta`, `ProviderPrefs`),
positional constructors (`osfs.New(dir)`, `embedfs.NewStorage(fsys)`,
`codex.NewTokenSource(t, f, o)`), a five-value `llm.Collect` and untyped end
reasons. Its sibling libraries (govengers/auth, cache, livewire) live in the
govengers organisation and follow govengers/standards with the `library`
profile. A v1 freezes the API, so the names had to be right before it.

**Decision.**
- Module `github.com/govengers/aikido`, Go 1.26, Apache 2.0 (was MIT), v1.0.0
  as the first release there. No aliases or shims for the old path.
- govengers/standards `library` profile: the shared lint baseline, the
  template justfile (unit tests with an 80 % coverage gate, e2e suite,
  vulncheck), CI on the organisation's reusable workflow, `.govengers.yml` with
  the waived rules and their reasons.
- Names are spelled out (NAM-001): `Maximum*`, `ToolDefinition`,
  `Environment`, `FileMetadata`, `ThinkingConfiguration`, `ProviderPreferences`,
  `AfterError`, ... Components with settings are built from options (DES-001:
  `osfs.New(&osfs.Options{...})`, `embedfs.New`,
  `codex.NewTokenSource(&TokenSourceOptions{...})`); one component per package
  is built by `New` (`memory.New`).
- `llm.Collect` and `CollectWithRetry` return `llm.Response`; `agent.EndReason`
  is a type; `tools.Result.Display` and `SessionOptions.Logger`, which nothing
  read, are removed; the conformance suites move to `vfs/vfstest` and
  `agent/history/historytest`.
- Documentation follows govengers/auth: README, `llms.txt`, `docs/wiki`
  (mirrored to the GitHub wiki on every release), `docs/migration.md`, this
  file. The v1/v2 planning documents are deleted.

**Consequences.** Every consumer migrates once ([migration](migration.md)); the
compiler finds all renames, the behaviour changes are listed separately. From
v1.0.0 on, changes are additive within v1. Exceptions to the standards are
recorded in `.govengers.yml` (`NewLocalSession`, `llmtest.NewStubClient`,
`CollectWithRetry` restarting a stream).

## ADR-038 - Copy-on-write overlay and mounts as the connection to external files

**Date:** 01.11.2026
**Status:** Accepted

**Context.** `vfs/osfs` (ADR-033) gave agents a real directory, but every tool
call wrote straight to disk: a confused run edits files with no way back, and
History cannot be rewound to match. Callers also asked to show reference
material next to a writable workspace, and for a review step before anything
is written. A shell or a sync mechanism would open far more than files.

**Decision.**
- `vfs/overlay`: a copy-on-write `vfs.Storage` over any base. Reads fall
  through, writes and deletes stay in memory until `Commit`, which applies them
  in path order and keeps the rest after a failure for a retry. `Changes` lists
  creates, modifications and deletes against the base, `UnifiedDiff` renders
  them (a port of the Go toolchain's anchored `internal/diff`), `Discard` drops
  them. The overlay is `Searchable` over the merged view.
- `vfs/mount`: several storages in one tree by path prefix, longest prefix
  wins, `ReadOnly` per mount, `Searchable` exactly when one mount is.
- Files are the authority: the agent loop stays non-transactional (ADR-019) and
  History append-only. Reversibility comes from the overlay, not from undoing
  messages.
- CLI: `aikido agent --dir` runs on an overlay and prints the changes and the
  diff; only `--apply` commits. `--mount name=path[:ro]` adds directories.

**Consequences.** The safe default for agents on real files is an overlay over
`vfs/osfs` plus a review. The overlay holds every written file in memory until
`Commit`; a run that writes gigabytes needs a different approach. `Commit` is
not atomic across files.

## ADR-039 - Harness limits: tool timeout, bounded tool results, prompt caching

**Date:** 01.11.2026
**Status:** Accepted

**Context.** The run was bounded by turns, a run timeout and a model-call
timeout, but a hanging tool held the run until `RunTimeout`, a large tool
result (a whole file, a broad grep) went to the model and into History in full
and filled the context window, and long tool loops resent the whole
conversation at full price on every call because no prompt-cache breakpoints
were set unless the caller managed them.

**Decision.**
- `SessionOptions.ToolCallTimeout`, default 2 minutes, negative disables: each
  dispatch runs under that deadline; a call that fails after it is reported to
  the model as timed out and the run continues.
- `SessionOptions.MaximumToolResultBytes`, default 64 KiB, negative disables:
  the model's (and History's) copy of a longer tool result is replaced by valid
  JSON `{"truncated", "total_bytes", "notice", "content"}` with a prefix.
  `EventToolResult` keeps the full `Content` and the capped `ModelContent`;
  `Drain` stores the capped copy, so a rebuilt log matches what the model saw.
  `read_file` stops at 40 KiB so a normal read stays under the cap, and numbers
  its lines so a cut read can continue.
- Prompt caching on by default: every request marks the system prompt and its
  last message with a 5 minute `CacheBreakpoint` (2 of Anthropic's 4), on the
  request only, never in History, and not at all when the messages already
  carry a breakpoint. `DisablePromptCaching` opts out.

**Consequences.** Existing sessions behave differently without code changes
(listed in the migration guide). The tool timeout binds only handlers that
honour `ctx`. Caching lowers cost on Anthropic and Gemini models and is ignored
by providers that cache on their own.

## ADR-040 - Tool panics and argument checks in Dispatch

**Date:** 01.11.2026
**Status:** Accepted

**Context.** Models send malformed calls: missing required fields, a string
where an object belongs, JSON `null`. Every handler had to check this itself,
and most did not, so the model got unhelpful errors. A handler that panicked
(nil map, index out of range) crashed the host process, since the run goroutine
had no recover.

**Decision.**
- `tools.Registry.Dispatch` checks before the handler runs: empty arguments
  count as `{}`, anything else must be a JSON object that holds every field of
  the schema's top-level `required` list (`null` counts as missing). A failure
  is `tools.ErrInvalidArguments`, naming the tool and the field. Types, enums
  and nested schemas are not validated: no JSON Schema validator dependency,
  and handlers parse into typed structs anyway.
- `Dispatch` recovers a handler panic as `tools.ErrToolPanicked`, naming the
  tool and the panic value. In an agent run it is a tool error the model sees.
- A panic elsewhere in a run (provider client, History) ends the run with
  `EventError` (with the stack) and `EndReasonError`; the lock is released.
- Error messages of `Dispatch` and the built-in tools are written for the
  model, so it can correct the call.

**Consequences.** Handlers receive arguments that at least contain their
required fields. A bug in a tool no longer takes the process down, but it is
also easier to miss: watch `EventToolResult` with `OK == false` in logs and
metrics.

## ADR-041 - Shell access for agents

**Status:** Accepted for v1.0.0 (no shell tool in the library); amended for v1.1 by the opt-in virtual shell `tools/shell` (amendment at the end).

**Context.** Coding harnesses (Claude Code, opencode) do much of their editing through a shell: sed, grep, wc, python. aikido's agent sees only `vfs.Storage` through its file tools. The question was whether aikido should give agents a shell. The benchmark in `benchmark/` (12 tasks, 3 harnesses, Claude Haiku 5.5 and GLM 5.3 via OpenRouter, 2 repetitions, 144 runs, 01.11.2026, [RESULTS-2026-11-01.md](../benchmark/RESULTS-2026-11-01.md)) compared aikido's file tools, the same plus a benchmark-only `bash` tool, and opencode.

**Evidence.**

| harness | pass | median wall | tool calls | cost (USD) |
|---|---|---|---|---|
| aikido (file tools only) | 47/48 | 10.7 s | 646 | 0.49 |
| aikido + bash | 47/48 | 8.6 s | 313 | 0.34 |
| opencode | 46/48 | 13.3 s | 450 | 0.24 (its own estimate) |

- The shell does not change the pass rate: every harness solves the same tasks (the tasks saturate on these models).
- Its effect sits almost entirely in shell-shaped work: on the two shell-like tasks (count lines of many files, replace a hostname across 40 files) aikido needed 300 tool calls and 23.9 s median, with bash 37 calls and 10.8 s. On the other ten tasks the difference is small (346 vs 276 calls, 8.5 s vs 8.4 s).
- aikido's file tools alone are on par with opencode: same pass rate, faster median (opencode's cost is its own computation, aikido's is OpenRouter's bill, so costs are not comparable across harnesses).

**Decision.** v1.0.0 ships no shell or exec tool. Reasons:
- A shell bypasses `vfs.Storage`: it acts on the real filesystem, so overlays, dry runs, mounts, path policy, hidden paths and per-tenant scoping stop meaning anything. The in-memory harness model and a shell are at odds.
- Embedded hosts (a multi-tenant app with anonymous chat guests) must never get one by accident; library-not-framework (ADR-021) keeps such capabilities with the caller, who can register any tool through `tools.Registry` today.
- The measured gain is speed and turn count on shell-shaped tasks, not correctness.

**Proposed for v1.x (additive, needs the maintainer's decision).** An opt-in package (for example `tools/shell`) with an explicit runner interface (`Run(ctx, command) (output, exitCode, error)`), a local runner with working directory, per-call timeout, output cap, scrubbed environment and process-group kill (the benchmark prototype in `benchmark/cmd/bench` is that shape), and a CLI flag that is only allowed with `--dir` and that runs on the real directory instead of the overlay (documented: no dry run then). Containers or VMs as runners belong to the caller.

**Amendment for v1.1 (01.11.2026): a virtual shell instead of a host runner.** `tools/shell` resolves the objection above instead of documenting it: the shell runs over `vfs.Storage`, not the host. The interpreter of `mvdan.cc/sh/v3` (v3.14.1, imported only by `tools/shell`) parses and runs bash; its open, stat, glob, access and exec handlers go to the Storage and to Go `Command`s (cat, ls, find, mkdir, rm, mv, cp, xargs, grep, sed, ... with GNU flags, output and exit codes, checked by differential tests against GNU bash). So overlays, dry runs, mounts, read-only mounts and tenant scoping keep their meaning, and an embedded host gets no host access by registering it. The workspace appears at `Options.MountPoint` (default `/`; the CLI uses the real directory path in `--direct` mode, so the shell and host programs agree on every absolute path), `/tmp` is a memory scratch that lives as long as the Shell, directories are implied by files plus those `mkdir` created in the Shell, redirects are stored when they close and a failed store fails the command. `HideHiddenPaths` applies the file tools' hidden-path policy to the shell. Host programs (git, kubectl) are opt-in per program with `shell.External`: fixed directory, complete environment (the host's is never inherited), an `Allow` policy per call, timeout and process-group kill. `shell.Register` adds the `bash` tool (`command`, `description`; result `output`, `exit_code`, `truncated`); the working directory persists between calls, variables do not. A runner on the real directory, the CLI flag and containers stay out of the library. Page: [Shell](wiki/Shell.md).

---

## ADR-042 - Model calls are observed through a client decorator and adapter packages

**Date:** 04.11.2026
**Status:** Accepted

**Context.** Services need the rate, failures, latency, tokens and cost of their model calls as metrics, the calls as spans in the request's trace, and the totals on the request's wide event (govengers/standards MET, TRC, LOG). `llm.Usage` carried the numbers, but nothing reported them; the library never logs (LIB-003) and its core imports no metrics, tracing or logging library (LIB-007, LIB-012).

**Decision.** `llm.NewObservedClient` wraps any `llm.Client` and reports each `Stream` and `Complete` call to `llm.Observer`s: `CallStarted(ctx, *Call) context.Context` before the call, `CallFinished(ctx, *Call, *CallOutcome)` after the stream closed or the response returned, with usage, finish reason, error and duration. The decorator owns the stream interception (passing events through, noticing a caller that gave up), so the adapters only translate: `llm/prometheusadapter` (`<ns>_llm_requests_total`, `_request_duration_seconds`, `_tokens_total`, `_cost_usd_total`), `llm/oteladapter` (one GenAI client span per call, the context returned by `CallStarted` carries it to the provider's HTTP instrumentation), `llm/wideeventadapter` (summed `llm.*` fields). A decorator instead of an Observer field on every provider's options: it works for every `Client` (OpenRouter, Codex, the stub, a caller's own) with one implementation. Prompts and completions are never recorded.

**Consequences.** `ObservedClient` implements only `Client`; the optional capabilities (`ImageGenerator`, `SpeechGenerator`, `VideoGenerator`, `Decider`) of the wrapped client are neither reachable through it nor observed, so callers keep the original for them. Agent runs and tool calls get no spans or metrics of their own yet: their model calls are observed through the session's client and nest under the caller's span; add an agent observer when a service needs tool latency. The adapters bring `client_golang`, the OpenTelemetry API and `wide-event-logger` into the module graph; module graph pruning keeps them out of consumers that do not import the adapter packages.


---

## ADR-043 - PostgreSQL backends in a nested module

**Date:** 16.11.2026
**Status:** Accepted (supplements ADR-014 and ADR-024: the library now ships a persistent History and a multi-replica Locker next to the in-process ones; the test harness part is superseded by ADR-048)

**Context.** A service with more than one replica needs a durable `agent.History`, a `Locker` that works across processes, and a place to keep spend (ADR-045). Every such service would write the same tables and queries; the root module has no database dependency, and consumers of `llm` alone must not inherit pgx and embedded-postgres.

**Decision.** `github.com/govengers/aikido/postgresadapter` is a module of its own in the repository (`postgresadapter/go.mod`, `replace github.com/govengers/aikido => ../` while developing) with one package: `History`, `Locker` and `Ledger`, each built with `NewX(&XOptions{...})`, and `MigrationV1`, the DDL as a constant for the application's goose migrations (tables `govengers_aikido_conversations`, `govengers_aikido_messages`, `govengers_aikido_spend`); nothing runs DDL at startup. One package rather than one per backend: the three share the pool handling and the test harness and are small. `History` stores one row per message as `json` (`jsonb` rejects the `\u0000` escape a model or a binary tool result produces, and the store never queries inside a message) in a private JSON shape with its own field names, so a change to `llm.Message` cannot make stored rows unreadable. A batch is appended in one statement: the upsert on the conversation row increments `message_count` and locks the row, so concurrent appends to one conversation take turns and each gets contiguous ordinals. Every write runs in a transaction pinned to READ COMMITTED, because under a REPEATABLE READ server or role default the waiting upsert fails with a serialization error. For a UI the History adds `Create` (owner and title, `ErrConversationExists` when taken), `Get`, `Rename`, `List` (one owner, newest update first, keyset pages with an opaque cursor) and `Delete`; `Append` to an unknown ID still starts a conversation without owner, as the `historytest` contract requires. The tests start one embedded PostgreSQL 18 per test binary and give each test its own schema (the jobs harness); the unpacked binaries live in `~/.embedded-postgres-go`, which CI caches, so a run does not pay the 30 s of unpacking under `-race`.

**Consequences.** The nested module is versioned with its own tags (`postgresadapter/vX.Y.Z`); before tagging it, its `go.mod` must require the aikido release that contains the root packages it uses (`llm/budget`, `agent/lockertest`). The justfile lints, tests (with its own coverage gate) and scans both modules. `Delete` racing a running session's `Append` starts the conversation again without owner; callers delete under the session's lock. `List` pages over a sort key that changes on every append, so a conversation updated between two pages can be missed until the first page is reloaded.

---

## ADR-044 - The PostgreSQL Locker holds a session-level advisory lock on its own connection

**Date:** 16.11.2026
**Status:** Accepted

**Context.** Runs of one session must not interleave across replicas. Two designs fit PostgreSQL: a session-level advisory lock held on a connection for the length of the run, or a lease row with an expiry, a heartbeat and a fencing token. `agent.Locker` returns only an unlock function: it cannot tell a run that it lost the lock, and `History.Append` takes no fencing token.

**Decision.** Advisory lock. `Lock` opens a connection of its own from `LockerOptions.ConnConfig` (not from the application's pool), runs `pg_advisory_lock(key)` with the caller's context and returns an idempotent unlock that runs `pg_advisory_unlock` and closes the connection. The key is the first 8 bytes of SHA-256 over a namespace and the session ID. The waiter needs no polling or clock, the server queues waiters, a crashed replica releases its locks with its connection, and nothing expires while a long run is still working. A waiter whose context ends leaves the server's queue at once: pgx sends a cancel request when it drops a connection on a cancelled context, and a test pins it. After connect, one `set_config` statement clears `statement_timeout`, `lock_timeout`, `transaction_timeout`, `idle_session_timeout` and `idle_in_transaction_session_timeout` (those the server knows), which the copied `ConnConfig`, the role or the database may set: they would end a wait while its context lives, or the idle connection that holds the lock. A statement rather than startup parameters, so a session-mode pooler that refuses unknown startup parameters keeps working. Calls for one session ID take turns in the process before they open a connection, so a session costs one connection per replica however many calls wait for it, and `LockerOptions.MaximumConnections` (default 20) caps the lock connections of a Locker; further calls wait in the process on their context. The cap exists because the number of waiters is set by request concurrency, not by configuration: without it, parallel requests could exhaust `max_connections` for every client of the server. `LockerOptions.LockLost(sessionID, err)` is told when the unlock statement fails or finds no lock, the only trace of a lock lost during a run.

**Consequences.** Up to `MaximumConnections` database connections per replica, outside the application's pool; size `max_connections` for replicas times that plus the pools. A cap that is too low makes runs of other sessions wait in the process. A connection lost in the middle of a run releases the lock while the run continues, so another replica can start a run of the same session; a lease would have the same gap without fencing in History. Locks need a direct connection or a session-mode pooler; a transaction-mode pooler (PgBouncer) breaks them. Two session IDs with the same key wait for each other, which costs time, not correctness. `agent/lockertest` is the Locker conformance suite, extracted from the agent package's tests; `LocalLocker` and this Locker both run it.

---

## ADR-045 - A spend budget as a client decorator with a Ledger interface

**Date:** 16.11.2026
**Status:** Accepted (removes the "no spending cap" limit of the Security page)

**Context.** A service that lets users trigger model calls needs a cap per user, per tenant and overall, in real money: providers report the billed cost of each call (`llm.Usage.CostUSD`, ADR-030). The cost is known only after the call, calls run concurrently, and several replicas share the cap.

**Decision.** Package `llm/budget`. `budget.New(&Options{Ledger, Limits, ChargeFailed, CancelledCostUSD, Now})` returns a `Budget`; `Budget.Wrap(client)` returns an `llm.Client` that, before each call, asks `Limits(ctx)` for the limits of the call (`Limit{Key, Period, CapMicroUSD}`, the application derives them from the identity in the context), reads their spend for the current period (`PeriodDay` or `PeriodMonth`, UTC) from the `Ledger` and refuses the call with `ErrBudgetExceeded` when one is at or above its cap; after the call it charges the cost to every limit's account in one `Ledger.Charge`. An `Account` is the key, the period and the period's start: the day and the month that start on the first of a month are two accounts. A call whose context ended before the provider reported its cost is charged `CancelledCostUSD(ctx, model)` when set, since the provider bills what it generated until the stop; nil charges it nothing. Amounts are int64 micro-USD, rounded to the nearest, so sums are exact. Stream and Complete go through an internal `ObservedClient` whose observer charges the call before the stream's channel closes, reusing its handling of abandoned streams and panics; the next call of the same caller sees the charge. The charge runs with the caller's context values but without its cancellation, bounded by 10 s, because a call the caller gave up on was billed anyway. A failed charge goes to the optional `ChargeFailed` callback (the library does not log). `Ledger` is `Spent(ctx, accounts)` and `Charge(ctx, accounts, microUSD)`; `NewMemoryLedger` and `postgresadapter.Ledger` implement it, `llm/budget/ledgertest` is the conformance suite. The Postgres ledger upserts all accounts in one statement ordered by key and period, so two charges of overlapping accounts wait for each other instead of deadlocking, and pins READ COMMITTED. `Budget.Status` returns the limits with their spend for a UI.

**Consequences.** The cap is soft: calls admitted at the same time can push the spend above the cap by what they cost, and a stream abandoned before its usage event is charged only the application's estimate. A usage event the provider had already queued when the caller gave up is charged (ADR-047); one it still sends after that is not seen: `ObservedClient` reports an abandoned call when it closes the caller's channel, so observers that write into the request's wide event or span are done before the handler returns; OpenRouter's stream stops sending on cancellation anyway. A hard cap would need an atomic check-and-reserve in the ledger; it can come later as an optional interface a Ledger implements (`Budget` type-asserts it), without breaking `Ledger`. Calls without a reported cost are not charged; speech is checked but never charged, since the speech endpoint reports no cost. Wrap `budget(observed(provider))`: refused calls then never reach the provider or its metrics. The returned client implements exactly the capabilities `llm.Capability` finds on the wrapped client (ADR-046), each checked and charged, so a caller's type assertion and fallback keep working. Ledger rows grow with keys times periods; `Prune` deletes old periods.

---

## ADR-046 - Decorators expose the wrapped client with Unwrap; llm.Capability finds a capability behind them

**Date:** 16.11.2026
**Status:** Accepted (supplements ADR-042)

**Context.** Optional capabilities (`ImageGenerator`, `SpeechGenerator`, `VideoGenerator`, `Decider`) are interfaces callers type-assert on (ADR-029). A decorator such as `ObservedClient` implements only `Client`, so the capabilities of the client behind it were unreachable through it, and the spend budget (ADR-045) has to wrap both the chat calls and the capabilities.

**Decision.** `ObservedClient.Unwrap() Client` returns the wrapped client, and `llm.Capability[T](client)` walks `client`, `client.Unwrap()`, ... and returns the first that implements `T`, the way `errors.As` walks an error chain. The budget wrapper implements `Unwrap` too and, since Go cannot add methods at run time, returns one of sixteen types: one per combination of the four capabilities the wrapped chain has.

**Consequences.** A call through a capability found behind a decorator skips that decorator: images found behind an `ObservedClient` are not observed, as before. A new capability interface needs a new dimension in the budget wrapper's combinations.

## ADR-047 - An abandoned stream still counts the events its producer already queued

**Date:** 16.11.2026
**Status:** Accepted (supplements ADR-042)

**Context.** OpenRouter's stream is a buffered channel (16 events). When a caller cancels while it has not read the last events, the usage event can already wait in that buffer. `ObservedClient` reported the call at the cancel and drained the rest in the background, so the billed cost was lost to its observers, and to the spend budget (ADR-045), which then charged only `CancelledCostUSD`. With the recommended `budget(observed(provider))` there are two `ObservedClient`s, and the inner one took the queued events without handing them on.

**Decision.** On a cancel, `ObservedClient` first takes the events already queued in the wrapped stream without waiting (at most its buffer size plus one, since a producer that ignores ctx could send forever) and records them, then reports the call and drains the rest in the background as before. When the wrapped client is itself an `ObservedClient`, it reads that stream to its close, since an `ObservedClient` closes at once after a cancel; the inner one, told through the context that its consumer reads to the close, hands the queued events on before it closes, and the event it was offering when the cancel came first.

**Consequences.** Every `ObservedClient` of a chain of directly nested `ObservedClient`s reports the same usage (the budget wraps one, ADR-045); a decorator of another type in between reads like an ordinary caller, so the clients above it can miss the queued usage. A cancelled stream whose end was already queued counts as a success, as one whose last event the caller did not read did already. The report still comes before the caller's channel closes. A usage event the provider produces after the cancel stays unseen.

---

## ADR-048 - The postgresadapter tests run on govengers/postgrestest with a database per test

**Date:** 16.11.2026
**Status:** Accepted (supersedes the test harness part of ADR-043)

**Context.** `postgresadapter/internal/postgrestest` was a copy of the jobs harness: one embedded-postgres instance per test binary on a TCP port, a schema per test with `MigrationV1` applied per test, its own orphan sweep in the OS temp directory. Every govengers library carried such a copy, and a fix in one reached none of the others. `github.com/govengers/postgrestest` is the shared version.

**Decision.** The module's tests use postgrestest directly: a package variable `postgres = postgrestest.New(&Options{Migrate: Statements(MigrationV1), Fingerprint: MigrationV1})`, `TestMain` is `goleak.VerifyTestMain(postgres.Main(m))`, and each test takes `postgres.Pool(t)`, a database copied from the template that `MigrationV1` built once. The copied harness is deleted, not kept as a wrapper: it had one entry point and one caller package. The lock tests that read `pg_locks` or `pg_stat_activity` filter on `current_database()`, since every test database shares the server. The justfile does not run the tests through postgrestest's launcher: the module has one PostgreSQL package, so one server per test binary already is one server per run, and the launcher would only add a `go run` build. The module requires the pseudo-version of postgrestest's main until it is tagged.

**Consequences.** Tables are in `public` of the test's own database instead of a schema of a shared one; the tests themselves did not change. The test binaries reach the server over a Unix socket. The Go test cache keeps hitting: the harness's inputs it sees are `POSTGRESTEST_URL`, `HOME`, `PATH` and pgx's `PG*` variables, none of which change between runs. The unpacked binaries move to `~/.embedded-postgres-go/postgrestest`; the old `~/.embedded-postgres-go/govengers-aikido-postgres-18.3.0` can be deleted on developer machines. The module gains a test dependency on postgrestest; consumers of `postgresadapter` do not build it, since only test files import it.

---

## ADR-049 - Live speech as streaming capabilities, and a hands-free voice.Call with barge-in

**Date:** 18.12.2026
**Status:** Accepted

**Context.** `voice.Pipeline` transcribes a whole clip through a chat model and synthesizes each sentence with a request of its own: two to three seconds from the end of speech to the first sound. A conversation that feels like a phone call needs the transcript at the end of speech and the first sound under a second after it, which only streaming APIs give (measured in an Apple Watch spike on ElevenLabs: transcript about 160 ms after commit, first sound 0.75 to 1.1 s).

**Decision.** Two optional capabilities in `llm`, `LiveTranscriber` and `LiveSpeaker`, with a session interface each (`LiveTranscription`, `LiveSpeech`): PCM only, channels for results, `Err` after the channel closed, `Close` to stop at once. `llm/elevenlabs` implements both on gorilla/websocket, one socket per transcription and per speech, base URL settable for fakes. `voice.Call` builds a hands-free conversation on them and an agent: one loop goroutine owns the state, each turn runs beside it, the call keeps its own history and runs the agent with `RunWithMessages`, so an interrupted reply can be booked as far as it was spoken (aikido's History keeps no cancelled run). Barge-in is decided on the transcript, not on audio energy: a partial pauses, words that are not backchannels stop, a committed backchannel or silence resumes. Events are typed and transport-free; a server maps them to its socket.

**Consequences.** aikido gains a dependency on gorilla/websocket. The barge-in quality rests on the client's echo cancellation. A long tool call is visible as `EventReplyTool`, the seam where a later narrator can keep the caller company. The backchannel list is English and German; other languages pass their own.

---

## ADR-050 - A pause is not the end of a turn: a judged, held reply and a check-in

**Date:** 18.12.2026
**Status:** Accepted (amends ADR-049)

**Context.** v1.3.0 answered every committed stretch of speech. A live call recorded on 18.12.2026 showed the caller's thinking pauses (1.3 to 1.7 s) end the turn every time: the transcriber's silence fallback (0.7 s) commits long before its turn prediction, the agent answered fragments such as "dass du mir", and 7 of 10 replies were talked over. The same kind of recording with the Claude app: replies 0.8 to 1.7 s after the caller's last word (median 0.96 s), and a 2.2 s pause in an unfinished sentence was waited out.

**Decision.**
- A commit ends a stretch, the call decides the turn. The reply starts at the commit but is held (its events buffered, its speech synthesized) for `MaximumTurnWait` (3 s) times (1 - p); words in the hold drop it unheard and join the turn, and speech energy in the caller's audio extends the hold at once (the transcriber's first partial comes 0.3 to 0.5 s after the voice).
- p comes from a `TurnJudge` on the words and, with turn prediction, the transcriber's estimate from the sound: p = words * (0.5 + 0.5 * sound). The decision judge asks a decision model one yes/no question with the caller's words and the agent's last reply (Jev 1.16, 0.15 to 0.27 s); a judge that fails or takes over 1.5 s falls back to a text heuristic. On the recorded voice the words alone took grammatically complete clauses the caller went on after for ends (0.64, 0.77), the sound did not (0.06, 0.39); unfinished stretches scored 0.00 to 0.07 from the sound, ends of turns 0.48 to 0.91.
- Stretches are joined without the transcriber's full stop or ellipsis at the pause and without the capital it started the next one with: with them a decision model judges the joined turn as broken text (0.11 instead of 0.78). The judge also never sees the transcriber's final full stop (an unfinished clause: 0.54 with it, 0.04 without).
- Below `CheckInBelow` (0.25) the call asks whether the caller is done once the hold passed in silence; the answer is read by word lists: yes answers the turn, no/wait says `GoAheadPrompt` and keeps it open, more words continue it.
- Barge-in over an audible reply needs three words instead of two.
- Released as a patch: it fixes the turn taking of `voice.Call`; the added options and events are additive.

**Consequences.** Verified with the caller's own recorded voice: a 30 s turn with six pauses up to 2.2 s is answered once, at its end; a finished question is answered 0.3 to 0.8 s after the commit, and when the hold exceeds the model's latency the answer plays the moment the hold ends. A call makes one decision call per pause. Prompts (check-in, go-ahead) are not part of the history. The hold is measured from the commit, so `TurnTiming` includes it and reports it as `Wait`. The weights and the 3 s are tuned on one speaker in German; `EventTurnDecision` carries both estimates for tuning.

---

## ADR-051 - Voxtral speech in `llm/mistral`: a streamed request per sentence, not the realtime socket

**Date:** 22.12.2026
**Status:** Accepted

**Context.** `voice.Call` speaks through `llm/elevenlabs`. Mistral's Voxtral TTS is a third of the price (OpenRouter lists `mistralai/voxtral-mini-tts-3-1` at 0.000013 USD per character, `elevenlabs/eleven-v4-turbo` at 0.00004), has German preset voices, and its open-weights version `Voxtral-4B-TTS-2603` runs on a local machine. OpenRouter serves Voxtral on `/audio/speech` as a whole clip only: 0.5 to 0.8 s for a sentence of 36 to 50 characters (22.12.2026), so `voice.Pipeline` can use it as it is, but `voice.Call` needs an `llm.LiveSpeaker`. Mistral's API speaks in three ways: `POST /v1/audio/speech` answers JSON with base64 `audio_data`; with `stream: true` server-sent events `speech.audio.delta` (`audio_data`) and `speech.audio.done` (with token usage); and a realtime WebSocket that takes text in pieces. The local servers differ from it and from each other: voxtral-tts-server (Rust) streams server-sent events with the audio in `delta`, always 16-bit PCM; mlx-audio, the one fast enough on Apple silicon, streams the audio itself, chunked; both take `voice` where Mistral takes `voice_id`, and neither has the WebSocket. Mistral documents its own `pcm` as 32-bit float, `llm`'s PCM is 16-bit.

**Decision.**
- A package `llm/mistral` with `NewClient(&Options{APIKey, BaseURL, Dialect, HTTPClient})`. `DialectMistral` (default, needs the key) sends `voice_id` and reads a whole clip from JSON; `DialectOpenAI` sends `voice` and reads the raw audio. The client implements `llm.SpeechGenerator` and `llm.LiveSpeaker`.
- A live speech sends one streamed `/audio/speech` request per `Say`; texts said while one streams are joined into the next request (up to 1000 bytes). The requests run one after the other, so the sound stays in order. The answer is read as server-sent events when it says `text/event-stream` (audio in `audio_data`, `delta` or `audio`), else as chunked audio.
- Mistral is asked for `wav`, whose header says whether the samples are 16-bit or 32-bit float; OpenAI-compatible servers for `pcm`, 16-bit by OpenAI's definition. One decoder turns either into 16-bit mono PCM at 24 kHz and refuses anything else. `Speak` with `Format: "pcm"` goes the same way.
- The realtime WebSocket is not used: no local server has it, and `voice.Call` hands over whole sentences anyway. It is the upgrade path once intonation across sentences matters on Mistral's API.
- No retries, no usage report: prices stay with the caller (ADR-025, `voice.Options.SpeechUSDPerCharacter`); Mistral's done event counts tokens, not money.
- The HTTP status mapping (written out in openrouter, codex and elevenlabs) and the SSE data-line reader (openrouter and codex) moved to `internal/httpstatus` and `internal/sse` first, so the new client calls them instead of adding a copy.

**Consequences.** Verified live on 22.12.2026 against local servers on an M5 Max, two German sentences, the second said after the first sound, transcribed back through OpenRouter: mlx-audio (`mlx-community/Voxtral-4B-TTS-2603-mlx-bf16`) gives the first sound 0.66 to 0.73 s after the first `Say` and runs at 0.35 times real time, word for word; voxtral-tts-server gives it after 0.95 s warm, runs at 1.05 to 1.3 times real time (slower than playback) and sometimes speaks a garbled phrase before the text, with `Speak` too. Mistral's own streaming is tested only against a fake built from its documented events, for want of a key; that `voxtral-mini-tts-3-1` is a model id of Mistral's API is taken from OpenRouter (Mistral's docs name `voxtral-mini-tts-3-0`). Each sentence is a generation of its own, so there is no intonation across sentences, and each pays the time to its first sound (mlx-audio sends its first chunk after its `streaming_interval`, 2 s of sound by default; 0.5 s would bring the first sound to some 0.2 s, but the field is mlx-audio's own and not sent). `llm/elevenlabs` now maps 402 and 408 like the other clients, `llm/codex` a status that is no error at all to `llm.ErrServerError`.

## ADR-052 - Live transcription on a clip model by cutting at pauses

**Date:** 22.12.2026
**Status:** Accepted

**Context.** `voice.Call` needs an `llm.LiveTranscriber`. The best local transcription models (Cohere Transcribe 2, Whisper) take whole clips; mlx-audio serves them on OpenAI's `POST /audio/transcriptions`.

**Decision.** `llm/segmented` cuts the audio with the energy detector `voice.Call` already uses (moved to `internal/voiceactivity`), sends the speech so far every 500 ms of audio for a partial and once more after `SilenceThreshold` for the committed transcript, one request at a time.

- A clip model is fast enough for this: Cohere Transcribe 2 (8 bit, mlx-audio, M5 Max) answers an utterance of a few seconds in about 0.1 s.
- No neural voice detector: it would add a model runtime to the library. Loud noise counts as speech; a noise-suppressing microphone is assumed.
- No turn prediction, so `CommitTurnPrediction` is refused: accepted silently, `voice.Call` would read the missing probability as "not finished" and halve its estimate.

**Consequences.** Every partial transcribes the segment again from its start, so the work grows with the square of its length, bounded by the 30 s segment limit. A transcription request that fails ends the call.
