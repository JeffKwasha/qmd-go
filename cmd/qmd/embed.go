package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ba0f3/qmd-go/internal/config"
	"github.com/ba0f3/qmd-go/internal/llm"
	"github.com/ba0f3/qmd-go/internal/store"
	"github.com/spf13/cobra"
)

const (
	embedTextBatchSize  = 32
	embedGroupMaxDocs   = 16
	embedGroupMaxBytes  = 8 << 20
	embedWorkPageSize   = 50
	embedDefaultTimeout = 120000
)

// embedTruncateTimeout is a variable so tests can shorten the pinned
// busy_timeout wait; production uses 5s.
var embedTruncateTimeout = 5000

func formatDocForEmbedding(text, title string) string {
	if title == "" {
		title = "none"
	}
	return "title: " + title + " | text: " + text
}

func extractTitle(body string) string {
	lines := strings.Split(strings.TrimSpace(body), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
		return line
	}
	return ""
}

func docTitleFor(body, path string) string {
	title := extractTitle(body)
	if title == "" {
		parts := strings.Split(path, "/")
		if len(parts) > 0 {
			title = parts[len(parts)-1]
		}
	}
	return title
}

var embedCmd = &cobra.Command{
	Use:           "embed",
	Short:         "Generate vector embeddings, in every index unless --index names one",
	Long:          "Generate vector embeddings for indexed documents. The model comes from --model, then embed_model in <index>.yml, then $QMD_EMBED_MODEL; a model other than the one the stored vectors came from is refused until --force rebuilds them.",
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		names, err := indexTargets(cmd.Flag("index").Changed, getIndexName())
		if err != nil {
			return err
		}
		force, _ := cmd.Flags().GetBool("force")
		model, _ := cmd.Flags().GetString("model")
		var errs []error
		for _, name := range names {
			if err := embedIndex(name, force, model); err != nil {
				errs = append(errs, fmt.Errorf("index %q: %w", name, err))
			}
		}
		return errors.Join(errs...)
	},
}

// checkpointTruncateTolerant checkpoints with TRUNCATE on a pinned connection
// using a short busy timeout, then restores the DSN timeout. A busy result is
// tolerated; a later writer autocheckpoint or close checkpoints again.
func checkpointTruncateTolerant(s *store.Store) error {
	ctx := context.Background()
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, embedTruncateTimeout)); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, embedDefaultTimeout))
	}()
	var busy, logFrames, checkpointed int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return err
	}
	return nil
}

type embedDoc struct {
	work       store.EmbeddingWork
	positions  []int
	results    []*llm.EmbeddingResult
	unresolved int
	appended   bool
	failed     bool
	completed  bool
}

type embedItemRef struct {
	doc *embedDoc
	seq int
}

type embedPendingDoc struct {
	hash  string
	items []store.EmbeddedChunk
}

type embedRun struct {
	s      *store.Store
	client llm.LLM
	model  string
	now    time.Time

	totalDocs int
	doneDocs  int

	embeddedChunks int
	committedDocs  int
	failedDocs     int

	batchTexts []string
	batchRefs  []embedItemRef

	pendingGroup []embedPendingDoc
	groupBytes   int
}

func (r *embedRun) flushBatch() error {
	if len(r.batchTexts) == 0 {
		return nil
	}
	results, err := r.client.EmbedBatch(r.batchTexts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nembed batch error: %v\n", err)
	}
	touched := make([]*embedDoc, 0)
	seen := make(map[*embedDoc]bool)
	for i, ref := range r.batchRefs {
		d := ref.doc
		if !seen[d] {
			seen[d] = true
			touched = append(touched, d)
		}
		var res *llm.EmbeddingResult
		if i < len(results) {
			res = results[i]
		}
		if res == nil {
			d.failed = true
		} else if d.results[ref.seq] == nil {
			d.results[ref.seq] = res
		}
		d.unresolved--
	}
	r.batchTexts = r.batchTexts[:0]
	r.batchRefs = r.batchRefs[:0]
	for _, d := range touched {
		if err := r.completeIfReady(d); err != nil {
			return err
		}
	}
	return nil
}

