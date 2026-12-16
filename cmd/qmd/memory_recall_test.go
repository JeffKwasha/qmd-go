package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ba0f3/qmd-go/internal/indexer"
	"github.com/ba0f3/qmd-go/internal/store"
)

func writeRecallFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func recallSources(t *testing.T, files map[string]string) []indexSource {
	t.Helper()
	root := t.TempDir()
	writeRecallFiles(t, root, files)
	s := buildMemoryEvalStore(t, root)
	return []indexSource{{Name: "memo", Store: s}}
}

func itemBodies(b *memoryBundle) []string {
	out := make([]string, 0, len(b.Items))
	for _, it := range b.Items {
		out = append(out, it.Body)
	}
	return out
}

func hasBodyContaining(b *memoryBundle, needle string) bool {
	for _, it := range b.Items {
		if strings.Contains(it.Body, needle) {
			return true
		}
	}
	return false
}

func statusTestFiles() map[string]string {
	return map[string]string{
		"semantic/active.md": `---
type: memory
kind: semantic
key: k
created: '2026-01-01T10:00:00Z'
updated: '2026-01-01T10:00:00Z'
status: active
---

# Active note

alpha needle memoryone
`,
		"semantic/old.md": `---
type: memory
kind: semantic
key: k
created: '2026-01-01T10:00:00Z'
updated: '2026-01-01T10:00:00Z'
status: superseded
---

# Old note

alpha needle memoryold
`,
		"docs/plain.md": `# Plain doc

alpha needle plainonly
`,
	}
}

