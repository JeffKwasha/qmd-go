package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type OpenAIClient struct {
	BaseURL string
	APIKey  string
	Model   string

	latchMu     sync.Mutex
	singlesOnly bool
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
		Index     *int      `json:"index"`
	} `json:"data"`
}

// StatusError is a non-200 response from the embedding endpoint.
type StatusError struct {
	StatusCode int
	Body       string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("API error HTTP %d: %s", e.StatusCode, e.Body)
}

func latchStatus(code int) bool {
	switch code {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

func (c *OpenAIClient) latchSingles() {
	c.latchMu.Lock()
	c.singlesOnly = true
	c.latchMu.Unlock()
}

func (c *OpenAIClient) isLatched() bool {
	c.latchMu.Lock()
	defer c.latchMu.Unlock()
	return c.singlesOnly
}

func allNilResults(n int) []*EmbeddingResult {
	return make([]*EmbeddingResult, n)
}

func (c *OpenAIClient) Embed(text string) (*EmbeddingResult, error) {
	results, err := c.EmbedBatch([]string{text})
	if err != nil {
		return nil, err
	}
	if len(results) == 0 || results[0] == nil {
		return nil, fmt.Errorf("embedding response missing result")
	}
	return results[0], nil
}

// EmbedBatch returns a len(texts) result slice in input order. Nil entries mark
// failed items, with errors.Join of item failures (err is nil only when every
// item succeeded). A total failure before any item is attempted (transport,
// status, decode, count mismatch) returns an all-nil len(texts) slice and the
// error. Callers must handle nil entries.
//
// Batch requests rejected with 400/404/413/422 fall back to sequential single
// requests and latch that fallback for this client; transient statuses
// (408/409/425/429/5xx) and timeouts never latch.
func (c *OpenAIClient) EmbedBatch(texts []string) ([]*EmbeddingResult, error) {
	if len(texts) == 0 {
		return []*EmbeddingResult{}, nil
	}
	if len(texts) > 1 && c.isLatched() {
		return c.embedSingles(texts)
	}
	results, err := c.embedBatchRequest(texts)
	if err != nil {
		var statusErr *StatusError
		if len(texts) > 1 && errors.As(err, &statusErr) && latchStatus(statusErr.StatusCode) {
			c.latchSingles()
			return c.embedSingles(texts)
		}
	}
	return results, err
}

func (c *OpenAIClient) embedBatchRequest(texts []string) ([]*EmbeddingResult, error) {
	input := interface{}(texts)
	if len(texts) == 1 {
		input = texts[0]
	}
	reqBody := embeddingRequest{Input: input, Model: c.Model}
	data, err := json.Marshal(reqBody)
	if err != nil {
		return allNilResults(len(texts)), err
	}
	req, err := http.NewRequest("POST", c.BaseURL+"/embeddings", bytes.NewBuffer(data))
	if err != nil {
		return allNilResults(len(texts)), err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := &http.Client{Timeout: 300 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return allNilResults(len(texts)), err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return allNilResults(len(texts)), &StatusError{
			StatusCode: resp.StatusCode,
			Body:       strings.TrimSpace(string(body)),
		}
	}
	var res embeddingResponse
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return allNilResults(len(texts)), err
	}
	if len(res.Data) != len(texts) {
		return allNilResults(len(texts)), fmt.Errorf("batch size mismatch: got %d want %d", len(res.Data), len(texts))
	}
	anyIndex := false
	for _, d := range res.Data {
		if d.Index != nil {
			anyIndex = true
			break
		}
	}
	out := make([]*EmbeddingResult, len(texts))
	if !anyIndex {
		// Servers that omit data[].index: map by position.
		for i := range texts {
			out[i] = &EmbeddingResult{Embedding: res.Data[i].Embedding, Model: c.Model}
		}
		return out, nil
	}
	var errs []error
	for _, d := range res.Data {
		if d.Index == nil {
			errs = append(errs, fmt.Errorf("embedding response entry missing index"))
			continue
		}
		idx := *d.Index
		if idx < 0 || idx >= len(texts) {
			errs = append(errs, fmt.Errorf("embedding response index %d out of range", idx))
			continue
		}
		if out[idx] != nil {
			errs = append(errs, fmt.Errorf("duplicate embedding response index %d", idx))
			continue
		}
		out[idx] = &EmbeddingResult{Embedding: d.Embedding, Model: c.Model}
	}
	for i := range out {
		if out[i] == nil {
			errs = append(errs, fmt.Errorf("missing embedding for input %d", i))
		}
	}
	if len(errs) > 0 {
		return out, errors.Join(errs...)
	}
	return out, nil
}

func (c *OpenAIClient) embedSingles(texts []string) ([]*EmbeddingResult, error) {
	out := make([]*EmbeddingResult, len(texts))
	var errs []error
	for i, text := range texts {
		res, err := c.embedBatchRequest([]string{text})
		if err != nil || len(res) == 0 || res[0] == nil {
			if err == nil {
				err = fmt.Errorf("embedding response missing result")
			}
			errs = append(errs, fmt.Errorf("item %d: %w", i, err))
			continue
		}
		out[i] = res[0]
	}
	return out, errors.Join(errs...)
}
