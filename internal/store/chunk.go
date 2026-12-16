package store

import "unicode/utf8"

// ChunkSizeChars and ChunkOverlapChars match TS defaults (~800 tokens * 4 chars, 15% overlap).
// maxChars and overlapChars are byte budgets. Chunk boundaries are aligned to
// UTF-8 rune boundaries; callers should pass byte budgets comfortably wider
// than one rune (a budget narrower than one rune still advances by one rune).
const (
	ChunkSizeChars    = 3200
	ChunkOverlapChars = 480
)

// Chunk is one piece of document text with its start byte offset.
type Chunk struct {
	Text string
	Pos  int
}

// RuneAlignDown returns the largest rune boundary at or before i.
func RuneAlignDown(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

// RuneAlignUp returns the smallest rune boundary at or after i.
func RuneAlignUp(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		return len(s)
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// NextRuneEnd returns the end of the rune starting at pos (one byte for an
// invalid or empty sequence), clamped to len(s).
func NextRuneEnd(s string, pos int) int {
	if pos >= len(s) {
		return len(s)
	}
	_, size := utf8.DecodeRuneInString(s[pos:])
	if size <= 0 {
		size = 1
	}
	end := pos + size
	if end > len(s) {
		end = len(s)
	}
	return end
}

// ChunkDocument splits content into overlapping chunks with break-at-boundary logic.
func ChunkDocument(content string, maxChars, overlapChars int) []Chunk {
	if maxChars <= 0 {
		maxChars = ChunkSizeChars
	}
	if overlapChars <= 0 {
		overlapChars = ChunkOverlapChars
	}
	if len(content) <= maxChars {
		return []Chunk{{Text: content, Pos: 0}}
	}
	var chunks []Chunk
	pos := 0
	for pos < len(content) {
		end := pos + maxChars
		if end > len(content) {
			end = len(content)
		}
		end = RuneAlignDown(content, end)
		if end <= pos {
			// The byte budget is narrower than the rune at pos: take the rune
			// so the loop always advances on valid UTF-8.
			end = NextRuneEnd(content, pos)
		}
		slice := content[pos:end]
		if end < len(content) {
			// Prefer break in last 30%
			searchStart := len(slice) * 7 / 10
			searchSlice := content[pos+searchStart : end]
			breakOff := findBreak(searchSlice)
			if breakOff >= 0 {
				end = RuneAlignDown(content, pos+searchStart+breakOff)
				if end <= pos {
					end = NextRuneEnd(content, pos)
				}
				slice = content[pos:end]
			}
		}
		chunks = append(chunks, Chunk{Text: slice, Pos: pos})
		if end >= len(content) {
			break
		}
		pos = RuneAlignUp(content, end-overlapChars)
		if pos <= chunks[len(chunks)-1].Pos {
			pos = end
		}
	}
	return chunks
}

func findBreak(s string) int {
	// Paragraph
	if i := lastIndex(s, "\n\n"); i >= 0 {
		return i + 2
	}
	// Sentence
	for _, sep := range []string{". ", ".\n", "? ", "?\n", "! ", "!\n"} {
		if i := lastIndex(s, sep); i >= 0 {
			return i + len(sep)
		}
	}
	// Line
	if i := lastIndex(s, "\n"); i >= 0 {
		return i + 1
	}
	// Word
	if i := lastIndex(s, " "); i >= 0 {
		return i + 1
	}
	return -1
}

func lastIndex(s, sep string) int {
	for i := len(s) - len(sep); i >= 0; i-- {
		if s[i:i+len(sep)] == sep {
			return i
		}
	}
	return -1
}
