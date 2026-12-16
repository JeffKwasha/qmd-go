package llm

import "os"

// NewEmbedClient returns an OpenAI-compatible embedding client.
// OLLAMA_HOST sets the base URL (default http://localhost:11434/v1).
func NewEmbedClient(model string) (LLM, error) {
	baseURL := os.Getenv("OLLAMA_HOST")
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1"
	}
	return NewOpenAIClient(baseURL, model), nil
}
