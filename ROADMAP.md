# Roadmap

Forward-looking work items. Design docs under `docs/` describe the current
system; this file tracks what comes next. GitHub Issues are disabled on this
repository, so items live here until they are completed or split into PRs.

## Release sequence

**1.5.0** is the public feature release: MCP HTTP/federation, federated memory,
optional external rerank, accuracy fixes, and the API-only embedding backend.
**2.0** is reserved for the full codebase design/rework pass below.

## Design and simplification (first)

- **High-level design and simplification pass:** before hardening or security
  work, step back and simplify the whole shape. Look for duplication between
  CLI, HTTP/MCP server, and store paths; remove inappropriate boilerplate and
  template leftovers; review package boundaries (`cmd`, `internal/store`,
  `indexer`, `llm`, `config`), responsibilities, API-only embedding seams,
  configuration layout, and testing seams. Prefer KISS/DRY.
- **Thin remote and CLI paths:** the HTTP/MCP server and CLI commands should
  stay thin wrappers over shared core logic. Test the core (store, search,
  embed, cleanup, memory, federation, rerank) thoroughly; don't chase coverage
  of server/CLI glue that only forwards calls.
- **Local-search-tool best practices:** review SQLite/cgo portability, WAL
  defaults, error handling, concurrency, cross-platform builds, and CLI/MCP
  behavior against similar local-first tools.

## Hardening and security (after the design pass)

- Review HTTP MCP auth, mounts, key handling, path validation, and config
  parsing for security and failure modes.
- Add targeted tests for any behavior that survives the simplification pass
  and carries real risk.

## CI and release

- GitHub Actions has no recorded runs on the repository; verify workflow
  triggers/settings so CI actually gates changes. The release workflow uses
  native cgo runners and needs an actual run to validate its artifacts.

## Operational follow-ups

- Record the embedding model at first committed vector rather than run end so
  a mid-loop fatal error cannot leave it unrecorded.
- Use the LongMemEval S-tier benchmark (26,500 notes; local results in
  `history/Benchmarked.md`, method in `docs/benchmarking.md`) as the
  large-corpus retrieval/rerank reference; re-run it on ranking or embedding
  changes. Publish index-size and memory ratios for a real corpus using the
  methodology in `docs/benchmarks.md`.
- Validate grouped indexer writes/WAL behavior at large index scale.
