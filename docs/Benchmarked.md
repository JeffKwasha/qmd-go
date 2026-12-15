# Benchmarked — qmd-go agentic memory (LongMemEval retrieval)

Results log for the benchmark specified in [benchmarking.md](benchmarking.md).
Append-only: one block per run. Retrieval metrics only (session-level
Recall@k / NDCG@10 vs `answer_session_ids`); **not** QA accuracy. Abstention
questions excluded from scoring and counted.

## Run 1 — 2026-12-14 · oracle tier · FTS-only

| Field | Value |
|---|---|
| Branch / commit | `feat/agentic-memory` @ `384fb00` (+ harness changes, uncommitted at run time) |
| Dataset | `longmemeval_oracle.json` (xiaowu0162/longmemeval-cleaned @ `98d7416c…`), 15,388,478 bytes |
| Dataset sha256 | `821a2034d219ab45846873dd14c14f12cfe7776e73527a483f9dac095d38620c` |
| Arms | `fts`, `memory` (identical pre-embeddings: FTS-only store) |
| Embedding model | `n/a (FTS-only)` — endpoint down (`llama-swap`) |
| Scored / abstention excluded | 470 / 30 (of 500) |
| Budget violations | 0 |

| Category | n | Arm | R@1 | R@5 | R@10 | NDCG@10 | p50 ms | p90 ms |
|---|---:|---|---:|---:|---:|---:|---:|---:|
| knowledge-update | 72 | fts / memory | 0.215 | 0.299 | 0.299 | 0.329 | 0.3 | 0.5 |
| multi-session | 121 | fts / memory | 0.029 | 0.035 | 0.035 | 0.042 | 0.3 | 0.4 |
| single-session-assistant | 56 | fts / memory | 0.018 | 0.018 | 0.018 | 0.018 | 0.3 | 0.4 |
| single-session-preference | 30 | fts / memory | 0.133 | 0.133 | 0.133 | 0.133 | 0.2 | 0.3 |
| single-session-user | 64 | fts / memory | 0.344 | 0.344 | 0.344 | 0.344 | 0.2 | 0.3 |
| temporal-reasoning | 127 | fts / memory | 0.020 | 0.024 | 0.024 | 0.030 | 0.3 | 0.4 |
| **OVERALL** | **470** | **fts / memory** | **0.103** | **0.119** | **0.119** | **0.127** | **0.3** | **0.4** |

Note: oracle haystacks contain evidence sessions only (plus distractors per
question ≈ 2 sessions/question here). Ranking quality is measured without
full-distractor noise; the S tier below is the publishable number.

## Run 2 — 2026-12-14 · S tier (full haystacks) · FTS-only

| Field | Value |
|---|---|
| Branch / commit | `feat/agentic-memory` (harness changes committed with this file) |
| Dataset | `longmemeval_s_cleaned.json` (xiaowu0162/longmemeval-cleaned @ `98d7416c…`), 277,383,467 bytes |
| Dataset sha256 | `d6f21ea9d60a0d56f34a05b609c79c88a451d2ae03597821ea3d5a9678c3a442` |
| Arms | `fts`, `memory` (FTS-only store; memory arm = hybrid path with no vectors present) |
| Embedding model | `n/a (FTS-only)` |
| Scored / abstention excluded | 470 / 30 (of 500) |
| Empty FTS results (`empty_fts`) | **393 / 470 (84%)** — FTS5 AND-matching returns nothing for most natural questions |
| Budget violations | 0 |
| Wall time | 8m51s |

| Category | n | R@1 | R@5 | R@10 | NDCG@10 | p50 ms | p90 ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| knowledge-update | 72 | 0.208 | 0.299 | 0.299 | 0.324 | 1.0 | 1.7 |
| multi-session | 121 | 0.027 | 0.035 | 0.035 | 0.041 | 0.8 | 1.3 |
| single-session-assistant | 56 | 0.018 | 0.018 | 0.018 | 0.018 | 1.5 | 2.5 |
| single-session-preference | 30 | 0.067 | 0.100 | 0.133 | 0.098 | 1.1 | 1.7 |
| single-session-user | 64 | 0.328 | 0.344 | 0.344 | 0.338 | 0.8 | 1.4 |
| temporal-reasoning | 127 | 0.017 | 0.024 | 0.024 | 0.028 | 1.0 | 1.8 |
| **OVERALL** | **470** | **0.095** | **0.117** | **0.119** | **0.122** | **0.9** | **1.8** |

(Both arms identical: with no embeddings in the store, `memory_recall`'s
hybrid search degenerates to the FTS arm, and its frontmatter filter
(`key=longmemeval`, `status=active` default) passes every ingested note.)

