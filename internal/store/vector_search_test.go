package store

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func testVectorStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir() + "/vectors.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	return s
}

type testDocSpec struct {
	collection string
	path       string
	title      string
	body       string
	chunks     []EmbeddedChunk
	inactive   bool
}

func seedVectorDocs(t *testing.T, s *Store, docs []testDocSpec) {
	t.Helper()
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range docs {
		hash := HashContent(d.body)
		if err := w.InsertContent(hash, d.body, now); err != nil {
			t.Fatal(err)
		}
		if err := w.InsertDocument(d.collection, d.path, d.title, hash, now, now); err != nil {
			t.Fatal(err)
		}
		if len(d.chunks) > 0 {
			if err := w.ReplaceEmbeddings(hash, d.chunks, "model", now); err != nil {
				t.Fatal(err)
			}
		}
		if d.inactive {
			if err := w.DeactivateDocument(d.collection, d.path); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
}

func naiveCosine(query []float32, blob []byte) (float64, bool) {
	if len(query) == 0 || len(blob) != 4*len(query) {
		return 0, false
	}
	var dot, normA, normB float64
	for i := range query {
		v := math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
		dot += float64(query[i]) * float64(v)
		normA += float64(query[i]) * float64(query[i])
		normB += float64(v) * float64(v)
	}
	if normA == 0 || normB == 0 {
		return 0, true
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB)), true
}

// naiveVectorSearch is the REQ-IDX-02 reference: one best chunk per content
// hash, hydrated at the canonical active path for the (optional) collection.
func naiveVectorSearch(t *testing.T, s *Store, query []float32, limit int, collection string) []VecSearchResult {
	t.Helper()
	q := `
		SELECT cd.id, cd.hash, cv.pos, eb.embedding
		FROM content_docs cd
		JOIN content_vectors cv ON cv.hash = cd.hash
		JOIN embedding_blobs eb ON eb.hash_seq = cv.hash || '_' || cv.seq
		WHERE cd.active = 1`
	var args []any
	if collection != "" {
		q += ` AND EXISTS (SELECT 1 FROM documents d
			WHERE d.hash = cd.hash AND d.active = 1 AND d.collection = ?)`
		args = append(args, collection)
	}
	q += ` ORDER BY cd.id, cv.seq`
	rows, err := s.DB.Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type cand struct {
		id          int64
		hash        string
		pos         int
		score       float64
		filepath, display, title, body string
	}
	best := make(map[string]cand)
	for rows.Next() {
		var c cand
		var blob []byte
		if err := rows.Scan(&c.id, &c.hash, &c.pos, &blob); err != nil {
			t.Fatal(err)
		}
		score, ok := naiveCosine(query, blob)
		if !ok {
			continue
		}
		c.score = score
		prev, exists := best[c.hash]
		if !exists || c.score > prev.score || (c.score == prev.score && c.pos < prev.pos) {
			best[c.hash] = c
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	list := make([]cand, 0, len(best))
	for _, c := range best {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		if list[i].id != list[j].id {
			return list[i].id < list[j].id
		}
		return list[i].pos < list[j].pos
	})
	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]VecSearchResult, 0, len(list))
	for _, c := range list {
		pathQ := `SELECT collection, path, title FROM documents
			WHERE hash = ? AND active = 1`
		pathArgs := []any{c.hash}
		if collection != "" {
			pathQ += ` AND collection = ?`
			pathArgs = append(pathArgs, collection)
		}
		pathQ += ` ORDER BY collection, path LIMIT 1`
		var col, path, title string
		if err := s.DB.QueryRow(pathQ, pathArgs...).Scan(&col, &path, &title); err != nil {
			continue
		}
		var body string
		if err := s.DB.QueryRow(`SELECT doc FROM content WHERE hash = ?`, c.hash).Scan(&body); err != nil {
			t.Fatal(err)
		}
		display := col + "/" + path
		out = append(out, VecSearchResult{
			Filepath: "qmd://" + display, DisplayPath: display, Title: title,
			Body: body, Score: c.score, Hash: c.hash, Pos: c.pos,
		})
	}
	return out
}

