package main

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

var memoryEvalCorpus = []struct {
	file string
	body string
}{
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
	{"docs/plain-notes.md", `# Plain notes

The cafeteria menu this week features tomato soup and grilled cheese. Parking is available behind building C.
`},
}

var memoryEvalCases = []struct {
	id             string
	query          string
	key, kind      string
	status         *string
	since, until   string
	includeWorking bool
	expect         string
	category       string
	budget         int
}{
	{"editor-current", "editor helix standard switched march", "", "", strPtr("active"), "", "", true, "Helix", "contradiction", 0},
	{"editor-history", "editor choice January vim", "", "", strPtr(""), "2026-01-01", "2026-01-31", true, "Vim", "temporal", 0},
	{"postgres", "PostgreSQL production primary", "", "", nil, "", "", true, "16.2", "recall", 0},
	{"redis-ttl", "redis sessions cached TTL", "", "", nil, "", "", true, "15 minute", "recall", 0},
	{"deploy-steps", "deploy migrations runbook", "", "procedural", nil, "", "", true, "migrations", "recall", 0},
	{"alice-stair", "staircase gate", "alice", "", nil, "", "", true, "wooden staircase gate", "key", 0},
	{"bob-stair", "staircase gate latch", "bob", "", nil, "", "", true, "door latch", "key", 0},
	{"working-focus", "sprint prototype auth refactor paused", "", "", nil, "", "", true, "memory prototype", "recall", 0},
	{"tight-budget", "PostgreSQL production version replica lag", "", "", nil, "", "", true, "16.2", "budget", 120},
}

func strPtr(s string) *string { return &s }

// ─── Harness ─────────────────────────────────────────────────────────────────

func seedMemoryEvalCorpus(t *testing.T, root string) {
	t.Helper()
	for _, n := range memoryEvalCorpus {
		p := filepath.Join(root, n.file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(n.body), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
}

func buildMemoryEvalStore(t *testing.T, root string) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "memory-eval.sqlite")
	s, err := store.NewStore(dbPath)
	if err != nil {
		if strings.Contains(err.Error(), "no such module: fts5") {
			t.Skip("sqlite3 built without FTS5; skip memory eval")
		}
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := indexer.IndexFiles(s, "memo", root, "**/*.md"); err != nil {
		t.Fatalf("IndexFiles: %v", err)
	}
	return s
}

func rankOfBodies(docs []string, expect string) int {
	for i, d := range docs {
		if strings.Contains(d, expect) {
			return i + 1
		}
	}
	return -1
}

type evalCategoryStats struct {
	total, hit1, hit5 int
	mrrSum            float64
}

func (c *evalCategoryStats) add(rank int) {
	c.total++
	if rank == 1 {
		c.hit1++
	}
	if rank >= 1 && rank <= 5 {
		c.hit5++
	}
	if rank > 0 {
		c.mrrSum += 1.0 / float64(rank)
	}
}

func TestMemoryEval(t *testing.T) {
	root := t.TempDir()
	memoRoot := filepath.Join(root, "memory")
	seedMemoryEvalCorpus(t, memoRoot)
	s := buildMemoryEvalStore(t, memoRoot)
	sources := []indexSource{{Name: "memo", Store: s}}

	cats := map[string]*evalCategoryStats{}
	get := func(cat string) *evalCategoryStats {
		if cats[cat] == nil {
			cats[cat] = &evalCategoryStats{}
		}
		return cats[cat]
	}
	var budgetViolations int
	var latencies []float64

	t.Log("=== Memory recall (real runMemoryRecall) vs plain FTS ===")
	for _, tc := range memoryEvalCases {
		budget := tc.budget
		if budget == 0 {
			budget = 2000
		}
		status := ""
		if tc.status != nil {
			status = *tc.status
		}
		start := time.Now()
		bundle, err := runMemoryRecall(sources, memoryRecallOpts{
			Query: tc.query, Key: tc.key, Kind: tc.kind,
			Status: status, StatusSet: tc.status != nil,
			Since: tc.since, Until: tc.until,
			BudgetTokens: budget, IncludeWorking: tc.includeWorking,
		})
		lat := float64(time.Since(start).Microseconds()) / 1000.0
		latencies = append(latencies, lat)
		if err != nil {
			t.Errorf("[%s] runMemoryRecall error: %v", tc.id, err)
			get(tc.category).add(-1)
			continue
		}
		if bundle.TokensUsed > budget {
			budgetViolations++
		}
		packed := make([]string, 0, len(bundle.Items))
		for _, it := range bundle.Items {
			packed = append(packed, it.Body)
		}
		rank := rankOfBodies(packed, tc.expect)
		get(tc.category).add(rank)
		statusMark := "✗"
		if rank == 1 {
			statusMark = "✓"
		} else if rank > 0 {
			statusMark = fmt.Sprintf("@%d", rank)
		}
		t.Logf("[%s] %-13s %-16s q=%q expect=%q rank=%d tokens=%d/%d lat=%.2fms items=%d note=%q",
			statusMark, tc.category, tc.id, tc.query, tc.expect, rank,
			bundle.TokensUsed, budget, lat, len(bundle.Items), bundle.Note)

		baseHits, err := s.SearchFTS(tc.query, 40, "")
		if err != nil {
			t.Logf("[%s] baseline FTS error: %v", tc.id, err)
		} else {
			baseDocs := make([]string, 0, len(baseHits))
			for _, h := range baseHits {
				baseDocs = append(baseDocs, h.Body)
			}
			t.Logf("         baseline-FTS rank=%d (no key/status/date filters)", rankOfBodies(baseDocs, tc.expect))
		}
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
		r1, r5, m := 0.0, 0.0, 0.0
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
		t.Logf("Latency ms: median=%.2f p95=%.2f", median, p95)
	}
	t.Logf("Budget violations: %d (must be 0)", budgetViolations)
	if budgetViolations > 0 {
		t.Errorf("budget violations: %d", budgetViolations)
	}
}
