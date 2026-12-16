package store

import (
	"os"
	"testing"
	"time"
)

func TestDocumentsCRUD(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "qmd-test-*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())

	s, err := NewStore(tmpFile.Name())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	content := "test content"
	hash := HashContent(content)
	now := time.Now().Truncate(time.Second)

	seedDocument(t, s, "testcol", "path/to/doc.md", "Test Title", hash, content, now, now)

	// Find Document
	doc, err := s.FindActiveDocument("testcol", "path/to/doc.md")
	if err != nil {
		t.Fatalf("FindActiveDocument failed: %v", err)
	}
	if doc.Title != "Test Title" {
		t.Errorf("Expected title 'Test Title', got '%s'", doc.Title)
	}

	// Get Active Paths
	paths, err := s.GetActiveDocumentPaths("testcol")
	if err != nil {
		t.Fatalf("GetActiveDocumentPaths failed: %v", err)
	}
	if len(paths) != 1 || paths[0] != "path/to/doc.md" {
		t.Errorf("Unexpected paths: %v", paths)
	}

	// Deactivate through Writer
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.DeactivateDocument("testcol", "path/to/doc.md"); err != nil {
		t.Fatalf("DeactivateDocument failed: %v", err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	_, err = s.FindActiveDocument("testcol", "path/to/doc.md")
	if err == nil {
		t.Error("Expected error finding deactivated document")
	}

	// Cleanup
	affected, err := s.CleanupOrphanedContentBatched()
	if err != nil {
		t.Fatalf("CleanupOrphanedContentBatched failed: %v", err)
	}
	if affected != 1 {
		t.Errorf("Expected 1 orphaned content deleted, got %d", affected)
	}
}

func TestWriterCommitAndRollback(t *testing.T) {
	s, err := NewStore(t.TempDir() + "/writer.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()

	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	hash := HashContent("committed")
	if err := w.InsertContent(hash, "committed", now); err != nil {
		t.Fatal(err)
	}
	if err := w.InsertDocument("c", "ok.md", "ok", hash, now, now); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	// Rollback after Commit is a no-op.
	if err := w.Rollback(); err != nil {
		t.Fatalf("Rollback after Commit = %v, want nil", err)
	}
	if _, err := s.FindActiveDocument("c", "ok.md"); err != nil {
		t.Fatalf("committed document missing: %v", err)
	}

	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	hash2 := HashContent("rolled back")
	if err := w.InsertContent(hash2, "rolled back", now); err != nil {
		t.Fatal(err)
	}
	if err := w.InsertDocument("c", "gone.md", "gone", hash2, now, now); err != nil {
		t.Fatal(err)
	}
	if err := w.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FindActiveDocument("c", "gone.md"); err == nil {
		t.Fatal("rolled-back document persisted")
	}
	var count int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM content WHERE hash = ?`, hash2).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("rolled-back content persisted: %d rows", count)
	}
}
