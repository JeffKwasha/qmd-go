package store

import (
	"testing"
	"time"
)

// seedDocument writes one document through a Writer transaction, the only
// write path left in the store.
func seedDocument(t *testing.T, s *Store, collection, path, title, hash, content string, created, modified time.Time) {
	t.Helper()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	if err := w.InsertContent(hash, content, created); err != nil {
		t.Fatal(err)
	}
	if err := w.InsertDocument(collection, path, title, hash, created, modified); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
}
