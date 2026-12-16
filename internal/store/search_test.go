package store

import (
	"os"
	"testing"
	"time"
)

func TestSearchFTS(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "qmd-test-*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())

	s, err := NewStore(tmpFile.Name())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	now := time.Now()
	content := "This is a test document about bananas."
	hash := HashContent(content)
	s.InsertContent(hash, content, now)
	s.InsertDocument("testcol", "banana.md", "Banana Doc", hash, now, now)

	content2 := "This is another document about apples."
	hash2 := HashContent(content2)
	s.InsertContent(hash2, content2, now)
	s.InsertDocument("testcol", "apple.md", "Apple Doc", hash2, now, now)

	// Search for "banana"
	results, err := s.SearchFTS("banana", 10, "")
	if err != nil {
		t.Fatalf("SearchFTS failed: %v", err)
	}
	if len(results) != 1 {
		t.Errorf("Expected 1 result, got %d", len(results))
	}
	if results[0].Title != "Banana Doc" {
		t.Errorf("Expected 'Banana Doc', got '%s'", results[0].Title)
	}

	// Search for "test"
	results, err = s.SearchFTS("test", 10, "")
	if err != nil {
		t.Fatalf("SearchFTS failed: %v", err)
	}
	if len(results) != 2 {
		t.Errorf("Expected 2 results, got %d", len(results))
	}
}

func TestBuildFTS5QueryQuotesTerms(t *testing.T) {
	cases := []struct {
		query string
		want  string
	}{
		{"foo-bar", `"foo-bar"*`},
		{"1.2.3", `"1.2.3"*`},
		{`fo"o`, `"fo""o"*`},
		{"foo - bar", `"foo"* AND "bar"*`},
		{"?!", ""},
		{"\x00\x07", ""},
		{"foo\x00bar baz", `"foo"* AND "bar"* AND "baz"*`},
		{"end-to-end", `"end-to-end"*`},
		{"日本語", `"日本語"*`},
	}
	for _, c := range cases {
		if got := BuildFTS5Query(c.query); got != c.want {
			t.Errorf("BuildFTS5Query(%q) = %q, want %q", c.query, got, c.want)
		}
	}
}

func TestSearchFTSPunctuationTerms(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "qmd-fts-*.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	tmpFile.Close()
	defer os.Remove(tmpFile.Name())

	s, err := NewStore(tmpFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	now := time.Now()
	docs := map[string]string{
		"hyphen.md":  "release foo-bar notes",
		"joined.md":  "release foobar notes",
		"version.md": "upgrade to 1.2.3 now",
		"cjk.md":     "日本語のテキスト",
		"sub.md":     "unrelated content",
	}
	for path, body := range docs {
		hash := HashContent(body)
		if err := s.InsertContent(hash, body, now); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertDocument("testcol", path, path, hash, now, now); err != nil {
			t.Fatal(err)
		}
	}

	cases := []struct {
		query string
		path  string
	}{
		{"foo-bar", "hyphen.md"},
		{"1.2.3", "version.md"},
		{"日本語", "cjk.md"},
		{"foo - bar", "hyphen.md"},
	}
	for _, c := range cases {
		hits, err := s.SearchFTS(c.query, 10, "")
		if err != nil {
			t.Fatalf("SearchFTS(%q): %v", c.query, err)
		}
		found := false
		for _, h := range hits {
			if h.Body == docs[c.path] {
				found = true
			}
		}
		if !found {
			t.Errorf("SearchFTS(%q) did not find %s", c.query, c.path)
		}
	}

	if hits, err := s.SearchFTS("?!", 10, ""); err != nil || len(hits) != 0 {
		t.Errorf("punctuation-only query = %v, %v; want empty, nil", hits, err)
	}
}
