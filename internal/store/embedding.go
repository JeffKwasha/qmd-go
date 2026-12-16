package store

import (
	"encoding/binary"
	"math"
	"time"
)

// pendingEmbeddingWhere is the shared "active document lacks seq 0 vector"
// predicate used by PendingEmbeddingCount and EmbeddingWorkPage.
const pendingEmbeddingWhere = `
	LEFT JOIN content_vectors v ON d.hash = v.hash AND v.seq = 0
	WHERE d.active = 1 AND v.hash IS NULL`

// PendingEmbeddingCount returns the number of distinct content hashes that
// still need embedding.
func (s *Store) PendingEmbeddingCount() (int, error) {
	var n int
	err := s.DB.QueryRow(`SELECT COUNT(DISTINCT d.hash) FROM documents d` + pendingEmbeddingWhere).Scan(&n)
	return n, err
}

// EmbeddingWork identifies one distinct pending content hash; Path is the
// lexicographically first active path holding it.
type EmbeddingWork struct {
	Hash string
	Path string
}

// EmbeddingWorkPage returns up to limit pending hashes after afterHash, ordered
// by hash, for keyset paging. Rows are fully read before returning, so callers
// can write between pages.
func (s *Store) EmbeddingWorkPage(afterHash string, limit int) ([]EmbeddingWork, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.DB.Query(`
		SELECT d.hash, MIN(d.path) AS path
		FROM documents d
		JOIN content c ON d.hash = c.hash
	`+pendingEmbeddingWhere+` AND d.hash > ?
		GROUP BY d.hash
		ORDER BY d.hash
		LIMIT ?
	`, afterHash, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmbeddingWork
	for rows.Next() {
		var w EmbeddingWork
		if err := rows.Scan(&w.Hash, &w.Path); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ContentByHash fetches the document body by primary key without holding rows
// open.
func (s *Store) ContentByHash(hash string) (string, error) {
	var body string
	err := s.DB.QueryRow(`SELECT doc FROM content WHERE hash = ?`, hash).Scan(&body)
	return body, err
}

// EnsureEmbeddingBlobTable creates the embedding_blobs table if it does not exist.
// We use a BLOB table so Go can store/retrieve vectors without sqlite-vec.
func (s *Store) EnsureEmbeddingBlobTable() error {
	_, err := s.DB.Exec(`
		CREATE TABLE IF NOT EXISTS embedding_blobs (
			hash_seq TEXT PRIMARY KEY,
			embedding BLOB NOT NULL
		)
	`)
	return err
}

// EmbeddedChunk is one chunk position and its vector for ReplaceEmbeddings.
type EmbeddedChunk struct {
	Pos int
	Vec []float32
}

// ReplaceEmbeddings atomically replaces all vectors for hash: previous
// content_vectors and embedding_blobs rows for the hash are pruned in the same
// Writer transaction, then chunks are written with seq = slice index.
func (w *Writer) ReplaceEmbeddings(hash string, items []EmbeddedChunk, model string, embeddedAt time.Time) error {
	if _, err := w.tx.Exec(`DELETE FROM embedding_blobs WHERE hash_seq IN (
		SELECT hash || '_' || seq FROM content_vectors WHERE hash = ?
	)`, hash); err != nil {
		return err
	}
	if _, err := w.tx.Exec(`DELETE FROM content_vectors WHERE hash = ?`, hash); err != nil {
		return err
	}
	at := embeddedAt.Format(time.RFC3339)
	for seq, item := range items {
		if _, err := w.tx.Exec(`
			INSERT INTO content_vectors (hash, seq, pos, model, embedded_at)
			VALUES (?, ?, ?, ?, ?)
		`, hash, seq, item.Pos, model, at); err != nil {
			return err
		}
		if _, err := w.tx.Exec(`
			INSERT INTO embedding_blobs (hash_seq, embedding) VALUES (?, ?)
		`, hash+"_"+itoa(seq), float32SliceToBlob(item.Vec)); err != nil {
			return err
		}
	}
	return nil
}

func itoa(i int) string {
	if i <= 0 {
		return "0"
	}
	var b [20]byte
	pos := len(b)
	for i > 0 {
		pos--
		b[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(b[pos:])
}

func float32SliceToBlob(f []float32) []byte {
	b := make([]byte, 4*len(f))
	for i, v := range f {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(v))
	}
	return b
}

// BlobToFloat32Slice decodes a BLOB back to float32 slice (for vsearch).
func BlobToFloat32Slice(b []byte) []float32 {
	n := len(b) / 4
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		out[i] = float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func float32frombits(x uint32) float32 {
	return math.Float32frombits(x)
}

const clearEmbeddingBatch = 500

// checkpointPassive asks SQLite to checkpoint frames without blocking on
// readers. A busy answer is fine; a later writer/close checkpoints again.
func checkpointPassive(s *Store) {
	var busy, logFrames, checkpointed int
	_ = s.DB.QueryRow(`PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logFrames, &checkpointed)
}

// ClearAllEmbeddings removes all rows from content_vectors and embedding_blobs
// (force re-embed) in bounded hash batches, pairing vector/blob deletes per hash
// in one Writer transaction and checkpointing between batches.
func (s *Store) ClearAllEmbeddings() error {
	afterHash := ""
	for {
		rows, err := s.DB.Query(`
			SELECT DISTINCT hash FROM content_vectors
			WHERE hash > ? ORDER BY hash LIMIT ?
		`, afterHash, clearEmbeddingBatch)
		if err != nil {
			return err
		}
		var hashes []string
		for rows.Next() {
			var hash string
			if err := rows.Scan(&hash); err != nil {
				rows.Close()
				return err
			}
			hashes = append(hashes, hash)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(hashes) == 0 {
			break
		}
		w, err := s.BeginWriter()
		if err != nil {
			return err
		}
		for _, hash := range hashes {
			if _, err := w.tx.Exec(`DELETE FROM embedding_blobs WHERE hash_seq IN (
				SELECT hash || '_' || seq FROM content_vectors WHERE hash = ?
			)`, hash); err != nil {
				w.Rollback()
				return err
			}
			if _, err := w.tx.Exec(`DELETE FROM content_vectors WHERE hash = ?`, hash); err != nil {
				w.Rollback()
				return err
			}
		}
		if err := w.Commit(); err != nil {
			return err
		}
		afterHash = hashes[len(hashes)-1]
		checkpointPassive(s)
	}
	// Orphan blobs (no matching content_vectors row) in bounded batches.
	afterSeq := ""
	for {
		rows, err := s.DB.Query(`
			SELECT hash_seq FROM embedding_blobs
			WHERE hash_seq > ? ORDER BY hash_seq LIMIT ?
		`, afterSeq, clearEmbeddingBatch)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var key string
			if err := rows.Scan(&key); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, key)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(keys) == 0 {
			break
		}
		w, err := s.BeginWriter()
		if err != nil {
			return err
		}
		for _, key := range keys {
			if _, err := w.tx.Exec(`DELETE FROM embedding_blobs WHERE hash_seq = ?`, key); err != nil {
				w.Rollback()
				return err
			}
		}
		if err := w.Commit(); err != nil {
			return err
		}
		afterSeq = keys[len(keys)-1]
		checkpointPassive(s)
	}
	return nil
}

// VecSearchResult is one vector search hit.
type VecSearchResult struct {
	Filepath    string
	DisplayPath string
	Title       string
	Body        string
	Score       float64
	Hash        string
	// Pos is the byte offset of the chunk that matched, for snippets.
	Pos int
}

// SearchVectorsBrute does brute-force cosine similarity search over embedding_blobs.
// queryEmbedding must be the same dimension as stored embeddings. Returns results sorted by score descending.
func (s *Store) SearchVectorsBrute(queryEmbedding []float32, limit int, collection string) ([]VecSearchResult, error) {
	// The collection filter belongs in the query: the caller's limit must count
	// rows of that collection, not rows that survive afterwards.
	query := `
		SELECT eb.hash_seq, eb.embedding,
			'qmd://' || d.collection || '/' || d.path AS filepath,
			d.collection || '/' || d.path AS display_path,
			d.title, content.doc AS body, d.hash, cv.pos
		FROM embedding_blobs eb
		JOIN content_vectors cv ON cv.hash || '_' || cv.seq = eb.hash_seq
		JOIN documents d ON d.hash = cv.hash AND d.active = 1
		JOIN content ON content.hash = d.hash`
	var args []any
	if collection != "" {
		query += ` WHERE d.collection = ?`
		args = append(args, collection)
	}
	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type row struct {
		HashSeq     string
		Embedding   []byte
		Filepath    string
		DisplayPath string
		Title       string
		Body        string
		Hash        string
		Pos         int
	}
	var rowsList []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.HashSeq, &r.Embedding, &r.Filepath, &r.DisplayPath, &r.Title, &r.Body, &r.Hash, &r.Pos); err != nil {
			return nil, err
		}
		rowsList = append(rowsList, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Cosine similarity with each, then sort and limit
	type scored struct {
		r     row
		score float64
	}
	scores := make([]scored, 0, len(rowsList))
	for _, r := range rowsList {
		vec := BlobToFloat32Slice(r.Embedding)
		sim := cosineSimilarity(queryEmbedding, vec)
		scores = append(scores, scored{r: r, score: sim})
	}
	// Sort descending by score
	for i := 0; i < len(scores); i++ {
		for j := i + 1; j < len(scores); j++ {
			if scores[j].score > scores[i].score {
				scores[i], scores[j] = scores[j], scores[i]
			}
		}
	}
	if limit <= 0 || limit > len(scores) {
		limit = len(scores)
	}
	out := make([]VecSearchResult, 0, limit)
	for i := 0; i < limit && i < len(scores); i++ {
		s := scores[i]
		out = append(out, VecSearchResult{
			Filepath:    s.r.Filepath,
			DisplayPath: s.r.DisplayPath,
			Title:       s.r.Title,
			Body:        s.r.Body,
			Score:       s.score,
			Hash:        s.r.Hash,
			Pos:         s.r.Pos,
		})
	}
	return out, nil
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// EmbeddingModels lists the distinct models recorded for stored vectors, sorted.
// A non-empty result that does not match the configured model means the index
// holds vectors from another model, which cannot be compared by dimension.
func (s *Store) EmbeddingModels() ([]string, error) {
	rows, err := s.DB.Query(`SELECT DISTINCT model FROM content_vectors WHERE model <> '' ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var models []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		models = append(models, m)
	}
	return models, rows.Err()
}
