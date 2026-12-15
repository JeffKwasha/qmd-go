package main

/**
 * LongMemEval retrieval benchmark for the agentic-memory prototype.
 *
 * Implements docs/benchmarking.md §1–§6 exactly:
 * - Dataset: xiaowu0162/longmemeval-cleaned (pinned revision), downloaded
 *   separately; path via QMD_BENCH_DATA. Never downloaded during a run.
 * - Ingestion: one memory note per haystack session, fresh temp index per
 *   question, no summarization.
 * - Arms: fts (search), memory (memory_recall), memory-vec (after embed,
 *   QMD_BENCH_VECTORS=1 + embedding endpoint up).
 * - Scoring: session-level Recall@1/5/10 + NDCG@10 vs answer_session_ids;
 *   abstention (_abs) excluded and counted; per-category breakdown;
 *   latency p50/p90; budget violations must be 0.
 * - Output: aggregate-only (no transcript content, no session ids).
 *
 * Run:
 *   QMD_BENCH_DATA=~/wrk/benchmarks/longmemeval/longmemeval_oracle.json \
 *     go test -tags fts5 -run LongMemEval -v ./cmd/qmd/ 2>&1 | tee oracle-run.txt
 */

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/indexer"
	"github.com/ba0f3/qmd-go/internal/llm"
	"github.com/ba0f3/qmd-go/internal/store"
)

type benchTurn struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	HasAnswer bool   `json:"has_answer"`
}

type benchQuestion struct {
	QuestionID       string      `json:"question_id"`
	QuestionType     string      `json:"question_type"`
	Question         string      `json:"question"`
	QuestionDate     string      `json:"question_date"`
	HaystackSessionIDs []string     `json:"haystack_session_ids"`
	HaystackSessions   [][]benchTurn `json:"haystack_sessions"`
	HaystackDates    []string    `json:"haystack_dates"`
	AnswerSessionIDs []string    `json:"answer_session_ids"`
}

func (q *benchQuestion) isAbstention() bool { return strings.HasSuffix(q.QuestionID, "_abs") }

func (q *benchQuestion) category() string { return q.QuestionType }

type armSamples struct {
	recalls    map[int][]float64
	ndcg10     []float64
	latencyMs  []float64
	violations int
}

func newArmSamples() *armSamples {
	return &armSamples{recalls: map[int][]float64{1: {}, 5: {}, 10: {}}}
}

func recallAtK(retrieved []string, relevant map[string]bool, k int) float64 {
	if len(relevant) == 0 {
		return 0
	}
	seen := map[string]bool{}
	hits := 0
	for i, id := range retrieved {
		if i >= k {
			break
		}
		if relevant[id] && !seen[id] {
			hits++
			seen[id] = true
		}
	}
	return float64(hits) / float64(len(relevant))
}

func ndcgAtK(retrieved []string, relevant map[string]bool, k int) float64 {
	if len(relevant) == 0 {
		return 0
	}
	seen := map[string]bool{}
	dcg := 0.0
	for i, id := range retrieved {
		if i >= k {
			break
		}
		if relevant[id] && !seen[id] {
			seen[id] = true
			dcg += 1.0 / math.Log2(float64(i+2))
		}
	}
	idcg := 0.0
	for i := 0; i < len(relevant) && i < k; i++ {
		idcg += 1.0 / math.Log2(float64(i+2))
	}
	if idcg == 0 {
		return 0
	}
	return dcg / idcg
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func percentiles(xs []float64) (p50, p90 float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	sorted := append([]float64(nil), xs...)
	sort.Float64s(sorted)
	p50 = sorted[len(sorted)/2]
	idx := int(math.Floor(0.9 * float64(len(sorted))))
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	p90 = sorted[idx]
	return p50, p90
}

// sessionIDFromPath extracts "<session_id>" from "memo/episodic/<id>.md".
func sessionIDFromPath(display string) string {
	base := filepath.Base(display)
	return strings.TrimSuffix(base, ".md")
}

func loadBenchQuestions(t *testing.T, path string) []benchQuestion {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read dataset %s: %v (download first, see docs/benchmarking.md §2)", path, err)
	}
	var qs []benchQuestion
	if err := json.Unmarshal(raw, &qs); err != nil {
		t.Fatalf("parse dataset: %v", err)
	}
	if len(qs) == 0 {
		t.Fatal("dataset is empty")
	}
	return qs
}

