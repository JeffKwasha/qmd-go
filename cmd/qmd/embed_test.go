package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
)

type embedTestServer struct {
	mu             sync.Mutex
	batchRequests  int
	singleRequests int
	batchSizes     []int
	singleTexts    []string
	batchHandler   func(texts []string) (int, string)
	singleHandler  func(text string) (int, string)
}

func happyEmbedJSON(texts []string) string {
	entries := make([]map[string]any, 0, len(texts))
	for i := range texts {
		entries = append(entries, map[string]any{"index": i, "embedding": []float32{1, 0}})
	}
	b, _ := json.Marshal(map[string]any{"data": entries})
	return string(b)
}

func (f *embedTestServer) start(t *testing.T) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		raw := bytes.TrimSpace(req.Input)
		batch := len(raw) > 0 && raw[0] == '['
		var texts []string
		if batch {
			if err := json.Unmarshal(raw, &texts); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		} else {
			var one string
			if err := json.Unmarshal(raw, &one); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			texts = []string{one}
		}
		f.mu.Lock()
		if batch {
			f.batchRequests++
			f.batchSizes = append(f.batchSizes, len(texts))
		} else {
			f.singleRequests++
			f.singleTexts = append(f.singleTexts, texts[0])
		}
		f.mu.Unlock()
		status, body := 200, ""
		if batch {
			if f.batchHandler != nil {
				status, body = f.batchHandler(texts)
			} else {
				body = happyEmbedJSON(texts)
			}
		} else {
			if f.singleHandler != nil {
				status, body = f.singleHandler(texts[0])
			} else {
				body = happyEmbedJSON(texts)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OLLAMA_HOST", srv.URL)
}

type seedVector struct {
	body   string
	chunks []store.EmbeddedChunk
}

func setupEmbedTestIndex(t *testing.T, embedModel string, docs map[string]string, oldModel string, oldVectors []seedVector) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("QMD_CONFIG_DIR", dir)
	dbPath := filepath.Join(dir, "index.sqlite")
	yml := "db_path: " + dbPath + "\ncollections: {}\n"
	if embedModel != "" {
		yml = "db_path: " + dbPath + "\nembed_model: " + embedModel + "\ncollections: {}\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "index.yml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for path, body := range docs {
		writeTestDoc(t, st, "c", path, path, store.HashContent(body), body, now, now)
	}
	if len(oldVectors) > 0 {
		if err := st.EnsureEmbeddingBlobTable(); err != nil {
			t.Fatal(err)
		}
		for _, v := range oldVectors {
			writeTestEmbeddings(t, st, store.HashContent(v.body), v.chunks, oldModel, now)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, dbPath
}

func openEmbedCheck(t *testing.T, dbPath string) *store.Store {
	t.Helper()
	st, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func vectorRowCount(t *testing.T, st *store.Store) int {
	t.Helper()
	var n int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestEmbedForceProbeKeepsVectorsOnDeadBackend(t *testing.T) {
	_, dbPath := setupEmbedTestIndex(t, "old-model", map[string]string{"a.md": "alpha"}, "old-model",
		[]seedVector{{body: "alpha", chunks: []store.EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}}})
	f := &embedTestServer{singleHandler: func(text string) (int, string) { return 500, "down" }}
	f.start(t)

	err := embedIndex("index", true, "new-model")
	if err == nil {
		t.Fatal("force against dead backend succeeded")
	}
	if !strings.Contains(err.Error(), "existing vectors were kept") {
		t.Fatalf("error = %v, want kept-vectors message", err)
	}
	st := openEmbedCheck(t, dbPath)
	if got := vectorRowCount(t, st); got != 1 {
		t.Fatalf("vectors after failed force = %d, want 1 preserved", got)
	}
	models, err := st.EmbeddingModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0] != "old-model" {
		t.Fatalf("models = %v, want old-model preserved", models)
	}
}

func TestEmbedForceRebuildsAndReusesProbedClient(t *testing.T) {
	_, dbPath := setupEmbedTestIndex(t, "old-model", map[string]string{"a.md": "alpha"}, "old-model",
		[]seedVector{{body: "alpha", chunks: []store.EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}}})
	f := &embedTestServer{}
	f.start(t)

	if err := embedIndex("index", true, "new-model"); err != nil {
		t.Fatalf("force rebuild: %v", err)
	}
	probes := 0
	for _, text := range f.singleTexts {
		if text == "qmd embed probe" {
			probes++
		}
	}
	if probes != 1 {
		t.Errorf("probe requests = %d, want 1", probes)
	}
	if f.singleRequests != 2 {
		t.Errorf("single requests = %d, want 2 (probe + one-chunk doc)", f.singleRequests)
	}
	st := openEmbedCheck(t, dbPath)
	pending, err := st.PendingEmbeddingCount()
	if err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("pending after force rebuild = %d, want 0", pending)
	}
	if got := vectorRowCount(t, st); got != 1 {
		t.Errorf("vectors after force rebuild = %d, want 1", got)
	}
	models, err := st.EmbeddingModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0] != "new-model" {
		t.Errorf("models = %v, want new-model", models)
	}
	yml, _ := os.ReadFile(filepath.Join(os.Getenv("QMD_CONFIG_DIR"), "index.yml"))
	if !strings.Contains(string(yml), "embed_model: new-model") {
		t.Errorf("index.yml did not record new-model:\n%s", yml)
	}
}