func runRecallWithStatus(t *testing.T, sources []indexSource, status *string) *memoryBundle {
	t.Helper()
	opts := memoryRecallOpts{Query: "alpha needle", IncludeWorking: false, StatusSet: status != nil}
	if status != nil {
		opts.Status = *status
	}
	bundle, err := runMemoryRecall(sources, opts)
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestMemoryRecallNonMemoryRuleAndStatuses(t *testing.T) {
	sources := recallSources(t, statusTestFiles())

	def := runRecallWithStatus(t, sources, nil)
	if !hasBodyContaining(def, "memoryone") || !hasBodyContaining(def, "plainonly") {
		t.Errorf("default recall items = %v, want active memory + plain doc", itemBodies(def))
	}
	if hasBodyContaining(def, "memoryold") {
		t.Errorf("default recall leaked superseded note: %v", itemBodies(def))
	}

	active := runRecallWithStatus(t, sources, strPtr("active"))
	if !hasBodyContaining(active, "memoryone") {
		t.Errorf("explicit active missing active note: %v", itemBodies(active))
	}
	if hasBodyContaining(active, "plainonly") {
		t.Errorf("explicit --status active included plain doc: %v", itemBodies(active))
	}
	if hasBodyContaining(active, "memoryold") {
		t.Errorf("explicit --status active leaked superseded note: %v", itemBodies(active))
	}

	anyStatus := runRecallWithStatus(t, sources, strPtr(""))
	if !hasBodyContaining(anyStatus, "memoryone") || !hasBodyContaining(anyStatus, "memoryold") {
		t.Errorf("explicit empty status should include all memory notes: %v", itemBodies(anyStatus))
	}
	if hasBodyContaining(anyStatus, "plainonly") {
		t.Errorf("explicit empty status included plain doc: %v", itemBodies(anyStatus))
	}

	superseded := runRecallWithStatus(t, sources, strPtr("superseded"))
	if !hasBodyContaining(superseded, "memoryold") {
		t.Errorf("explicit superseded missing old note: %v", itemBodies(superseded))
	}
	if hasBodyContaining(superseded, "memoryone") || hasBodyContaining(superseded, "plainonly") {
		t.Errorf("explicit superseded leaked other docs: %v", itemBodies(superseded))
	}
}

func TestMemoryRecallMCPStatusMapping(t *testing.T) {
	sources := recallSources(t, statusTestFiles())

	absent := memoryRecallOptsFromMCP(memoryRecallArgs{Query: "alpha needle"})
	if absent.StatusSet {
		t.Fatal("MCP nil status should leave StatusSet false")
	}
	bundle, err := runMemoryRecall(sources, absent)
	if err != nil {
		t.Fatal(err)
	}
	if !hasBodyContaining(bundle, "memoryone") || !hasBodyContaining(bundle, "plainonly") {
		t.Errorf("MCP nil status (default) items = %v, want active memory + plain", itemBodies(bundle))
	}

	emptyPtr := ""
	explicit := memoryRecallOptsFromMCP(memoryRecallArgs{Query: "alpha needle", Status: &emptyPtr})
	if !explicit.StatusSet || explicit.Status != "" {
		t.Fatalf("MCP pointer-to-empty = StatusSet %v Status %q, want true,\"\"", explicit.StatusSet, explicit.Status)
	}
	bundle, err = runMemoryRecall(sources, explicit)
	if err != nil {
		t.Fatal(err)
	}
	if !hasBodyContaining(bundle, "memoryone") || !hasBodyContaining(bundle, "memoryold") {
		t.Errorf("MCP --status \"\" items = %v, want all memory notes", itemBodies(bundle))
	}
	if hasBodyContaining(bundle, "plainonly") {
		t.Errorf("MCP pointer-to-empty included plain doc: %v", itemBodies(bundle))
	}
}

func TestMemoryRecallCLIStatusFlag(t *testing.T) {
	root := t.TempDir()
	memoRoot := filepath.Join(root, "memory")
	writeRecallFiles(t, memoRoot, statusTestFiles())
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "index.sqlite")
	if err := os.WriteFile(filepath.Join(configDir, "index.yml"),
		[]byte("db_path: "+dbPath+"\ncollections:\n  memo:\n    path: "+memoRoot+"\n    pattern: \"**/*.md\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QMD_CONFIG_DIR", configDir)
	s, err := store.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := indexer.IndexFiles(s, "memo", memoRoot, "**/*.md"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	c, _, err := rootCmd.Find([]string{"memory", "recall"})
	if err != nil {
		t.Fatal(err)
	}
	statusFlag := c.Flags().Lookup("status")
	reset := func() {
		if statusFlag != nil {
			_ = statusFlag.Value.Set(statusFlag.DefValue)
			statusFlag.Changed = false
		}
	}
	defer reset()

	runCLI := func(extra ...string) *memoryBundle {
		reset()
		args := append([]string{"memory", "recall", "alpha needle", "--json"}, extra...)
		out := runRootCapture(t, args...)
		var bundle memoryBundle
		if err := json.Unmarshal([]byte(out), &bundle); err != nil {
			t.Fatalf("decode recall JSON for args %v: %v\noutput: %s", extra, err, out)
		}
		return &bundle
	}

	def := runCLI()
	if !hasBodyContaining(def, "memoryone") || !hasBodyContaining(def, "plainonly") {
		t.Errorf("CLI default recall = %v, want active memory + plain", itemBodies(def))
	}
	active := runCLI("--status", "active")
	if !hasBodyContaining(active, "memoryone") || hasBodyContaining(active, "plainonly") {
		t.Errorf("CLI --status active = %v, want active memory without plain", itemBodies(active))
	}
	anyStatus := runCLI("--status", "")
	if !hasBodyContaining(anyStatus, "memoryone") || !hasBodyContaining(anyStatus, "memoryold") || hasBodyContaining(anyStatus, "plainonly") {
		t.Errorf("CLI --status '' = %v, want all memory notes without plain", itemBodies(anyStatus))
	}
}

func TestMemoryRecallExplicitFilterFetchesBeyondForty(t *testing.T) {
	files := make(map[string]string)
	repeat := strings.Repeat("needle ", 12)
	for i := 0; i < 45; i++ {
		files["semantic/filler-"+string(rune('a'+i%26))+string(rune('a'+i/26))+".md"] =
			"---\ntype: memory\nkind: semantic\nkey: other\nupdated: '2026-01-01T10:00:00Z'\nstatus: active\n---\n\n# Filler\n\n" + repeat + " filler\n"
	}
	files["semantic/target.md"] = `---
type: memory
kind: semantic
key: rare
updated: '2026-01-01T10:00:00Z'
status: active
---

# Rare

needle rarekeytarget
`
	files["semantic/oldtarget.md"] = `---
type: memory
kind: semantic
key: other
updated: '2025-01-01T10:00:00Z'
status: superseded
---

# Old target

needle supersededtarget
`
	sources := recallSources(t, files)

	rare, err := runMemoryRecall(sources, memoryRecallOpts{
		Query: "needle", Key: "rare", IncludeWorking: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !hasBodyContaining(rare, "rarekeytarget") {
		t.Fatalf("rare key below top-40 not returned: %v", itemBodies(rare))
	}

	old, err := runMemoryRecall(sources, memoryRecallOpts{
		Query: "needle", Status: "superseded", StatusSet: true, IncludeWorking: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !hasBodyContaining(old, "supersededtarget") {
		t.Fatalf("explicit superseded note below top-40 not returned: %v", itemBodies(old))
	}
}

func TestMemoryRecallWorkingSelectionAppliesFilters(t *testing.T) {
	files := map[string]string{
		"working/old.md": `---
type: memory
kind: working
created: '2026-01-01T10:00:00Z'
updated: '2026-01-01T10:00:00Z'
status: superseded
---

# Working old

focus needle focus needle focus needle focus needle oldloser
`,
		"working/active.md": `---
type: memory
kind: working
created: '2026-01-02T10:00:00Z'
updated: '2026-01-02T10:00:00Z'
status: active
---

# Working active

focus needle activewinner
`,
	}
	sources := recallSources(t, files)
	bundle, err := runMemoryRecall(sources, memoryRecallOpts{
		Query: "focus needle", IncludeWorking: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Items) == 0 || bundle.Items[0].Tier != "working" {
		t.Fatalf("expected working tier packed first, got %+v", bundle.Items)
	}
	if !strings.Contains(bundle.Items[0].Body, "activewinner") {
		t.Fatalf("superseded working note selected instead of lower-ranked active one: %+v", bundle.Items[0])
	}
	if strings.Contains(bundle.Items[0].Body, "oldloser") {
		t.Fatal("superseded working note bypassed filters")
	}
}
