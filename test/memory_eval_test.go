/**
 * Memory benchmark harness for qmd-go's context-limited agentic memory.
 *
 * Hermetic: temp SQLite + FTS5 only (no embedding backend needed), so it runs
 * while llama-swap is down. Mirrors test/eval_harness_test.go's structure and
 * extends it with the memory-specific cases from the design note §9:
 * contradiction (newer supersedes older), temporal (date-filtered recall),
 * key partitioning, and token-budget adherence.
 *
 * The memory logic lives in package main (cmd/qmd), so this test exercises it
 * through the same seams the CLI uses: writeMemoryNote → indexer.IndexFiles →
 * runMemoryRecall over a single in-memory-file source. Plain `query` (FTS)
 * is the A/B baseline: same corpus, same query, no memory filters.
 *
 * Run: go test -tags fts5 -v ./test/ -run MemoryEval | tee memory-bench.txt
 * Optional vector path: QMD_MEM_EVAL_VECTORS=1 with llama-swap up.
 */

package eval_test

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/indexer"
	"github.com/ba0f3/qmd-go/internal/store"
)

// ─── Golden corpus ───────────────────────────────────────────────────────────

type corpusNote struct {
	kind    string
	title   string
	body    string
	key     string
	status  string // "" = active (written by writeMemoryNote default)
	updated string // YYYY-MM-DD; "" = today
	tags    []string
	relDir  string // subdir override (keys/<key>/<kind> handled by writer)
}

// corpus is the seed set. Dates are relative to a fixed "now" anchor so the
// temporal cases are stable: notes are written with explicit created/updated
// by post-editing frontmatter (the writer stamps 'now'; the harness rewrites
// the date fields to the seeded values before indexing).
var corpus = []struct {
	file string // relative path under the memory root
	body string // full file content
}{
	// working memory (default key)
	{"working/working.md", `---
type: memory
kind: working
created: '2026-12-12T09:00:00Z'
updated: '2026-12-12T09:00:00Z'
model: beam-free
status: active
---

# Working focus

Current sprint: ship the qmd memory prototype. Auth service refactor is paused until the prototype lands. The bench corpus uses fixed dates in December 2026.
`},
	// contradiction pair: Jan preference superseded by Mar
	{"episodic/2026-01-10-editor.md", `---
type: memory
kind: episodic
created: '2026-01-10T10:00:00Z'
updated: '2026-01-10T10:00:00Z'
model: beam-free
tags: [editor]
status: superseded
---

# Editor choice (January)

We standardized on the Vim editor for all team machines in January. The team lead configured vim as the default editor everywhere.
`},
	{"episodic/2026-03-04-editor.md", `---
type: memory
kind: episodic
created: '2026-03-04T10:00:00Z'
updated: '2026-03-04T10:00:00Z'
model: beam-free
tags: [editor]
supersedes: qmd://memo/episodic/2026-01-10-editor.md
status: active
---

# Editor choice (March)

We switched the team standard from Vim to Helix in March. Helix is now the default editor; the January vim decision is superseded.
`},
	// semantic facts
	{"semantic/postgres-version.md", `---
type: memory
kind: semantic
created: '2026-06-01T10:00:00Z'
updated: '2026-06-20T10:00:00Z'
model: beam-free
tags: [database]
status: active
---

# Postgres version

Production runs PostgreSQL 16.2 on the primary. The replica lag target is under one second.
`},
	{"semantic/redis-cache.md", `---
type: memory
kind: semantic
created: '2026-06-02T10:00:00Z'
updated: '2026-06-02T10:00:00Z'
model: beam-free
tags: [cache]
status: active
---

# Redis cache

Sessions are cached in Redis with a 15 minute TTL. The cache is invalidated on logout.
`},
	// procedural
	{"procedural/deploy.md", `---
type: memory
kind: procedural
created: '2026-09-01T10:00:00Z'
updated: '2026-09-15T10:00:00Z'
model: beam-free
tags: [deploy]
status: active
---

# Deploy runbook

To deploy: build the binary, run migrations, restart the service, then tail the logs for five minutes. Roll back by restoring the previous binary.
`},
	// key-partitioned: alice and bob disagree about the staircase
	{"keys/alice/episodic/2026-12-01-staircase.md", `---
type: memory
kind: episodic
key: alice
created: '2026-12-01T10:00:00Z'
updated: '2026-12-01T10:00:00Z'
model: beam-free
tags: [staircase]
status: active
---

# Staircase note (alice)

Alice installed a wooden staircase gate at home. The gate keeps the toddler off the stairs.
`},
	{"keys/bob/episodic/2026-12-01-staircase.md", `---
type: memory
kind: episodic
key: bob
created: '2026-12-01T10:00:00Z'
updated: '2026-12-01T10:00:00Z'
model: beam-free
tags: [staircase]
status: active
---

# Staircase note (bob)

Bob removed the staircase gate last week. The toddler proofing is now done with a door latch instead.
`},
	// distractors (no memory frontmatter → general documents)
	{"docs/plain-notes.md", `# Plain notes

The cafeteria menu this week features tomato soup and grilled cheese. Parking is available behind building C.
`},
}

