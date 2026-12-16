package store

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
)

// cleanupBatchRows bounds rows selected per delete transaction so mass deletes
// do not grow peak WAL without limit. A single row larger than the batch can
// still exceed a byte estimate; batches bound row count.
const cleanupBatchRows = 500

// CleanupReport holds read-only counts of removable rows.
type CleanupReport struct {
	CacheRows      int64
	ContentOrphans int64
	VectorOrphans  int64
	BlobOrphans    int64
}

func tableExists(db *sql.DB, name string) bool {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

func countIf(db *sql.DB, ok bool, query string) (int64, error) {
	if !ok {
		return 0, nil
	}
	var n int64
	if err := db.QueryRow(query).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// QueryCleanupStats counts cleanup candidates. Missing optional tables
// (embedding_blobs, llm_cache) and legacy schemas count as zero instead of
// failing, so a dry-run never needs schema init.
func QueryCleanupStats(db *sql.DB) (CleanupReport, error) {
	var rep CleanupReport
	var err error
	hasCache := tableExists(db, "llm_cache")
	hasContent := tableExists(db, "content")
	hasDocs := tableExists(db, "documents")
	hasVectors := tableExists(db, "content_vectors")
	hasBlobs := tableExists(db, "embedding_blobs")
	if rep.CacheRows, err = countIf(db, hasCache, `SELECT COUNT(*) FROM llm_cache`); err != nil {
		return rep, err
	}
	if rep.ContentOrphans, err = countIf(db, hasContent && hasDocs, `
		SELECT COUNT(*) FROM content
		WHERE hash NOT IN (SELECT DISTINCT hash FROM documents WHERE active = 1)`); err != nil {
		return rep, err
	}
	if rep.VectorOrphans, err = countIf(db, hasVectors && hasDocs, `
		SELECT COUNT(*) FROM content_vectors
		WHERE hash NOT IN (SELECT DISTINCT hash FROM documents WHERE active = 1)`); err != nil {
		return rep, err
	}
	if rep.BlobOrphans, err = countIf(db, hasBlobs && hasVectors, `
		SELECT COUNT(*) FROM embedding_blobs
		WHERE hash_seq NOT IN (SELECT hash || '_' || seq FROM content_vectors)`); err != nil {
		return rep, err
	}
	return rep, nil
}

// OpenCleanupReadOnly opens an existing database for dry-run counts without
// schema initialization or content writes. When no -wal/-shm files exist it
// opens immutable/read-only so SQLite creates no side-effect files; when they
// exist it uses the read-only query path (which may create a runtime -shm file)
// and returns advisory=true so callers label counts advisory while a writer may
// be active.
func OpenCleanupReadOnly(dbPath string) (*sql.DB, bool, error) {
	advisory := false
	dsn := fmt.Sprintf("file:%s?mode=ro&immutable=1", dbPath)
	if _, err := os.Stat(dbPath + "-wal"); err == nil {
		dsn = fmt.Sprintf("file:%s?mode=ro", dbPath)
		advisory = true
	} else if _, err := os.Stat(dbPath + "-shm"); err == nil {
		dsn = fmt.Sprintf("file:%s?mode=ro", dbPath)
		advisory = true
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, false, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, false, err
	}
	return db, advisory, nil
}

// CleanupOrphanedContentBatched deletes content rows not referenced by any
// active document in bounded hash batches, committing each batch in its own
// Writer transaction with a PASSIVE checkpoint between batches. Deletes cascade
// to inactive document rows per the schema FK.
func (s *Store) CleanupOrphanedContentBatched() (int64, error) {
	if !tableExists(s.DB, "content") || !tableExists(s.DB, "documents") {
		return 0, nil
	}
	afterHash := ""
	var total int64
	for {
		rows, err := s.DB.Query(`
			SELECT hash FROM content
			WHERE hash > ? AND hash NOT IN (SELECT DISTINCT hash FROM documents WHERE active = 1)
			ORDER BY hash LIMIT ?
		`, afterHash, cleanupBatchRows)
		if err != nil {
			return total, err
		}
		var hashes []string
		for rows.Next() {
			var h string
			if err := rows.Scan(&h); err != nil {
				rows.Close()
				return total, err
			}
			hashes = append(hashes, h)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return total, err
		}
		rows.Close()
		if len(hashes) == 0 {
			break
		}
		w, err := s.BeginWriter()
		if err != nil {
			return total, err
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(hashes)), ",")
		args := make([]any, len(hashes))
		for i, h := range hashes {
			args[i] = h
		}
		res, err := w.tx.Exec(`DELETE FROM content WHERE hash IN (`+placeholders+`)`, args...)
		if err != nil {
			w.Rollback()
			return total, err
		}
		affected, _ := res.RowsAffected()
		if err := w.Commit(); err != nil {
			return total, err
		}
		total += affected
		afterHash = hashes[len(hashes)-1]
		checkpointPassive(s)
	}
	return total, nil
}

// CleanupOrphanedVectorsAndBlobs deletes vectors/blobs whose hash has no active
// document, pairing each hash's blobs and vector rows in one Writer transaction
// (vectors after blobs), then removes orphan blobs not referenced by
// content_vectors. Batches are bounded and checkpoints run between batches.
func (s *Store) CleanupOrphanedVectorsAndBlobs() (vectors, blobs int64, err error) {
	hasVectors := tableExists(s.DB, "content_vectors")
	hasBlobs := tableExists(s.DB, "embedding_blobs")
	if !tableExists(s.DB, "documents") {
		return 0, 0, nil
	}
	if hasVectors {
		afterHash := ""
		for {
			rows, err := s.DB.Query(`
				SELECT DISTINCT hash FROM content_vectors
				WHERE hash > ? AND hash NOT IN (SELECT DISTINCT hash FROM documents WHERE active = 1)
				ORDER BY hash LIMIT ?
			`, afterHash, cleanupBatchRows)
			if err != nil {
				return vectors, blobs, err
			}
			var hashes []string
			for rows.Next() {
				var h string
				if err := rows.Scan(&h); err != nil {
					rows.Close()
					return vectors, blobs, err
				}
				hashes = append(hashes, h)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return vectors, blobs, err
			}
			rows.Close()
			if len(hashes) == 0 {
				break
			}
			w, err := s.BeginWriter()
			if err != nil {
				return vectors, blobs, err
			}
			for _, hash := range hashes {
				if hasBlobs {
					res, err := w.tx.Exec(`
						DELETE FROM embedding_blobs WHERE hash_seq IN (
							SELECT hash || '_' || seq FROM content_vectors WHERE hash = ?
						)`, hash)
					if err != nil {
						w.Rollback()
						return vectors, blobs, err
					}
					n, _ := res.RowsAffected()
					blobs += n
				}
				res, err := w.tx.Exec(`DELETE FROM content_vectors WHERE hash = ?`, hash)
				if err != nil {
					w.Rollback()
					return vectors, blobs, err
				}
				n, _ := res.RowsAffected()
				vectors += n
			}
			if err := w.Commit(); err != nil {
				return vectors, blobs, err
			}
			afterHash = hashes[len(hashes)-1]
			checkpointPassive(s)
		}
	}
	if hasBlobs {
		afterSeq := ""
		for {
			query := `SELECT hash_seq FROM embedding_blobs WHERE hash_seq > ?`
			if hasVectors {
				query += ` AND hash_seq NOT IN (SELECT hash || '_' || seq FROM content_vectors)`
			}
			query += ` ORDER BY hash_seq LIMIT ?`
			rows, err := s.DB.Query(query, afterSeq, cleanupBatchRows)
			if err != nil {
				return vectors, blobs, err
			}
			var keys []string
			for rows.Next() {
				var k string
				if err := rows.Scan(&k); err != nil {
					rows.Close()
					return vectors, blobs, err
				}
				keys = append(keys, k)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return vectors, blobs, err
			}
			rows.Close()
			if len(keys) == 0 {
				break
			}
			w, err := s.BeginWriter()
			if err != nil {
				return vectors, blobs, err
			}
			for _, key := range keys {
				if _, err := w.tx.Exec(`DELETE FROM embedding_blobs WHERE hash_seq = ?`, key); err != nil {
					w.Rollback()
					return vectors, blobs, err
				}
				blobs++
			}
			if err := w.Commit(); err != nil {
				return vectors, blobs, err
			}
			afterSeq = keys[len(keys)-1]
			checkpointPassive(s)
		}
	}
	return vectors, blobs, nil
}

// DropLLMCache drops the legacy llm_cache table if present.
func (s *Store) DropLLMCache() (bool, error) {
	if !tableExists(s.DB, "llm_cache") {
		return false, nil
	}
	if _, err := s.DB.Exec(`DROP TABLE llm_cache`); err != nil {
		return false, err
	}
	return true, nil
}
