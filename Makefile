# QMD Makefile
# Build: make build
# Install: make install [PREFIX=~/.local]

GO ?= go
PREFIX ?= ~/.local

.PHONY: build install clean

build:
	$(GO) build -tags fts5 -o qmd ./cmd/qmd

install: build
	@mkdir -p $(PREFIX)/bin
	@cp -f qmd $(PREFIX)/bin/qmd
	@echo "installed $(PREFIX)/bin/qmd"

clean:
	rm -f qmd
