package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/fixer"
	"github.com/Aycan214/stablgo/internal/gitctx"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/ignore"
	"github.com/Aycan214/stablgo/internal/reporter"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/theme"
)

// runFix shows, or writes, the safe version of the migrations that are not
// deployed yet. Migration tools refuse files that change after they ran, so it
// never touches one that exists on the base branch.
func runFix(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("stablgo fix", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	write := fs.Bool("write", false, "Save the changes; without it they are only shown")
	base := fs.String("base", "", "Fix the migrations that are new since this branch, tag or commit, e.g. origin/main")
	pgVersion := fs.String("pg-version", "", "PostgreSQL major version the migrations run on")
	lang := fs.String("lang", "", "Language: en (default) or tr")
	only := fs.String("only", "", "Comma-separated checks or rule IDs to fix")
	skip := fs.String("skip", "", "Comma-separated checks or rule IDs to leave alone")
	configPath := fs.String("config", "", "Config file (default: .stablgo.yml in the current directory, if present)")
	var paths []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Print("Rewrites new migrations so they don't block, or shows how.\n\n  stablgo fix db/migrations --base main          show the changes\n  stablgo fix db/migrations --base main --write  save them\n  stablgo fix db/migrations/0042_orders.sql      one file\n\nFlags:\n")
				fs.SetOutput(os.Stdout)
				fs.PrintDefaults()
				return exitOK
			}
			return fail("%v (see stablgo fix -h)", err)
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		paths, rest = append(paths, rest[0]), rest[1:]
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fail("%v", err)
	}
	setting := func(flagValue *string, key string) {
		if *flagValue == "" && cfg != nil {
			*flagValue = cfg.values[key]
		}
	}
	setting(base, "base")
	setting(pgVersion, "pg-version")
	setting(lang, "lang")
	if *lang != "" {
		if err := i18n.SetLang(*lang); err != nil {
			return fail("--lang: %v", err)
		}
	}
	target := "."
	switch {
	case len(paths) == 1:
		target = paths[0]
	case len(paths) > 1:
		return fail("expected one folder or migration, got: %s", strings.Join(paths, " "))
	case cfg != nil && cfg.values["migrations"] != "":
		target = cfg.values["migrations"]
	}
	opts := analyze.Options{Target: target, Only: splitCSV(*only), Skip: splitCSV(*skip), Ignore: ignore.Options{Now: time.Now()}}
	if *pgVersion != "" {
		v, err := analyze.ParsePostgres(*pgVersion)
		if err != nil {
			return fail("%v", err)
		}
		opts.Postgres = scanner.Postgres{TargetVersion: v, Source: "--pg-version"}
	}
	info, err := os.Stat(target)
	if err != nil {
		return fail("%v", err)
	}

	// A single file is checked together with the migrations around it.
	folder, editable := target, func(sources.File) bool { return false }
	if !info.IsDir() {
		folder = filepath.Dir(target)
		if filepath.Base(target) == "migration.sql" {
			folder = filepath.Dir(folder)
		}
	}
	set, err := sources.Load(folder)
	if err != nil {
		return fail("%v", err)
	}
	var kept int
	switch {
	case *base != "":
		changes, err := gitctx.Changed(ctx, folder, *base)
		if err != nil {
			return fail("--base: %v", err)
		}
		opts.Base, opts.Changed, opts.Edited = *base, changes.All, changes.Edited
		editable = func(f sources.File) bool {
			return changes.All[f.Abs] && !changes.Edited[f.Abs] && (info.IsDir() || sameFile(f.Abs, info))
		}
		for _, f := range set.Files {
			if changes.Edited[f.Abs] {
				kept++
			}
		}
	case !info.IsDir():
		opts.Base, opts.Changed = "-", map[string]bool{}
		for _, f := range set.Files {
			if sameFile(f.Abs, info) {
				opts.Changed[f.Abs] = true
			}
		}
		editable = func(f sources.File) bool { return opts.Changed[f.Abs] }
	default:
		return fail("say which migrations are new: --base main, or the path of one file. Tools refuse a migration that changes after it ran, so stablgo doesn't guess")
	}
	plan, err := fixer.Build(ctx, set, opts, editable)
	if err != nil {
		return fail("%v", err)
	}

	st := theme.New(lipgloss.NewRenderer(os.Stdout))
	if kept > 0 {
		fmt.Println(st.Hint.Render(fmt.Sprintf("%d migration(s) exist on %s already and stay as they are", kept, *base)))
	}
	for _, c := range plan.Changes {
		reporter.RenderDiff(os.Stdout, st, c.Path, c.Old, c.New)
	}
	for _, l := range plan.Left {
		if t, ok := i18n.Rule(l.Finding.RuleID); ok {
			l.Finding.Title = t.Title
		}
		fmt.Printf("%s  %s\n  %s\n  → %s\n", st.Hint.Render(i18n.T("By hand:")), l.Finding.Title, l.Finding.Location(), l.Why)
	}
	switch {
	case len(plan.Changes) == 0:
		fmt.Println(i18n.T("Nothing to change."))
	case *write:
		if err := plan.Write(); err != nil {
			return fail("%v", err)
		}
		fmt.Println(i18n.Tf("%d finding(s) fixed in %d file(s). Read the result before you commit it.", len(plan.Fixed), len(plan.Changes)))
	default:
		fmt.Println(i18n.Tf("%d finding(s) can be fixed in %d file(s). Save it with --write.", len(plan.Fixed), len(plan.Changes)))
	}
	return exitOK
}

func sameFile(path string, info os.FileInfo) bool {
	other, err := os.Stat(path)
	return err == nil && os.SameFile(other, info)
}
