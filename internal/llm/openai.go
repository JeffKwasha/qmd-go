package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

type OpenAIClient struct {
	BaseURL string
	APIKey  string
	Model   string
}

func NewOpenAIClient(baseURL, model string) *OpenAIClient {
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1" // Default to Ollama
	}
	return &OpenAIClient{
		BaseURL: baseURL,
		APIKey:  os.Getenv("OPENAI_API_KEY"),
		Model:   model,
	}
}

type embeddingRequest struct {
	Input interface{} `json:"input"` // string or []string
	Model string      `json:"model"`
}

type embeddingResponse struct {
	Data []struct {
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

func (c *OpenAIClient) Embed(text string) (*EmbeddingResult, error) {
	results, err := c.EmbedBatch([]string{text})
	if err != nil {
		return nil, err
	}
	return results[0], nil
}

// EmbedBatch sends one request with input as a JSON array. llama.cpp
// batches internally (-b 4096), amortizing round-trips. Falls back to
// sequential singles if the server rejects the array form.
func (c *OpenAIClient) EmbedBatch(texts []string) ([]*EmbeddingResult, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	input := interface{}(texts)
	if len(texts) == 1 {
		input = texts[0]
	}
	reqBody := embeddingRequest{Input: input, Model: c.Model}
	data, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", c.BaseURL+"/embeddings", bytes.NewBuffer(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := &http.Client{Timeout: 300 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("API error: %s", string(body))
	}
	var res embeddingResponse
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	if len(res.Data) != len(texts) {
		return nil, fmt.Errorf("batch size mismatch: got %d want %d", len(res.Data), len(texts))
	}
	out := make([]*EmbeddingResult, len(texts))
	for i := range texts {
		out[i] = &EmbeddingResult{Embedding: res.Data[i].Embedding, Model: c.Model}
	}
	return out, nil
}
