package llm

type EmbeddingResult struct {
	Embedding []float32
	Model     string
}

type LLM interface {
	Embed(text string) (*EmbeddingResult, error)
	// EmbedBatch embeds many texts and returns a len(texts) result slice in
	// input order. Nil entries mark failed items with errors.Join of item
	// failures (nil error only when all succeeded); a total failure before any
	// item is attempted returns an all-nil len(texts) slice and the error.
	EmbedBatch(texts []string) ([]*EmbeddingResult, error)
}
