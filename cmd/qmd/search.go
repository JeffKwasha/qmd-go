package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

var searchCmd = &cobra.Command{
	Use:   "search [query]",
	Short: "Full-text search (BM25)",
	Args:  cobra.MinimumNArgs(1),
	Run: func(cmd *cobra.Command, args []string) {
		initRoot()
		query := strings.Join(args, " ")
		flags := parseSearchFlags(cmd)
		all, _ := cmd.Flags().GetBool("all")
		if all && flags.limit == 5 {
			flags.limit = 100000
		}
		if (flags.format == "json" || flags.format == "files") && flags.limit == 5 {
			flags.limit = 20
		}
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

		hits, err := runFTS(sources, query, flags.limit, flags.collection, flags.minScore)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Search failed: %v\n", err)
			os.Exit(1)
		}
		if !writeSearchHits(hits, flags.limit, flags, len(sources) > 1) {
			fmt.Println("No results found.")
		}
	},
}

func init() {
	addSearchFlags(searchCmd, 0)
	searchCmd.Flags().Bool("all", false, "Return all matches (use with --min-score)")
	rootCmd.AddCommand(searchCmd)
}
