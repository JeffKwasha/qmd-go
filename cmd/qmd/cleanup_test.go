package main

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
)

func TestCleanupMissingDatabaseCreatesNothing(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "missing.sqlite")
	if err := cleanupDatabase(dbPath, cleanupOptions{dryRun: true}); err != nil {
		t.Fatal(err)
	}
	if err := cleanupDatabase(dbPath, cleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("cleanup created files for missing DB: %v", entries)
	}
}

func fileHash(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func schemaNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT type || ':' || name FROM sqlite_master ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCleanupDryRunDoesNotModifyOrInitSchema(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "legacy.sqlite")
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE legacy (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO legacy VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	beforeSchema := schemaNames(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	beforeHash := fileHash(t, dbPath)

	if err := cleanupDatabase(dbPath, cleanupOptions{dryRun: true}); err != nil {
		t.Fatal(err)
	}
	if afterHash := fileHash(t, dbPath); afterHash != beforeHash {
		t.Fatal("dry-run modified the existing database file")
	}
	db, err = sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	afterSchema := schemaNames(t, db)
	if strings.Join(beforeSchema, ",") != strings.Join(afterSchema, ",") {
		t.Fatalf("dry-run changed schema:\nbefore: %v\nafter: %v", beforeSchema, afterSchema)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != "legacy.sqlite" {
			t.Errorf("dry-run created side-effect file %q", e.Name())
		}
	}
}

func TestCleanupFreshSchemaWithoutOptionalTables(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fresh.sqlite")
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cleanupDatabase(dbPath, cleanupOptions{dryRun: true}); err != nil {
		t.Fatalf("dry-run on fresh schema: %v", err)
	}
	if err := cleanupDatabase(dbPath, cleanupOptions{}); err != nil {
		t.Fatalf("cleanup on fresh schema without embedding_blobs/llm_cache: %v", err)
	}
}

func setupCleanupCorpus(t *testing.T, dbPath string, docs int) {
	t.Helper()
	s, err := store.NewStore(dbPath)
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
	pad := strings.Repeat("x", 4096)
	for i := 0; i < docs; i++ {
		body := fmt.Sprintf("doc %04d %s", i, pad)
		hash := store.HashContent(body)
		if err := w.InsertContent(hash, body, now); err != nil {
			t.Fatal(err)
		}
		if err := w.InsertDocument("c", fmt.Sprintf("d%04d.md", i), body, hash, now, now); err != nil {
			t.Fatal(err)
		}
		if err := w.ReplaceEmbeddings(hash, []store.EmbeddedChunk{{Pos: 0, Vec: []float32{1, 0}}}, "m", now); err != nil {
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
	for i := 0; i < docs/2; i++ {
		if err := w.DeactivateDocument("c", fmt.Sprintf("d%04d.md", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
}

func freelistCount(t *testing.T, dbPath string) int {
	t.Helper()
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB.QueryRow(`PRAGMA freelist_count`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCleanupRemovesOrphansDryRunAndNoVacuum(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "orphans.sqlite")
	const docs = 200
	setupCleanupCorpus(t, dbPath, docs)

	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := store.QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ContentOrphans != docs/2 || rep.VectorOrphans != docs/2 {
		t.Fatalf("setup stats = %+v, want content/vector orphans %d", rep, docs/2)
	}
	_ = s.Close()

	if err := cleanupDatabase(dbPath, cleanupOptions{dryRun: true}); err != nil {
		t.Fatal(err)
	}
	s, err = store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rep, err = store.QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep.ContentOrphans != docs/2 || rep.VectorOrphans != docs/2 {
		t.Fatalf("dry-run deleted rows: stats = %+v", rep)
	}
	_ = s.Close()

	if err := cleanupDatabase(dbPath, cleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	s, err = store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	rep, err = store.QueryCleanupStats(s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if rep != (store.CleanupReport{}) {
		t.Fatalf("after default cleanup stats = %+v, want zeros", rep)
	}
	var activeDocs, vectors, blobs int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM documents WHERE active = 1`).Scan(&activeDocs)
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors`).Scan(&vectors)
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM embedding_blobs`).Scan(&blobs)
	if activeDocs != docs/2 || vectors != docs/2 || blobs != docs/2 {
		t.Fatalf("active docs=%d vectors=%d blobs=%d, want %d each", activeDocs, vectors, blobs, docs/2)
	}
	_ = s.Close()

	if n := freelistCount(t, dbPath); n == 0 {
		t.Fatal("default cleanup ran VACUUM (freelist_count == 0), want freelist preserved")
	}
	if err := cleanupDatabase(dbPath, cleanupOptions{vacuum: true}); err != nil {
		t.Fatalf("cleanup --vacuum: %v", err)
	}
	if n := freelistCount(t, dbPath); n != 0 {
		t.Fatalf("cleanup --vacuum left freelist_count = %d, want 0", n)
	}
}

func TestCleanupDropsLegacyLLMCacheTable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy-cache.sqlite")
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`CREATE TABLE llm_cache (hash TEXT PRIMARY KEY, result TEXT NOT NULL, created_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO llm_cache VALUES ('h', 'r', 't')`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	if err := cleanupDatabase(dbPath, cleanupOptions{}); err != nil {
		t.Fatal(err)
	}
	s, err = store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='llm_cache'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("legacy llm_cache table survived cleanup")
	}
}