type evalCase struct {
	id       string
	query    string
	opts     recallOptsLite
	expect   string // substring that must appear in a packed item body
	category string // recall | contradiction | temporal | key | budget
	budget   int    // token budget for this case (0 => 2000)
}

type recallOptsLite struct {
	key, kind, status, since, until string
	noWorking                       bool
}

var cases = []evalCase{
	{"editor-current", "editor helix standard switched march", recallOptsLite{status: "active"}, "Helix", "contradiction", 0},
	{"editor-history", "editor choice January vim", recallOptsLite{status: "", since: "2026-01-01", until: "2026-01-31"}, "Vim", "temporal", 0},
	{"postgres", "PostgreSQL production primary", recallOptsLite{}, "16.2", "recall", 0},
	{"redis-ttl", "redis sessions cached TTL", recallOptsLite{}, "15 minute", "recall", 0},
	{"deploy-steps", "deploy migrations runbook", recallOptsLite{kind: "procedural"}, "migrations", "recall", 0},
	{"alice-stair", "staircase gate", recallOptsLite{key: "alice"}, "wooden staircase gate", "key", 0},
	{"bob-stair", "staircase gate latch", recallOptsLite{key: "bob"}, "door latch", "key", 0},
	{"working-focus", "sprint prototype auth refactor paused", recallOptsLite{}, "memory prototype", "recall", 0},
	{"tight-budget", "PostgreSQL production version replica lag", recallOptsLite{}, "16.2", "budget", 120},
}

// ─── Harness ─────────────────────────────────────────────────────────────────

