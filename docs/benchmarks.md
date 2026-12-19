# Benchmarks: how to run them and what they are worth

This document lists the benchmarks in the repository, how to run each one, and
what claims each result can — and cannot — support. For the LongMemEval method
details see [benchmarking.md](benchmarking.md); for the memory feature see
[agentic-memory.md](agentic-memory.md).

The short version: these benchmarks are **regression and scaling checks on
small or synthetic fixtures**, not a leaderboard. None of them measures
end-to-end answer quality (no QA judge), and none is a substitute for measuring
on your own corpus.

## Running the benchmarks

### 1. Hermetic memory eval (fast smoke test)

```sh
go test -tags fts5 -run TestMemoryEval -v ./cmd/qmd/
```

- **What it is:** a seeded 9-note memory corpus (working note, contradiction
  pair, temporal notes, key partitions, distractors) exercising the real
  `runMemoryRecall`, scored on expected-substring rank, budget adherence, and
  latency, A/B against plain FTS (`SearchFTS`).
- **What it reports:** per-case rank (`✓`/`@n`), `tokens_used/budget`, latency
  ms, category Recall@1/@5/MRR, and budget violations (must be 0).
- **Reference result (2026-12-16, `a548f6c`, FTS-only):** 9/9 rank 1, 0 budget
  violations, median 0.23 ms / p95 0.35 ms.
- **Value:** catches regressions in status/plain-document filters, key/kind
  filtering, working-note selection, fetch/filter logic, and budget packing.
  It runs in milliseconds with no embedding backend.
- **Limits:** 9 notes is not a quality benchmark. Queries are keyword-like
  because pure BM25; there is no vector arm; sub-millisecond timings are mostly
  process noise. Extend `memoryEvalCorpus` / `memoryEvalCases` in
  `cmd/qmd/memory_eval_test.go` to add cases.

### 2. LongMemEval retrieval benchmark (quality/retrieval proxy)

See [benchmarking.md](benchmarking.md) for the pinned dataset, ingestion rules,
scoring, and exact commands. The harness lives in
`cmd/qmd/bench_longmemeval_test.go` (run with `-run LongMemEval ./cmd/qmd/`).

- **What it is:** LongMemEval haystack sessions ingested as memory notes, with
  `fts`, `memory`, and optional `memory-vec` arms, scored on session-level
  Recall@1/5/10, NDCG@10, latency p50/p90, and budget violations.
- **Value:** measures retrieval ranking on a fixed public dataset; useful for
  comparing retrieval changes (BM25/vector/rerank/ingestion) and catching
  regressions when the dataset and config are unchanged.
- **Limits:** metrics are retrieval proxies only, not QA accuracy; session-level
  credit is optimistic vs turn-level; the `fts` narrative can under-retrieve
  conversational questions because FTS5 AND-matches all terms; ingestion and
  embeddings dominate wall time (tens of minutes on S tier). Historical run
  tables live in the local gitignored `history/Benchmarked.md` and are not
  tracked in git; re-run to compare on current code. Model choice strongly
  affects retrieval/latency numbers, so reported results should name the
  embedding/rerank model and endpoint used; this doc reports what we measured,
  not a recommended model.

### 3. Synthetic vector-search benchmark (scaling and retention)

```sh
go test -tags fts5 ./internal/store/ -run '^$' \
  -bench BenchmarkSearchVectorsBrute -benchtime 10x
```

Runs sub-benchmarks for 1k/10k/100k documents (dense, sparse, collection
filtered). Use `-benchtime` larger than 10x when comparing timings; start with
10x to confirm the harness works.

- **What it measures:** query elapsed time, allocation churn (`allocs/op`,
  `B/op`), and `retainedB` (live heap delta after GC before/after the loop —
  expected near zero, since search streams and keeps only a K-document heap).
- **Reference results (2026-12-16, `a548f6c`, dense, 10x, go1.27.5/linux amd64):**

  | docs | ns/op (ms) | B/op | allocs/op | retainedB |
  |---:|---:|---:|---:|---:|
  | 1,000 | 2.26 ms | 199,494 | 9,180 | ~0 (-2,872) |
  | 10,000 | 23.0 ms | 1,855,496 | 90,180 | ~0 (-2,792) |
  | 100,000 | 447 ms | 18,415,601 | 900,180 | ~0 (-2,264) |

