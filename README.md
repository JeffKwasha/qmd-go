# QMD - Query Markup Documents

An on-device search engine for everything you need to remember. Index your markdown notes, meeting transcripts, documentation, and knowledge bases. Search with keywords or natural language. Ideal for your agentic flows.

QMD combines BM25 full-text search and vector semantic search, merged with reciprocal rank fusion. Files and the SQLite index stay local; embeddings come from an OpenAI-compatible API (local Ollama, or a remote endpoint you configure).

**This project is a fork of [tobi/qmd](https://github.com/tobi/qmd)** (Go port).

## Quick Start

```sh
# Build/install from source (requires Go 1.25+ and a C compiler for CGO)
git clone https://github.com/JeffKwasha/qmd-go && cd qmd-go
make install          # installs ~/.local/bin/qmd; or: make install PREFIX=/usr/local

# Create collections for your notes, docs, and meeting transcripts
qmd collection add ~/notes --name notes
qmd collection add ~/Documents/meetings --name meetings
qmd collection add ~/work/docs --name docs

# Add context to help with search results
qmd context add qmd://notes "Personal notes and ideas"
qmd context add qmd://meetings "Meeting transcripts and notes"
qmd context add qmd://docs "Work documentation"

# Generate embeddings for semantic search
qmd embed

# Search across everything
qmd search "project timeline"           # Fast keyword search
qmd vsearch "how to deploy"             # Semantic search
qmd query "quarterly planning process"  # Hybrid + optional external rerank (QMD_RERANK_MODEL)

# Get a specific document
qmd get "meetings/2024-01-15.md"

# Get a document by docid (shown in search results)
qmd get "#abc123"

# Get multiple documents by glob pattern
qmd multi-get "journals/2025-05*.md"

# Search within a specific collection
qmd search "API" -c notes

# Export all matches for an agent
qmd search "API" --all --files --min-score 0.3
```

### Using with AI Agents

QMD's `--json` and `--files` output formats are designed for agentic workflows:

```sh
# Get structured results for an LLM
qmd search "authentication" --json -n 10

# List all relevant files above a threshold
qmd query "error handling" --all --files --min-score 0.4

# Retrieve full document content
qmd get "docs/api-reference.md" --full
```

### MCP Server

QMD exposes an MCP (Model Context Protocol) server for integration with Claude, Cursor, and other AI tools.

**Tools exposed:**
- `search` – Fast BM25 keyword search (supports collection filter)
- `vsearch` – Semantic vector search (supports collection filter); `-n N` returns up to N documents, ranked by each document's best chunk
- `query` – Hybrid search (BM25 + vector, RRF)
- `get` – Retrieve document by path or docid
- `multi_get` – Retrieve multiple documents by glob or list
- `status` – Index health and collection info

**Resources:** Documents are readable via `qmd://` URIs (e.g. `qmd://collection/path/to/file.md`).

**Shared HTTP server (one process, many clients)**

`qmd mcp` defaults to stdio — one child process per client. With `--http` it serves
several named indexes over MCP streamable HTTP, so a single process can back every
agent on the machine:

```bash
qmd mcp --http --addr 127.0.0.1:8422     # config: <configdir>/CONFIG.yml
```

`CONFIG.yml` maps URL paths to named indexes and gates access with bearer keys:

```yaml
servers:
  /mcp: index              # conventional endpoint (same index as /mcp/shared)
  /mcp/shared: index       # project notes, docs
  /mcp/personal: personal  # private index

auth:
  public: [/mcp, /mcp/shared]   # reachable without a key
  groups:                       # paths only
    personal:
      allow: [/mcp/personal, /mcp]
  keys:                         # one record per key, one group each
    - hash: "sha256:<hex>"
      group: personal
      label: laptop
      expires: 2027-02-10T00:00:00Z   # optional; absent means never
```

Issue keys with the CLI rather than by hand. Only the hash is written:

```bash
qmd server key add personal --label laptop --allow /mcp/personal
qmd server key list
qmd server key remove sha256:ab12cd34
qmd server check            # dead or unreachable mounts, dead allow rules,
                            # expiring or expired keys; nonzero on problems
```

A request searches every index behind the mounts the caller may reach: the
`public:` paths, plus the paths the key's group allows. A mount may name `all`
instead of an index, which is a catchall: it answers from whatever that caller is
granted, while a mount naming an index answers from that index only.

Public paths need no key. The same hash in two records is a startup error, not a
rule about which group wins. An unknown path returns 404; a missing, unknown or
expired key returns 401 (`WWW-Authenticate: Bearer`, with `key expired` when that
is why); a credential accepted for the mount that reaches no index returns 403.
Keys are logged only as `sha256:<8>`, `GET /healthz` reports liveness, and keys
and `public:` entries reload without a restart; adding a mount still needs one. Older configs that stored keys under `auth.groups.*` must move them to
`auth.keys` by hand; see [docs/http-mcp.md](docs/http-mcp.md).
Point any streamable-HTTP MCP client at
`http://127.0.0.1:8422/mcp`; add `Authorization: Bearer <token>` for private indexes.

Full guide: [docs/http-mcp.md](docs/http-mcp.md), which also covers adding an index
and the filesystem exposure of the SQLite files themselves.

**Claude Desktop** (`~/Library/Application Support/Claude/claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "qmd": {
      "command": "qmd",
      "args": ["mcp"]
    }
  }
}
```

**Claude Code** — Install the plugin (recommended):

```bash
claude marketplace add ba0f3/qmd-go
claude plugin add qmd@qmd-go
```

Or configure MCP manually in `~/.claude/settings.json`:

```json
{
  "mcpServers": {
    "qmd": {
      "command": "qmd",
      "args": ["mcp"]
    }
  }
}
```

## Architecture

- **SQLite FTS5** – Full-text search (BM25)
- **Embeddings** – Stored in SQLite; generated via an OpenAI-compatible embedding API (including Ollama)
- **Hybrid search** – `query` combines BM25 and vector results using Reciprocal Rank Fusion (RRF)
- **Chunking** – ~800-token equivalent (3200-byte default budget, 15% overlap), byte-budget chunks aligned to rune boundaries in Go
- **Index** – `db_path` in `<index>.yml`, else `QMD_DB_DIR/<name>.sqlite`, else `INDEX_PATH`, else `~/.cache/qmd/<name>.sqlite`. A relative `db_path` is refused; it would be one database per working directory

```
Query ──┬──► BM25 (FTS5) ──► Ranked list
        │
        └──► Embed query ──► Vector similarity ──► Ranked list
                                    │
                                    ▼
                            RRF fusion ──► Final results
```

## Requirements

- **Go** 1.25 or later (matches `go.mod`; CI uses the same)
- **C compiler and CGO enabled** for builds: SQLite FTS5 comes from `github.com/mattn/go-sqlite3` (enable with build tag `fts5`). Cross-compiling needs a C toolchain for the target platform.
- **Embeddings**: an OpenAI-compatible embedding endpoint (local [Ollama](https://ollama.ai) or a remote endpoint via `OLLAMA_HOST` + optional `OPENAI_API_KEY`); qmd does not load local models.

### Build tags

| Tag   | Purpose |
|-------|---------|
| `fts5` | **Use for normal builds.** Enables SQLite FTS5 full-text search. Without it, `qmd search` and related features will not work. |

**Examples:** `make build` (outputs `qmd`) or `go build -tags fts5 -o qmd ./cmd/qmd`.

## Installation

**From source (recommended)**

```sh
git clone https://github.com/JeffKwasha/qmd-go
cd qmd-go
make build
make install
# Makefile default PREFIX is ~/.local, so this installs ~/.local/bin/qmd
# Add ~/.local/bin to PATH if it is not already there.
```

Install to another prefix (e.g. system-wide or another directory):

```sh
make install PREFIX=/usr/local       # /usr/local/bin/qmd
# or run ./install.sh, which builds with FTS5 and installs to DEST.
# On this checkout ./install.sh defaults to /mnt/pool/tools/bin/qmd; override:
DEST="$HOME/.local/bin/qmd" ./install.sh
```

The installed command name is **`qmd`**, even though the project/repo is **`qmd-go`**.
If you need both this fork and upstream `qmd` installed, rename or symlink the binary
(no runtime dependency on its filename); `QMD_*` environment variables and config paths
keep the `qmd` naming.

**Using Go install**

```sh
# From a checkout (installs as $GOBIN/qmd or $HOME/go/bin/qmd):
go install -tags fts5 ./cmd/qmd
```

Remote `go install` follows the module path in `go.mod`:
`go install -tags fts5 github.com/ba0f3/qmd-go/cmd/qmd@latest` (the module path has not
been renamed to the fork yet; a local checkout build is recommended).

### Development

```sh
git clone https://github.com/JeffKwasha/qmd-go
cd qmd-go
make build
./qmd --help
./qmd status
go test -tags fts5 ./...

# Build and install in one step (DEST overrides the target file or directory)
./install.sh

# Default build is stripped (~15 MB); optional unstripped build (~22 MB):
make build-unstripped
```

`make build` passes `-ldflags "-s -w"`, which strips the symbol table and DWARF debug
info. Use `make build-unstripped` when you need debugger/profiler symbols. Removing local
GGUF support did not shrink the binary because that backend was compiled only with
`-tags gguf` and was never part of the default build; the remaining size is Go runtime +
embedded SQLite/CGO.

Future work is tracked in [ROADMAP.md](ROADMAP.md).

### Quick sanity check

```sh
go test -tags fts5 ./...
./qmd collection add . --name test
./qmd update
./qmd embed    # requires an OpenAI-compatible embedding endpoint (e.g. Ollama)
./qmd vsearch "some query"
```

## Benchmarks

Measured, reproducible numbers and honest caveats are documented in
[`docs/benchmarks.md`](docs/benchmarks.md). Highlights:

- **Hermetic memory eval** (`go test -tags fts5 -run MemoryEval -v ./cmd/qmd/`):
  9/9 rank 1, 0 budget violations, median 0.23 ms / p95 0.35 ms — a tiny FTS-only
  smoke/regression test, not a quality claim.
- **Streaming vector search** synthetic benchmarks (`BenchmarkSearchVectorsBrute`):
  dense 10x runs at 1k/10k/100k docs take 2.26 ms / 23.0 ms / 447 ms per query with
  ~0 retained heap (allocation churn still scales with scanned rows). Single-machine
  timings only.
- **LongMemEval retrieval** methodology is in [`docs/benchmarking.md`](docs/benchmarking.md);
  historical result logs moved to the local gitignored `history/` folder. It measures
  retrieval proxies (Recall@k/NDCG), not QA accuracy.
- **Index size and memory use** are corpus-dependent; rough formulas and how to measure
  them locally are in [`docs/benchmarks.md`](docs/benchmarks.md).

## Usage

### Collection Management

```sh
# Create a collection from current directory
qmd collection add . --name myproject

# Create a collection with explicit path and custom glob mask
qmd collection add ~/Documents/notes --name notes --mask "**/*.md"

# List all collections
qmd collection list

# Remove a collection
qmd collection remove myproject

# Rename a collection
qmd collection rename myproject my-project

# List files in a collection
qmd ls notes
qmd ls notes/subfolder
```

### Generate Vector Embeddings

```sh
# Embed all indexed documents (Ollama or OpenAI-compatible API)
qmd embed

# Force re-embed everything
qmd embed -f
```

If you upgrade from a release before rune-aligned chunk boundaries, run
`qmd embed --force` once for exact chunk-boundary vectors (optional; stale
vectors remain approximately usable).

Each index records its own model as `embed_model` in `<index>.yml`. Resolution is
`--model` on `qmd embed`, then the file, then `QMD_EMBED_MODEL`, then the build
default, so the environment only seeds a new index. `qmd embed --force --model
<spec>` is how a model changes; stored vectors from another model are refused, for
reads as well as writes. `qmd embed --force` probes the embedding endpoint before
clearing anything, so a dead endpoint leaves existing vectors intact; a run with
failed documents exits non-zero and retries the pending documents next time.

### Context Management

Context adds descriptive metadata to collections and paths, helping search understand your content.

```sh
# Add context to a collection (using qmd:// virtual paths)
qmd context add qmd://notes "Personal notes and ideas"
qmd context add qmd://docs/api "API documentation"

# Add context from within a collection directory
cd ~/notes && qmd context add "Personal notes and ideas"

# Add global context (applies to all collections)
qmd context add / "Knowledge base for my projects"

# List all contexts
qmd context list

# Remove context
qmd context rm qmd://notes/old
```

### Search Commands

| Command   | Description                                      |
|----------|--------------------------------------------------|
| `search` | BM25 full-text search only                       |
| `vsearch` | Vector semantic search only                    |
| `query`  | Hybrid: BM25 + vector, RRF (optional external rerank via `QMD_RERANK_MODEL`) |

```sh
# Full-text search (fast, keyword-based)
qmd search "authentication flow"

# Vector search (semantic similarity)
qmd vsearch "how to login"

# Hybrid search (best quality without external reranker)
qmd query "user authentication"
```

### Options

```sh
# Search options
-n <num>           # Number of results (default: 5, or 20 for --files/--json)
-c, --collection   # Restrict search to a specific collection
--all              # Return all matches (use with --min-score to filter)
--min-score <num>  # Minimum score threshold (default: 0)
--full             # Show full document content
--line-numbers     # Add line numbers to output
--index <name>     # Use named index (default: index.yml; reads cover every index without it)

# Output formats (for search and multi-get)
--files            # Output: docid,score,filepath,context
--json             # JSON output with snippets
--csv              # CSV output
--md               # Markdown output
--xml              # XML output

# Get options
qmd get <file>[:line]  # Get document, optionally starting at line
-l <num>               # Maximum lines to return
--from <num>           # Start from line number

# Multi-get options
-l <num>           # Maximum lines per file
--max-bytes <num>  # Skip files larger than N bytes (default: 10KB)
```

### Index Maintenance

```sh
# Show index status and collections
qmd status

# Re-index all collections
qmd update

# Re-index with git pull first (for remote repos)
qmd update --pull

# Get document by filepath (with docid fallback)
qmd get notes/meeting.md

# Get document by docid (from search results)
qmd get "#abc123"

# Get document starting at line 50, max 100 lines
qmd get notes/meeting.md:50 -l 100

# Get multiple documents by glob pattern
qmd multi-get "journals/2025-05*.md"

# Get multiple documents by comma-separated list (supports docids)
qmd multi-get "doc1.md, doc2.md, #abc123"

# Limit multi-get to files under 20KB
qmd multi-get "docs/*.md" --max-bytes 20480

# Output multi-get as JSON for agent processing
qmd multi-get "docs/*.md" --json

# Remove orphaned data (no VACUUM unless --vacuum)
qmd cleanup

# Report read-only what cleanup would remove
qmd cleanup --dry-run

# Reclaim space with VACUUM (needs roughly 2x free space)
qmd cleanup --vacuum
```

## Data Storage

`db_path` in `<index>.yml` wins; otherwise `QMD_DB_DIR/<name>.sqlite`, `INDEX_PATH`,
or `~/.cache/qmd/<name>.sqlite`. `--index <name>` selects the index file, not a
path. The server and the CLI use the same resolution.

### Schema (overview)

- **documents** – Paths, titles, content hash, collection, active flag
- **content** – Full document text (keyed by hash)
- **documents_fts** – FTS5 full-text index
- **content_vectors** / **embedding_blobs** – Chunk embeddings for vector search
- Config (collections, context, `db_path`, `embed_model`, `snippet_centering`) – YAML in `<index>.yml` (or per `--index`)

## Embedding backend

Embeddings use an OpenAI-compatible API (including Ollama). Default model: `nomic-embed-text`.
Point `OLLAMA_HOST` at the API base URL (Ollama default `http://localhost:11434/v1`, or a
remote provider's `/v1` URL) and set `OPENAI_API_KEY` if that endpoint requires auth.

```sh
ollama pull nomic-embed-text
qmd embed
```

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `QMD_CONFIG_DIR` | `~/.config/qmd` | Directory holding `<index>.yml` and `CONFIG.yml` (CLI flag: `--config-dir`) |
| `QMD_DB_DIR` | (derived) | Directory for `<name>.sqlite` when the index file names no `db_path` |
| `QMD_SERVER_CONFIG` | `<configdir>/CONFIG.yml` | Server config path, when `--server-config` is not given |
| `XDG_CACHE_HOME` | `~/.cache` | Fallback cache directory for index SQLite files |
| `INDEX_PATH` | (derived) | Legacy override for a single index DB path |
| `OLLAMA_HOST` | `http://localhost:11434/v1` | Base URL for the embedding API |
| `QMD_EMBED_MODEL` | `nomic-embed-text` | Seed for a new index; `embed_model` in the index file wins |
| `OPENAI_API_KEY` | (empty) | API key for OpenAI-compatible endpoints that require auth |
| `QMD_RERANK_MODEL` | (none) | Optional cross-encoder model for `query`; uses the `OLLAMA_HOST` server's `/rerank` endpoint, fails open to RRF order |
| `QMD_RERANK_TOPN` | `20` | Top-N fused hits sent to the optional reranker |

## License

MIT
