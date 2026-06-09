# Golem: A Lightweight Go Language Server

This document is the working blueprint for building a faster, narrower Go
language server inspired by `gopls` and Salsa. The goal is not to clone every
`gopls` feature. The goal is to make the hot editing loop feel instant in large
repositories by doing less work, doing it later, and caching smaller facts.

## Product Goal

Golem should optimize for the operations developers notice dozens of times per
minute:

- Open a large workspace without blocking on a full semantic model.
- Type inside a function body without invalidating unrelated packages.
- Ask for completion, hover, symbols, or definition near the cursor with low
  tail latency.
- Keep memory bounded by storing summaries for closed files and richer state
  only for hot open files.

The first version should intentionally leave some broad workspace features to
`gopls`: whole-repo rename, heavy analyzers, deep code actions, and exact parity
for unusual build layouts.

## Lessons From gopls

The useful pieces to borrow:

- `Session -> View -> Snapshot -> Cache` is a good mental model for separating
  client state, workspace configuration, immutable revision state, and shared
  caches.
- `parsego.Header` versus `parsego.Full` is exactly the right split. Many LSP
  features need only package clauses, imports, and declarations.
- The parse cache is worth copying conceptually: parse results are keyed by file
  identity and parser mode, with LRU eviction and stable `token.Pos` handling.
- `typeCheckBatch` is a strong pattern for request coalescing. Multiple editor
  requests should share in-flight parse/type work.
- Shallow export data is the right dependency boundary. Most requests should
  inspect imported packages through compact summaries, not by rechecking source.
- Machine-global persistent caches matter for export data, type refs, analysis
  facts, and module-cache indexes.

The parts to avoid in the first design:

- Package-wide invalidation for edits that only touch function bodies.
- Eager diagnostics or analysis for the whole workspace.
- Long-lived `go/types` object graphs as the main cache value.
- Full `go/packages` parity before the fast path has proved itself.
- Heavy module-cache scanning on the foreground request path.

## Salsa-Inspired Model

Salsa's core idea is a demand-driven graph of memoized queries. Inputs change;
queries are marked dirty; values are recomputed or revalidated only when a user
request asks for them.

For Golem, use a small custom Go query engine instead of trying to port Salsa:

```go
type Revision uint64

type Query[K comparable, V any] interface {
    Get(ctx context.Context, db *DB, key K) (V, error)
}

type DB struct {
    rev   Revision
    input *InputStore
    deps  *DepGraph
    memo  *MemoStore
}
```

Each query records child queries used during execution. On file edits, direct
inputs advance their revision. Dependent query results become suspect, but they
are revalidated lazily. If a query's dependencies produce the same stable hashes,
the query stays green without rebuilding its value.

## Identity Model

Use compact stable IDs internally:

- `FileID`: canonical URI plus workspace identity.
- `PackageID`: import path plus build configuration plus test variant marker.
- `ModuleID`: module path plus root directory.
- `SymbolID`: package ID plus declaration path plus optional receiver identity.
- `BuildConfigID`: `GOOS`, `GOARCH`, tags, cgo, module/workspace mode.

Avoid using file paths or import paths directly as deep cache keys. Convert them
to IDs early and keep canonical string data in intern tables.

## Query Graph

Start with these query families:

- `FileContent(FileID) -> []byte`
- `FileHash(FileID) -> Hash`
- `ParseHeader(FileID) -> Header`
- `ParseFull(FileID) -> ParsedFile`
- `FileImports(FileID) -> []ImportDecl`
- `FileDeclIndex(FileID) -> DeclIndex`
- `PackageFiles(PackageID) -> []FileID`
- `PackageHeader(PackageID) -> PackageHeader`
- `PackageDeclIndex(PackageID) -> PackageDeclIndex`
- `PackageExportSurface(PackageID) -> ExportSurface`
- `PackageTypeEnv(PackageID) -> TypeEnv`
- `DefinitionAt(PositionKey) -> Location`
- `HoverAt(PositionKey) -> Hover`
- `CompletionAt(PositionKey) -> CompletionList`
- `FileDiagnostics(FileID) -> []Diagnostic`
- `PackageDiagnostics(PackageID) -> []Diagnostic`

