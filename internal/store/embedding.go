package store

import (
	"container/heap"
	"database/sql"
	"encoding/binary"
	"math"
	"sort"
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

// afterVectorScan is a test hook invoked after the streaming SELECT closes and
// before winners are hydrated.
var afterVectorScan func()

// vectorWinner is one document's best-scoring chunk from the streaming scan.
type vectorWinner struct {
	id    int64
	hash  string
	pos   int
	score float64
}

func winnerWorse(a, b vectorWinner) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	if a.id != b.id {
		return a.id > b.id
	}
	return a.pos > b.pos
}

func winnerBetter(a, b vectorWinner) bool { return winnerWorse(b, a) }

type winnerHeap []vectorWinner

func (h winnerHeap) Len() int           { return len(h) }
func (h winnerHeap) Less(i, j int) bool { return winnerWorse(h[i], h[j]) }
func (h winnerHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *winnerHeap) Push(x any)        { *h = append(*h, x.(vectorWinner)) }
func (h *winnerHeap) Pop() any {
	old := *h
	n := len(old)
	w := old[n-1]
	*h = old[:n-1]
	return w
}

// cosineBlob scores a stored float32 blob against query without allocating a
// slice for the stored vector. A length mismatch returns ok=false.
func cosineBlob(query []float32, queryNorm float64, blob []byte) (float64, bool) {
	if len(query) == 0 || len(blob) != 4*len(query) {
		return 0, false
	}
	var dot, normB float64
	for i := range query {
		v := math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
		q := query[i]
		dot += float64(q) * float64(v)
		normB += float64(v) * float64(v)
	}
	if queryNorm == 0 || normB == 0 {
		return 0, true
	}
	return dot / (queryNorm * math.Sqrt(normB)), true
}

// SearchVectorsBrute streams chunks in content_docs-first order, collapsing to
// the best chunk per content hash (equal scores prefer smaller pos) and returns
// up to limit DOCUMENTS sorted by score desc, content_docs id asc, pos asc.
// Winner rows are rechecked against active content_docs and hydrated at the
// canonical (collection-scoped) active path, so a concurrent update or delete
// skips the stale winner instead of returning mismatched content.
func (s *Store) SearchVectorsBrute(queryEmbedding []float32, limit int, collection string) ([]VecSearchResult, error) {
	if limit <= 0 {
		return []VecSearchResult{}, nil
	}
	queryNorm := 0.0
	for _, v := range queryEmbedding {
		queryNorm += float64(v) * float64(v)
	}
	queryNorm = math.Sqrt(queryNorm)

	// REQ-IDX-02 (docs/index-model.md): scan one row per content hash instead of
	// one per path; duplicate paths cannot multiply scan work or winner slots.
	query := `
		SELECT cd.id, cd.hash, cv.seq, cv.pos, eb.embedding
		FROM content_docs cd
		CROSS JOIN content_vectors cv ON cv.hash = cd.hash
		CROSS JOIN embedding_blobs eb ON eb.hash_seq = cv.hash || '_' || cv.seq
		WHERE cd.active = 1`
	var args []any
	if collection != "" {
		query += ` AND EXISTS (SELECT 1 FROM documents d
			WHERE d.hash = cd.hash AND d.active = 1 AND d.collection = ?)`
		args = append(args, collection)
	}
	query += ` ORDER BY cd.id, cv.seq`

	rows, err := s.DB.Query(query, args...)
	if err != nil {
		return nil, err
	}

	h := make(winnerHeap, 0, limit)
	pushWinner := func(w vectorWinner) {
		if len(h) < limit {
			heap.Push(&h, w)
			return
		}
		if winnerBetter(w, h[0]) {
			h[0] = w
			heap.Fix(&h, 0)
		}
	}

	var currentID int64 = -1
	var best vectorWinner
	hasBest := false
	flushDoc := func() {
		if hasBest {
			pushWinner(best)
			hasBest = false
		}
	}
	for rows.Next() {
		var id int64
		var hash string
		var seq, pos int
		var blob sql.RawBytes
		if err := rows.Scan(&id, &hash, &seq, &pos, &blob); err != nil {
			rows.Close()
			return nil, err
		}
		score, ok := cosineBlob(queryEmbedding, queryNorm, blob)
		if !ok {
			continue
		}
		if id != currentID {
			flushDoc()
			currentID = id
			hasBest = false
		}
		if !hasBest || score > best.score || (score == best.score && pos < best.pos) {
			best = vectorWinner{id: id, hash: hash, pos: pos, score: score}
			hasBest = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	flushDoc()

	if afterVectorScan != nil {
		afterVectorScan()
	}

	winners := []vectorWinner(h)
	sort.Slice(winners, func(i, j int) bool { return winnerBetter(winners[i], winners[j]) })
	out := make([]VecSearchResult, 0, len(winners))
	for _, w := range winners {
		var active int
		var body string
		err := s.DB.QueryRow(`
			SELECT cd.active, content.doc
			FROM content_docs cd
			JOIN content ON content.hash = cd.hash
			WHERE cd.id = ? AND cd.hash = ?
		`, w.id, w.hash).Scan(&active, &body)
		if err != nil {
			if err == sql.ErrNoRows {
				continue
			}
			return nil, err
		}
		if active == 0 {
			continue
		}
		col, path, title, err := s.canonicalActivePath(w.hash, collection)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		r := VecSearchResult{
			Filepath:    "qmd://" + col + "/" + path,
			DisplayPath: col + "/" + path,
			Title:       title,
			Body:        body,
			Hash:        w.hash,
			Score:       w.score,
			Pos:         w.pos,
		}
		out = append(out, r)
	}
	return out, nil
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