func randomVec(r *rand.Rand) []float32 {
	if r.Intn(4) == 0 {
		// Exact axis vectors create frequent exact ties.
		v := []float32{0, 0, 0}
		v[r.Intn(3)] = 1
		return v
	}
	return []float32{
		float32(r.Intn(5) - 2),
		float32(r.Intn(5) - 2),
		float32(r.Intn(5) - 2),
	}
}

func TestSearchVectorsBruteMatchesNaive(t *testing.T) {
	s := testVectorStore(t)
	r := rand.New(rand.NewSource(7))
	var docs []testDocSpec
	sharedBody := "shared body"
	sharedChunks := []EmbeddedChunk{
		{Pos: 0, Vec: randomVec(r)},
		{Pos: 50, Vec: randomVec(r)},
	}
	// Shared-hash pair: two active documents with identical content/hash.
	docs = append(docs,
		testDocSpec{collection: "c1", path: "shared-a.md", title: "shared-a", body: sharedBody, chunks: sharedChunks},
		testDocSpec{collection: "c2", path: "shared-b.md", title: "shared-b", body: sharedBody, chunks: sharedChunks},
	)
	for i := 0; i < 10; i++ {
		nChunks := 1 + r.Intn(4)
		chunks := make([]EmbeddedChunk, 0, nChunks)
		for j := 0; j < nChunks; j++ {
			chunks = append(chunks, EmbeddedChunk{Pos: j * 100, Vec: randomVec(r)})
		}
		if i == 0 {
			// Two equal-score chunks in one doc: smaller pos must win.
			chunks = append(chunks, EmbeddedChunk{Pos: 5, Vec: []float32{1, 0, 0}}, EmbeddedChunk{Pos: 200, Vec: []float32{1, 0, 0}})
		}
		if i == 1 {
			// Blob length mismatch row is skipped.
			chunks = append(chunks, EmbeddedChunk{Pos: 300, Vec: []float32{1, 0, 0, 0}})
		}
		col := "c1"
		if i%2 == 1 {
			col = "c2"
		}
		docs = append(docs, testDocSpec{
			collection: col,
			path:       fmt.Sprintf("doc-%02d.md", i),
			title:      fmt.Sprintf("doc-%02d", i),
			body:       fmt.Sprintf("body %02d", i),
			chunks:     chunks,
		})
	}
	docs = append(docs, testDocSpec{
		collection: "c1", path: "inactive.md", title: "inactive", body: "inactive body",
		chunks:   []EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0, 0}}},
		inactive: true,
	})
	seedVectorDocs(t, s, docs)

	queries := [][]float32{
		{1, 0, 0},
		{0, 1, 0},
		{-1, 2, 3},
	}
	for qi, query := range queries {
		for _, limit := range []int{1, 3, 50} {
			for _, collection := range []string{"", "c1", "c2"} {
				got, err := s.SearchVectorsBrute(query, limit, collection)
				if err != nil {
					t.Fatalf("SearchVectorsBrute: %v", err)
				}
				want := naiveVectorSearch(t, s, query, limit, collection)
				if len(got) != len(want) {
					t.Fatalf("q%d limit=%d col=%q: got %d results, want %d", qi, limit, collection, len(got), len(want))
				}
				for i := range want {
					if got[i] != want[i] {
						t.Errorf("q%d limit=%d col=%q result %d:\n got %+v\nwant %+v", qi, limit, collection, i, got[i], want[i])
					}
				}
			}
		}
	}
	// Inactive document must never appear and must not occupy a heap slot.
	hits, err := s.SearchVectorsBrute([]float32{1, 0, 0}, 1, "c1")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || strings.HasSuffix(hits[0].Filepath, "/inactive.md") || hits[0].DisplayPath == "c1/inactive.md" {
		t.Fatalf("inactive doc leaked into limit-1 heap: %+v", hits)
	}
}

