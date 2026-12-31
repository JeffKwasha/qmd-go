package store

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// REQ-IDX-02 (docs/index-model.md): one searchable item per content hash,
// with all active paths still addressable.

func newDedupTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir() + "/dedup.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		t.Fatal(err)
	}
	return s
}

func contentDocsRowCount(t *testing.T, s *Store, hash string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM content_docs WHERE hash = ?`, hash).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func ftsRowCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM documents_fts`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func seedDedupVectors(t *testing.T, s *Store, hash string, vec []float32) {
	t.Helper()
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	if err := w.ReplaceEmbeddings(hash, []EmbeddedChunk{{Pos: 1, Vec: vec}}, "model", now); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestREQIDX02OneSearchHitPerContentHash(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	shared := "shared unique body zebra"
	distinct := "different unique body mango"
	sharedHash := HashContent(shared)
	distinctHash := HashContent(distinct)

	seedDocument(t, s, "c1", "a.md", "alpha", sharedHash, shared, now, now)
	seedDocument(t, s, "c2", "b.md", "beta", sharedHash, shared, now, now)
	seedDocument(t, s, "c2", "c.md", "gamma", distinctHash, distinct, now, now)

	if got := contentDocsRowCount(t, s, sharedHash); got != 1 {
		t.Fatalf("REQ-IDX-02: expected 1 content_docs row for shared hash, got %d", got)
	}
	if got := ftsRowCount(t, s); got != 2 {
		t.Fatalf("REQ-IDX-02: expected 2 FTS rows, got %d", got)
	}

	fts, err := s.SearchFTS("unique body", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(fts) != 2 {
		t.Fatalf("REQ-IDX-02: expected 2 FTS hits, got %d", len(fts))
	}
	byHash := make(map[string]string)
	for _, r := range fts {
		if _, dup := byHash[r.Hash]; dup {
			t.Errorf("REQ-IDX-02: duplicate FTS hit for hash %s", r.Hash)
		}
		byHash[r.Hash] = r.DisplayPath
	}
	if byHash[sharedHash] != "c1/a.md" {
		t.Errorf("REQ-IDX-02: canonical path = %q, want c1/a.md", byHash[sharedHash])
	}

	// Collection-scoped search returns a path from the requested collection.
	scoped, err := s.SearchFTS("unique body", 10, "c2")
	if err != nil {
		t.Fatal(err)
	}
	foundShared := false
	for _, r := range scoped {
		if r.Hash == sharedHash {
			foundShared = true
			if r.DisplayPath != "c2/b.md" {
				t.Errorf("REQ-IDX-02: c2-scoped path = %q, want c2/b.md", r.DisplayPath)
			}
		}
		if !strings.HasPrefix(r.DisplayPath, "c2/") {
			t.Errorf("REQ-IDX-02: c2-scoped search returned %q", r.DisplayPath)
		}
	}
	if !foundShared {
		t.Error("REQ-IDX-02: c2-scoped search missed shared content")
	}

	// Vector search returns one winner per hash, not per path.
	seedDedupVectors(t, s, sharedHash, []float32{1, 0, 0})
	seedDedupVectors(t, s, distinctHash, []float32{0, 1, 0})
	vecs, err := s.SearchVectorsBrute([]float32{1, 0, 0}, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(vecs) != 2 {
		t.Fatalf("REQ-IDX-02: expected 2 vector winners, got %d", len(vecs))
	}
	seen := make(map[string]bool)
	for _, r := range vecs {
		if seen[r.Hash] {
			t.Errorf("REQ-IDX-02: duplicate vector winner for hash %s", r.Hash)
		}
		seen[r.Hash] = true
	}
	if len(seen) != 2 {
		t.Errorf("REQ-IDX-02: vector winners missing a distinct hash: %v", seen)
	}

	vecScoped, err := s.SearchVectorsBrute([]float32{1, 0, 0}, 2, "c2")
	if err != nil {
		t.Fatal(err)
	}
	if len(vecScoped) != 2 || vecScoped[0].DisplayPath != "c2/b.md" || vecScoped[0].Score != 1 {
		t.Fatalf("REQ-IDX-02: c2-scoped vector result = %+v, want c2/b.md first", vecScoped)
	}
	if vecScoped[1].DisplayPath != "c2/c.md" {
		t.Errorf("REQ-IDX-02: c2-scoped vector second hit = %q, want c2/c.md", vecScoped[1].DisplayPath)
	}
}

func TestREQIDX02CanonicalPathAliasesAndDocid(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	body := "canon body plover"
	hash := HashContent(body)

	// Insert non-canonical path first to prove canonical choice is deterministic.
	seedDocument(t, s, "b", "nickname.md", "nickname", hash, body, now, now)
	seedDocument(t, s, "a", "real.md", "real", hash, body, now, now)

	var canonical, title string
	var active int
	if err := s.DB.QueryRow(`SELECT canonical_path, canonical_title, active FROM content_docs WHERE hash = ?`, hash).
		Scan(&canonical, &title, &active); err != nil {
		t.Fatal(err)
	}
	if canonical != "a/real.md" || title != "real" || active != 1 {
		t.Fatalf("REQ-IDX-02: canonical = (%q, %q, %d), want (a/real.md, real, 1)", canonical, title, active)
	}

	// Non-canonical alias filename is not BM25-matchable.
	aliasHits, err := s.SearchFTS("nickname", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliasHits) != 0 {
		t.Errorf("REQ-IDX-02: non-canonical alias filename matched FTS: %+v", aliasHits)
	}
	canonHits, err := s.SearchFTS("real", 10, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(canonHits) != 1 || canonHits[0].DisplayPath != "a/real.md" {
		t.Errorf("REQ-IDX-02: canonical filename search = %+v", canonHits)
	}

	// FindByDocid is deterministic regardless of path count.
	col, path, gotHash, err := s.FindByDocid(hash[:6])
	if err != nil || gotHash != hash || col != "a" || path != "real.md" {
		t.Fatalf("REQ-IDX-02: FindByDocid = (%q,%q,%q,%v), want (a,real.md,%s,nil)", col, path, gotHash, err, hash)
	}
}

func TestREQIDX02AliasLifecycle(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	body := "lifecycle body swallow"
	hash := HashContent(body)
	seedDocument(t, s, "c", "a.md", "a", hash, body, now, now)
	seedDocument(t, s, "c", "b.md", "b", hash, body, now, now)
	seedDedupVectors(t, s, hash, []float32{1, 0})

	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.DeactivateDocument("c", "a.md"); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}

	var canonical string
	var active int
	if err := s.DB.QueryRow(`SELECT canonical_path, active FROM content_docs WHERE hash = ?`, hash).Scan(&canonical, &active); err != nil {
		t.Fatal(err)
	}
	if canonical != "c/b.md" || active != 1 {
		t.Fatalf("REQ-IDX-02: after deactivating canonical alias: (%q, %d), want (c/b.md, 1)", canonical, active)
	}
	fts, err := s.SearchFTS("lifecycle", 10, "")
	if err != nil || len(fts) != 1 {
		t.Fatalf("REQ-IDX-02: expected 1 FTS hit after first deactivation, got %v (%v)", fts, err)
	}

	// Re-adding a deactivated path succeeds; active duplicate still errors.
	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.InsertDocument("c", "a.md", "a", hash, now, now); err != nil {
		w.Rollback()
		t.Fatalf("REQ-IDX-02: re-adding deactivated path failed: %v", err)
	}
	if err := w.InsertDocument("c", "a.md", "dup", hash, now, now); err == nil {
		w.Rollback()
		t.Fatal("REQ-IDX-02: active duplicate insert should fail")
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}

	// Deactivate every alias: content_docs inactive, FTS empty, cleanup removes content.
	w, err = s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"a.md", "b.md"} {
		if err := w.DeactivateDocument("c", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow(`SELECT active FROM content_docs WHERE hash = ?`, hash).Scan(&active); err != nil || active != 0 {
		t.Fatalf("REQ-IDX-02: content_docs should be inactive, got (%d, %v)", active, err)
	}
	if got := ftsRowCount(t, s); got != 0 {
		t.Fatalf("REQ-IDX-02: expected 0 FTS rows, got %d", got)
	}
	removed, err := s.CleanupOrphanedContentBatched()
	if err != nil {
		t.Fatalf("REQ-IDX-02: cleanup failed: %v", err)
	}
	if removed == 0 {
		t.Error("REQ-IDX-02: cleanup did not remove orphaned content")
	}
	if got := contentDocsRowCount(t, s, hash); got != 0 {
		t.Errorf("REQ-IDX-02: cascade left %d content_docs rows", got)
	}
}

func TestREQIDX02HashChangeAndCollectionSQL(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	bodyA, bodyB := "hash change alpha", "hash change beta"
	hashA, hashB := HashContent(bodyA), HashContent(bodyB)
	seedDocument(t, s, "c", "a.md", "a", hashA, bodyA, now, now)
	seedDocument(t, s, "c", "b.md", "b", hashA, bodyA, now, now)

	doc, err := s.FindActiveDocument("c", "a.md")
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	if err := w.InsertContent(hashB, bodyB, now); err != nil {
		t.Fatal(err)
	}
	if err := w.UpdateDocument(doc.ID, "a", hashB, now); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}

	// Old hash remains active through c/b.md; new hash also active.
	for _, h := range []string{hashA, hashB} {
		var active int
		if err := s.DB.QueryRow(`SELECT active FROM content_docs WHERE hash = ?`, h).Scan(&active); err != nil || active != 1 {
			t.Fatalf("REQ-IDX-02: hash %s content_docs active = (%d,%v), want 1", h[:6], active, err)
		}
	}
	if got := ftsRowCount(t, s); got != 2 {
		t.Fatalf("REQ-IDX-02: expected 2 FTS rows after hash change, got %d", got)
	}

	// Raw collection SQL (collection rename/remove) refreshes content_docs/FTS.
	if _, err := s.DB.Exec(`UPDATE documents SET collection = ? WHERE collection = ?`, "renamed", "c"); err != nil {
		t.Fatal(err)
	}
	var canonical string
	if err := s.DB.QueryRow(`SELECT canonical_path FROM content_docs WHERE hash = ?`, hashA).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if canonical != "renamed/b.md" {
		t.Errorf("REQ-IDX-02: canonical after rename = %q, want renamed/b.md", canonical)
	}
	if _, err := s.DB.Exec(`DELETE FROM documents WHERE collection = ?`, "renamed"); err != nil {
		t.Fatal(err)
	}
	if got := ftsRowCount(t, s); got != 0 {
		t.Errorf("REQ-IDX-02: FTS rows after collection remove = %d, want 0", got)
	}
	if _, err := s.DB.Exec(`DELETE FROM content WHERE hash = ?`, hashA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DELETE FROM content WHERE hash = ?`, hashB); err != nil {
		t.Fatal(err)
	}
	if got := contentDocsRowCount(t, s, hashA) + contentDocsRowCount(t, s, hashB); got != 0 {
		t.Errorf("REQ-IDX-02: content_docs rows after content cascade = %d, want 0", got)
	}
}

func TestREQIDX02StatusCounts(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	body := "status body heron"
	hash := HashContent(body)
	seedDocument(t, s, "c1", "a.md", "a", hash, body, now, now)
	seedDocument(t, s, "c2", "b.md", "b", hash, body, now, now)

	st, err := s.GetStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.DocCount != 1 {
		t.Errorf("REQ-IDX-02: DocCount = %d, want 1", st.DocCount)
	}
	if st.PathCount != 2 {
		t.Errorf("REQ-IDX-02: PathCount = %d, want 2", st.PathCount)
	}
	sum := 0
	for _, c := range st.Collections {
		sum += c.ActiveCount
	}
	if sum != st.PathCount {
		t.Errorf("REQ-IDX-02: collection sum %d != PathCount %d", sum, st.PathCount)
	}
}

// legacySchemaSQL recreates the pre-REQ-IDX-02 schema so the migration can be
// exercised without touching any real index database.
var legacySchemaSQL = []string{
	`CREATE TABLE content (hash TEXT PRIMARY KEY, doc TEXT NOT NULL, created_at TEXT NOT NULL)`,
	`CREATE TABLE documents (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		collection TEXT NOT NULL, path TEXT NOT NULL, title TEXT NOT NULL,
		hash TEXT NOT NULL, created_at TEXT NOT NULL, modified_at TEXT NOT NULL,
		active INTEGER NOT NULL DEFAULT 1,
		FOREIGN KEY (hash) REFERENCES content(hash) ON DELETE CASCADE,
		UNIQUE(collection, path))`,
	`CREATE INDEX idx_documents_collection ON documents(collection, active)`,
	`CREATE INDEX idx_documents_hash ON documents(hash)`,
	`CREATE INDEX idx_documents_path ON documents(path, active)`,
	`CREATE TABLE content_vectors (
		hash TEXT NOT NULL, seq INTEGER NOT NULL DEFAULT 0, pos INTEGER NOT NULL DEFAULT 0,
		model TEXT NOT NULL, embedded_at TEXT NOT NULL, PRIMARY KEY (hash, seq))`,
	`CREATE VIRTUAL TABLE documents_fts USING fts5(filepath, title, body, tokenize='porter unicode61')`,
	`CREATE TRIGGER documents_ai AFTER INSERT ON documents WHEN new.active = 1 BEGIN
		INSERT INTO documents_fts(rowid, filepath, title, body)
		SELECT new.id, new.collection || '/' || new.path, new.title,
			(SELECT doc FROM content WHERE hash = new.hash); END`,
	`CREATE TRIGGER documents_ad AFTER DELETE ON documents BEGIN
		DELETE FROM documents_fts WHERE rowid = old.id; END`,
	`CREATE TRIGGER documents_au AFTER UPDATE ON documents BEGIN
		DELETE FROM documents_fts WHERE rowid = old.id AND new.active = 0;
		INSERT OR REPLACE INTO documents_fts(rowid, filepath, title, body)
		SELECT new.id, new.collection || '/' || new.path, new.title,
			(SELECT doc FROM content WHERE hash = new.hash) WHERE new.active = 1; END`,
}

func TestREQIDX02MigrationFromLegacySchema(t *testing.T) {
	dbPath := t.TempDir() + "/legacy.sqlite"
	db, err := sql.Open("sqlite3", fmt.Sprintf("file:%s?_journal_mode=WAL&_foreign_keys=on", dbPath))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range legacySchemaSQL {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Format(time.RFC3339)
	shared, distinct := "legacy shared body otter", "legacy distinct body lynx"
	hashShared, hashDistinct := HashContent(shared), HashContent(distinct)
	for _, d := range []struct{ col, path, title, hash, doc, active string }{
		{"c2", "b.md", "b", hashShared, shared, "1"},
		{"c1", "a.md", "a", hashShared, shared, "1"},
		{"c1", "gone.md", "gone", hashDistinct, distinct, "0"},
	} {
		if _, err := db.Exec(`INSERT OR IGNORE INTO content(hash, doc, created_at) VALUES (?,?,?)`, d.hash, d.doc, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO documents(collection,path,title,hash,created_at,modified_at,active)
			VALUES (?,?,?,?,?,?,?)`, d.col, d.path, d.title, d.hash, now, now, d.active); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO content_vectors(hash,seq,pos,model,embedded_at) VALUES (?,0,1,'m',?)`, hashShared, now); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Opening twice must be idempotent and preserve vectors and path rows.
	for i := 0; i < 2; i++ {
		s, err := NewStore(dbPath)
		if err != nil {
			t.Fatalf("REQ-IDX-02: migration open #%d failed: %v", i+1, err)
		}
		var bad int
		if err := s.DB.QueryRow(`PRAGMA foreign_key_check`).Scan(&bad); err == nil {
			t.Fatal("REQ-IDX-02: foreign_key_check reported violations")
		}
		for _, dropped := range []string{"idx_documents_hash", "idx_documents_collection"} {
			var name string
			if err := s.DB.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'index' AND name = ?`, dropped).Scan(&name); err == nil {
				t.Errorf("REQ-IDX-02: legacy index %s still present", dropped)
			}
		}
		var canonical string
		var active int
		if err := s.DB.QueryRow(`SELECT canonical_path, active FROM content_docs WHERE hash = ?`, hashShared).
			Scan(&canonical, &active); err != nil {
			t.Fatal(err)
		}
		if canonical != "c1/a.md" || active != 1 {
			t.Fatalf("REQ-IDX-02: migrated canonical = (%q,%d), want (c1/a.md,1)", canonical, active)
		}
		if err := s.DB.QueryRow(`SELECT canonical_path, active FROM content_docs WHERE hash = ?`, hashDistinct).
			Scan(&canonical, &active); err != nil {
			t.Fatal(err)
		}
		if canonical != "" || active != 0 {
			t.Fatalf("REQ-IDX-02: inactive-only migrated row = (%q,%d), want ('',0)", canonical, active)
		}
		if got := ftsRowCount(t, s); got != 1 {
			t.Fatalf("REQ-IDX-02: migrated FTS rows = %d, want 1", got)
		}
		var vectors int
		if err := s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors WHERE hash = ?`, hashShared).Scan(&vectors); err != nil || vectors != 1 {
			t.Fatalf("REQ-IDX-02: vectors lost in migration: (%d,%v)", vectors, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestREQIDX02AliasPathsRemainAddressable(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	body := "addressable body walrus"
	hash := HashContent(body)
	seedDocument(t, s, "c1", "a.md", "a", hash, body, now, now)
	seedDocument(t, s, "c2", "b.md", "b", hash, body, now, now)

	for _, p := range []struct{ col, path string }{{"c1", "a.md"}, {"c2", "b.md"}} {
		if !s.DocumentExists(p.col, p.path) {
			t.Errorf("REQ-IDX-02: DocumentExists(%q,%q) = false", p.col, p.path)
		}
		got, err := s.GetDocumentBody(p.col, p.path, 0, 0)
		if err != nil || got != body {
			t.Errorf("REQ-IDX-02: GetDocumentBody(%q,%q) = (%q,%v)", p.col, p.path, got, err)
		}
		col, path, gotBody, err := s.GetDocumentByVirtualPath("qmd://" + p.col + "/" + p.path)
		if err != nil || col != p.col || path != p.path || gotBody != body {
			t.Errorf("REQ-IDX-02: GetDocumentByVirtualPath(%q/%q) = (%q,%q,%q,%v)", p.col, p.path, col, path, gotBody, err)
		}
	}
	paths, err := s.ListDocumentPaths()
	if err != nil || len(paths) != 2 {
		t.Fatalf("REQ-IDX-02: ListDocumentPaths = (%+v,%v), want 2", paths, err)
	}
	colPaths, err := s.GetActiveDocumentPaths("c2")
	if err != nil || len(colPaths) != 1 || colPaths[0] != "b.md" {
		t.Fatalf("REQ-IDX-02: GetActiveDocumentPaths(c2) = (%v,%v), want [b.md]", colPaths, err)
	}
}

func TestREQIDX02ActiveContentCascadeClearsFTS(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	body := "cascade body seal"
	hash := HashContent(body)
	seedDocument(t, s, "c1", "a.md", "a", hash, body, now, now)
	seedDocument(t, s, "c2", "b.md", "b", hash, body, now, now)
	if got := ftsRowCount(t, s); got != 1 {
		t.Fatalf("REQ-IDX-02: expected 1 FTS row, got %d", got)
	}
	// Delete content while paths are still active: both FK cascades and their
	// triggers fire without resurrecting content_docs or violating FK.
	if _, err := s.DB.Exec(`DELETE FROM content WHERE hash = ?`, hash); err != nil {
		t.Fatalf("REQ-IDX-02: active content cascade failed: %v", err)
	}
	if got := contentDocsRowCount(t, s, hash); got != 0 {
		t.Errorf("REQ-IDX-02: cascade left %d content_docs rows", got)
	}
	if got := ftsRowCount(t, s); got != 0 {
		t.Errorf("REQ-IDX-02: cascade left %d FTS rows", got)
	}
}

func TestREQIDX02BulkDeactivationAndScaling(t *testing.T) {
	s := newDedupTestStore(t)
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		t.Fatal(err)
	}
	const unique = 20
	for i := 0; i < unique; i++ {
		body := fmt.Sprintf("bulk unique body %d", i)
		hash := HashContent(body)
		if err := w.InsertContent(hash, body, now); err != nil {
			t.Fatal(err)
		}
		for _, col := range []string{"c1", "c2"} {
			if err := w.InsertDocument(col, fmt.Sprintf("doc-%d.md", i), "t", hash, now, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := ftsRowCount(t, s); got != unique {
		t.Fatalf("REQ-IDX-02: FTS rows = %d, want %d unique hashes", got, unique)
	}
	st, err := s.GetStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.DocCount != unique || st.PathCount != 2*unique {
		t.Fatalf("REQ-IDX-02: status = (%d docs, %d paths), want (%d, %d)", st.DocCount, st.PathCount, unique, 2*unique)
	}
	// Bulk deactivation of every alias in c1 leaves one FTS row per hash.
	if _, err := s.DB.Exec(`UPDATE documents SET active = 0 WHERE collection = 'c1'`); err != nil {
		t.Fatal(err)
	}
	if got := ftsRowCount(t, s); got != unique {
		t.Fatalf("REQ-IDX-02: FTS rows after bulk deactivation = %d, want %d", got, unique)
	}
	st, err = s.GetStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st.DocCount != unique || st.PathCount != unique {
		t.Fatalf("REQ-IDX-02: status after bulk deactivation = (%d docs, %d paths), want (%d, %d)", st.DocCount, st.PathCount, unique, unique)
	}
}

func TestREQIDX02VectorScanUsesContentDocs(t *testing.T) {
	s := newDedupTestStore(t)
	rows, err := s.DB.Query(`EXPLAIN QUERY PLAN
		SELECT cd.id, cd.hash, cv.seq, cv.pos, eb.embedding
		FROM content_docs cd
		CROSS JOIN content_vectors cv ON cv.hash = cd.hash
		CROSS JOIN embedding_blobs eb ON eb.hash_seq = cv.hash || '_' || cv.seq
		WHERE cd.active = 1 ORDER BY cd.id, cv.seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail)
		plan.WriteByte('\n')
	}
	if strings.Contains(plan.String(), "SCAN documents") || strings.Contains(plan.String(), "SEARCH documents") {
		t.Errorf("REQ-IDX-02: vector scan still reads documents table:\n%s", plan.String())
	}
}
