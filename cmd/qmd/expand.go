package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/ba0f3/qmd-go/internal/llm"
)

// expandQuery rewrites a natural-language question for retrieval.
// Default (no env): lexical trim — drop stopwords and punctuation,
// keep content terms. This is free, deterministic, and fixes the
// FTS5 AND-matching failure mode (84% of conversational questions
// returned zero hits on full-text ingestions).
//
// QMD_EXPAND_QUERY=1 + QMD_CHAT_MODEL=<id>: LLM rewrite via chat
// endpoint (internal/llm). Any failure returns the trimmed form.
// NOTE: chat models are 27B-class on spinning rust — minutes to load.
// Only use a small resident chat model; never a cold 27B per query.
func expandQuery(query string) string {
	trimmed := lexicalTrim(query)
	if os.Getenv("QMD_EXPAND_QUERY") == "" {
		return trimmed
	}
	model := os.Getenv("QMD_CHAT_MODEL")
	if model == "" {
		return trimmed
	}
	out, err := llmExpand(model, query)
	if err != nil || strings.TrimSpace(out) == "" {
		return trimmed
	}
	out = strings.TrimSpace(strings.Trim(out, `"'`))
	if len(out) < 3 || len(out) > 500 {
		return trimmed
	}
	return out
}

// llmExpand asks a chat model to rewrite the question as keywords.
func llmExpand(model, query string) (string, error) {
	base := os.Getenv("OLLAMA_HOST")
	if base == "" {
		base = "http://localhost:11434/v1"
	}
	client := llm.NewOpenAIClient(base, model)
	prompt := fmt.Sprintf("Rewrite this question as search keywords. Keep proper nouns, numbers, dates. Add synonyms. Output ONLY keywords: %s", query)
	return client.Generate(prompt)
}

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