func TestSearchVectorsBruteSkipsStaleHydration(t *testing.T) {
	s := testVectorStore(t)
	seedVectorDocs(t, s, []testDocSpec{{
		collection: "c", path: "doc.md", title: "doc", body: "old body",
		chunks: []EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}},
	}})
	doc, err := s.FindActiveDocument("c", "doc.md")
	if err != nil {
		t.Fatal(err)
	}
	afterVectorScan = func() {
		now := time.Now()
		w, err := s.BeginWriter()
		if err != nil {
			t.Error(err)
			return
		}
		if err := w.InsertContent("newhash", "new body", now); err != nil {
			t.Error(err)
			_ = w.Rollback()
			return
		}
		if err := w.UpdateDocument(doc.ID, "new title", "newhash", now); err != nil {
			t.Error(err)
			_ = w.Rollback()
			return
		}
		if err := w.Commit(); err != nil {
			t.Error(err)
		}
	}
	defer func() { afterVectorScan = nil }()
	hits, err := s.SearchVectorsBrute([]float32{1, 0}, 5, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("hydrated stale winner after hash change: %+v", hits)
	}
}

func vectorEQP(t *testing.T, s *Store, collection string) string {
	t.Helper()
	// REQ-IDX-02: matches SearchVectorsBrute's streaming scan.
	query := `
		SELECT cd.id, cd.hash, cv.seq, cv.pos, eb.embedding
		FROM content_docs cd
		CROSS JOIN content_vectors cv ON cv.hash = cd.hash
		CROSS JOIN embedding_blobs eb ON eb.hash_seq = cv.hash || '_' || cv.seq
		WHERE cd.active = 1`
	args := []any{}
	if collection != "" {
		query += ` AND EXISTS (SELECT 1 FROM documents d
			WHERE d.hash = cd.hash AND d.active = 1 AND d.collection = ?)`
		args = append(args, collection)
	}
	query += ` ORDER BY cd.id, cv.seq`
	rows, err := s.DB.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, " | ")
}

func seedEQPCorpus(t *testing.T, docs, embedded int) *Store {
	t.Helper()
	s := testVectorStore(t)
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < docs; i++ {
		body := fmt.Sprintf("doc %05d", i)
		hash := HashContent(body)
		if err := w.InsertContent(hash, body, now); err != nil {
			t.Fatal(err)
		}
		col := "c1"
		if i%2 == 1 {
			col = "c2"
		}
		if err := w.InsertDocument(col, fmt.Sprintf("d%05d.md", i), body, hash, now, now); err != nil {
			t.Fatal(err)
		}
		if i < embedded {
			if err := w.ReplaceEmbeddings(hash, []EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}, "m", now); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertStreamingPlan(t *testing.T, shape string, s *Store, analyze, collection string) {
	t.Helper()
	if analyze == "analyze" {
		if _, err := s.DB.Exec(`ANALYZE`); err != nil {
			t.Fatal(err)
		}
	}
	plan := vectorEQP(t, s, collection)
	t.Logf("%s analyze=%s collection=%q plan: %s", shape, analyze, collection, plan)
	if strings.Contains(plan, "TEMP B-TREE") {
		t.Errorf("%s analyze=%s col=%q plan uses TEMP B-TREE: %s", shape, analyze, collection, plan)
	}
	if strings.Contains(plan, "SCAN cv") || strings.Contains(plan, "SCAN eb") {
		t.Errorf("%s analyze=%s col=%q plan scans vector tables: %s", shape, analyze, collection, plan)
	}
}

func TestSearchVectorsStreamingPlan(t *testing.T) {
	sizes := []int{1000, 10000}
	if !testing.Short() && os.Getenv("QMD_LARGE_EQP") != "" {
		sizes = append(sizes, 100000)
	}
	for _, n := range sizes {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			embedded := n / 20
			if embedded < 1 {
				embedded = 1
			}
			dense := seedEQPCorpus(t, n, n)
			sparse := seedEQPCorpus(t, n, embedded)
			for _, state := range []string{"no-analyze", "analyze"} {
				for _, collection := range []string{"", "c1"} {
					assertStreamingPlan(t, "dense", dense, state, collection)
					assertStreamingPlan(t, "sparse", sparse, state, collection)
				}
			}
		})
	}
}
