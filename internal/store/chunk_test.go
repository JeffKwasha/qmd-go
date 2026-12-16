package store

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func checkChunks(t *testing.T, content string, chunks []Chunk, checkValid bool) {
	t.Helper()
	if len(chunks) == 0 {
		t.Fatal("no chunks returned")
	}
	prevPos := -1
	maxEnd := 0
	for i, ch := range chunks {
		if ch.Pos < 0 || ch.Pos > len(content) {
			t.Fatalf("chunk %d pos %d out of range [0,%d]", i, ch.Pos, len(content))
		}
		if ch.Pos <= prevPos {
			t.Fatalf("chunk %d pos %d did not advance past %d", i, ch.Pos, prevPos)
		}
		if ch.Text == "" {
			t.Fatalf("chunk %d is empty", i)
		}
		if ch.Pos+len(ch.Text) > len(content) {
			t.Fatalf("chunk %d exceeds content: pos=%d len=%d content=%d", i, ch.Pos, len(ch.Text), len(content))
		}
		if content[ch.Pos:ch.Pos+len(ch.Text)] != ch.Text {
			t.Fatalf("chunk %d text is not content[pos:pos+len]", i)
		}
		if checkValid && !utf8.ValidString(ch.Text) {
			t.Fatalf("chunk %d is not valid UTF-8: %q", i, ch.Text)
		}
		prevPos = ch.Pos
		if end := ch.Pos + len(ch.Text); end > maxEnd {
			maxEnd = end
		}
	}
	if maxEnd != len(content) {
		t.Fatalf("chunks cover %d bytes, want %d", maxEnd, len(content))
	}
}

func TestChunkDocumentRuneAlignment(t *testing.T) {
	inputs := map[string]string{
		"cjk":   strings.Repeat("日本語のテキストです。", 120),
		"emoji": strings.Repeat("a😀b🚀c✅d", 100),
		"mixed": strings.Repeat("hello 世界 — café\n", 150),
		"dense": strings.Repeat("é", 3000),
	}
	for name, content := range inputs {
		t.Run(name, func(t *testing.T) {
			for _, budget := range []int{3200, 480, 64, 7} {
				chunks := ChunkDocument(content, budget, budget/5+1)
				checkChunks(t, content, chunks, true)
			}
		})
	}
}

func TestChunkDocumentBudgetNarrowerThanRune(t *testing.T) {
	content := "😀🚀✅"
	chunks := ChunkDocument(content, 1, 1)
	checkChunks(t, content, chunks, true)
	if len(chunks) != 3 {
		t.Fatalf("got %d chunks, want one per rune", len(chunks))
	}
}

func TestChunkDocumentInvalidUTF8Terminates(t *testing.T) {
	content := strings.Repeat("ok\xff\xfe\x80bad", 2000)
	chunks := ChunkDocument(content, 64, 8)
	checkChunks(t, content, chunks, false)
}