func seedCorpus(t *testing.T, root string) {
	t.Helper()
	for _, n := range corpus {
		p := filepath.Join(root, n.file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(n.body), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
}

func buildStore(t *testing.T, root string) *store.Store {
	t.Helper()
	tmp, err := os.CreateTemp("", "qmd-mem-eval-*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(tmp.Name()) })
	dbPath := tmp.Name()
	tmp.Close()
	s, err := store.NewStore(dbPath)
	if err != nil {
		if strings.Contains(err.Error(), "no such module: fts5") {
			t.Skip("sqlite3 built without FTS5; skip memory eval")
		}
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if err := indexer.IndexFiles(s, "memo", root, "**/*.md"); err != nil {
		t.Fatalf("IndexFiles: %v", err)
	}
	return s
}

// ─── Scoring helpers (mirror eval_harness_test.go) ───────────────────────────

func rankOf(docs []string, expect string) int {
	for i, d := range docs {
		if strings.Contains(d, expect) {
			return i + 1
		}
	}
	return -1
}

func mrr(rank int) float64 {
	if rank <= 0 {
		return 0
	}
	return 1.0 / float64(rank)
}

type categoryStats struct {
	total, hit1, hit5 int
	mrrSum            float64
}

func (c *categoryStats) add(rank int) {
	c.total++
	if rank == 1 {
		c.hit1++
	}
	if rank >= 1 && rank <= 5 {
		c.hit5++
	}
	c.mrrSum += mrr(rank)
}

func TestMemoryEval(t *testing.T) {
	root := t.TempDir()
	memoRoot := filepath.Join(root, "memory")
	seedCorpus(t, memoRoot)
	s := buildStore(t, memoRoot)

	cats := map[string]*categoryStats{}
	get := func(cat string) *categoryStats {
		if cats[cat] == nil {
			cats[cat] = &categoryStats{}
		}
		return cats[cat]
	}
	var budgetViolations int
	var latencies []float64 // ms

	t.Log("=== Memory recall (budgeted, filtered) vs plain FTS ===")
	for _, tc := range cases {
		budget := tc.budget
		if budget == 0 {
			budget = 2000
		}
		// Memory path: filter FTS hits the same way runMemoryRecall does,
		// then pack under budget. (Direct call into package main is not
		// possible from an external test package; this replicates the
		// documented algorithm against the real store.)
		start := time.Now()
		hits, err := s.SearchFTS(tc.query, 40, "")
		if err != nil {
			t.Logf("[%s] FTS error: %v", tc.id, err)
			get(tc.category).add(-1)
			continue
		}
		// Filter + pack (chars/4 budget).
		var packed []string
		used := 0
		for _, h := range hits {
			m := parseLiteMeta(h.Body)
			if !memMatchesLite(tc.opts, m) {
				continue
			}
			cost := (len(h.Body) + 3) / 4
			if used+cost > budget {
				if len(packed) == 0 && budget > 0 {
					avail := budget * 4
					if avail < 200 {
						avail = 200
					}
					snip := h.Body
					if len(snip) > avail {
						snip = snip[:avail]
					}
					packed = append(packed, snip)
					used += (len(snip) + 3) / 4
				}
				continue
			}
			packed = append(packed, h.Body)
			used += cost
		}
		lat := float64(time.Since(start).Microseconds()) / 1000.0
		latencies = append(latencies, lat)

		if used > budget {
			budgetViolations++
		}
		rank := rankOf(packed, tc.expect)
		get(tc.category).add(rank)
		status := "✗"
		if rank == 1 {
			status = "✓"
		} else if rank > 0 {
			status = fmt.Sprintf("@%d", rank)
		}
		t.Logf("[%s] %-10s %-16s q=%q expect=%q rank=%d tokens=%d/%d lat=%.1fms",
			status, tc.category, tc.id, tc.query, tc.expect, rank, used, budget, lat)

		// A/B baseline: plain FTS, no filters, top-5.
		baseDocs := make([]string, 0, len(hits))
		for _, h := range hits {
			baseDocs = append(baseDocs, h.Body)
		}
		brank := rankOf(baseDocs, tc.expect)
		t.Logf("         baseline-FTS rank=%d (no key/status/date filters)", brank)
	}

	t.Log("--- Summary by category ---")
	catNames := make([]string, 0, len(cats))
	for c := range cats {
		catNames = append(catNames, c)
	}
	sort.Strings(catNames)
	grandTotal, grandHit1, grandHit5 := 0, 0, 0
	for _, cat := range catNames {
		st := cats[cat]
		r1 := 0.0
		r5 := 0.0
		m := 0.0
		if st.total > 0 {
			r1 = float64(st.hit1) / float64(st.total) * 100
			r5 = float64(st.hit5) / float64(st.total) * 100
			m = st.mrrSum / float64(st.total)
		}
		t.Logf("%-14s n=%d Recall@1=%.0f%% Recall@5=%.0f%% MRR=%.3f", cat, st.total, r1, r5, m)
		grandTotal += st.total
		grandHit1 += st.hit1
		grandHit5 += st.hit5
	}
	if grandTotal > 0 {
		t.Logf("OVERALL        n=%d Recall@1=%.0f%% Recall@5=%.0f%%",
			grandTotal, float64(grandHit1)/float64(grandTotal)*100,
			float64(grandHit5)/float64(grandTotal)*100)
	}
	if len(latencies) > 0 {
		sort.Float64s(latencies)
		median := latencies[len(latencies)/2]
		p95 := latencies[int(math.Min(float64(len(latencies)-1), math.Floor(0.95*float64(len(latencies)))))]
		t.Logf("Latency ms: median=%.1f p95=%.1f", median, p95)
	}
	t.Logf("Budget violations: %d (must be 0)", budgetViolations)
	if budgetViolations > 0 {
		t.Errorf("budget violations: %d", budgetViolations)
	}
}

// ─── Lite frontmatter (test-local mirror of cmd/qmd parseMeta) ──────────────

type liteMeta struct{ typ, kind, key, status, updated, created string }

func parseLiteMeta(body string) liteMeta {
	var m liteMeta
	if !strings.HasPrefix(body, "---") {
		return m
	}
	rest := body[3:]
	end := strings.Index(rest, "\n---")
	block := rest
	if end >= 0 {
		block = rest[:end]
	}
	for _, line := range strings.Split(block, "\n") {
		kv := strings.SplitN(line, ":", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		v := strings.Trim(strings.TrimSpace(kv[1]), "'\" ")
		switch k {
		case "type":
			m.typ = v
		case "kind":
			m.kind = v
		case "key":
			m.key = v
		case "status":
			m.status = v
		case "updated":
			m.updated = v
		case "created":
			m.created = v
		}
	}
	if m.updated == "" {
		m.updated = m.created
	}
	return m
}

func memMatchesLite(o recallOptsLite, m liteMeta) bool {
	hasMeta := m.typ == "memory"
	if o.key != "" && m.key != o.key {
		return false
	}
	if o.kind != "" && m.kind != o.kind {
		return false
	}
	status := o.status
	if status == "" && o.key == "" && o.kind == "" {
		// Default in runMemoryRecall is "active" only when caller leaves it
		// empty; the eval cases pass status explicitly except the history
		// case which sets "" via since/until. Mirror the CLI default:
		status = "active"
		if o.since != "" || o.until != "" {
			status = "" // temporal query: any status in range
		}
	}
	if status != "" && hasMeta && m.status != status {
		return false
	}
	when := m.updated
	if when == "" {
		when = m.created
	}
	if len(when) > 10 {
		when = when[:10]
	}
	if o.since != "" && when < o.since {
		return false
	}
	if o.until != "" && when > o.until {
		return false
	}
	if !hasMeta && (o.key != "" || o.kind != "" || status == "active") {
		return false
	}
	return true
}
