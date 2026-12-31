package indexer

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ba0f3/qmd-go/internal/store"
	"github.com/bmatcuk/doublestar/v4"
)

// Group boundaries: writes commit every 256 changed files or ~8MiB of changed
// content, whichever comes first. A single oversized file may exceed the byte
// cap. Read/hash work happens outside the transaction; the write lock is held
// only while applying a group.
const (
	indexGroupMaxFiles = 256
	indexGroupMaxBytes = 8 << 20
)

type indexOpKind int

const (
	opInsert indexOpKind = iota
	opUpdate
)

type indexOp struct {
	kind     indexOpKind
	path     string
	title    string
	hash     string
	content  string
	docID    int64
	fileTime time.Time
}

func groupFull(ops, changedBytes int) bool {
	return ops >= indexGroupMaxFiles || changedBytes >= indexGroupMaxBytes
}

func applyIndexOp(w *store.Writer, collectionName string, op indexOp, now time.Time) error {
	if err := w.InsertContent(op.hash, op.content, now); err != nil {
		return fmt.Errorf("inserting content for %s: %w", op.path, err)
	}
	switch op.kind {
	case opUpdate:
		if err := w.UpdateDocument(op.docID, op.title, op.hash, now); err != nil {
			return fmt.Errorf("updating document %s: %w", op.path, err)
		}
	case opInsert:
		if err := w.InsertDocument(collectionName, op.path, op.title, op.hash, op.fileTime, now); err != nil {
			return fmt.Errorf("inserting document %s: %w", op.path, err)
		}
	}
	return nil
}

func flushIndexOps(s *store.Store, collectionName string, ops []indexOp, now time.Time) error {
	if len(ops) == 0 {
		return nil
	}
	w, err := s.BeginWriter()
	if err != nil {
		return err
	}
	defer w.Rollback()
	for _, op := range ops {
		if err := applyIndexOp(w, collectionName, op, now); err != nil {
			return err
		}
	}
	return w.Commit()
}

func flushDeactivations(s *store.Store, collectionName string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	w, err := s.BeginWriter()
	if err != nil {
		return err
	}
	defer w.Rollback()
	for _, p := range paths {
		if err := w.DeactivateDocument(collectionName, p); err != nil {
			return fmt.Errorf("deactivating %s: %w", p, err)
		}
	}
	return w.Commit()
}

func IndexFiles(s *store.Store, collectionName, rootPath, pattern string) error {
	fsys := os.DirFS(rootPath)

	now := time.Now()

	// REQ-IDX-01 (docs/http-mcp.md): do not follow directory symlinks while
	// expanding the pattern; a symlink cycle would otherwise recurse forever.
	files, err := doublestar.Glob(fsys, pattern, doublestar.WithNoFollow())
	if err != nil {
		return err
	}

	indexedCount := 0
	updatedCount := 0
	seenPaths := make(map[string]bool, len(files))

	var ops []indexOp
	groupBytes := 0

	flush := func() error {
		if len(ops) == 0 {
			return nil
		}
		if err := flushIndexOps(s, collectionName, ops, now); err != nil {
			return err
		}
		for _, op := range ops {
			if op.kind == opInsert {
				indexedCount++
			} else {
				updatedCount++
			}
		}
		ops = ops[:0]
		groupBytes = 0
		return nil
	}

	for _, relPath := range files {
		fullPath := filepath.Join(rootPath, relPath)
		info, err := os.Stat(fullPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error stating file %s: %v\n", fullPath, err)
			continue
		}
		if info.IsDir() {
			continue
		}

		seenPaths[relPath] = true

		contentBytes, err := os.ReadFile(fullPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading file %s: %v\n", fullPath, err)
			continue
		}
		content := string(contentBytes)
		hash := store.HashContent(content)
		title := filepath.Base(relPath) // Simplified title extraction

		doc, err := s.FindActiveDocument(collectionName, relPath)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("finding %s: %w", relPath, err)
		}
		if err == nil {
			if doc.Hash == hash {
				continue
			}
			ops = append(ops, indexOp{
				kind:    opUpdate,
				path:    relPath,
				title:   title,
				hash:    hash,
				content: content,
				docID:   doc.ID,
			})
		} else {
			ops = append(ops, indexOp{
				kind:     opInsert,
				path:     relPath,
				title:    title,
				hash:     hash,
				content:  content,
				fileTime: info.ModTime(),
			})
		}
		groupBytes += len(content)
		if groupFull(len(ops), groupBytes) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}

	// Handle deletions in bounded groups.
	removedCount := 0
	activePaths, err := s.GetActiveDocumentPaths(collectionName)
	if err != nil {
		return fmt.Errorf("getting active documents: %w", err)
	}
	var pendingPaths []string
	flushDeletes := func() error {
		if len(pendingPaths) == 0 {
			return nil
		}
		if err := flushDeactivations(s, collectionName, pendingPaths); err != nil {
			return err
		}
		removedCount += len(pendingPaths)
		pendingPaths = pendingPaths[:0]
		return nil
	}
	for _, path := range activePaths {
		if seenPaths[path] {
			continue
		}
		pendingPaths = append(pendingPaths, path)
		if len(pendingPaths) >= indexGroupMaxFiles {
			if err := flushDeletes(); err != nil {
				return err
			}
		}
	}
	if err := flushDeletes(); err != nil {
		return err
	}

	// Cleanup orphans (migrated to bounded cleanup in M6).
	if _, err := s.CleanupOrphanedContentBatched(); err != nil {
		return fmt.Errorf("cleaning up orphans: %w", err)
	}

	fmt.Printf("Collection '%s': Indexed %d new, Updated %d, Removed %d.\n", collectionName, indexedCount, updatedCount, removedCount)
	return nil
}
