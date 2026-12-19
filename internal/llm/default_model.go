package llm

// DefaultEmbedModel returns the built-in fallback embedding model. There is no
// universal default for an arbitrary OpenAI-compatible endpoint; callers should
// prefer explicit config (index embed_model / QMD_EMBED_MODEL / --model).
func DefaultEmbedModel() string {
	return ""
}
