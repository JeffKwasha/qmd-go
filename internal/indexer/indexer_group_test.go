package indexer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "index.sqlite")
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestGroupFullBoundaries(t *testing.T) {
	if groupFull(indexGroupMaxFiles-1, indexGroupMaxBytes-1) {
		t.Fatal("group reported full below both boundaries")
	}
	if !groupFull(indexGroupMaxFiles, 0) {
		t.Fatal("group not full at file cap")
	}
	if !groupFull(1, indexGroupMaxBytes) {
		t.Fatal("group not full at byte cap")
	}
}

func TestIndexGroupRollbackIsolation(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()

	bodyA := "alpha"
	hashA := store.HashContent(bodyA)
	groupA := []indexOp{{kind: opInsert, path: "a.md", title: "a", hash: hashA, content: bodyA, fileTime: now}}
	if err := flushIndexOps(s, "c", groupA, now); err != nil {
		t.Fatalf("first group failed: %v", err)
	}

	bodyB := "beta"
	hashB := store.HashContent(bodyB)
	bodyC := "gamma"
	hashC := store.HashContent(bodyC)
	groupB := []indexOp{
		{kind: opInsert, path: "b.md", title: "b", hash: hashB, content: bodyB, fileTime: now},
		// Same collection/path violates UNIQUE(collection, path), failing the
		// group after the valid op has already run in the transaction.
		{kind: opInsert, path: "b.md", title: "dup", hash: hashC, content: bodyC, fileTime: now},
	}
	if err := flushIndexOps(s, "c", groupB, now); err == nil {
		t.Fatal("expected failing group to return an error")
	}

	if _, err := s.FindActiveDocument("c", "a.md"); err != nil {
		t.Fatalf("committed first group was lost: %v", err)
	}
	if _, err := s.FindActiveDocument("c", "b.md"); err == nil {
		t.Fatal("rolled-back group left b.md behind")
	}
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM content WHERE hash IN (?, ?)`, hashB, hashC).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rolled-back group left %d content rows", count)
	}
}

func TestIndexFilesWithSingleConnection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "one.md"), []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "two.md"), []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := newTestStore(t)
	s.DB.SetMaxOpenConns(1)

	done := make(chan error, 1)
	go func() { done <- IndexFiles(s, "c", dir, "*.md") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("IndexFiles stalled with one connection: a row set stayed open across a write")
	}
	doc, err := s.FindActiveDocument("c", "one.md")
	if err != nil || doc.Hash == "" {
		t.Fatalf("document not indexed: %v", err)
	}
}
