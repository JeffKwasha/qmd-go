# Benchmarking qmd-go agentic memory

How to reproduce LongMemEval retrieval numbers for agentic memory — exactly,
down to the dataset revision and the scoring rules — so anyone can verify
them and so future changes can be compared honestly. For an overview of all
benchmarks and what their numbers mean, see [benchmarks.md](benchmarks.md).

**Results:** local gitignored log at `history/Benchmarked.md` (append-only; each
run records its config). **Design:** [agentic-memory.md](agentic-memory.md).

## 1. What is measured

**Retrieval quality only.** LongMemEval labels the evidence session(s) per
question, so recall@k / NDCG@k are computable offline with no LLM judge.
QA accuracy (answer generation + GPT-4o judging, as in the paper) is a
separate, later tier and is **not** what this document publishes. Do not
compare our R@5 to a vendor's QA accuracy — different metric family (see
KB note §13).

Session-level granularity: a retrieved note credits its whole session.
Turn-level scoring would require per-turn notes and is not claimed.

## 2. Dataset (pinned)

- Source: Hugging Face `xiaowu0162/longmemeval-cleaned`, revision
  `98d7416c24c778c2fee6e6f3006e7a073259d48f` (the cleaned replacement for
  the deprecated `xiaowu0162/longmemeval`; the hermes-lcm harness uses the
  non-cleaned repo @ `2ec2a557…` — cite which one you ran).
- Tiers:
  - `longmemeval_oracle.json` (~15 MB) — evidence sessions only. Smoke
    tier: measures ranking without distractor noise.
  - `longmemeval_s_cleaned.json` (~277 MB) — full S haystacks (~53
    sessions/question, 500 questions). The publishable tier.
- Download separately, never during a run:

  ```bash
  mkdir -p ~/wrk/benchmarks/longmemeval
  curl -L -o ~/wrk/benchmarks/longmemeval/longmemeval_oracle.json \
    https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/98d7416c24c778c2fee6e6f3006e7a073259d48f/longmemeval_oracle.json
  curl -L -o ~/wrk/benchmarks/longmemeval/longmemeval_s_cleaned.json \
    https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/98d7416c24c778c2fee6e6f3006e7a073259d48f/longmemeval_s_cleaned.json
  sha256sum ~/wrk/benchmarks/longmemeval/*.json   # record in your run log
  ```

## 3. Ingestion (identical for every arm)

Per question, a fresh temp index (SQLite, FTS5):

1. Each haystack session becomes **one memory note**:
   `<tmp>/memory/episodic/<session_id>.md` with frontmatter
   `type: memory`, `kind: episodic`, `key: longmemeval`, `created` /
   `updated` = the session's `haystack_dates[i]`, `status: active`,
   `source: longmemeval:<question_id>`.
2. Body: turns rendered `role: content`, one per line (lexical content
   preserved; no summarization — summarization is a system feature that
   must be ablated separately, not baked into ingestion).
3. Indexed with the stock indexer (`IndexFiles`, `**/*.md`). No changes to
   your real indexes: `QMD_CONFIG_DIR`/`QMD_DB_DIR` point at scratch.

500 questions × ~53 sessions ≈ 26,500 notes. Ingestion is a few minutes
on FTS; embeddings (optional arm) dominate thereafter.

## 4. Arms

| Arm | Call | What it isolates |
|---|---|---|
| `fts` | `search` (BM25) | Baseline floor (paper: R@5 ≈ 51%) |
| `memory` | `memory_recall` (budget effectively infinite, k=10, key=`longmemeval`) | The system under test: hybrid + frontmatter filtering |
| `memory-vec` | `memory_recall` after `qmd embed` | Vector contribution (requires an embedding endpoint; record model) |

Report all arms you run; never report `memory-vec` without recording the
embedding model + endpoint. Model choice strongly affects both retrieval
quality and latency; report the models/config used with the numbers, not as a
recommendation.

## 5. Scoring rules

- **Evidence set** = `answer_session_ids`. Abstention questions
  (`question_id` ends `_abs`) are **excluded** from recall scoring and
  reported as a count.
- **Recall@k** = |evidence ∩ top-k retrieved sessions| / |evidence|,
  averaged over scored questions. k ∈ {1, 5, 10}.
- **NDCG@10** = binary-relevance NDCG over the top-10 (IR standard;
  `1/log2(rank+1)` discount).
- **Categories** from `question_type`:
  `single-session-user`, `single-session-assistant`,
  `single-session-preference`, `multi-session`, `temporal-reasoning`,
  `knowledge-update`.
- **Latency**: per-query wall time (ms), reported p50/p90.
- **Budget adherence** (memory arms only): `tokens_used ≤ budget` on every
  question; violations counted, must be 0.

## 6. Running

From the repository root (on `main`):

```bash
go build -tags fts5 -o /tmp/qmd-bench ./cmd/qmd
QMD_BENCH_DATA=~/wrk/benchmarks/longmemeval/longmemeval_oracle.json \
  go test -tags fts5 -run LongMemEval -v ./cmd/qmd/ 2>&1 | tee oracle-run.txt
QMD_BENCH_DATA=~/wrk/benchmarks/longmemeval/longmemeval_s_cleaned.json \
  go test -tags fts5 -run LongMemEval -v ./cmd/qmd/ 2>&1 | tee s-run.txt
```

Optional vector arm: start the embedding endpoint (e.g.
`systemctl --user start llama-swap.service`), set
`OLLAMA_HOST=http://localhost:8123/v1 QMD_EMBED_MODEL=<model>`, and re-run with `QMD_BENCH_VECTORS=1`.

## 7. Publishing a run

Append one block per run to `history/Benchmarked.md` (gitignored) recording:

- date, branch + commit, dataset file + sha256, tier (oracle/S),
- arms run, embedding model/endpoint (or `n/a (FTS-only)`),
- per-category + overall R@1/R@5/R@10, NDCG@10, latency p50/p90,
  budget violations, abstention count.

A run is *repeatable* iff re-running the commands above on the same
dataset file reproduces the table within timing jitter (recall/NDCG are
deterministic; latency is not). If a number changes without a code or
config change, the run is void — investigate before publishing.

## 8. Known limitations

- Session-level credit: `memory` returns whole sessions, so recall is
  optimistic vs. turn-level systems (note the `*` in hermes-lcm's report
  when you compare).
- FTS-only arms measure lexical retrieval; natural questions with
  stopwords under-retrieve under FTS5 AND-matching (see
  `docs/agentic-memory.md`). The vector arm is the honest comparison for
  conversational questions.
- No QA accuracy, no abstention scoring, no contradiction/temporal
  *answer* correctness — retrieval proxies only. Knowledge-update
  categories will look better here than in end-to-end QA.
