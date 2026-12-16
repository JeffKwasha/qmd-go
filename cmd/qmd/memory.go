package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ba0f3/qmd-go/internal/indexer"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// ─── Frontmatter ─────────────────────────────────────────────────────────────

// memoryMeta is the YAML frontmatter every memory note carries. The file is
// the source of truth; the index is a derived cache (see design note §4.2).
type memoryMeta struct {
	Type        string   `yaml:"type"`
	Kind        string   `yaml:"kind"`
	Key         string   `yaml:"key"`
	Created     string   `yaml:"created"`
	Updated     string   `yaml:"updated"`
	Model       string   `yaml:"model"`
	Tags        []string `yaml:"tags,omitempty"`
	Scope       string   `yaml:"scope,omitempty"`
	Source      string   `yaml:"source,omitempty"`
	Supersedes  string   `yaml:"supersedes,omitempty"`
	ValidFrom   string   `yaml:"valid_from,omitempty"`
	ValidUntil  string   `yaml:"valid_until,omitempty"`
	Status      string   `yaml:"status,omitempty"`
	Links       []string `yaml:"links,omitempty"`
	Confidence  float64  `yaml:"confidence,omitempty"`
}

// parseMeta extracts leading YAML frontmatter (--- … ---) from a document
// body. Notes without frontmatter return an empty meta — they are plain
// documents and the memory filters must not silently drop them from an
// unfiltered recall, nor claim them as active memories.
func parseMeta(body string) memoryMeta {
	if !strings.HasPrefix(body, "---") {
		return memoryMeta{}
	}
	rest := body[3:]
	// Frontmatter closes with a line containing only ---
	end := strings.Index(rest, "\n---")
	block := ""
	if end >= 0 {
		block = rest[:end]
	} else if strings.HasPrefix(strings.TrimSpace(rest), "---") {
		return memoryMeta{}
	} else {
		block = rest
		block = strings.TrimSuffix(block, "---")
	}
	var m memoryMeta
	_ = yaml.Unmarshal([]byte(block), &m)
	return m
}

func validKind(k string) (string, bool) {
	switch k {
	case "episodic", "semantic", "procedural", "working":
		return k, true
	}
	return "", false
}

