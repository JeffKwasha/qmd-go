# Agent notes

QMD is implemented in Go. Use the Go CLI; do not modify SQLite index files directly.

## Working in this checkout

This repository is shared with an agent account in group `claude`. The tree and
`.git` must stay group-writable, with a default ACL so new files stay editable
by the owner:

```sh
chmod -R g+rwX . && setfacl -R -d -m g::rwx .
```

If a write fails, stop and ask for that command. Do not clone the repository
elsewhere, work under `/tmp`, or report a commit that is not in this
repository's history. Keep agent work in a registered worktree:

```sh
git worktree add .worktrees/<name> -b <branch>
git worktree remove .worktrees/<name>
```

## Do not run automatically

- Never run `qmd collection add`, `qmd embed`, or `qmd update` automatically.
- Never modify the SQLite database directly.
- Write out example commands for the user to run manually.

## Development

```sh
make build                        # stripped qmd binary (FTS5)
make build-unstripped             # keeps debug/profiler symbols
go test -tags fts5 ./...
go build -tags fts5 ./...
```

## Indexes

- Each index is `<index>.yml` plus a SQLite file: `db_path` from the yml, else
  `QMD_DB_DIR/<name>.sqlite`, `INDEX_PATH`, or `~/.cache/qmd/<name>.sqlite`.
- The yml also records `embed_model`; `QMD_EMBED_MODEL` only seeds a new index.
- Reads merge every index when no `--index` is given; `get`/`multi-get` resolve
  the index from the path.
