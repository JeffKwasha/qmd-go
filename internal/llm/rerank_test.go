package llm

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRerankPostsToRerankEndpoint(t *testing.T) {
	for _, suffix := range []string{"", "/v1", "/v1/"} {
		t.Run("host suffix "+suffix, func(t *testing.T) {
			var gotMethod, gotPath, gotType string
			var gotBody rerankRequest
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod = r.Method
				gotPath = r.URL.Path
				gotType = r.Header.Get("Content-Type")
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"results":[{"index":1,"relevance_score":0.9},{"index":0,"relevance_score":0.2}]}`)
			}))
			defer srv.Close()
			t.Setenv("OLLAMA_HOST", srv.URL+suffix)

			res, err := Rerank("rerank-model", "the query", []string{"first doc", "second doc"})
			if err != nil {
				t.Fatalf("Rerank: %v", err)
			}
			if gotMethod != http.MethodPost || gotPath != "/rerank" {
				t.Errorf("request = %s %s, want POST /rerank", gotMethod, gotPath)
			}
			if gotType != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", gotType)
			}
			if gotBody.Model != "rerank-model" || gotBody.Query != "the query" {
				t.Errorf("payload = %+v", gotBody)
			}
			if len(gotBody.Documents) != 2 || gotBody.Documents[0] != "first doc" || gotBody.Documents[1] != "second doc" {
				t.Errorf("documents = %v", gotBody.Documents)
			}
			if len(res) != 2 || res[0].Index != 1 || res[0].RelevanceScore != 0.9 || res[1].Index != 0 {
				t.Errorf("results = %+v", res)
			}
		})
	}
}

func TestRerankValidationAndErrors(t *testing.T) {
	if _, err := Rerank("", "q", []string{"doc"}); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("empty model error = %v", err)
	}
	if _, err := Rerank("m", "q", nil); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("empty documents error = %v", err)
	}

	srvFor := func(t *testing.T, status int, body string) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		t.Setenv("OLLAMA_HOST", srv.URL)
		return srv
	}

	t.Run("http status", func(t *testing.T) {
		srvFor(t, http.StatusServiceUnavailable, "backend busy")
		_, err := Rerank("m", "q", []string{"doc"})
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") || !strings.Contains(err.Error(), "backend busy") {
			t.Errorf("status error = %v", err)
		}
	})
	t.Run("api error body", func(t *testing.T) {
		srvFor(t, http.StatusOK, `{"error":{"message":"model not loaded"}}`)
		_, err := Rerank("m", "q", []string{"doc"})
		if err == nil || !strings.Contains(err.Error(), "model not loaded") {
			t.Errorf("api error = %v", err)
		}
	})
	t.Run("malformed response", func(t *testing.T) {
		srvFor(t, http.StatusOK, `not json`)
		_, err := Rerank("m", "q", []string{"doc"})
		if err == nil || !strings.Contains(err.Error(), "decode") {
			t.Errorf("decode error = %v", err)
		}
	})
	t.Run("network failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := srv.URL
		srv.Close()
		t.Setenv("OLLAMA_HOST", url)
		if _, err := Rerank("m", "q", []string{"doc"}); err == nil {
			t.Error("unreachable endpoint returned success")
		}
	})
}
