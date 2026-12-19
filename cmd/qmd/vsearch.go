package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func formatQueryForEmbedding(query string) string {
	return "task: search result | query: " + query
}

var vsearchCmd = &cobra.Command{
	Use:   "vsearch [query]",
	Short: "Vector similarity search",
	Long:  "Search using vector embeddings. Run 'qmd embed' first. Uses Ollama or OpenAI-compatible API.",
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

		if !anyHasVectors(sources) {
			fmt.Fprintln(os.Stderr, "Vector index not found. Run 'qmd embed' first.")
			os.Exit(1)
		}

		hits, err := runVectors(sources, query, flags.limit, flags.minScore, flags.collection)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if !writeSearchHits(hits, flags.limit, flags, len(sources) > 1) {
			fmt.Println("No results found.")
		}
	},
}

func init() {
	addSearchFlags(vsearchCmd, 0.3)
	rootCmd.AddCommand(vsearchCmd)
}