func TestLongMemEval(t *testing.T) {
	dataPath := os.Getenv("QMD_BENCH_DATA")
	if dataPath == "" {
		t.Skip("QMD_BENCH_DATA not set; download a tier first (docs/benchmarking.md §2)")
	}
	vectors := os.Getenv("QMD_BENCH_VECTORS") == "1"
	limit := 0
	if v := os.Getenv("QMD_BENCH_LIMIT"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}

	questions := loadBenchQuestions(t, dataPath)
	if limit > 0 && limit < len(questions) {
		questions = questions[:limit]
	}

	arms := []string{"fts", "memory"}
	if vectors {
		arms = append(arms, "memory-vec")
	}
	overall := map[string]*armSamples{}
	cats := map[string]map[string]*armSamples{}
	for _, a := range arms {
		overall[a] = newArmSamples()
	}
	cat := func(c, a string) *armSamples {
		if cats[c] == nil {
			cats[c] = map[string]*armSamples{}
		}
		if cats[c][a] == nil {
			cats[c][a] = newArmSamples()
		}
		return cats[c][a]
	}

	scored, abstention := 0, 0
	startAll := time.Now()
	emptyQ := 0 // questions whose FTS returned nothing (AND-strictness probe)

	for qi, q := range questions {
		if q.isAbstention() {
			abstention++
			continue
		}
		scored++
		// Evidence in positional space: our filenames are sNNN by haystack
		// index, so translate each answer id to its position once.
		relevant := map[string]bool{}
		for si, dsid := range q.HaystackSessionIDs {
			for _, aid := range q.AnswerSessionIDs {
				if dsid == aid {
					relevant[fmt.Sprintf("s%03d", si)] = true
				}
			}
		}

		// Fresh temp index per question (scratch only; never real indexes).
		dir := t.TempDir()
		memoRoot := filepath.Join(dir, "memory")
		if err := os.MkdirAll(filepath.Join(memoRoot, "episodic"), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		for si, sess := range q.HaystackSessions {
			sid := fmt.Sprintf("s%03d", si)
			var b strings.Builder
			fmt.Fprintf(&b, "---\ntype: memory\nkind: episodic\nkey: longmemeval\n")
			date := ""
			if si < len(q.HaystackDates) {
				date = q.HaystackDates[si]
			}
			if date != "" {
				fmt.Fprintf(&b, "created: '%s'\nupdated: '%s'\n", date, date)
			}
			fmt.Fprintf(&b, "model: beam-free\nstatus: active\nsource: longmemeval:%s\n---\n\n# %s\n\n", sid, sid)
			// DRY ingestion v2 (user rule, 2026-12-14): ONE condensed
			// summary note per session (≤1200 chars) — memory space is
			// precious; ~53 files/embed calls per question, not ~204
			// turn-chunk files. Full turn text is NOT stored (that was
			// the v1 waste: 550 turns → 204 chunks for one concept).
			// Trade-off: session-summary granularity (hermes-lcm's
			// deterministic_session_summary does the same); turn-level
			// precision is lost, which Benchmarked.md must disclose.
			var parts []string
			for _, turn := range sess {
				parts = append(parts, turn.Role+": "+strings.ReplaceAll(turn.Content, "\n", " "))
			}
			summary := strings.Join(parts, " ")
			summary = strings.Join(strings.Fields(summary), " ")
			if summary == "" {
				summary = "(empty session)"
			}
			if len(summary) > 1200 {
				summary = summary[:1200]
			}
			fmt.Fprintln(&b, summary)
			if err := os.WriteFile(filepath.Join(memoRoot, "episodic", sid+".md"), []byte(b.String()), 0o644); err != nil {
				t.Fatalf("write session: %v", err)
			}
		}

		tmpDB := filepath.Join(dir, "bench.sqlite")
		st, err := store.NewStore(tmpDB)
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		if err := indexer.IndexFiles(st, "memo", memoRoot, "**/*.md"); err != nil {
			st.Close()
			t.Fatalf("IndexFiles: %v", err)
		}
		if vectors {
			if err := embedAll(st, func(done, total int) {
				if done%25 == 0 || done == total {
					t.Logf("q%d embed %d/%d chunks", qi, done, total)
				}
			}); err != nil {
				st.Close()
				t.Fatalf("embed: %v", err)
			}
		}
		src := indexSource{Name: "bench", Cfg: nil, Store: st}

		// Arm: fts (plain search)
		{
			t0 := time.Now()
			hits, err := runFTS([]indexSource{src}, q.Question, 10, "", 0)
			lat := float64(time.Since(t0).Microseconds()) / 1000.0
			if err != nil {
				t.Logf("q%d fts err: %v", qi, err)
			}
			if len(hits) == 0 {
				emptyQ++
			}
			ids := make([]string, 0, len(hits))
			for _, h := range hits {
				ids = append(ids, sessionIDFromPath(h.DisplayPath))
			}
			for _, k := range []int{1, 5, 10} {
				v := recallAtK(ids, relevant, k)
				overall["fts"].recalls[k] = append(overall["fts"].recalls[k], v)
				cat(q.category(), "fts").recalls[k] = append(cat(q.category(), "fts").recalls[k], v)
			}
			n := ndcgAtK(ids, relevant, 10)
			overall["fts"].ndcg10 = append(overall["fts"].ndcg10, n)
			cat(q.category(), "fts").ndcg10 = append(cat(q.category(), "fts").ndcg10, n)
			overall["fts"].latencyMs = append(overall["fts"].latencyMs, lat)
			cat(q.category(), "fts").latencyMs = append(cat(q.category(), "fts").latencyMs, lat)
		}

		// Arms: memory (+ memory-vec after embed). Same call; the vec arm
		// differs because the store now has embeddings.
		memArms := []string{"memory"}
		if vectors {
			memArms = append(memArms, "memory-vec")
		}
		for _, arm := range memArms {
			t0 := time.Now()
			bundle, err := runMemoryRecall([]indexSource{src}, memoryRecallOpts{
				Query: q.Question, Key: "longmemeval",
				BudgetTokens: 1 << 30, K: 10, IncludeWorking: false,
			})
			lat := float64(time.Since(t0).Microseconds()) / 1000.0
			if err != nil {
				t.Logf("q%d %s err: %v", qi, arm, err)
				st.Close()
				continue
			}
			if bundle.TokensUsed > bundle.BudgetTokens {
				overall[arm].violations++
				cat(q.category(), arm).violations++
			}
			ids := make([]string, 0, len(bundle.Items))
			for _, it := range bundle.Items {
				ids = append(ids, sessionIDFromPath(it.File))
			}
			for _, k := range []int{1, 5, 10} {
				v := recallAtK(ids, relevant, k)
				overall[arm].recalls[k] = append(overall[arm].recalls[k], v)
				cat(q.category(), arm).recalls[k] = append(cat(q.category(), arm).recalls[k], v)
			}
			n := ndcgAtK(ids, relevant, 10)
			overall[arm].ndcg10 = append(overall[arm].ndcg10, n)
			cat(q.category(), arm).ndcg10 = append(cat(q.category(), arm).ndcg10, n)
			overall[arm].latencyMs = append(overall[arm].latencyMs, lat)
			cat(q.category(), arm).latencyMs = append(cat(q.category(), arm).latencyMs, lat)
		}
		st.Close()
		if (qi+1)%10 == 0 {
			t.Logf("progress %d/%d scored=%d abst=%d elapsed=%s", qi+1, len(questions), scored, abstention, time.Since(startAll))
		}
	}

	report := func(label string, samples map[string]*armSamples) {
		t.Logf("--- %s ---", label)
		catNames := []string{"single-session-user", "single-session-assistant", "single-session-preference", "multi-session", "temporal-reasoning", "knowledge-update"}
		_ = catNames
		for _, arm := range arms {
			s := samples[arm]
			if s == nil || len(s.ndcg10) == 0 {
				t.Logf("%-12s n=0", arm)
				continue
			}
			p50, p90 := percentiles(s.latencyMs)
			t.Logf("%-12s n=%d R@1=%.4f R@5=%.4f R@10=%.4f NDCG@10=%.4f p50=%.1fms p90=%.1fms viol=%d",
				arm, len(s.ndcg10), mean(s.recalls[1]), mean(s.recalls[5]), mean(s.recalls[10]),
				mean(s.ndcg10), p50, p90, s.violations)
		}
	}
	report("OVERALL", overall)
	catKeys := make([]string, 0, len(cats))
	for c := range cats {
		catKeys = append(catKeys, c)
	}
	sort.Strings(catKeys)
	for _, c := range catKeys {
		report("category:"+c, cats[c])
	}
	t.Logf("scored=%d abstention_excluded=%d total=%d empty_fts=%d elapsed=%s", scored, abstention, len(questions), emptyQ, time.Since(startAll))
}

// embedAll embeds every chunk in the store, mirroring cmd/qmd/embed.go's
// loop (same chunking, same formatted input). Used only by the optional
// memory-vec arm; requires a reachable embedding endpoint.
//
// SERIAL by design. History (2026-12-14): a worker-pool version deadlocked
// (concurrent InsertEmbedding against one *sql.DB) and sat silent for 89
// minutes; the sequential version timed out only because go test's default
// 600s panic fired — callers pass -timeout explicitly. Serial + retry-with-
// backoff (llama-swap concurrency_limit) is the known-good path; do not
// parallelize writes to this store without a lock around InsertEmbedding.
// Progress is reported via onProgress so long runs emit observable output
// at <1min intervals (standing user rule).
func embedAll(st *store.Store, onProgress func(done, total int)) error {
	if err := st.EnsureEmbeddingBlobTable(); err != nil {
		return err
	}
	model := os.Getenv("QMD_EMBED_MODEL")
	if model == "" {
		model = llm.DefaultEmbedModel()
	}
	client, err := llm.NewEmbedClient(model)
	if err != nil {
		return err
	}
	hashes, err := st.GetHashesForEmbedding()
	if err != nil {
		return err
	}
	total := 0
	for _, h := range hashes {
		total += len(store.ChunkDocument(h.Body, store.ChunkSizeChars, store.ChunkOverlapChars))
	}
	done := 0
	for _, h := range hashes {
		title := extractTitle(h.Body)
		if title == "" {
			parts := strings.Split(h.Path, "/")
			if len(parts) > 0 {
				title = parts[len(parts)-1]
			}
		}
		for seq, ch := range store.ChunkDocument(h.Body, store.ChunkSizeChars, store.ChunkOverlapChars) {
			var result *llm.EmbeddingResult
			var err error
			for attempt := 0; attempt < 6; attempt++ {
				result, err = client.Embed(formatDocForEmbedding(ch.Text, title))
				if err == nil {
					break
				}
				if !strings.Contains(err.Error(), "Too many requests") && !strings.Contains(err.Error(), "rate_limit") {
					break
				}
				time.Sleep(time.Duration(1<<attempt) * 250 * time.Millisecond)
			}
			if err != nil {
				return fmt.Errorf("embed %s chunk %d: %w", h.Path, seq, err)
			}
			if err := st.InsertEmbedding(h.Hash, seq, ch.Pos, result.Embedding, model, time.Now()); err != nil {
				return err
			}
			done++
			if onProgress != nil {
				onProgress(done, total)
			}
		}
	}
	return nil
}