func TestEmbedBatchesThirtyTwoTextsAndDoublesOn32(t *testing.T) {
	docs := make(map[string]string, 40)
	for i := 0; i < 40; i++ {
		docs[filepath.Join("d", string(rune('a'+i%26))+string(rune('a'+i/26))+".md")] = "doc body " + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	_, dbPath := setupEmbedTestIndex(t, "", docs, "", nil)
	f := &embedTestServer{}
	f.start(t)

	if err := embedIndex("index", false, "model-a"); err != nil {
		t.Fatalf("embed: %v", err)
	}
	if f.singleRequests != 0 {
		t.Errorf("non-force single requests = %d, want 0 (no probe)", f.singleRequests)
	}
	if f.batchRequests != 2 {
		t.Fatalf("batch requests = %d, want 2", f.batchRequests)
	}
	if len(f.batchSizes) != 2 || f.batchSizes[0] != 32 || f.batchSizes[1] != 8 {
		t.Fatalf("batch sizes = %v, want [32 8]", f.batchSizes)
	}
	st := openEmbedCheck(t, dbPath)
	pending, err := st.PendingEmbeddingCount()
	if err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("pending = %d, want 0", pending)
	}
	if got := vectorRowCount(t, st); got != 40 {
		t.Errorf("vector rows = %d, want 40", got)
	}
}

func TestEmbedPartialForceFailureRecordsModelAndRetries(t *testing.T) {
	_, dbPath := setupEmbedTestIndex(t, "old-model",
		map[string]string{"good.md": "good-marker", "bad.md": "bad-marker"},
		"old-model",
		[]seedVector{{body: "good-marker", chunks: []store.EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}}})
	partial := func(texts []string) (int, string) {
		entries := make([]map[string]any, 0, len(texts))
		for i, text := range texts {
			entry := map[string]any{"embedding": []float32{1, 0}}
			if !strings.Contains(text, "bad-marker") {
				entry["index"] = i
			}
			entries = append(entries, entry)
		}
		b, _ := json.Marshal(map[string]any{"data": entries})
		return 200, string(b)
	}
	f := &embedTestServer{batchHandler: partial}
	f.start(t)

	err := embedIndex("index", true, "new-model")
	if err == nil {
		t.Fatal("partial force run should report failed documents")
	}
	if !strings.Contains(err.Error(), "failed to embed") {
		t.Fatalf("error = %v, want failed-to-embed message", err)
	}
	st := openEmbedCheck(t, dbPath)
	pending, err := st.PendingEmbeddingCount()
	if err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending after partial force = %d, want 1 (failed doc only)", pending)
	}
	yml, _ := os.ReadFile(filepath.Join(os.Getenv("QMD_CONFIG_DIR"), "index.yml"))
	if !strings.Contains(string(yml), "embed_model: new-model") {
		t.Fatalf("partial success did not record new-model:\n%s", yml)
	}

	// Fix the endpoint; non-force run uses the recorded model and retries the
	// pending document instead of refusing a model change.
	f.batchHandler = nil
	if err := embedIndex("index", false, ""); err != nil {
		t.Fatalf("retry run: %v", err)
	}
	models, err := st.EmbeddingModels()
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || models[0] != "new-model" {
		t.Fatalf("models after retry = %v, want new-model", models)
	}
	pending, err = st.PendingEmbeddingCount()
	if err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Errorf("pending after retry = %d, want 0", pending)
	}
	if got := vectorRowCount(t, st); got != 2 {
		t.Errorf("vector rows after retry = %d, want 2", got)
	}
}