## Run 3 — 2026-12-14 · S tier · vectors (summary ingestion)

| Field | Value |
|---|---|
| Branch / commit | `feat/agentic-memory` (serial-embed + DRY ingestion fixes) |
| Dataset | `longmemeval_s_cleaned.json` @ `98d7416c…`, sha256 `d6f21ea9…` (same as Run 2) |
| Arms | `fts`, `memory`, `memory-vec` (memory ≡ memory-vec: store embedded before both) |
| Embedding model | `embeddinggemma-2` via llama-swap (`OLLAMA_HOST=http://localhost:8123/v1`, `QMD_EMBED_BACKEND=api`) |
| Ingestion | **Summary notes**: one condensed session note (≤1200 chars), ~53 embeds/question (Run 2 used full-turn files) |
| Scored / abstention excluded | 470 / 30 |
| Budget violations | 0 |
| Wall time | 34m24s |

| Category | n | Arm | R@1 | R@5 | R@10 | NDCG@10 | p50 ms | p90 ms |
|---|---:|---|---:|---:|---:|---:|---:|---:|
| knowledge-update | 72 | fts | 0.014 | 0.021 | 0.021 | 0.022 | 0.5 | 0.8 |
| | | memory | 0.389 | 0.819 | 0.875 | 0.806 | 51.6 | 59.6 |
| multi-session | 121 | memory | 0.361 | 0.862 | 0.928 | 0.868 | 49.7 | 57.1 |
| single-session-assistant | 56 | memory | 0.982 | 0.982 | 1.000 | 0.988 | 61.2 | 63.2 |
| single-session-preference | 30 | memory | 0.600 | 0.833 | 0.933 | 0.770 | 49.9 | 59.2 |
| single-session-user | 64 | memory | 0.469 | 0.625 | 0.734 | 0.589 | 49.0 | 55.5 |
| temporal-reasoning | 127 | memory | 0.389 | 0.795 | 0.924 | 0.814 | 53.1 | 64.0 |
| **OVERALL** | **470** | **fts** | **0.005** | **0.006** | **0.006** | **0.007** | **0.6** | **1.0** |
| | | **memory** | **0.477** | **0.818** | **0.901** | **0.814** | **51.6** | **62.2** |

Vectors: R@5 0.117 → **0.818** (+70 pts vs Run 2 FTS). FTS on summary
notes collapses to ~0 (465/470 empty) — summaries strip the lexical
overlap FTS needs; vectors carry the run. Latency ~52 ms p50 (vector
search + embed-query), still interactive.

## Run 4 — 2026-12-14 · S tier · jina-v5 embed + jina-tiny rerank

| Field | Value |
|---|---|
| Branch / commit | `feat/agentic-memory` (rerank stage `6b69720`) |
| Dataset | `longmemeval_s_cleaned.json` @ `98d7416c…`, sha256 `d6f21ea9…` |
| Arms | `memory` (≡ `memory-vec`); rerank on (QMD_RERANK_MODEL set) |
| Embedding model | `jina-v5-small-text-matching` (llama-swap API) |
| Reranker | `jina-reranker-v1-tiny-en`, top-20 |
| Ingestion | Summary notes (as Run 3) |
| Scored / abstention excluded | 470 / 30 |
| Budget violations | 0 |
| Wall time | 88m19s (embedding-bound, serial) |

Subset A/B (30q) that selected this config: jina-v5 embed R@5 0.800 >
gemma+q3-rerank 0.733 = gemma+jina-tiny 0.733 > gemma 0.600 > gemma+r3 0.400.
Jina-tiny rerank ≈ q3 accuracy (ΔNDCG 0.001) at ~14× lower latency.

| Category | n | R@1 | R@5 | R@10 | NDCG@10 | p50 ms | p90 ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| knowledge-update | 72 | 0.403 | 0.819 | 0.903 | 0.815 | 438 | 585 |
| multi-session | 121 | 0.385 | 0.870 | 0.933 | 0.891 | 517 | 651 |
| single-session-assistant | 56 | 0.911 | 0.982 | 0.982 | 0.950 | 476 | 523 |
| single-session-preference | 30 | 0.533 | 0.800 | 0.900 | 0.711 | 486 | 647 |
| single-session-user | 64 | 0.500 | 0.750 | 0.875 | 0.677 | 475 | 592 |
| temporal-reasoning | 127 | 0.438 | 0.866 | 0.929 | 0.876 | 510 | 593 |
| **OVERALL** | **470** | **0.490** | **0.854** | **0.923** | **0.842** | **488** | **598** |

