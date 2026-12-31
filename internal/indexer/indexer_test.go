package indexer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
)

func TestIndexFiles(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "qmd-index-test")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// Create dummy file
	os.WriteFile(filepath.Join(tmpDir, "test.md"), []byte("# Hello World"), 0644)

	// Create store
	tmpDb, err := os.CreateTemp("", "qmd-db-*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	tmpDb.Close()
	defer os.Remove(tmpDb.Name())

	s, err := store.NewStore(tmpDb.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := IndexFiles(s, "testcol", tmpDir, "*.md"); err != nil {
		t.Fatalf("IndexFiles failed: %v", err)
	}

	// Verify
	doc, err := s.FindActiveDocument("testcol", "test.md")
	if err != nil {
		t.Fatalf("Document not found: %v", err)
	}
	if doc.Title != "test.md" {
		t.Errorf("Expected title 'test.md', got '%s'", doc.Title)
	}

	// Update file
	os.WriteFile(filepath.Join(tmpDir, "test.md"), []byte("# Hello World Updated"), 0644)

	// Re-index
	time.Sleep(10 * time.Millisecond)
	if err := IndexFiles(s, "testcol", tmpDir, "*.md"); err != nil {
		t.Fatalf("IndexFiles failed: %v", err)
	}

	// Verify update
	doc2, _ := s.FindActiveDocument("testcol", "test.md")
	if doc2.Hash == doc.Hash {
		t.Error("Hash should have changed")
	}

	// Delete file
	os.Remove(filepath.Join(tmpDir, "test.md"))

	// Re-index
	time.Sleep(10 * time.Millisecond)
	if err := IndexFiles(s, "testcol", tmpDir, "*.md"); err != nil {
		t.Fatalf("IndexFiles failed: %v", err)
	}

	// Verify deletion
	_, err = s.FindActiveDocument("testcol", "test.md")
	if err == nil {
		t.Error("Document should be deactivated")
	}
}

// REQ-IDX-01 (docs/http-mcp.md, "Collection traversal"): expansion must not
// follow directory symlinks, even when they point back into the collection.
func TestIndexFilesDoesNotFollowSymlinkLoops(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes", "keep.md"), []byte("# Keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, link := range [][2]string{
		{filepath.Join(root, "loop"), "."},
		{filepath.Join(root, "notes", "up"), ".."},
		{filepath.Join(root, "link.md"), filepath.Join("notes", "keep.md")},
	} {
		if err := os.Symlink(link[1], link[0]); err != nil {
			t.Fatal(err)
		}
	}

	dbPath := filepath.Join(t.TempDir(), "index.sqlite")
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, pattern := range []string{"**/*.md", "**"} {
		done := make(chan error, 1)
		go func() { done <- IndexFiles(s, "testcol", root, pattern) }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("IndexFiles(%q): %v", pattern, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("REQ-IDX-01: IndexFiles(%q) did not terminate with a self-referential symlink", pattern)
		}
	}

	paths, err := s.GetActiveDocumentPaths("testcol")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"notes/keep.md": true, "link.md": true}
	for _, p := range paths {
		if !want[p] {
			t.Errorf("unexpected indexed path %q (directory symlink followed?)", p)
		}
		delete(want, p)
	}
	for p := range want {
		t.Errorf("missing indexed path %q", p)
	}
}
