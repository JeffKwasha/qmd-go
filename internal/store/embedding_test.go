package store

import (
	"testing"
	"time"
)

func TestReplaceEmbeddingsPrunesStaleSeqs(t *testing.T) {
	s, err := NewStore(t.TempDir() + "/embed.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ReplaceEmbeddings("h1", []EmbeddedChunk{
		{Pos: 0, Vec: []float32{1, 0}},
		{Pos: 10, Vec: []float32{0, 1}},
		{Pos: 20, Vec: []float32{1, 1}},
	}, "m", now); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	var cv, blobs int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors WHERE hash = 'h1'`).Scan(&cv)
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM embedding_blobs WHERE hash_seq LIKE 'h1\_%' ESCAPE '\'`).Scan(&blobs)
	if cv != 3 || blobs != 3 {
		t.Fatalf("after 3-chunk write: cv=%d blobs=%d, want 3 and 3", cv, blobs)
	}

	// Shrink in a rolled-back transaction: old rows must survive.
	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ReplaceEmbeddings("h1", []EmbeddedChunk{{Pos: 0, Vec: []float32{2, 0}}}, "m", now); err != nil {
		t.Fatal(err)
	}
	if err := w.Rollback(); err != nil {
		t.Fatal(err)
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors WHERE hash = 'h1'`).Scan(&cv)
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM embedding_blobs WHERE hash_seq LIKE 'h1\_%' ESCAPE '\'`).Scan(&blobs)
	if cv != 3 || blobs != 3 {
		t.Fatalf("after rollback: cv=%d blobs=%d, want 3 and 3", cv, blobs)
	}

	// Shrink and commit: stale seqs must be pruned from both tables.
	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.ReplaceEmbeddings("h1", []EmbeddedChunk{{Pos: 0, Vec: []float32{2, 0}}}, "m", now); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors WHERE hash = 'h1'`).Scan(&cv)
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM embedding_blobs WHERE hash_seq LIKE 'h1\_%' ESCAPE '\'`).Scan(&blobs)
	if cv != 1 || blobs != 1 {
		t.Fatalf("after shrink: cv=%d blobs=%d, want 1 and 1", cv, blobs)
	}
}

func TestEmbeddingWorkPageKeyset(t *testing.T) {
	s, err := NewStore(t.TempDir() + "/work.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	for _, body := range []string{"a", "b", "c"} {
		seedDocument(t, s, "col", body+".md", body, HashContent(body), body, now, now)
	}
	page1, err := s.EmbeddingWorkPage("", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 2 || page1[0].Hash >= page1[1].Hash {
		t.Fatalf("page1 = %+v, want 2 hashes in order", page1)
	}
	page2, err := s.EmbeddingWorkPage(page1[1].Hash, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 1 || page2[0].Hash <= page1[1].Hash {
		t.Fatalf("page2 = %+v, want 1 hash after %s", page2, page1[1].Hash)
	}
	if got, err := s.PendingEmbeddingCount(); err != nil || got != 3 {
		t.Fatalf("PendingEmbeddingCount = %d, %v; want 3", got, err)
	}
}