// slugify lowercases and hyphenates a title for filenames.
func slugify(s string) string {
	var b strings.Builder
	lastDash := true // suppress leading dash
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash {
				b.WriteRune('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 60 {
		out = strings.Trim(out[:60], "-")
	}
	if out == "" {
		return "note"
	}
	return out
}

// estimateTokens is a cheap char/4 approximation. It is documented as a
// budget guard, not an exact tokenizer (design §6).
func estimateTokens(s string) int {
	n := (len(s) + 3) / 4
	if n < 1 && s != "" {
		return 1
	}
	return n
}

// ─── Write path ──────────────────────────────────────────────────────────────

type memoryWriteOpts struct {
	Kind       string
	Title      string
	Body       string
	Tags       []string
	Scope      string
	Source     string
	Supersedes string
	Key        string // partition key; empty = the store-wide "default" space
	Dir        string // memory root directory (absolute)
	Index      bool   // index after writing
}

// writeMemoryNote renders frontmatter + body, writes the file, and (if
// requested) indexes its collection. It returns the display path
// (collection/relative) and the file path. Partitioning: when Key is set
// the note lands under <dir>/keys/<key>/<kind>/, so one tree can hold
// several isolated memory spaces while staying a single collection.
func writeMemoryNote(opts memoryWriteOpts) (string, string, error) {
	kind, ok := validKind(opts.Kind)
	if !ok {
		kind = "episodic"
	}
	dir := opts.Dir
	if dir == "" {
		return "", "", fmt.Errorf("memory dir is required (pass --dir or set QMD_MEMORY_DIR)")
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	now := time.Now().UTC()
	date := now.Format("2006-01-02")
	slug := slugify(opts.Title)
	if slug == "" {
		slug = "note"
	}
	fname := date + "-" + slug + ".md"

	sub := filepath.Join(absDir, kind)
	if opts.Key != "" {
		sub = filepath.Join(absDir, "keys", opts.Key, kind)
	}
	if err := os.MkdirAll(sub, 0o755); err != nil {
		return "", "", err
	}
	fpath := filepath.Join(sub, fname)
	if _, err := os.Stat(fpath); err == nil {
		// Same-day same-title collision: append a counter rather than clobber.
		n := 2
		for {
			alt := filepath.Join(sub, fmt.Sprintf("%s-%s-%d.md", date, slug, n))
			if _, err := os.Stat(alt); os.IsNotExist(err) {
				fpath = alt
				break
			}
			n++
		}
	}

	meta := memoryMeta{
		Type:       "memory",
		Kind:       kind,
		Key:        opts.Key,
		Created:    now.Format(time.RFC3339),
		Updated:    now.Format(time.RFC3339),
		Model:      "beam-free",
		Tags:       opts.Tags,
		Scope:      opts.Scope,
		Source:     opts.Source,
		Supersedes: opts.Supersedes,
		Status:     "active",
	}
	fm, err := yaml.Marshal(meta)
	if err != nil {
		return "", "", err
	}
	body := opts.Body
	if opts.Title != "" && !strings.HasPrefix(strings.TrimSpace(body), "#") {
		body = "# " + opts.Title + "\n\n" + body
	}
	content := "---\n" + string(fm) + "---\n\n" + body
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := os.WriteFile(fpath, []byte(content), 0o644); err != nil {
		return "", "", err
	}
	if opts.Index {
		if err := indexMemoryDir(absDir); err != nil {
			return "", "", err
		}
	}
	rel, _ := filepath.Rel(absDir, fpath)
	display := "memory/" + filepath.ToSlash(rel)
	return display, fpath, nil
}

// indexMemoryDir (re)indexes the memory tree as the collection named after
// its base directory. Kept deliberately simple: a full IndexFiles pass over
// the tree; unchanged files are read, hashed, and not rewritten.
func indexMemoryDir(absDir string) error {
	collName := filepath.Base(absDir)
	s, err := openStore()
	if err != nil {
		return err
	}
	defer s.Close()
	return indexer.IndexFiles(s, collName, absDir, "**/*.md")
}

// resolveMemoryDir picks the memory root: --dir flag, $QMD_MEMORY_DIR, else ./memory.
func resolveMemoryDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if v := os.Getenv("QMD_MEMORY_DIR"); v != "" {
		return v
	}
	return "memory"
}

// ─── Recall ──────────────────────────────────────────────────────────────────

type memoryRecallOpts struct {
	Query          string
	Key            string // partition; empty = all keys (federated)
	Kind           string
	Status         string // defaults to "active"; "" with StatusSet = any
	StatusSet      bool   // caller explicitly supplied a status filter
	Since          string // YYYY-MM-DD, inclusive, on updated/created
	Until          string
	BudgetTokens   int
	K              int
	IncludeWorking bool
	Collection     string // restrict to one collection (else all sources)
}

// packedItem is one entry of a recall bundle.
type packedItem struct {
	Index      string  `json:"index,omitempty"`
	Docid      string  `json:"docid"`
	File       string  `json:"file"`
	Title      string  `json:"title"`
	Score      float64 `json:"score"`
	Kind       string  `json:"kind,omitempty"`
	Key        string  `json:"key,omitempty"`
	Status     string  `json:"status,omitempty"`
	Updated    string  `json:"updated,omitempty"`
	Tier       string  `json:"tier"` // working | hit
	Truncated  bool    `json:"truncated,omitempty"`
	Body       string  `json:"body"`
	Tokens     int     `json:"tokens"`
	MetaValid  bool    `json:"-"` // has parsed type:memory frontmatter
}

// memoryBundle is the structured recall result.
type memoryBundle struct {
	Query        string       `json:"query"`
	BudgetTokens int          `json:"budget_tokens"`
	TokensUsed   int          `json:"tokens_used"`
	Items        []packedItem `json:"items"`
	Omitted      []string     `json:"omitted,omitempty"`
	Note         string       `json:"note,omitempty"`
}

// dateInRange reports whether ts (RFC3339 or YYYY-MM-DD) falls in
// [since, until] (either bound may be empty).
func dateInRange(ts, since, until string) bool {
	if ts == "" {
		return since == "" && until == ""
	}
	d := ts
	if len(d) > 10 {
		d = d[:10]
	}
	if since != "" && d < since {
		return false
	}
	if until != "" && d > until {
		return false
	}
	return true
}

// hasExplicitMemoryFilter reports whether the caller set any memory filter
// (key/kind/status flag/since/until). Plain documents are included only when no
// explicit filter is set; any explicit filter excludes them regardless of value.
func hasExplicitMemoryFilter(opts memoryRecallOpts) bool {
	return opts.Key != "" || opts.Kind != "" || opts.StatusSet || opts.Since != "" || opts.Until != ""
}

// memoryMatches filters a hit by parsed frontmatter. A plain document with no
// memory frontmatter is included only when no explicit memory filter is set.
func memoryMatches(opts memoryRecallOpts, m memoryMeta) bool {
	hasMeta := m.Type == "memory"
	if !hasMeta {
		return !hasExplicitMemoryFilter(opts)
	}
	if opts.Key != "" && m.Key != opts.Key {
		return false
	}
	if opts.Kind != "" && m.Kind != opts.Kind {
		return false
	}
	if opts.Status != "" && m.Status != opts.Status {
		return false
	}
	when := m.Updated
	if when == "" {
		when = m.Created
	}
	if (opts.Since != "" || opts.Until != "") && !dateInRange(when, opts.Since, opts.Until) {
		return false
	}
	return true
}

// runMemoryRecall searches all sources (hybrid), filters, then packs a
// token-budgeted bundle: the first eligible working note (when requested and
// ranked) first, then hits in rank order. Superseded/older notes are excluded
// by the default active status filter.
func runMemoryRecall(sources []indexSource, opts memoryRecallOpts) (*memoryBundle, error) {
	if opts.BudgetTokens <= 0 {
		opts.BudgetTokens = 2000
	}
	if opts.K <= 0 {
		opts.K = 10
	}
	if !opts.StatusSet && opts.Status == "" {
		opts.Status = "active"
	}
	// Fetch depth: default recall stays at the small hot-path fetch; an
	// explicit filter may need to look past many unfiltered hits, so it uses a
	// fixed 512 cap (still bounded per leg; ~2x after fusion per index).
	var fetch int
	if hasExplicitMemoryFilter(opts) {
		fetch = 512
	} else {
		fetch = opts.K * 4
		if fetch < 40 {
			fetch = 40
		}
		if fetch > 512 {
			fetch = 512
		}
	}
	hits, err := runHybrid(sources, opts.Query, fetch, opts.Collection, 0)
	if err != nil {
		return nil, err
	}
	metas := make([]memoryMeta, len(hits))
	for i := range hits {
		metas[i] = parseMeta(hits[i].Body)
	}

	// Working memory: the best-ranked eligible kind=working note (filters apply
	// inside selection so a superseded/out-of-range top working note does not
	// suppress a lower-ranked eligible one). Surfacing is ranked-conditional;
	// a working note is not fetched directly when the query misses it.
	var working *fusedHit
	var workingMeta memoryMeta
	if opts.IncludeWorking {
		for i := range hits {
			if metas[i].Kind != "working" {
				continue
			}
			if !memoryMatches(opts, metas[i]) {
				continue
			}
			h := hits[i]
			working = &h
			workingMeta = metas[i]
			break
		}
	}
	used := 0
	bundle := &memoryBundle{Query: opts.Query, BudgetTokens: opts.BudgetTokens}

	// Pack helper: adds a hit if it fits; truncates to remaining budget only
	// for the very first overflow (flagged), else records as omitted.
	tryPack := func(h fusedHit, m memoryMeta, tier string) {
		cost := estimateTokens(h.Body)
		item := packedItem{
			Index: h.Index, Docid: docid(h.Hash), File: h.DisplayPath,
			Title: h.Title, Score: h.Score, Kind: m.Kind, Key: m.Key,
			Status: m.Status, Updated: m.Updated, Tier: tier,
			Body: h.Body, Tokens: cost, MetaValid: m.Type == "memory",
		}
		if used+cost <= opts.BudgetTokens {
			bundle.Items = append(bundle.Items, item)
			used += cost
			return
		}
		// Overflow: if this is the first item and nothing packed yet, clip
		// a centred snippet into the remaining budget and flag it.
		if used == 0 && opts.BudgetTokens > 0 {
			avail := opts.BudgetTokens * 4 // chars
			if avail < 200 {
				avail = 200
			}
			snip, _ := centeredSnippet(h.Body, h.Anchor, avail)
			if snip == "" {
				snip = h.Body
				if len(snip) > avail {
					snip = snip[:avail]
				}
			}
			item.Body = snip
			item.Truncated = true
			item.Tokens = estimateTokens(snip)
			bundle.Items = append(bundle.Items, item)
			used += item.Tokens
			return
		}
		bundle.Omitted = append(bundle.Omitted, h.DisplayPath)
	}

	if working != nil {
		tryPack(*working, workingMeta, "working")
	}
	seen := map[string]bool{}
	if working != nil {
		seen[working.Filepath] = true
	}
	count := 0
	for i, h := range hits {
		if seen[h.Filepath] {
			continue
		}
		if !memoryMatches(opts, metas[i]) {
			continue
		}
		seen[h.Filepath] = true
		count++
		tryPack(h, metas[i], "hit")
		if count >= opts.K {
			break
		}
	}
	bundle.TokensUsed = used
	if len(hits) >= fetch && len(bundle.Items) < opts.K {
		bundle.Note = "Recall hit the fetch cap before filling K; results may be incomplete (narrow filters or check index freshness)."
	} else if len(bundle.Items) == 0 {
		bundle.Note = "No memory notes matched. Run 'qmd memory add' or widen filters."
	}
	return bundle, nil
}

// ─── CLI ─────────────────────────────────────────────────────────────────────

var memoryCmd = &cobra.Command{
	Use:   "memory",
	Short: "Context-limited agentic memory (per-project markdown, key-partitioned)",
}

var memoryAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Write a memory note into a project's memory tree and index it",
	Long: `Writes <dir>[/keys/<key>]/<kind>/<YYYY-MM-DD>-<slug>.md with YAML
frontmatter and re-indexes the tree as a collection. The file is the source
of truth; a later 'qmd update' recovers from any crash mid-write.`,
	Run: func(cmd *cobra.Command, args []string) {
		initRoot()
		kind, _ := cmd.Flags().GetString("kind")
		title, _ := cmd.Flags().GetString("title")
		bodyFlag, _ := cmd.Flags().GetString("body")
		tagsStr, _ := cmd.Flags().GetString("tags")
		scope, _ := cmd.Flags().GetString("scope")
		source, _ := cmd.Flags().GetString("source")
		supersedes, _ := cmd.Flags().GetString("supersedes")
		key, _ := cmd.Flags().GetString("key")
		dirFlag, _ := cmd.Flags().GetString("dir")
		noIndex, _ := cmd.Flags().GetBool("no-index")

		body := bodyFlag
		if body == "" {
			// Read remaining stdin as the body (useful with pipes/heredocs).
			if fi, _ := os.Stdin.Stat(); fi != nil && (fi.Mode()&os.ModeCharDevice) == 0 {
				sc := bufio.NewScanner(os.Stdin)
				sc.Buffer(make([]byte, 0, 1024*1024), 1024*1024)
				var sb strings.Builder
				for sc.Scan() {
					sb.WriteString(sc.Text() + "\n")
				}
				body = sb.String()
			}
		}
		if title == "" && body == "" {
			fmt.Fprintln(os.Stderr, "qmd memory add: --title and a body (--body or stdin) are required")
			os.Exit(1)
		}
		var tags []string
		if tagsStr != "" {
			for _, t := range strings.Split(tagsStr, ",") {
				if t = strings.TrimSpace(t); t != "" {
					tags = append(tags, t)
				}
			}
		}
		dir := resolveMemoryDir(dirFlag)
		display, fpath, err := writeMemoryNote(memoryWriteOpts{
			Kind: kind, Title: title, Body: body, Tags: tags, Scope: scope,
			Source: source, Supersedes: supersedes, Key: key, Dir: dir,
			Index: !noIndex,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "memory add: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Wrote %s\n  file: %s\n", display, fpath)
		if key != "" {
			fmt.Printf("  key:  %s (isolated partition)\n", key)
		}
	},
}

var memoryRecallCmd = &cobra.Command{
	Use:   "recall [query]",
	Short: "Load a token-budgeted memory bundle on demand",
	Long: `Hybrid-searches memory notes across indexes, applies key/kind/status/
date filters, and packs a bundle that never exceeds --budget tokens.
Working memory is included first (when present and requested). The bundle
reports tokens_used and any omitted candidates so the caller can fetch more.`,
	Args: cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		initRoot()
		query := strings.Join(args, " ")
		budget, _ := cmd.Flags().GetInt("budget")
		k, _ := cmd.Flags().GetInt("k")
		key, _ := cmd.Flags().GetString("key")
		kind, _ := cmd.Flags().GetString("kind")
		status, _ := cmd.Flags().GetString("status")
		statusSet := cmd.Flags().Changed("status")
		since, _ := cmd.Flags().GetString("since")
		until, _ := cmd.Flags().GetString("until")
		collection, _ := cmd.Flags().GetString("collection")
		jsonOut, _ := cmd.Flags().GetBool("json")
		noWorking, _ := cmd.Flags().GetBool("no-working")

		sources, err := resolveSources()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer closeSources(sources)

		bundle, err := runMemoryRecall(sources, memoryRecallOpts{
			Query: query, Key: key, Kind: kind, Status: status, StatusSet: statusSet,
			Since: since, Until: until, BudgetTokens: budget, K: k,
			IncludeWorking: !noWorking, Collection: collection,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "memory recall: %v\n", err)
			os.Exit(1)
		}
		if jsonOut {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(bundle)
			return
		}
		for _, it := range bundle.Items {
			label := it.File
			if len(sources) > 1 && it.Index != "" {
				label = it.Index + ":" + label
			}
			fmt.Printf("--- %s #%s [%s tier=%s key=%q] ---\n", label, it.Docid, it.Kind, it.Tier, it.Key)
			fmt.Println(it.Body)
			fmt.Println()
		}
		fmt.Printf("// tokens_used=%d budget=%d items=%d omitted=%v\n",
			bundle.TokensUsed, bundle.BudgetTokens, len(bundle.Items), bundle.Omitted)
		if bundle.Note != "" {
			fmt.Fprintln(os.Stderr, bundle.Note)
		}
	},
}

