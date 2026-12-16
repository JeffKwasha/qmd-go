package llm

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

type fakeEmbedServer struct {
	mu             sync.Mutex
	handler        func(batch bool, texts []string) (int, string)
	batchRequests  int
	singleRequests int
}

func (f *fakeEmbedServer) start(t *testing.T) *OpenAIClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input interface{} `json:"input"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		var texts []string
		batch := false
		switch v := req.Input.(type) {
		case string:
			texts = []string{v}
		case []interface{}:
			batch = true
			for _, x := range v {
				s, _ := x.(string)
				texts = append(texts, s)
			}
		}
		f.mu.Lock()
		if batch {
			f.batchRequests++
		} else {
			f.singleRequests++
		}
		f.mu.Unlock()
		status, body := f.handler(batch, texts)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewOpenAIClient(srv.URL, "model")
}

func decodeJSONBody(r *http.Request, v interface{}) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

func TestEmbedBatchMapsByIndex(t *testing.T) {
	f := &fakeEmbedServer{handler: func(batch bool, texts []string) (int, string) {
		if len(texts) != 3 {
			return 400, "bad size"
		}
		return 200, `{"data":[
			{"index":2,"embedding":[3]},
			{"index":0,"embedding":[1]},
			{"index":1,"embedding":[2]}
		]}`
	}}
	c := f.start(t)
	out, err := c.EmbedBatch([]string{"a", "b", "c"})
	if err != nil {
		t.Fatalf("EmbedBatch: %v", err)
	}
	if len(out) != 3 || out[0] == nil || out[1] == nil || out[2] == nil {
		t.Fatalf("results = %v", out)
	}
	for i, want := range []float32{1, 2, 3} {
		if len(out[i].Embedding) != 1 || out[i].Embedding[0] != want {
			t.Errorf("result %d = %v, want %v", i, out[i].Embedding, want)
		}
	}
}

func TestEmbedBatchCountMismatchIsTotalFailure(t *testing.T) {
	f := &fakeEmbedServer{handler: func(batch bool, texts []string) (int, string) {
		return 200, `{"data":[{"index":0,"embedding":[1]}]}`
	}}
	c := f.start(t)
	out, err := c.EmbedBatch([]string{"a", "b"})
	if err == nil {
		t.Fatal("expected count mismatch error")
	}
	if len(out) != 2 || out[0] != nil || out[1] != nil {
		t.Fatalf("total failure must return all-nil slice of len(texts), got %v", out)
	}
}

func TestEmbedBatchDuplicateIndexReturnsNilItem(t *testing.T) {
	f := &fakeEmbedServer{handler: func(batch bool, texts []string) (int, string) {
		return 200, `{"data":[
			{"index":0,"embedding":[1]},
			{"index":0,"embedding":[2]}
		]}`
	}}
	c := f.start(t)
	out, err := c.EmbedBatch([]string{"a", "b"})
	if err == nil {
		t.Fatal("expected duplicate index error")
	}
	if len(out) != 2 || out[0] == nil || out[1] != nil {
		t.Fatalf("results = %v, err = %v", out, err)
	}
}

func TestEmbedBatchLatchesOnPermanentStatuses(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := &fakeEmbedServer{handler: func(batch bool, texts []string) (int, string) {
				if batch {
					return status, "rejected array"
				}
				return 200, `{"data":[{"index":0,"embedding":[1,0]}]}`
			}}
			c := f.start(t)
			out, err := c.EmbedBatch([]string{"a", "b"})
			if err != nil {
				t.Fatalf("first EmbedBatch: %v", err)
			}
			if len(out) != 2 || out[0] == nil || out[1] == nil {
				t.Fatalf("results = %v", out)
			}
			if f.batchRequests != 1 || f.singleRequests != 2 {
				t.Fatalf("after first call: batch=%d single=%d, want 1 and 2", f.batchRequests, f.singleRequests)
			}
			out, err = c.EmbedBatch([]string{"c", "d"})
			if err != nil {
				t.Fatalf("latched EmbedBatch: %v", err)
			}
			if len(out) != 2 || out[0] == nil || out[1] == nil {
				t.Fatalf("latched results = %v", out)
			}
			if f.batchRequests != 1 || f.singleRequests != 4 {
				t.Fatalf("latched call: batch=%d single=%d, want 1 and 4 (no re-probe)", f.batchRequests, f.singleRequests)
			}
		})
	}
}

func TestEmbedBatchDoesNotLatchOnTransientStatuses(t *testing.T) {
	for _, status := range []int{http.StatusRequestTimeout, http.StatusConflict, http.StatusTooEarly, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			f := &fakeEmbedServer{handler: func(batch bool, texts []string) (int, string) {
				return status, "transient"
			}}
			c := f.start(t)
			for attempt := 0; attempt < 2; attempt++ {
				out, err := c.EmbedBatch([]string{"a", "b"})
				if err == nil {
					t.Fatal("expected error")
				}
				var statusErr *StatusError
				if !errors.As(err, &statusErr) || statusErr.StatusCode != status {
					t.Fatalf("error %v is not typed StatusError %d", err, status)
				}
				if len(out) != 2 || out[0] != nil || out[1] != nil {
					t.Fatalf("results = %v", out)
				}
			}
			if f.batchRequests != 2 || f.singleRequests != 0 {
				t.Fatalf("batch=%d single=%d, want 2 batch attempts and no singles", f.batchRequests, f.singleRequests)
			}
		})
	}
}
