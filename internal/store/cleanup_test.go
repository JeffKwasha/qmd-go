package store

import (
	"fmt"
	"testing"
	"time"
)

func TestCleanupBatchedLargeAndStats(t *testing.T) {
	s, err := NewStore(t.TempDir() + "/cleanup.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const n = 620
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		body := fmt.Sprintf("body %04d", i)
		hash := HashContent(body)
		if err := w.InsertContent(hash, body, now); err != nil {
			t.Fatal(err)
		}
		if err := w.InsertDocument("c", fmt.Sprintf("d%04d.md", i), body, hash, now, now); err != nil {
			t.Fatal(err)
		}
		if err := w.ReplaceEmbeddings(hash, []EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}, "m", now); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := w.DeactivateDocument("c", fmt.Sprintf("d%04d.md", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	rep, err := QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ContentOrphans != n || rep.VectorOrphans != n || rep.BlobOrphans != 0 || rep.CacheRows != 0 {
		t.Fatalf("before cleanup stats = %+v, want content=%d vectors=%d blobs=0 cache=0", rep, n, n)
	}
	vectors, blobs, err := s.CleanupOrphanedVectorsAndBlobs()
	if err != nil {
		t.Fatal(err)
	}
	if vectors != n || blobs != n {
		t.Fatalf("deleted vectors=%d blobs=%d, want %d/%d across multiple batches", vectors, blobs, n, n)
	}
	content, err := s.CleanupOrphanedContentBatched()
	if err != nil {
		t.Fatal(err)
	}
	if content != n {
		t.Fatalf("deleted content=%d, want %d across multiple batches", content, n)
	}
	rep, err = QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep != (CleanupReport{}) {
		t.Fatalf("after cleanup stats = %+v, want zeros", rep)
	}
}

func TestDropLLMCache(t *testing.T) {
	s, err := NewStore(t.TempDir() + "/cache.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.DB.Exec(`CREATE TABLE llm_cache (hash TEXT PRIMARY KEY, result TEXT NOT NULL, created_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO llm_cache VALUES ('h', 'r', 't')`); err != nil {
		t.Fatal(err)
	}
	rep, err := QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CacheRows != 1 {
		t.Fatalf("cache rows = %d, want 1", rep.CacheRows)
	}
	dropped, err := s.DropLLMCache()
	if err != nil || !dropped {
		t.Fatalf("DropLLMCache = %v, %v; want true, nil", dropped, err)
	}
	dropped, err = s.DropLLMCache()
	if err != nil || dropped {
		t.Fatalf("second DropLLMCache = %v, %v; want false, nil", dropped, err)
	}
	rep, err = QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep.CacheRows != 0 {
		t.Fatalf("cache rows after drop = %d, want 0", rep.CacheRows)
	}
}