func init() {
	memoryAddCmd.Flags().String("kind", "episodic", "Memory kind: episodic|semantic|procedural|working")
	memoryAddCmd.Flags().String("title", "", "Note title (slugified for the filename)")
	memoryAddCmd.Flags().String("body", "", "Note body (else stdin)")
	memoryAddCmd.Flags().String("tags", "", "Comma-separated tags")
	memoryAddCmd.Flags().String("scope", "", "Optional scope, e.g. project:qmd-go")
	memoryAddCmd.Flags().String("source", "", "Optional source, e.g. session:<id>")
	memoryAddCmd.Flags().String("supersedes", "", "Path or docid this note supersedes")
	memoryAddCmd.Flags().String("key", "", "Partition key: different keys hold different memories")
	memoryAddCmd.Flags().String("dir", "", "Memory root dir (default $QMD_MEMORY_DIR or ./memory)")
	memoryAddCmd.Flags().Bool("no-index", false, "Write the file but skip indexing")

	memoryRecallCmd.Flags().Int("budget", 2000, "Hard token budget (estimated chars/4)")
	memoryRecallCmd.Flags().IntP("k", "n", 10, "Max memory notes to pack")
	memoryRecallCmd.Flags().String("key", "", "Restrict to one partition key")
	memoryRecallCmd.Flags().String("kind", "", "Restrict to a kind")
	memoryRecallCmd.Flags().String("status", "active", "Filter by frontmatter status ('' = any)")
	memoryRecallCmd.Flags().String("since", "", "Earliest updated date YYYY-MM-DD")
	memoryRecallCmd.Flags().String("until", "", "Latest updated date YYYY-MM-DD")
	memoryRecallCmd.Flags().StringP("collection", "c", "", "Restrict to one collection")
	memoryRecallCmd.Flags().Bool("json", false, "JSON output")
	memoryRecallCmd.Flags().Bool("no-working", false, "Do not auto-include working memory")

	memoryCmd.AddCommand(memoryAddCmd)
	memoryCmd.AddCommand(memoryRecallCmd)
	rootCmd.AddCommand(memoryCmd)
}

