#!/usr/bin/env bash
# Build stripped qmd with the FTS5 tag and install the binary.
# DEST overrides the target file (or directory); it defaults to this box's bin.
set -euo pipefail

cd "$(dirname "$0")"

DEST=${DEST:-/mnt/pool/tools/bin/qmd}
if [ -d "$DEST" ]; then
	DEST="$DEST/qmd"
fi

go build -tags fts5 -ldflags "-s -w" -o ./qmd ./cmd/qmd
install -m 775 ./qmd "$DEST"

echo "installed $DEST"
"$DEST" --version