vs Run 3 (gemma, no rerank): R@5 0.818 → **0.854** (+3.6 pts),
NDCG 0.814 → 0.842. Latency p50 52 ms → 488 ms (reranker + slower
embedder). Rerank gains are modest at full-S; most of the lift over
Run 2 is vectors + the jina-v5 embedder.

## Run 5 — 2026-12-15 · S tier · Q8 embed + batch + lexical trim

| Field | Value |
|---|---|
| Branch / commit | `feat/agentic-memory` (batch embed + trim `193f1d0`) |
| Dataset | `longmemeval_s_cleaned.json` @ `98d7416c…`, sha256 `d6f21ea9…` |
| Arms | `memory` (≡ `memory-vec`); rerank on |
| Embedding model | `jina-v5-small-text-matching-q8` (Q8_0 GGUF; Run 4 was Q6_K) |
| Reranker | `jina-reranker-v1-tiny-en`, top-20 |
| Ingestion | Summary notes; batched embedding (32/request) |
| Query handling | Lexical trim (stopword removal) in hybrid path |
| Scored / abstention excluded | 470 / 30 |
| Budget violations | 0 |
| Wall time | 63m08s (Run 4: 88m19s) |

| Category | n | R@1 | R@5 | R@10 | NDCG@10 | p50 ms | p90 ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| knowledge-update | 72 | 0.396 | 0.792 | 0.917 | 0.814 | 343 | 360 |
| multi-session | 121 | 0.363 | 0.883 | 0.942 | 0.889 | 272 | 290 |
| single-session-assistant | 56 | 0.875 | 0.964 | 0.982 | 0.935 | 373 | 391 |
| single-session-preference | 30 | 0.533 | 0.733 | 0.833 | 0.673 | 283 | 301 |
| single-session-user | 64 | 0.594 | 0.813 | 0.891 | 0.738 | 265 | 278 |
| temporal-reasoning | 127 | 0.396 | 0.836 | 0.911 | 0.829 | 345 | 390 |
| **OVERALL** | **470** | **0.480** | **0.847** | **0.921** | **0.832** | **285** | **374** |

vs Run 4 (Q6_K, serial embed, no trim): R@5 0.854 → 0.847 (−0.7 pt,
within noise); wall −28%; query p50 488 → 285 ms. Batch embedding
bought speed, not accuracy; Q8 vs Q6_K is a wash on this benchmark.
Lexical trim is neutral for vectors (FTS arm unchanged: summaries
carry no lexical signal). Honest read: optimizations so far are
latency wins; accuracy needs reranker/summarizer quality, not
quantization.

## Reading these numbers (honest)

- **FTS floor is real**: paper BM25 R@5 ≈ 51% is *oracle-tier* BM25 with
  the paper's own query handling. Our 11.9% is **full-S, raw-question,
  AND-strict FTS5** — 84% of questions return *zero* hits because every
  query term must appear in a single session. This is a known qmd-go BM25
  property, not a memory-system result: it says lexical-only retrieval on
  conversational questions is inadequate, which is exactly why the vector
  arm matters.
- **The `memory` arm adds nothing yet** — by construction (no vectors, no
  summaries, no contradiction judge). Its value proposition (budgeting,
  partitioning, supersession) is correctness/ergonomics, validated by the
  hermetic unit bench (9/9), not by this retrieval score.
- **Not comparable to**: MemPalace 96.6% / agentmemory 95.2% (R@5 with
  vectors + different ingestion), Mem0 93.4% (QA accuracy), OMEGA 95.4%
  (QA accuracy). Compare only within the retrieval family and only with
  the same tier/ingestion.
- **Next runs that would move the number**: (1) `memory-vec` arm once an
  embedding endpoint is up — the single biggest expected lever;
  (2) query rewriting (term dropping / OR-relaxation) for the FTS arm.

## Reproduce

```bash
go build -tags fts5 -o /tmp/qmd-bench ./cmd/qmd
QMD_BENCH_DATA=~/wrk/benchmarks/longmemeval/longmemeval_s_cleaned.json \
  go test -tags fts5 -run LongMemEval -v ./cmd/qmd/ 2>&1 | tee s-run.txt
# vector arm: start embedding endpoint, then
QMD_BENCH_VECTORS=1 QMD_EMBED_MODEL=<model> OLLAMA_HOST=http://localhost:8123/v1 \
  QMD_BENCH_DATA=~/wrk/benchmarks/longmemeval/longmemeval_s_cleaned.json \
  go test -tags fts5 -run LongMemEval -v ./cmd/qmd/ 2>&1 | tee s-run-vec.txt
```

Full method: [benchmarking.md](benchmarking.md). Raw logs:
`~/wrk/benchmarks/longmemeval/s-run-fts.txt` (host-local, not in repo).
