package llm

import "testing"

func TestDefaultEmbedModel(t *testing.T) {
	if got := DefaultEmbedModel(); got != "nomic-embed-text" {
		t.Fatalf("DefaultEmbedModel() = %q, want %q", got, "nomic-embed-text")
	}
}