func (r *embedRun) completeIfReady(d *embedDoc) error {
	if d.completed || !d.appended || d.unresolved > 0 {
		return nil
	}
	d.completed = true
	r.doneDocs++
	if d.failed {
		r.failedDocs++
	} else {
		items := make([]store.EmbeddedChunk, len(d.positions))
		bytes := 0
		for i, pos := range d.positions {
			res := d.results[i]
			if res == nil {
				d.failed = true
				break
			}
			items[i] = store.EmbeddedChunk{Pos: pos, Vec: res.Embedding}
			bytes += len(res.Embedding) * 4
		}
		if d.failed {
			r.failedDocs++
		} else {
			r.pendingGroup = append(r.pendingGroup, embedPendingDoc{hash: d.work.Hash, items: items})
			r.groupBytes += bytes
			if len(r.pendingGroup) >= embedGroupMaxDocs || r.groupBytes >= embedGroupMaxBytes {
				if err := r.flushGroup(); err != nil {
					return err
				}
			}
		}
	}
	fmt.Fprintf(os.Stderr, "\rEmbedded %d/%d documents (%d chunks)...", r.doneDocs, r.totalDocs, r.embeddedChunks)
	return nil
}

func (r *embedRun) flushGroup() error {
	if len(r.pendingGroup) == 0 {
		return nil
	}
	w, err := r.s.BeginWriter()
	if err != nil {
		return err
	}
	defer w.Rollback()
	for _, pd := range r.pendingGroup {
		if err := w.ReplaceEmbeddings(pd.hash, pd.items, r.model, r.now); err != nil {
			return err
		}
	}
	if err := w.Commit(); err != nil {
		return err
	}
	for _, pd := range r.pendingGroup {
		r.embeddedChunks += len(pd.items)
		r.committedDocs++
	}
	r.pendingGroup = r.pendingGroup[:0]
	r.groupBytes = 0
	return nil
}

func (r *embedRun) processDoc(work store.EmbeddingWork, body string) error {
	title := docTitleFor(body, work.Path)
	chunks := store.ChunkDocument(body, store.ChunkSizeChars, store.ChunkOverlapChars)
	d := &embedDoc{
		work:       work,
		positions:  make([]int, len(chunks)),
		results:    make([]*llm.EmbeddingResult, len(chunks)),
		unresolved: len(chunks),
	}
	for seq, ch := range chunks {
		d.positions[seq] = ch.Pos
		r.batchTexts = append(r.batchTexts, formatDocForEmbedding(ch.Text, title))
		r.batchRefs = append(r.batchRefs, embedItemRef{doc: d, seq: seq})
		if len(r.batchTexts) >= embedTextBatchSize {
			if err := r.flushBatch(); err != nil {
				return err
			}
		}
	}
	d.appended = true
	return r.completeIfReady(d)
}

