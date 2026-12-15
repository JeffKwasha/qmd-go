package llm

type EmbeddingResult struct {
	Embedding []float32
	Model     string
}

type LLM interface {
	Embed(text string) (*EmbeddingResult, error)
	// EmbedBatch embeds many texts in one request where supported.
	// Implementations without native batching fall back to sequential
	// single Embed calls; order of results matches input order.
	EmbedBatch(texts []string) ([]*EmbeddingResult, error)
	Generate(prompt string) (string, error)
}
