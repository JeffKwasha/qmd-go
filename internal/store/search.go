package store

import (
	"fmt"
	"math"
	"strings"
	"unicode"
)

// FTS5 bm25() weights are ordered by column: filepath, title, body.
// The TypeScript qmd weighted filepath 10 and title 1 on a two-column table;
// this schema has three columns, so name all three explicitly (SQLite would
// default the omitted body weight to 1.0).
const (
	bm25WeightFilepath = 10.0
	bm25WeightTitle    = 1.0
	bm25WeightBody     = 1.0
)

type SearchResult struct {
	Filepath       string
	DisplayPath    string
	Title          string
	Body           string
	Hash           string
	Score          float64
	Source         string
	CollectionName string
}

// hasWordChar reports whether the term contains a letter or digit. Terms that
// do not (bare punctuation, control bytes) are skipped: quoting them would make
// the FTS5 AND query match nothing.
func hasWordChar(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// BuildFTS5Query quotes each whitespace term and passes it to FTS5 with a
// trailing prefix-star. Quoting keeps punctuation meaningful ("foo-bar",
// "1.2.3") instead of stripping it into a different token; FTS5 phrase matching
// means "foo-bar" matches both the hyphenated and space-separated forms.
// Embedded quotes are doubled per FTS5 string rules. CJK matches from the token
// start via prefix, not infix. Control bytes and punctuation-only terms are
// skipped.
func BuildFTS5Query(query string) string {
	query = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, query)
	terms := strings.Fields(query)
	validTerms := make([]string, 0, len(terms))
	for _, t := range terms {
		if !hasWordChar(t) {
			continue
		}
		t = strings.ReplaceAll(t, `"`, `""`)
		validTerms = append(validTerms, `"`+t+`"*`)
	}
	if len(validTerms) == 0 {
		return ""
	}
	return strings.Join(validTerms, " AND ")
}

func (s *Store) SearchFTS(query string, limit int, collectionFilter string) ([]SearchResult, error) {
	ftsQuery := BuildFTS5Query(query)
	if ftsQuery == "" {
		return []SearchResult{}, nil
	}

	sql := fmt.Sprintf(`
		SELECT
			'qmd://' || d.collection || '/' || d.path as filepath,
			d.collection || '/' || d.path as display_path,
			d.title,
			content.doc as body,
			d.hash,
			bm25(documents_fts, %.1f, %.1f, %.1f) as bm25_score,
			d.collection
		FROM documents_fts f
		JOIN documents d ON d.id = f.rowid
		JOIN content ON content.hash = d.hash
		WHERE documents_fts MATCH ? AND d.active = 1
	`, bm25WeightFilepath, bm25WeightTitle, bm25WeightBody)
	args := []interface{}{ftsQuery}
	if collectionFilter != "" {
		sql += ` AND d.collection = ?`
		args = append(args, collectionFilter)
	}
	sql += ` ORDER BY bm25_score ASC LIMIT ?`
	args = append(args, limit)

	rows, err := s.DB.Query(sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []SearchResult
	for rows.Next() {
		var r SearchResult
		var bm25Score float64
		if err := rows.Scan(&r.Filepath, &r.DisplayPath, &r.Title, &r.Body, &r.Hash, &bm25Score, &r.CollectionName); err != nil {
			return nil, err
		}
		// Normalize BM25 (negative, lower is better)
		// Map to 0-1 where higher is better using sigmoid-ish logic from original
		absScore := math.Abs(bm25Score)
		r.Score = 1.0 / (1.0 + math.Exp(-(absScore-5.0)/3.0))
		r.Source = "fts"
		results = append(results, r)
	}
	return results, nil
}
