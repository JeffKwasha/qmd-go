package main

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestGetFormatFlag(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, "cli"},
		{"format", []string{"--format", "json"}, "json"},
		{"shortcut", []string{"--csv"}, "csv"},
		{"shortcut wins over format", []string{"--format=md", "--xml"}, "xml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{Use: "test"}
			addOutputFlags(cmd, "files")
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			if got := getFormatFlag(cmd); got != tc.want {
				t.Errorf("getFormatFlag(%v) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestSplitLineSuffix(t *testing.T) {
	for _, tc := range []struct {
		input    string
		fromLine int
		wantPath string
		wantLine int
	}{
		{"a.md:100", 0, "a.md", 100},
		{"a.md", 0, "a.md", 0},
		{"a.md:abc", 0, "a.md:abc", 0},
		{"a.md:100", 5, "a.md:100", 5},
		{"public:qmd://c/a.md:12", 0, "public:qmd://c/a.md", 12},
	} {
		path, line := splitLineSuffix(tc.input, tc.fromLine)
		if path != tc.wantPath || line != tc.wantLine {
			t.Errorf("splitLineSuffix(%q, %d) = %q, %d; want %q, %d",
				tc.input, tc.fromLine, path, line, tc.wantPath, tc.wantLine)
		}
	}
}

func TestHybridFetchLimit(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{
		{1, 20},
		{4, 20},
		{5, 20},
		{10, 40},
	} {
		if got := hybridFetchLimit(tc.limit); got != tc.want {
			t.Errorf("hybridFetchLimit(%d) = %d, want %d", tc.limit, got, tc.want)
		}
	}
}