// ─── MCP tools ───────────────────────────────────────────────────────────────

type memoryStoreArgs struct {
	Kind       string   `json:"kind,omitempty" jsonschema:"episodic|semantic|procedural|working (default episodic)"`
	Title      string   `json:"title,omitempty" jsonschema:"Note title"`
	Body       string   `json:"body" jsonschema:"Markdown body"`
	Tags       []string `json:"tags,omitempty" jsonschema:"Tags"`
	Scope      string   `json:"scope,omitempty" jsonschema:"Optional scope e.g. project:qmd-go"`
	Source     string   `json:"source,omitempty" jsonschema:"Optional source e.g. session id"`
	Supersedes string   `json:"supersedes,omitempty" jsonschema:"Path or docid superseded"`
	Key        string   `json:"key,omitempty" jsonschema:"Partition key — different keys hold different memories"`
	Dir        string   `json:"dir,omitempty" jsonschema:"Memory root dir (default $QMD_MEMORY_DIR or ./memory)"`
	NoIndex    bool     `json:"noIndex,omitempty" jsonschema:"Write file but skip indexing"`
}

type memoryRecallArgs struct {
	Query     string `json:"query" jsonschema:"Natural language query"`
	Budget    int    `json:"budget,omitempty" jsonschema:"Hard token budget (default 2000)"`
	Limit     int    `json:"limit,omitempty" jsonschema:"Max notes to pack (default 10)"`
	Key       string `json:"key,omitempty" jsonschema:"Restrict to one partition key"`
	Kind      string `json:"kind,omitempty" jsonschema:"Restrict to a kind"`
	Status    *string `json:"status,omitempty" jsonschema:"Filter by status (absent defaults to active; empty string = any; explicit active also excludes plain documents)"`
	Since     string `json:"since,omitempty" jsonschema:"Earliest updated YYYY-MM-DD"`
	Until     string `json:"until,omitempty" jsonschema:"Latest updated YYYY-MM-DD"`
	NoWorking bool   `json:"noWorking,omitempty" jsonschema:"Do not auto-include working memory"`
}