- **Value:** catches plan regressions (the query plan is asserted separately in
  `TestSearchVectorsStreamingPlan`: no TEMP B-TREE on dense/sparse/filtered
  shapes, with and without `ANALYZE`), checks live-heap retention stays flat,
  and shows scaling slope. Run the 100k EQP assertion with
  `QMD_LARGE_EQP=1 go test -tags fts5 -run TestSearchVectorsStreamingPlan ./internal/store/`.
- **Limits:** single-machine CPU/OS/SQLite-version numbers; synthetic tiny
  documents; allocation churn scales with rows scanned (driver row copies),
  not retained search state; not an end-to-end search benchmark (no HTTP/MCP,
  query embedding, snippets, or fusion).

### 4. Index size and process memory

There is no fixed "index is X% of corpus" or "query uses Y% of index"
advertised here because both depend heavily on document size, chunking,
embedding dimension, and tokenization. What is predictable:

- **Vector/blob share:** each chunk stores one `4 × dim` byte vector. With the
  default 768-dimension model that is about 3 KB per chunk. Chunks have a
  3200-byte budget with 15% overlap, so long documents add roughly
  `(4 × dim) / (3200 × 0.85)` bytes of vectors per content byte (~1.1× at 768
  dims). Short documents (≤3200 bytes) are one chunk regardless of length, so a
  1 KB note can have ~3× its text size in vectors.
- **Content + FTS:** SQLite stores content once plus the FTS5 token index and
  several indexes/triggers; the FTS share depends on token count and vocabulary.
  Expect the on-disk index to be on the order of the corpus size to a few times
  the corpus size once embeddings exist; the exact ratio is corpus-specific.
- **Query memory:** search streams in a documents-first order, keeps at most K
  winning documents plus one scanned row in memory, and memory recall caps
  fused fetch at 512 hits per leg (default is `max(K*4, 40)`), so query live
  memory is governed by result count/snippet/body sizes rather than index size.
  Embedding runs buffer 32 texts and at most 16 documents / 8 MiB of vector
  bytes per group commit. Indexing holds the collection's path list and up to
  ~8 MiB of changed-content ops per group plus one read file.
- **How to measure your own corpus:**

  ```sh
  du -sb <collection dirs>                      # corpus bytes
  du -sb <index.sqlite> <index.sqlite>-wal      # index bytes (WAL is transient)
  # index size as % of corpus = index bytes / corpus bytes * 100
  /usr/bin/time -v qmd query "your query"       # "Maximum resident set size"
  ```

  Lossy formats/frontmatter and how much you embed (all chunks vs. subset)
  will move the result. Record the model, dimension, document count, and corpus
  bytes alongside any number you publish.

### 5. Binary size

`make build` defaults to a stripped binary (~15 MB on linux/amd64 with the
current Go toolchain and CGO SQLite) via `-ldflags "-s -w"`. `make
build-unstripped` keeps the symbol table and DWARF debug info (~22 MB) for
debuggers/profilers. Removing the optional local GGUF backend did not change
the size because GGUF code was behind the `gguf` build tag and was never
compiled into the default binary; the remaining size is largely Go runtime +
embedded SQLite/CGO (+ ~7 MB debug/symbol info when unstripped). Check with:

```sh
make build && ls -lh qmd
```

## What benchmarks realistically provide

- **Regression detection, not product truth.** Compare the same benchmark on
  two commits on one machine; do not present a single run as a general
  performance or quality claim.
- **State the limiter and spread.** Report repeat count, median and spread, and
  whether time was dominated by local CPU, disk, or the embedding API/network
  (LongMemEval and `qmd embed` are usually endpoint-bound).
- **Match the benchmark to the question.** Use Hermetic eval for filtering and
  budget logic, vector benchmarks for streaming-plan/heap behavior, LongMemEval
  for retrieval ranking proxies, and your own corpus for size/memory ratios.
- **Do not claim QA accuracy from retrieval metrics.** LongMemEval recall/NDCG
  says whether the evidence session was retrieved, not whether an agent would
  answer correctly.
- **Fixtures are small and biased.** The 9-note eval is a smoke test; synthetic
  vector corpora are uniform tiny docs; synthetic timings exclude query
  embedding latency unless you run the full command against an endpoint.
