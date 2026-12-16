package main

import (
	"strings"
)

var stopwords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "as": true,
	"at": true, "be": true, "by": true, "do": true, "does": true,
	"did": true, "for": true, "from": true, "has": true, "have": true,
	"how": true, "i": true, "in": true, "is": true, "it": true,
	"me": true, "my": true, "of": true, "on": true, "or": true,
	"that": true, "the": true, "to": true, "was": true, "were": true,
	"what": true, "when": true, "where": true, "which": true, "who": true,
	"why": true, "will": true, "with": true, "you": true, "your": true,
}

// lexicalTrim drops stopwords/punctuation and collapses whitespace.
// Proper nouns, numbers, and content words survive.
func lexicalTrim(query string) string {
	var kept []string
	for _, w := range strings.Fields(strings.ToLower(query)) {
		w = strings.Trim(w, `.,;:!?()[]{}"'`)
		if w == "" || stopwords[w] {
			continue
		}
		kept = append(kept, w)
	}
	out := strings.Join(kept, " ")
	if out == "" {
		return query
	}
	return out
}
