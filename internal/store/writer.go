package store

import (
	"database/sql"
	"time"
)

// Writer is a single SQLite transaction for store writes. Every write that
// mutates index state goes through it so commits are grouped and bounded by
// the caller. Rollback is a no-op after Commit so callers can write:
//
//	w, err := s.BeginWriter()
//	if err != nil { return err }
//	defer w.Rollback()
//	...
//	return w.Commit()
type Writer struct {
	tx     *sql.Tx
	closed bool
}

// BeginWriter starts a write transaction. The store's DSN uses
// _txlock=immediate, so the write lock is taken at Begin.
func (s *Store) BeginWriter() (*Writer, error) {
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	return &Writer{tx: tx}, nil
}

// Commit commits the transaction. Rollback after this is a no-op.
func (w *Writer) Commit() error {
	if w.closed {
		return sql.ErrTxDone
	}
	w.closed = true
	return w.tx.Commit()
}

// Rollback aborts the transaction. It is a no-op (nil) after Commit or after
// an earlier Rollback, which makes `defer w.Rollback()` safe everywhere.
func (w *Writer) Rollback() error {
	if w.closed {
		return nil
	}
	w.closed = true
	return w.tx.Rollback()
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

func insertContent(e execer, hash, content string, createdAt time.Time) error {
	_, err := e.Exec(`INSERT OR IGNORE INTO content (hash, doc, created_at) VALUES (?, ?, ?)`,
		hash, content, createdAt.Format(time.RFC3339))
	return err
}

// REQ-IDX-02 (docs/index-model.md): revive a deactivated path row if one exists;
// otherwise plain INSERT so an active duplicate still violates UNIQUE(collection, path).
// An ON CONFLICT ... DO UPDATE ... WHERE active = 0 would silently ignore active
// conflicts instead of raising.
func insertDocument(e execer, collection, path, title, hash string, createdAt, modifiedAt time.Time) error {
	created := createdAt.Format(time.RFC3339)
	modified := modifiedAt.Format(time.RFC3339)
	res, err := e.Exec(`
		UPDATE documents SET title = ?, hash = ?, created_at = ?, modified_at = ?, active = 1
		WHERE collection = ? AND path = ? AND active = 0
	`, title, hash, created, modified, collection, path)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	_, err = e.Exec(`
		INSERT INTO documents (collection, path, title, hash, created_at, modified_at, active)
		VALUES (?, ?, ?, ?, ?, ?, 1)
	`, collection, path, title, hash, created, modified)
	return err
}

func updateDocument(e execer, id int64, title, hash string, modifiedAt time.Time) error {
	_, err := e.Exec(`UPDATE documents SET title = ?, hash = ?, modified_at = ? WHERE id = ?`,
		title, hash, modifiedAt.Format(time.RFC3339), id)
	return err
}

func deactivateDocument(e execer, collection, path string) error {
	_, err := e.Exec(`UPDATE documents SET active = 0 WHERE collection = ? AND path = ? AND active = 1`,
		collection, path)
	return err
}

func (w *Writer) InsertContent(hash, content string, createdAt time.Time) error {
	return insertContent(w.tx, hash, content, createdAt)
}

func (w *Writer) InsertDocument(collection, path, title, hash string, createdAt, modifiedAt time.Time) error {
	return insertDocument(w.tx, collection, path, title, hash, createdAt, modifiedAt)
}

func (w *Writer) UpdateDocument(id int64, title, hash string, modifiedAt time.Time) error {
	return updateDocument(w.tx, id, title, hash, modifiedAt)
}

func (w *Writer) DeactivateDocument(collection, path string) error {
	return deactivateDocument(w.tx, collection, path)
}
