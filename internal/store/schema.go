package store

import "fmt"

// REQ-IDX-02 (docs/index-model.md): content_docs is the one-row-per-hash search
// anchor; documents remains the path table. Canonical path/title are derived from
// the active path ordered by (collection, path), or '' when none is active.
// hashExpr must evaluate to a content hash in the surrounding SQL scope; inner
// aliases are always "dp" to avoid shadowing.

func canonicalPathSQL(hashExpr string) string {
	return fmt.Sprintf(`COALESCE((SELECT dp.collection || '/' || dp.path FROM documents dp
		WHERE dp.hash = %s AND dp.active = 1 ORDER BY dp.collection, dp.path LIMIT 1), '')`, hashExpr)
}

func canonicalTitleSQL(hashExpr string) string {
	return fmt.Sprintf(`COALESCE((SELECT dp.title FROM documents dp
		WHERE dp.hash = %s AND dp.active = 1 ORDER BY dp.collection, dp.path LIMIT 1), '')`, hashExpr)
}

func hasActivePathSQL(hashExpr string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM documents dp WHERE dp.hash = %s AND dp.active = 1)`, hashExpr)
}

// refreshContentDocsSQL keeps one content_docs row for hashExpr in sync with
// documents. Both statements are guarded by the content parent's existence so a
// cleanup cascade (content -> documents, content_docs) cannot resurrect a row
// whose content is already deleted, regardless of FK action order.
func refreshContentDocsSQL(hashExpr string) string {
	contentExists := fmt.Sprintf(`EXISTS (SELECT 1 FROM content c WHERE c.hash = %s)`, hashExpr)
	pathExists := fmt.Sprintf(`EXISTS (SELECT 1 FROM documents dp WHERE dp.hash = %s)`, hashExpr)
	return fmt.Sprintf(`
		DELETE FROM content_docs
		WHERE hash = %s AND %s AND NOT %s;
		INSERT INTO content_docs (hash, canonical_path, canonical_title, active)
		SELECT %s, %s, %s, %s
		WHERE %s AND %s
		ON CONFLICT(hash) DO UPDATE SET
			canonical_path = excluded.canonical_path,
			canonical_title = excluded.canonical_title,
			active = excluded.active
		WHERE content_docs.canonical_path != excluded.canonical_path
			OR content_docs.canonical_title != excluded.canonical_title
			OR content_docs.active != excluded.active;
	`, hashExpr, contentExists, pathExists, hashExpr,
		canonicalPathSQL(hashExpr), canonicalTitleSQL(hashExpr), hasActivePathSQL(hashExpr),
		contentExists, pathExists)
}

func schemaQueries() []string {
	return []string{
		// Drop legacy indexes superseded by composite (hash, active) and
		// (collection, active) prefixes; idempotent on fresh and migrated DBs.
		`DROP INDEX IF EXISTS idx_documents_hash`,
		`DROP INDEX IF EXISTS idx_documents_collection`,
		`CREATE TABLE IF NOT EXISTS content (
			hash TEXT PRIMARY KEY,
			doc TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS documents (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			collection TEXT NOT NULL,
			path TEXT NOT NULL,
			title TEXT NOT NULL,
			hash TEXT NOT NULL,
			created_at TEXT NOT NULL,
			modified_at TEXT NOT NULL,
			active INTEGER NOT NULL DEFAULT 1,
			FOREIGN KEY (hash) REFERENCES content(hash) ON DELETE CASCADE,
			UNIQUE(collection, path)
		)`,
		`CREATE TABLE IF NOT EXISTS content_docs (
			id INTEGER PRIMARY KEY,
			hash TEXT NOT NULL UNIQUE,
			canonical_path TEXT NOT NULL DEFAULT '',
			canonical_title TEXT NOT NULL DEFAULT '',
			active INTEGER NOT NULL DEFAULT 0,
			FOREIGN KEY (hash) REFERENCES content(hash) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_content_docs_active ON content_docs(active)`,
		`CREATE INDEX IF NOT EXISTS idx_documents_hash_active ON documents(hash, active)`,
		`CREATE INDEX IF NOT EXISTS idx_documents_collection_active ON documents(collection, active)`,
		`CREATE INDEX IF NOT EXISTS idx_documents_path ON documents(path, active)`,
		`CREATE TABLE IF NOT EXISTS content_vectors (
			hash TEXT NOT NULL,
			seq INTEGER NOT NULL DEFAULT 0,
			pos INTEGER NOT NULL DEFAULT 0,
			model TEXT NOT NULL,
			embedded_at TEXT NOT NULL,
			PRIMARY KEY (hash, seq)
		)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS documents_fts USING fts5(
			filepath, title, body,
			tokenize='porter unicode61'
		)`,
	}
}

func triggerQueries() []string {
	ai := refreshContentDocsSQL("new.hash")
	auNew := refreshContentDocsSQL("new.hash")
	auOld := refreshContentDocsSQL("old.hash")
	ad := refreshContentDocsSQL("old.hash")
	return []string{
		`CREATE TRIGGER IF NOT EXISTS documents_ai AFTER INSERT ON documents BEGIN
			` + ai + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS documents_au_new AFTER UPDATE ON documents
		WHEN old.hash != new.hash OR old.active != new.active
			OR old.collection != new.collection OR old.path != new.path
			OR old.title != new.title
		BEGIN
			` + auNew + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS documents_au_old AFTER UPDATE ON documents
		WHEN old.hash != new.hash
		BEGIN
			` + auOld + `
		END`,
		`CREATE TRIGGER IF NOT EXISTS documents_ad AFTER DELETE ON documents BEGIN
			` + ad + `
		END`,
		// content_docs triggers are the sole writers of documents_fts.
		`CREATE TRIGGER IF NOT EXISTS content_docs_ai AFTER INSERT ON content_docs
		WHEN new.active = 1
		BEGIN
			INSERT INTO documents_fts(rowid, filepath, title, body)
			SELECT new.id, new.canonical_path, new.canonical_title,
				(SELECT doc FROM content WHERE hash = new.hash);
		END`,
		`CREATE TRIGGER IF NOT EXISTS content_docs_ad AFTER DELETE ON content_docs BEGIN
			DELETE FROM documents_fts WHERE rowid = old.id;
		END`,
		`CREATE TRIGGER IF NOT EXISTS content_docs_au AFTER UPDATE ON content_docs BEGIN
			DELETE FROM documents_fts WHERE rowid = old.id;
			INSERT INTO documents_fts(rowid, filepath, title, body)
			SELECT new.id, new.canonical_path, new.canonical_title,
				(SELECT doc FROM content WHERE hash = new.hash)
			WHERE new.active = 1;
		END`,
	}
}

// initSchema creates the current schema and migrates legacy indexes inside one
// immediate transaction. Legacy triggers are dropped before the FTS rebuild, so
// re-running on an already-migrated index is an idempotent no-op.
func (s *Store) initSchema() error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Distinguish fresh, legacy, and already-migrated indexes inside the
	// immediate transaction so concurrent NewStore callers cannot both migrate.
	var hadContentDocs, hadDocuments int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'content_docs'`).Scan(&hadContentDocs); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'documents'`).Scan(&hadDocuments); err != nil {
		return err
	}
	legacy := hadContentDocs == 0 && hadDocuments > 0

	if legacy {
		for _, name := range []string{"documents_ai", "documents_ad", "documents_au"} {
			if _, err := tx.Exec(`DROP TRIGGER IF EXISTS ` + name); err != nil {
				return err
			}
		}
	}

	for _, q := range schemaQueries() {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("schema init failed: %w (query: %s)", err, q)
		}
	}

	if legacy {
		backfill := fmt.Sprintf(`
			INSERT OR IGNORE INTO content_docs (id, hash, canonical_path, canonical_title, active)
			SELECT MIN(o.id), o.hash, %s, %s, %s
			FROM documents o
			GROUP BY o.hash
			ORDER BY o.hash
		`, canonicalPathSQL("o.hash"), canonicalTitleSQL("o.hash"), hasActivePathSQL("o.hash"))
		if _, err := tx.Exec(backfill); err != nil {
			return fmt.Errorf("content_docs backfill failed: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM documents_fts`); err != nil {
			return err
		}
		if _, err := tx.Exec(`
			INSERT INTO documents_fts(rowid, filepath, title, body)
			SELECT cd.id, cd.canonical_path, cd.canonical_title, c.doc
			FROM content_docs cd
			JOIN content c ON c.hash = cd.hash
			WHERE cd.active = 1
		`); err != nil {
			return err
		}
	}

	for _, q := range triggerQueries() {
		if _, err := tx.Exec(q); err != nil {
			return fmt.Errorf("trigger init failed: %w (query: %s)", err, q)
		}
	}

	if legacy {
		violations, err := tx.Query(`PRAGMA foreign_key_check`)
		if err != nil {
			return err
		}
		hasViolations := violations.Next()
		err = violations.Err()
		violations.Close()
		if err != nil {
			return err
		}
		if hasViolations {
			return fmt.Errorf("foreign key check failed after schema migration")
		}
	}
	return tx.Commit()
}

// canonicalActivePath resolves the active path for a hash, optionally scoped to
// one collection, using the REQ-IDX-02 ordering rule. sql.ErrNoRows means no
// matching active path exists.
func (s *Store) canonicalActivePath(hash, collection string) (col, path, title string, err error) {
	q := `SELECT collection, path, title FROM documents
		WHERE hash = ? AND active = 1`
	args := []any{hash}
	if collection != "" {
		q += ` AND collection = ?`
		args = append(args, collection)
	}
	q += ` ORDER BY collection, path LIMIT 1`
	err = s.DB.QueryRow(q, args...).Scan(&col, &path, &title)
	return col, path, title, err
}
