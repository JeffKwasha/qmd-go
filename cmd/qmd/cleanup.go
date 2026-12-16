package main

import (
	"fmt"
	"os"

	"github.com/ba0f3/qmd-go/internal/store"
	"github.com/spf13/cobra"
)

type cleanupOptions struct {
	dryRun bool
	vacuum bool
}

func printCleanupReport(dbPath string, rep store.CleanupReport) {
	fmt.Printf("Cleanup report for %s:\n", dbPath)
	fmt.Printf("  llm_cache rows: %d\n", rep.CacheRows)
	fmt.Printf("  orphaned content hashes: %d\n", rep.ContentOrphans)
	fmt.Printf("  orphaned vector rows: %d\n", rep.VectorOrphans)
	fmt.Printf("  orphaned vector blobs: %d\n", rep.BlobOrphans)
}

func cleanupDatabase(dbPath string, opts cleanupOptions) error {
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		fmt.Printf("Cleanup report for %s:\n  database does not exist (nothing to clean)\n", dbPath)
		return nil
	} else if err != nil {
		return err
	}
	if opts.dryRun {
		db, advisory, err := store.OpenCleanupReadOnly(dbPath)
		if err != nil {
			return err
		}
		defer db.Close()
		rep, err := store.QueryCleanupStats(db)
		if err != nil {
			return err
		}
		printCleanupReport(dbPath, rep)
		if advisory {
			fmt.Println("Note: -wal/-shm files exist; counts are advisory while a writer may be active (read-only open may create a runtime -shm file).")
		}
		return nil
	}
	s, err := store.NewStore(dbPath)
	if err != nil {
		return err
	}
	defer s.Close()
	rep, err := store.QueryCleanupStats(s.DB)
	if err != nil {
		return err
	}
	printCleanupReport(dbPath, rep)
	vectors, blobs, err := s.CleanupOrphanedVectorsAndBlobs()
	if err != nil {
		return err
	}
	content, err := s.CleanupOrphanedContentBatched()
	if err != nil {
		return err
	}
	dropped, err := s.DropLLMCache()
	if err != nil {
		return err
	}
	fmt.Printf("Removed %d orphaned content hash(es), %d orphaned vector row(s), %d orphaned vector blob(s).\n",
		content, vectors, blobs)
	if dropped {
		fmt.Println("Dropped legacy llm_cache table")
	}
	if opts.vacuum {
		fmt.Printf("VACUUM rebuilds %s in place and needs roughly 2x its current size free.\n", dbPath)
		if _, err := s.DB.Exec(`VACUUM`); err != nil {
			return fmt.Errorf("vacuum: %w", err)
		}
		fmt.Println("Database vacuumed")
	}
	return nil
}

var cleanupCmd = &cobra.Command{
	Use:           "cleanup",
	Short:         "Remove orphaned data (VACUUM only with --vacuum)",
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		initRoot()
		requireIndex()
		dbPath, err := getStorePath()
		if err != nil {
			return err
		}
		dryRun, _ := cmd.Flags().GetBool("dry-run")
		vacuum, _ := cmd.Flags().GetBool("vacuum")
		return cleanupDatabase(dbPath, cleanupOptions{dryRun: dryRun, vacuum: vacuum})
	},
}

func init() {
	cleanupCmd.Flags().Bool("dry-run", false, "Report counts read-only without deleting anything")
	cleanupCmd.Flags().Bool("vacuum", false, "Run VACUUM after cleanup (needs roughly 2x free space)")
	rootCmd.AddCommand(cleanupCmd)
}
