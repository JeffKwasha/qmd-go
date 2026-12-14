# Agentic memory (prototype)

Context-limited agentic memory for qmd-go: a project writes memories into a
markdown directory hierarchy that qmd indexes; agents load only what they
need through a token-budgeted recall. Design note:
`tools/qmd-agentic-memory.md` in the KB vault.

**Status: prototype on branch `feat/agentic-memory`.** Not in `main`, not
installed. Memories are plain files — the index is a derived cache.

## Layout

```
<project>/
  memory/                          # $QMD_MEMORY_DIR or --dir
    working.md                     # kind=working, auto-included first
    episodic/2026-12-14-x.md
    semantic/y.md
    procedural/z.md
    keys/<key>/episodic/...        # key partitions: isolated memory spaces
```

`--key <k>` writes under `keys/<k>/<kind>/`. Different keys hold different
memories in one tree / one collection; recall filters by key. For remote
MCP callers, partition isolation is enforced by the existing bearer-key
auth groups on the HTTP server.

## Write

```bash
qmd memory add --kind episodic --title "Editor choice" --tags editor \
  --body "We switched ..." [--key alice] [--supersedes qmd://...] \
  [--dir ./memory] [--no-index]
# body may also come from stdin
```

Frontmatter written: `type: memory`, `kind`, `key`, `created`, `updated`,
`model: beam-free`, `tags`, `scope`, `source`, `supersedes`, `status: active`.
The file is the source of truth; `qmd update` recovers from any crash.

## Recall

```bash
qmd memory recall "editor standard" --budget 2000 --key alice \
  --kind episodic --status active --since 2026-01-01 --json
```

- Hybrid search (BM25 + vectors when embedded) over all indexes, then
  frontmatter filters (key / kind / status / updated date range).
- Working memory is packed first, then hits in rank order, deduped by file.
- **Hard budget**: tokens estimated as chars/4; the bundle never exceeds
  `--budget` (0 = 2000). First-overflow clips a centred snippet (flagged
  `truncated`). Output reports `tokens_used` and `omitted[]`.
- Default status filter is `active`, so superseded notes stay out unless
  you ask (`--status ""` = any, `--status superseded` = history).

MCP: `memory_store` and `memory_recall` tools on the existing qmd server
(both stdio and streamable HTTP).

## Benchmark

Hermetic (temp SQLite, FTS5 only — no embedding backend needed):

```bash
go test -tags fts5 -run MemoryEval -v ./test/
```

Seeded corpus (9 notes: working, a contradiction pair, temporal set,
key alice/bob, distractors) scored on Recall@1/@5, MRR, budget adherence,
latency — memory recall A/B vs plain FTS `query`. Current result:
9/9 at rank 1, 0 budget violations, ~0.2 ms median (FTS path; vectors are
additional). Natural-language queries with stopwords return empty on pure
BM25 (FTS5 AND-matching) — the hybrid path handles those once embeddings
are available; the bench deliberately uses keyword queries for the
hermetic run. Extend `test/memory_eval_test.go` `cases`/`corpus` to iterate.

## Not yet

- Folder summaries (RAPTOR-tier), LLM contradiction detection at store
  time, proactive surfacing primitive — Phases 2–3 in the design note.
- Vector A/B: set `QMD_MEM_EVAL_VECTORS=1` once an embedding endpoint is up.
