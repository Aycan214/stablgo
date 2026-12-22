package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/reporter"
	"github.com/Aycan214/stablgo/internal/stats"
)

// dbURLVariable holds the database URL, so that a password never has to be
// typed on a command line.
const dbURLVariable = "STABLGO_DB_URL"

// tableSizes collects what is known about the tables: numbers from a file or a
// database, and sizes from the config, which win. It returns nil if there is
// nothing.
func tableSizes(ctx context.Context, file, url string, cfg *fileConfig) (*stats.Stats, error) {
	var s *stats.Stats
	var err error
	if url == "" && file == "" {
		url = os.Getenv(dbURLVariable)
	}
	switch {
	case file != "" && url != "":
		return nil, errors.New("--stats-file and --db-url can't be used together")
	case file != "":
		if s, err = stats.Load(file); err != nil {
			return nil, fmt.Errorf("--stats-file: %w", err)
		}
	case url != "":
		if s, _, err = stats.Fetch(ctx, url, 0); err != nil {
			return nil, err
		}
	}
	return withHints(s, cfg), nil
}

// withHints adds the sizes that the config names.
func withHints(s *stats.Stats, cfg *fileConfig) *stats.Stats {
	if cfg == nil || len(cfg.tables) == 0 {
		return s
	}
	if s == nil {
		s = &stats.Stats{Source: cfg.path}
	}
	for name, size := range cfg.tables {
		s.Hint(name, size)
	}
	return s
}

// savedSizes is tableSizes without a database.
func savedSizes(file string, cfg *fileConfig) (*stats.Stats, error) {
	if file == "" {
		return withHints(nil, cfg), nil
	}
	s, err := stats.Load(file)
	if err != nil {
		return nil, fmt.Errorf("stats-file: %w", err)
	}
	return withHints(s, cfg), nil
}

// runStats saves the table sizes of a database, or prints the query for people
// who can't or don't want to give stablgo a connection.
func runStats(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("stablgo stats", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	url := fs.String("db-url", "", "postgres://user@host/database; better set "+dbURLVariable+", which stays out of the shell history")
	out := fs.String("o", "-", "File to write, or '-' for stdout")
	sample := fs.Duration("sample", 0, "Measure the traffic for this long, e.g. 60s, instead of taking the average since the statistics were reset")
	sql := fs.Bool("sql", false, "Print the read-only query instead of running it")
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		fmt.Print(`Saves how big and busy the tables are, for stablgo --stats-file.
It reads planner statistics, never the rows of a table.

  stablgo stats --db-url postgres://user@host/shop -o stablgo-stats.json
  stablgo stats --sql | psql -At shop > stablgo-stats.json

Flags:
`)
		fs.SetOutput(os.Stdout)
		fs.PrintDefaults()
		return exitOK
	case err != nil:
		return fail("%v (see stablgo stats -h)", err)
	case fs.NArg() > 0:
		return fail("unexpected argument %q (see stablgo stats -h)", fs.Arg(0))
	case *sample < 0 || *sample > time.Hour:
		return fail("--sample must be between 0 and 1h")
	}
	if *sql {
		fmt.Println(stats.Query + ";")
		return exitOK
	}
	if strings.TrimSpace(*url) == "" {
		*url = os.Getenv(dbURLVariable)
	}
	if *url == "" {
		return fail("give the database with --db-url or %s, or print the query with --sql", dbURLVariable)
	}
	if *sample > 0 {
		fmt.Fprintf(os.Stderr, "Measuring the traffic for %s…\n", *sample)
	}
	s, data, err := stats.Fetch(ctx, *url, *sample)
	if err != nil {
		return fail("%v", err)
	}
	if *out == "-" {
		_, err = os.Stdout.Write(data)
	} else if err = reporter.WriteFile(*out, data); err == nil {
		fmt.Printf("%d table(s) of %s written to %s\n", len(s.Tables), s.Source, *out)
	}
	if err != nil {
		return fail("%v", err)
	}
	if s.LooksLikeDevelopment() {
		fmt.Fprintln(os.Stderr, "Warning: not a single table has 10,000 rows. Use the production database, or a replica of it.")
	}
	return exitOK
}
