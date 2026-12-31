package store

import (
	"database/sql"
	"fmt"

	"github.com/ba0f3/qmd-go/internal/config"

	_ "github.com/mattn/go-sqlite3"
)

type Store struct {
	DB     *sql.DB
	DBPath string
}

// GetDefaultDbPath resolves the SQLite path for a named index.
// Deprecated: use config.DBPathFor, which additionally honours db_path in the
// index config file (so CLI and MCP server agree on one location).
func GetDefaultDbPath(indexName string) (string, error) {
	return config.DBPathFor(indexName)
}

func NewStore(dbPath string) (*Store, error) {
	if dbPath == "" {
		var err error
		dbPath, err = GetDefaultDbPath("index")
		if err != nil {
			return nil, err
		}
	}

	// DSN: WAL + foreign keys; immediate write transactions keep grouped write
	// transactions bounded and short; NORMAL avoids an fsync per group commit
	// (OS/power loss can drop commits since last checkpoint, but the index is a
	// derived cache and integrity is preserved).
	dsn := fmt.Sprintf("file:%s?_journal_mode=WAL&_foreign_keys=on&_busy_timeout=120000&_synchronous=NORMAL&_txlock=immediate", dbPath)
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}

	if err := db.Ping(); err != nil {
		return nil, err
	}

	s := &Store{DB: db, DBPath: dbPath}
	if err := s.initSchema(); err != nil {
		db.Close()
		return nil, err
	}

	return s, nil
}

func (s *Store) Close() error {
	return s.DB.Close()
}

// Status holds index status for the status command.
type Status struct {
	DBPath      string
	DocCount    int // distinct content hashes (REQ-IDX-02)
	PathCount   int // active path rows
	VectorCount int
	Collections []CollectionStatus
}

// CollectionStatus is per-collection stats.
type CollectionStatus struct {
	Name         string
	ActiveCount  int
	LastModified string
}

// GetStatus returns index path, document count, vector count, and per-collection stats.
func (s *Store) GetStatus() (*Status, error) {
	st := &Status{DBPath: s.DBPath}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM content_docs WHERE active = 1`).Scan(&st.DocCount); err != nil {
		return nil, err
	}
	if err := s.DB.QueryRow(`SELECT COUNT(*) FROM documents WHERE active = 1`).Scan(&st.PathCount); err != nil {
		return nil, err
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM content_vectors`).Scan(&st.VectorCount)

	rows, err := s.DB.Query(`
		SELECT collection, COUNT(*) as cnt, MAX(modified_at) as last_modified
		FROM documents WHERE active = 1
		GROUP BY collection
		ORDER BY collection
	`)
	if err != nil {
		return st, nil
	}
	defer rows.Close()
	for rows.Next() {
		var c CollectionStatus
		var lastMod sql.NullString
		if err := rows.Scan(&c.Name, &c.ActiveCount, &lastMod); err != nil {
			continue
		}
		if lastMod.Valid {
			c.LastModified = lastMod.String
		}
		st.Collections = append(st.Collections, c)
	}
	return st, rows.Err()
}

