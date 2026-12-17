# QMD Makefile
# Build (stripped, default): make build
# Unstripped build for debugging/profiling: make build-unstripped
# Install: make install [PREFIX=~/.local]

GO ?= go
PREFIX ?= ~/.local
LDFLAGS ?= -s -w

.PHONY: build build-unstripped install clean

build:
	$(GO) build -tags fts5 -ldflags "$(LDFLAGS)" -o qmd ./cmd/qmd

build-unstripped:
	$(GO) build -tags fts5 -o qmd ./cmd/qmd

install: build
	@mkdir -p $(PREFIX)/bin
	@cp -f qmd $(PREFIX)/bin/qmd
	@echo "installed $(PREFIX)/bin/qmd"

clean:
	rm -f qmd