The important design rule: syntactic queries must not depend on semantic
queries. Semantic queries may depend on syntax and export surfaces. Workspace
queries should be requested explicitly, not as a side effect of opening a file.

## Parsing Strategy

Use three tiers:

- Header parse: package clause, imports, build tags, and coarse top-level spans.
- Declaration parse: top-level declarations, signatures, receiver names, field
  names, doc comments, and exported/local symbol summaries.
- Full parse: complete AST, used only for hot files or features that need bodies.

Implementation options:

- Use `go/parser` first for correctness and speed of delivery.
- Add a custom scanner-backed header parser later if profiling shows parser cost
  dominates large-file operations.
- Keep parser mode in the query key so `Header`, `Decls`, and `Full` cache
  independently.

## Semantic Strategy

The MVP semantic layer should be package-local:

- Type check the current package on demand.
- Load direct imports through `ExportSurface` or shallow export data.
- Prefer package-local answers for definition, references, hover, and completion.
- Defer whole-workspace references and rename.

For dependencies, store a compact export surface:

```go
type ExportSurface struct {
    PackageID PackageID
    Name      string
    Hash      Hash
    Symbols   []ExportedSymbol
    Imports   []PackageID
}

type ExportedSymbol struct {
    ID        SymbolID
    Name      string
    Kind      SymbolKind
    Signature string
    DocHash   Hash
}
```

The export surface hash is the dependency invalidation boundary. If a function
body changes without changing the package export surface, downstream packages
should stay green.

## Cache Layers

Use three cache tiers:

- Hot memory cache: open files, recently queried parsed ASTs, package-local type
  environments, completion context.
- Warm memory summaries: headers, declaration indexes, package membership, export
  surface hashes.
- Disk cache: declaration indexes, export surfaces, module-cache indexes, and
  optionally package diagnostics.

Cache keys must include:

- Golem cache schema version.
- Go version.
- Build configuration ID.
- File content hash or package membership hash.
- Query-specific options.

Avoid persisting raw `go/types` graphs in the first version. Persist compact
summaries and rebuild rich objects only for hot requests.

## Workspace Discovery

Workspace discovery should be its own subsystem, not hidden inside semantic
queries.

Responsibilities:

- Track module roots from `go.mod` and `go.work`.
- Maintain directory-to-package candidates.
- Map files to package IDs under a build configuration.
- Watch changes to build tags, `go.mod`, `go.work`, and file create/delete.
- Keep generated/vendor/testdata filtering explicit and configurable.

Foreground LSP requests should use the latest known workspace map. Expensive
rediscovery can run in the background unless the current file cannot be mapped.

## LSP Feature Order

MVP:

- Initialize/shutdown.
- `textDocument/didOpen`, `didChange`, `didClose`.
- Parse diagnostics.
- Document symbols.
- Workspace symbols from declaration indexes.
- Same-file and same-package go-to definition.
- Current-module cross-package definition for imported exported declarations.
- Standard-library definition locations from `GOROOT/src`.
- Dependency-module definition locations from version-aware local/module
  `replace` targets and the module cache.
- `go.work` sibling-module definition and import-path completion.
- Vendor directory definition and import-path completion.
- Generated-file filtering and deleted-file reconciliation for recursive
  workspace scans.
- LSP `workspace/didChangeWatchedFiles` handling for client-reported file
  create/change/delete events.
- Package-local references through `go/types` object identity.
- Package-local rename as a workspace edit over object-identity references.
- Syntactic completion from package declarations.
- CLI query mode for the same core use cases: definition, references, rename,
  hover, completion, diagnostics, document symbols, workspace symbols, and
  optional query stats.

Next:

- Selected analyzers behind an opt-in setting.