func TestEmbedAllFailedFlushMarksEveryContributingDocIncomplete(t *testing.T) {
	docs := make(map[string]string, 8)
	for i := 0; i < 8; i++ {
		docs["doc-"+string(rune('a'+i))+".md"] = strings.Repeat("word ", 3000) + " unique-" + string(rune('a'+i))
	}
	_, dbPath := setupEmbedTestIndex(t, "", docs, "", nil)
	f := &embedTestServer{batchHandler: func(texts []string) (int, string) {
		return 500, "boom"
	}}
	f.start(t)

	err := embedIndex("index", false, "model-fail")
	if err == nil {
		t.Fatal("all-failed run should error")
	}
	if !strings.Contains(err.Error(), "document(s) failed to embed") {
		t.Fatalf("error = %v", err)
	}
	st := openEmbedCheck(t, dbPath)
	pending, err := st.PendingEmbeddingCount()
	if err != nil {
		t.Fatal(err)
	}
	if pending != 8 {
		t.Fatalf("pending after all-failed flush = %d, want all 8 docs incomplete", pending)
	}
	if got := vectorRowCount(t, st); got != 0 {
		t.Fatalf("vector rows after all-failed run = %d, want 0", got)
	}
	yml, _ := os.ReadFile(filepath.Join(os.Getenv("QMD_CONFIG_DIR"), "index.yml"))
	if strings.Contains(string(yml), "embed_model:") {
		t.Fatalf("all-failed run recorded a model:\n%s", yml)
	}
}

func TestEmbedLatchFallbackEndToEnd(t *testing.T) {
	_, dbPath := setupEmbedTestIndex(t, "", map[string]string{"a.md": "alpha", "b.md": "beta"}, "", nil)
	f := &embedTestServer{
		batchHandler: func(texts []string) (int, string) { return 422, "no arrays" },
	}
	f.start(t)

	if err := embedIndex("index", false, "model-latch"); err != nil {
		t.Fatalf("embed with latch fallback: %v", err)
	}
	if f.batchRequests != 1 {
		t.Errorf("batch requests = %d, want 1 (latched after 422)", f.batchRequests)
	}
	if f.singleRequests != 2 {
		t.Errorf("single requests = %d, want 2 (one per item)", f.singleRequests)
	}
	st := openEmbedCheck(t, dbPath)
	if got := vectorRowCount(t, st); got != 2 {
		t.Errorf("vector rows = %d, want 2", got)
	}
}

func TestCheckpointTruncateToleratesBusy(t *testing.T) {
	s, err := store.NewStore(filepath.Join(t.TempDir(), "busy.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	old := embedTruncateTimeout
	embedTruncateTimeout = 25
	defer func() { embedTruncateTimeout = old }()
	done := make(chan error, 1)
	go func() { done <- checkpointTruncateTolerant(s) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("checkpointTruncateTolerant = %v, want BUSY tolerated", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("checkpointTruncateTolerant did not return")
	}
}