func memoryRecallOptsFromMCP(args memoryRecallArgs) memoryRecallOpts {
	status := ""
	statusSet := args.Status != nil
	if args.Status != nil {
		status = *args.Status
	}
	return memoryRecallOpts{
		Query: args.Query, Key: args.Key, Kind: args.Kind,
		Status: status, StatusSet: statusSet,
		Since: args.Since, Until: args.Until, BudgetTokens: args.Budget,
		K: args.Limit, IncludeWorking: !args.NoWorking,
	}
}

// registerMemoryTools adds memory_store and memory_recall to the server.
// The http server builds its servers through newServer, so both surfaces
// get them; the bearer-key auth there is what enforces partition isolation
// for remote callers (CLI callers are a single local user).
func registerMemoryTools(server *mcp.Server, sources []indexSource) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "memory_store",
		Description: "Write a memory note (markdown + frontmatter) into a per-project memory tree and index it. Key partitions memory spaces: different keys hold different memories.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args memoryStoreArgs) (*mcp.CallToolResult, any, error) {
		kind := args.Kind
		if kind == "" {
			kind = "episodic"
		}
		display, fpath, err := writeMemoryNote(memoryWriteOpts{
			Kind: kind, Title: args.Title, Body: args.Body, Tags: args.Tags,
			Scope: args.Scope, Source: args.Source, Supersedes: args.Supersedes,
			Key: args.Key, Dir: resolveMemoryDir(args.Dir), Index: !args.NoIndex,
		})
		if err != nil {
			return toolError("memory_store failed: " + err.Error())
		}
		msg := fmt.Sprintf("Stored memory %s\nfile: %s", display, fpath)
		if args.Key != "" {
			msg += fmt.Sprintf("\nkey: %s (isolated partition)", args.Key)
		}
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: msg}},
			StructuredContent: map[string]any{"file": display, "path": fpath, "key": args.Key, "kind": kind},
		}, nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "memory_recall",
		Description: "Load a token-budgeted memory bundle on demand: working memory first, then hybrid hits filtered by key/kind/status/dates. Never exceeds the token budget.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args memoryRecallArgs) (*mcp.CallToolResult, any, error) {
		bundle, err := runMemoryRecall(sources, memoryRecallOptsFromMCP(args))
		if err != nil {
			return toolError("memory_recall failed: " + err.Error())
		}
		var b strings.Builder
		for _, it := range bundle.Items {
			fmt.Fprintf(&b, "--- %s #%s [%s tier=%s key=%q] ---\n%s\n\n", it.File, it.Docid, it.Kind, it.Tier, it.Key, it.Body)
		}
		fmt.Fprintf(&b, "// tokens_used=%d budget=%d items=%d omitted=%v", bundle.TokensUsed, bundle.BudgetTokens, len(bundle.Items), bundle.Omitted)
		structured := make([]map[string]any, len(bundle.Items))
		for i, it := range bundle.Items {
			structured[i] = map[string]any{
				"docid": "#" + it.Docid, "file": it.File, "title": it.Title,
				"score": roundScore(it.Score), "kind": it.Kind, "key": it.Key,
				"status": it.Status, "updated": it.Updated, "tier": it.Tier,
				"truncated": it.Truncated, "tokens": it.Tokens,
			}
			if len(sources) > 1 && it.Index != "" {
				structured[i]["index"] = it.Index
			}
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: b.String()}},
			StructuredContent: map[string]any{
				"query": bundle.Query, "tokens_used": bundle.TokensUsed,
				"budget_tokens": bundle.BudgetTokens, "items": structured,
				"omitted": bundle.Omitted,
			},
		}, nil, nil
	})
}