func embedIndex(name string, force bool, modelOverride string) error {
	cfg, err := config.LoadConfigFor(name)
	if err != nil {
		return err
	}
	model := strings.TrimSpace(modelOverride)
	source := "--model"
	if model == "" {
		model = config.EmbedModel(cfg)
		source = config.EmbedModelSource(cfg)
	}
	if model == "" {
		return fmt.Errorf("no embed model configured (set QMD_EMBED_MODEL, pass --model, or set embed_model in the index config)")
	}

	config.CurrentIndexName = name
	dbPath, err := config.DBPathFor(name)
	if err != nil {
		return err
	}
	s, err := store.NewStore(dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		return err
	}

	// The model is recorded once the run has something to show for it, so a
	// failed run cannot pin the index to a model that never produced a vector.
	recordModel := func() error {
		if strings.TrimSpace(cfg.EmbedModel) == model {
			return nil
		}
		changed, err := config.SetEmbedModel(name, model)
		if err != nil {
			return err
		}
		if changed {
			fmt.Printf("Index %q: recording embed_model: %s\n", name, model)
		}
		return nil
	}

	pending, err := s.PendingEmbeddingCount()
	if err != nil {
		return err
	}
	stored, err := s.EmbeddingModels()
	if err != nil {
		return err
	}

	var client llm.LLM
	if force {
		// A forced run destroys what is there, so ask the backend for one vector
		// before clearing: a typo'd model or a dead service leaves the index
		// intact. With nothing indexed and no vectors, there is nothing to
		// protect or clear.
		if pending == 0 && len(stored) == 0 {
			fmt.Printf("Index %q: nothing to embed\n", name)
			return recordModel()
		}
		c := llm.NewEmbedClient(model)
		if _, err := c.Embed("qmd embed probe"); err != nil {
			return fmt.Errorf("backend did not answer, so the existing vectors were kept: %w", err)
		}
		client = c
		fmt.Printf("Index %q: clearing all vectors\n", name)
		if err := s.ClearAllEmbeddings(); err != nil {
			return err
		}
		if err := checkpointTruncateTolerant(s); err != nil {
			return err
		}
		// Page from the empty hash after clearing; never reuse a pre-clear list.
		pending, err = s.PendingEmbeddingCount()
		if err != nil {
			return err
		}
		if pending == 0 {
			fmt.Printf("Index %q: nothing to embed\n", name)
			return recordModel()
		}
	} else {
		for _, m := range stored {
			if m != model {
				return fmt.Errorf("holds embeddings from model %q while %s gives %q; run qmd embed --force to rebuild", m, source, model)
			}
		}
		if pending == 0 {
			fmt.Printf("Index %q: nothing to embed\n", name)
			return recordModel()
		}
		client = llm.NewEmbedClient(model)
	}
	backend := os.Getenv("OLLAMA_HOST")
	if backend == "" {
		backend = "http://localhost:11434/v1 (default)"
	}
	fmt.Printf("Index %q: embedding %d documents, model: %s, backend: %s\n",
		name, pending, model, backend)

	r := &embedRun{
		s:         s,
		client:    client,
		model:     model,
		now:       time.Now(),
		totalDocs: pending,
	}
	afterHash := ""
	for {
		page, err := s.EmbeddingWorkPage(afterHash, embedWorkPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}
		afterHash = page[len(page)-1].Hash
		for _, work := range page {
			body, err := s.ContentByHash(work.Hash)
			if err != nil {
				fmt.Fprintf(os.Stderr, "\nError reading content for %s: %v\n", work.Path, err)
				r.doneDocs++
				r.failedDocs++
				continue
			}
			if err := r.processDoc(work, body); err != nil {
				return err
			}
		}
		if err := r.flushBatch(); err != nil {
			return err
		}
		if err := r.flushGroup(); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr)
	fmt.Printf("Done. Embedded %d chunks from %d documents in %.1fs\n",
		r.embeddedChunks, r.committedDocs, time.Since(r.now).Seconds())
	// Once any vector commits, record the model so the next non-force run can
	// retry pending documents instead of refusing the model change.
	if r.committedDocs > 0 || r.embeddedChunks > 0 {
		if err := recordModel(); err != nil {
			return err
		}
	}
	if r.failedDocs > 0 {
		return fmt.Errorf("%d document(s) failed to embed", r.failedDocs)
	}
	return nil
}

func init() {
	embedCmd.Flags().BoolP("force", "f", false, "Clear this index's vectors and rebuild them with the configured model")
	embedCmd.Flags().String("model", "", "Embedding model for this run; recorded in <index>.yml and overrides embed_model and $QMD_EMBED_MODEL")
	rootCmd.AddCommand(embedCmd)
}
