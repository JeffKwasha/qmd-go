package llm

import "testing"

func TestDefaultEmbedModel(t *testing.T) {
	if got := DefaultEmbedModel(); got != "" {
		t.Fatalf("DefaultEmbedModel() = %q, want empty (no built-in default)", got)
	}
}
