package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.jacobcolvin.com/dotfiles/tools/claude-audit/store"
)

// errArguments reports arguments that are not flags.
var errArguments = errors.New("unexpected arguments")

func main() {
	err := run(context.Background(), os.Args[1:], os.Stdout)

	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintf(os.Stderr, "claude-audit: %v\n", err)
		os.Exit(1)
	}
}

// run loads the transcripts that args select and prints a summary of
// the run to stdout.
func run(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("claude-audit", flag.ContinueOnError)
	projects := fs.String("projects", "", "directory of the transcripts (default ~/.claude/projects)")
	db := fs.String("db", "", "path of the database (default $XDG_STATE_HOME/claude-audit/audit.db)")

	err := fs.Parse(args)
	if err != nil {
		return fmt.Errorf("parsing flags: %w", err)
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("%w: %q", errArguments, fs.Args())
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("locating the home directory: %w", err)
	}

	if *projects == "" {
		*projects = filepath.Join(home, ".claude", "projects")
	}

	if *db == "" {
		*db = defaultDB(home)
	}

	st, err := store.Open(ctx, *db)
	if err != nil {
		return fmt.Errorf("opening %s: %w", *db, err)
	}

	got, err := load(ctx, st, *projects)

	err = errors.Join(err, st.Close())
	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(
		stdout,
		"Loaded %d new lines of %d transcripts into %s.\nSkipped %d lines that are not valid transcript JSON.\n",
		got.lines-got.skipped, got.files, *db, got.skipped,
	)
	if err != nil {
		return fmt.Errorf("writing the summary: %w", err)
	}

	return nil
}

// defaultDB returns the path of the database under the XDG state
// directory.
func defaultDB(home string) string {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(home, ".local", "state")
	}

	return filepath.Join(state, "claude-audit", "audit.db")
}
