# Index model: content identity and paths

`REQ-IDX-01` (collection traversal: no directory symlink following) is defined in
[http-mcp.md](http-mcp.md#collection-traversal-req-idx-01).

## One searchable item per content (REQ-IDX-02)

Content is identified by its SHA-256 hash. `content`, `content_vectors`, and
`embedding_blobs` are already keyed by hash; `content_docs` is the searchable
anchor with one row (and one `documents_fts` row) per hash, while `documents`
holds one row per active or previously active path (`collection`, `path`, `title`,
`hash`, timestamps). Multiple paths may therefore list the same content.

- Search returns at most one hit per content hash in FTS, vector search, and
  reciprocal rank fusion within an index, so duplicate paths cannot skew BM25
  corpus statistics, consume top-K slots, or double-count RRF.
- Every active path remains addressable by `qmd get`, `qmd multi-get`, `qmd ls`,
  and MCP path lookups, including after a collection rename or path removal.
- BM25 filepath/title matching and result display use the canonical path of the
  content: the active path ordered by `(collection, path)`, or `''` when no
  active path exists. Non-canonical alias filenames are not BM25-matchable;
  body terms and collection filters apply to all active paths. Collection-scoped
  searches return a path from the requested collection.
- `qmd status` reports distinct content documents and active paths separately;
  per-collection counts are path counts.
- A short docid resolves deterministically by `(collection, path)` ordering.
- Existing indexes migrate automatically on open in a single transaction,
  preserving path rows and vectors without re-embedding.
