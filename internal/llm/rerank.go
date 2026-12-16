package llm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// RerankResult is one scored document from a /rerank response.
type RerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
}

type rerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

type rerankResponse struct {
	Results []RerankResult `json:"results"`
	Error   *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Rerank scores documents against a query via llama-server's /rerank
// endpoint (cross-encoder rescoring). Base URL comes from OLLAMA_HOST
// (e.g. http://localhost:8123/v1); the path layout is the llama.cpp
// server's: strip a trailing /v1 when present, then append /rerank.
// Callers must treat any error as "reranking unavailable" and fall back
// to the pre-rerank order — a search must never fail because a reranker
// is down.
func Rerank(model, query string, documents []string) ([]RerankResult, error) {
	if model == "" || len(documents) == 0 {
		return nil, fmt.Errorf("rerank: model and documents required")
	}
	base := os.Getenv("OLLAMA_HOST")
	if base == "" {
		base = "http://localhost:11434/v1"
	}
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/"), "/v1")
	url := base + "/rerank"

	payload, err := json.Marshal(rerankRequest{Model: model, Query: query, Documents: documents})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank %s: HTTP %d: %s", model, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out rerankResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("rerank decode: %w", err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("rerank %s: %s", model, out.Error.Message)
	}
	return out.Results, nil
}