Later:

- Whole-workspace references and rename.

## Proposed Package Layout

```text
cmd/golem/             CLI query tool and stdio LSP launcher
cmd/golem-ls/          LSP server entrypoint
internal/lsp/          JSON-RPC protocol glue and request routing
internal/db/           Revisioned query database
internal/query/        Query implementations and keys
internal/file/         Overlays, file IDs, content hashes
internal/parse/        Header/declaration/full parsing
internal/workspace/    Module, package, and build config discovery
internal/index/        Declaration, symbol, import, and module-cache indexes
internal/semantic/     Type checking, export surfaces, hover/definition logic
internal/cache/        Memory and disk cache implementations
internal/trace/        Timings, counters, and debug endpoints
```

Keep `internal/lsp` thin. Most request handlers should translate protocol
objects into query keys and call `db.Get`.

CLI examples:

```sh
go run ./cmd/golem definition --file ./main.go --line 12 --column 8 --stats
go run ./cmd/golem completion --file ./main.go --line 12 --column 8
go run ./cmd/golem diagnostics --file ./main.go
go run ./cmd/golem workspace-symbols --root . --query Handler
go run ./cmd/golem serve
```

## Performance Contract

Set targets early:

- First document symbols for a large file: under 30 ms warm, under 100 ms cold.
- Completion after a function-body edit: under 50 ms p95 in hot package.
- Function-body edit invalidates no downstream packages when export hash is
  unchanged.
- Idle memory should scale with open files plus summaries, not full workspace
  type state.
- No foreground request should scan the full module cache.

Benchmark scenarios:

- Medium single-module project.
- Large monorepo with thousands of packages.
- Repository with large generated files.
- Heavy test package layout.
- Repeated rapid edits in one hot file.

## Milestones

1. Skeleton server and DB:
   Implement LSP lifecycle, file overlays, revision tracking, query memo tables,
   and dependency recording.

2. Fast syntax layer:
   Implement header/full parse queries, declaration indexes, parse diagnostics,
   document symbols, and same-file definition.

3. Package index:
   Implement workspace discovery, package membership, package declaration index,
   workspace symbols, and same-package definition.

4. Package-local semantics:
   Add package type checking on demand, direct local hover, type diagnostics, and
   request coalescing for concurrent semantic requests.

5. Export surfaces:
   Persist compact package export surfaces, use export hashes for invalidation,
   and answer direct-import completion/definition from summaries.

6. Performance hardening:
   Add tracing, benchmark harnesses against `gopls`, cache eviction policy, and
   background warmup for hot packages.

## Open Design Questions

- Should the first type checker use `go/types` directly, or should it wrap
  `go/packages` for correctness while the rest of the system stabilizes?
- How much of `parsego` should be copied conceptually versus reimplemented with
  public APIs?
- What is the minimum export surface that gives useful completion and hover
  without rebuilding imported `types.Package` values?
- How strict should build-tag and test-variant parity be in the MVP?
- Should disk cache be local to the workspace first, then later machine-global?

## Near-Term Decision

Start with a small custom query engine and public Go APIs. Use `go/parser`,
`go/ast`, `go/token`, and `go/types` directly for the first implementation.
Avoid relying on `gopls/internal` packages because they are internal and will
make the project brittle.

The first proof point should be simple and measurable: after editing inside a
function body, document symbols and same-package completion should be served
without rechecking or rescanning unrelated packages.

## gopls Gap Tracker

Use this section as a living checkpoint. After each implementation pass, update
what Golem shares with `gopls`, where it intentionally diverges, and what is
still missing before the divergence is meaningful in real projects.

Current shared ground:

- Both systems keep editor overlays as direct inputs.
- Both systems cache parsed syntax and package-derived facts.
- Both systems use immutable-ish request state rather than mutating feature code
  directly from every LSP handler.
- Both systems aim to avoid recomputing downstream work for local edits when the
  public package shape did not change.

Current Golem divergence:

- The central abstraction is a generic hash-validated query graph.
- Query results record the exact input/query hashes they used.
- Concurrent requests for the same uncached query are coalesced through the DB's
  inflight table, so one leader computes while waiters reuse the same result.
- The DB records per-query hit, miss, coalesced-wait, error, compute-time, and
  wait-time counters, exposed as a snapshot API for tracing and gap checks.
- LSP features are being built as composed queries from the start.
- The first package index is intentionally small and foreground-friendly:
  package membership scans the current package directory on demand, without a
  `go/packages` load or a whole-workspace metadata graph.
- Package identity now includes module root, file directory, package name, and a
  package variant plus a build configuration composed from `GOOS`, `GOARCH`,
  `CGO_ENABLED`, and build tags supplied through initialization options.
- Package file membership now filters open and closed same-directory files using
  `//go:build` constraints and filename suffix constraints such as `_linux.go`
  and `_linux_amd64.go` against the active build configuration.
- Open editor buffers take precedence over disk content, while closed files are
  refreshed from disk and removed from the in-memory file set when deleted.
- `workspace/symbol` is implemented as an explicit on-demand query: it captures
  LSP workspace roots from initialization, recursively scans Go files under
  those roots, skips heavy directories such as `vendor`, `.git`, and `testdata`,
  filters standard `Code generated ... DO NOT EDIT.` files from recursive
  indexes, reconciles deleted disk files, and returns matching declaration
  summaries.
- Client-reported `workspace/didChangeWatchedFiles` events refresh disk-backed
  files, preserve open overlays, remove deleted files, and clear memoized query
  results so disk-only metadata such as `go.mod` and `go.work` is re-read.
- `textDocument/completion` is implemented as a package-local syntactic query:
  it extracts the prefix at the cursor, reads package declarations through the
  same package index as definition, de-duplicates labels, and respects build
  constraints, enriches local symbols with package-local `go/types` details,
  and assigns simple kind-ranked sort keys before returning completion items.
- Selector completion for direct imports now handles expressions like `fmt.Pr`
  by resolving the file-local qualifier to an import path, then reusing a compact
  `semantic.exportSurfaceForImportPath` query across files before filtering its
  exported scope names by prefix.
- Import-path export surfaces are now persisted as schema-versioned JSON under
  Golem's export-surface cache, with best-effort writes so cache permissions do
  not break foreground completion. Cache records include schema version, Go
  runtime version, and import-path metadata before a disk hit is accepted.
- Import string completion now merges cached `semantic.standardImportPaths`
  results from `GOROOT/src` with cached local module package paths derived from
  `go.mod` and `go.work`, vendored package paths under the current module's
  `vendor` directory, plus dependency package paths from version-aware local or
  module `replace` targets and required modules already present in the module
  cache. It does not invoke `go list` or scan unrelated module-cache roots on the
  foreground path.
- `textDocument/publishDiagnostics` now reports parser syntax errors plus
  package-local `go/types` errors after open/change/close, without running
  analyzers or whole-workspace diagnostics.
- `textDocument/hover` now runs a package-local `go/types` check on demand and
  returns local object/type information without building a workspace-wide
  semantic graph.
- Package file membership recognizes regular packages, internal test variants,
  and external `_test` packages.
- Declaration summaries for functions ignore body spans, so implementation-only
  edits do not change the declaration index hash.

Current gopls advantages:

- Real package identity across modules, workspaces, build tags, test variants,
  cgo, generated files, and custom package drivers.
- Mature type checking, diagnostics, imports, completion, references, rename,
  analyzers, and persistent export/analysis caches.
- Sophisticated invalidation around package handles, metadata graphs, shallow
  export data, and type reference reachability.

Next divergence checkpoints:

- Declaration indexes should remain green when an edit only changes function
  bodies.
- Package export-surface hashes should become the dependency boundary for
  downstream packages.
- Type checking should be demand-driven and package-local before broader
  workspace operations run.
