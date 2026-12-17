package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

var queryCmd = &cobra.Command{
	Use:   "query [query]",
	Short: "Hybrid search (BM25 + vector)",
	Long:  "Combines BM25 and vector search with RRF. Run 'qmd embed' for vector results. Optional external cross-encoder rerank via QMD_RERANK_MODEL.",
	Args:  cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		initRoot()
		query := strings.Join(args, " ")
		flags := parseSearchFlags(cmd)
		if flags.limit <= 0 {
			fmt.Println("No results found.")
			return
		}

		sources, err := resolveSources()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer closeSources(sources)

		hits, err := runHybrid(sources, query, hybridFetchLimit(flags.limit), flags.collection, flags.minScore)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Search failed: %v\n", err)
			os.Exit(1)
		}
		if !writeSearchHits(hits, flags.limit, flags, len(sources) > 1) {
			fmt.Println("No results found.")
			fmt.Fprintln(os.Stderr, "Tip: Run 'qmd collection add' and 'qmd update' to index documents; run 'qmd embed' for vector search.")
		}
	},
}

func parseVirtualPath(v string) (collection, path string) {
	if !strings.HasPrefix(v, "qmd://") {
		return "", ""
	}
	rest := strings.TrimPrefix(v, "qmd://")
	idx := strings.Index(rest, "/")
	if idx < 0 {
		return rest, ""
	}
	return rest[:idx], rest[idx+1:]
}

func init() {
	addSearchFlags(queryCmd, 0)
	rootCmd.AddCommand(queryCmd)
}
