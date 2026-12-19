package main

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

func addOutputFlags(cmd *cobra.Command, filesHelp string) {
	cmd.Flags().String("format", "cli", "Output: cli, json, csv, md, xml, files")
	cmd.Flags().Bool("json", false, "JSON output")
	cmd.Flags().Bool("csv", false, "CSV output")
	cmd.Flags().Bool("md", false, "Markdown output")
	cmd.Flags().Bool("xml", false, "XML output")
	cmd.Flags().Bool("files", false, filesHelp)
}

func addSearchFlags(cmd *cobra.Command, defaultMinScore float64) {
	cmd.Flags().IntP("n", "n", 5, "Number of results")
	cmd.Flags().StringP("collection", "c", "", "Restrict to collection")
	cmd.Flags().Float64("min-score", defaultMinScore, "Minimum score threshold")
	cmd.Flags().Bool("full", false, "Show full document content")
	cmd.Flags().Bool("line-numbers", false, "Add line numbers")
	addOutputFlags(cmd, "Output docid,score,filepath,context")
}

type searchCLIFlags struct {
	limit       int
	collection  string
	minScore    float64
	full        bool
	lineNumbers bool
	format      string
}

func parseSearchFlags(cmd *cobra.Command) searchCLIFlags {
	limit, _ := cmd.Flags().GetInt("n")
	collection, _ := cmd.Flags().GetString("collection")
	minScore, _ := cmd.Flags().GetFloat64("min-score")
	full, _ := cmd.Flags().GetBool("full")
	lineNumbers, _ := cmd.Flags().GetBool("line-numbers")
	return searchCLIFlags{
		limit:       limit,
		collection:  collection,
		minScore:    minScore,
		full:        full,
		lineNumbers: lineNumbers,
		format:      getFormatFlag(cmd),
	}
}

func getFormatFlag(cmd *cobra.Command) string {
	if ok, _ := cmd.Flags().GetBool("json"); ok {
		return "json"
	}
	if ok, _ := cmd.Flags().GetBool("csv"); ok {
		return "csv"
	}
	if ok, _ := cmd.Flags().GetBool("md"); ok {
		return "md"
	}
	if ok, _ := cmd.Flags().GetBool("xml"); ok {
		return "xml"
	}
	if ok, _ := cmd.Flags().GetBool("files"); ok {
		return "files"
	}
	s, _ := cmd.Flags().GetString("format")
	if s == "" {
		return "cli"
	}
	return s
}

// writeSearchHits truncates fused hits, renders them, and reports whether
// anything was printed.
func writeSearchHits(hits []fusedHit, limit int, f searchCLIFlags, federated bool) bool {
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	if len(hits) == 0 {
		return false
	}
	rows := make([]SearchOutputRow, 0, len(hits))
	for _, h := range hits {
		rows = append(rows, rowFromHit(h, f.full, federated))
	}
	WriteSearchOutput(rows, f.format, f.full, f.lineNumbers)
	return true
}

func hybridFetchLimit(limit int) int {
	n := limit * 4
	if n < 20 {
		n = 20
	}
	return n
}

func anyHasVectors(sources []indexSource) bool {
	for _, src := range sources {
		if src.hasVectors() {
			return true
		}
	}
	return false
}

func splitLineSuffix(input string, fromLine int) (string, int) {
	if fromLine == 0 {
		if idx := strings.LastIndex(input, ":"); idx >= 0 {
			if n, err := strconv.Atoi(input[idx+1:]); err == nil {
				return input[:idx], n
			}
		}
	}
	return input, fromLine
}

func multiGetDocs(sources []indexSource, pattern string, maxLines, maxBytes int) []docForMultiGet {
	if strings.Contains(pattern, ",") && !strings.Contains(pattern, "*") && !strings.Contains(pattern, "?") {
		return multiGetByList(sources, strings.Split(pattern, ","), maxLines, maxBytes)
	}
	narrowed, globPattern := indexPrefix(sources, pattern)
	var docs []docForMultiGet
	for _, src := range narrowed {
		docs = append(docs, multiGetByGlob(src, globPattern, maxLines, maxBytes)...)
	}
	return docs
}
