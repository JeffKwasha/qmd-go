package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func runRootCapture(t *testing.T, args ...string) string {
	t.Helper()
	oldStdout := os.Stdout
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = f
	defer func() { os.Stdout = oldStdout }()
	var errBuf bytes.Buffer
	rootCmd.SetOut(&errBuf)
	rootCmd.SetErr(&errBuf)
	rootCmd.SetArgs(args)
	defer func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
	}()
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("qmd %v: %v", args, err)
	}
	os.Stdout = oldStdout
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data) + errBuf.String()
}

func resetLimitFlags(t *testing.T) {
	t.Helper()
	for _, name := range []string{"search", "vsearch", "query"} {
		c, _, err := rootCmd.Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		if fl := c.Flags().Lookup("n"); fl != nil {
			if err := fl.Value.Set(fl.DefValue); err != nil {
				t.Fatal(err)
			}
			fl.Changed = false
		}
	}
}

func TestCLITreatsNonPositiveLimitAsEmpty(t *testing.T) {
	defer resetLimitFlags(t)
	for _, cmd := range []string{"search", "vsearch", "query"} {
		for _, n := range []string{"-1", "0"} {
			out := runRootCapture(t, cmd, "-n", n, "anything")
			if !strings.Contains(out, "No results found.") {
				t.Errorf("%s -n %s output = %q, want No results found.", cmd, n, out)
			}
		}
	}
}
