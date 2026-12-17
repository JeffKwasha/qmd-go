# Roadmap

Forward-looking work items. Design docs under `docs/` describe the current
system; this file tracks what comes next. GitHub Issues are disabled on this
repository, so items live here until they are completed or split into PRs.

## Codebase review and hardening

- **Boilerplate and template leftovers:** audit CI/release configuration, docs
  claims, copied helpers, unused flags/build tags, and stale references for
  things that do not apply to this tool.
- **Best practices for a local search tool:** review SQLite/cgo portability,
  index/WAL defaults, error handling, concurrency, cross-platform builds, and
  CLI/MCP behavior against similar local-first search tools.
- **Form and structure:** brainstorm the right package boundaries (`cmd`,
  `internal/store`, `indexer`, `llm`), responsibilities, API-only embedding
  seams, configuration layout, and testing seams for qmd-go.

## CI and release

- GitHub Actions has no recorded runs on the repository; verify workflow
  triggers/settings so CI actually gates changes. The release workflow uses
  native cgo runners and needs an actual run to validate its artifacts.

## Operational follow-ups

- Record the embedding model at first committed vector rather than run end so
  a mid-loop fatal error cannot leave it unrecorded.
- Validate grouped indexer writes/WAL behavior against a large real index.
- Add a checked-in quality corpus for reranking; publish real-corpus index
  size and memory ratios using the methodology in `docs/benchmarks.md`.
