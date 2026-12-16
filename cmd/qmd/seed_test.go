package main

import (
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
)

// writeTestDoc seeds one document through the Writer transaction; tests share
// this helper for the indexer and embedding paths.
func writeTestDoc(t *testing.T, st *store.Store, collection, docPath, title, hash, body string, createdAt, modifiedAt time.Time) {
	t.Helper()
	w, err := st.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	if err := w.InsertContent(hash, body, createdAt); err != nil {
		t.Fatal(err)
	}
	if err := w.InsertDocument(collection, docPath, title, hash, createdAt, modifiedAt); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
}
