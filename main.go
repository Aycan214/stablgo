// Command stablgo is a preflight check for PostgreSQL migrations: run it
// before a deploy to catch the ones that lock tables, lose data or break the
// running app.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/lipgloss"
	"golang.org/x/term"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/gitctx"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/ignore"
	"github.com/Aycan214/stablgo/internal/reporter"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/theme"
	"github.com/Aycan214/stablgo/internal/tui"
	"github.com/Aycan214/stablgo/internal/version"
)

// Exit codes, the same as vulngo's.
const (
	exitOK          = 0
	exitGateFailed  = 1
	exitError       = 2 // also when not a single statement could be analyzed
	exitInterrupted = 130
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// isTerminal uses the console API, which is reliable for a double-clicked
// .exe where file-mode checks are not.
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func run(args []string) int {
	// A check is over before collecting its garbage would pay off. The servers
	// for editors and agents go back to Go's own setting.
	debug.SetGCPercent(400)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The output language: STABLGO_LANG, overridden by --lang (or the config).
	if err := i18n.SetLang(os.Getenv("STABLGO_LANG")); err != nil {
		return fail("STABLGO_LANG: %v", err)
	}
	if len(args) == 0 && isTerminal(os.Stdin) && isTerminal(os.Stdout) {
		offerInstall()
		if err := tui.Run(ctx, checkForTUI); err != nil {
			fail("%v", err)
			// Keep a double-clicked window open long enough to read it.
			fmt.Fprint(os.Stderr, "\nPress Enter to exit...")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			return exitError
		}
		return exitOK
	}
	if len(args) > 0 {
		switch args[0] {
		case "check":
			args = args[1:]
		case "rules":
			return runRules(args[1:])
		case "fix":
			return runFix(ctx, args[1:])
		case "stats":
			return runStats(ctx, args[1:])
		case "lsp", "mcp":
			return runServer(ctx, args[0], args[1:])
		case "install":
			return runInstall()
		case "version":
			printVersion()
			return exitOK
		case "help":
			args = []string{"-h"}
		}
	}
	return runCheck(ctx, args)
}

func checkForTUI(ctx context.Context, path, postgres string) (*scanner.Report, error) {
	opts := analyze.Options{Target: path, Ignore: ignore.Options{Now: time.Now()}}
	if postgres != "" {
		v, err := analyze.ParsePostgres(postgres)
		if err != nil {
			return nil, err
		}
		opts.Postgres = scanner.Postgres{TargetVersion: v, Source: "entered by hand"}
	}
	set, err := sources.Load(path)
	if err != nil {
		return nil, err
	}
	rep, err := analyze.Run(ctx, set, opts)
	if err == nil {
		reporter.Localize(rep)
	}
	return rep, err
}

func runCheck(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("stablgo", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pgVersion := fs.String("pg-version", "", fmt.Sprintf("PostgreSQL major version the migrations run on, %d to %d (default %d)", analyze.MinPostgres, analyze.MaxPostgres, analyze.DefaultPostgres))
	base := fs.String("base", "", "Check only the migrations changed since this branch, tag or commit, e.g. origin/main; the others tell what the schema looks like")
	lang := fs.String("lang", "", "Report language: en (default) or tr (Turkish); STABLGO_LANG works too")
	only := fs.String("only", "", "Comma-separated checks or rule IDs to run (see stablgo rules)")
	skip := fs.String("skip", "", "Comma-separated checks or rule IDs to skip")
	enable := fs.String("enable", "", "Comma-separated opt-in rules to run as well (marked opt-in in stablgo rules)")
	failOn := fs.String("fail-on", "", "CI gate: exit 1 if a finding at or above this severity exists (info|low|medium|high|critical)")
	minCoverage := fs.String("min-coverage", "", "CI gate: exit 1 if less than this percentage of the statements could be analyzed (0-100)")
	minSeverity := fs.String("min-severity", "info", "Hide terminal findings below this severity (exported reports keep everything)")
	requireReason := fs.Bool("require-ignore-reason", false, "Ignore comments only work with a reason")
	otherComments := fs.Bool("compat-ignore-comments", true, "Also accept the ignore comments of squawk, eugene and pg-migration-lint")
	baselinePath := fs.String("baseline", "", "Previous stablgo JSON report: known findings are marked and don't fail the gate")
	statsFile := fs.String("stats-file", "", "Table sizes from `stablgo stats`, so findings on small tables count less and on large ones more")
	dbURL := fs.String("db-url", "", "Read the table sizes from this database (read-only); better set STABLGO_DB_URL, which stays out of the shell history")
	tryIt := fs.Bool("trace", false, "Also run the migrations on an empty test server (Docker or an installed PostgreSQL) and compare its locks with the analysis; use it only for migrations you trust")
	traceServer := fs.String("trace-server", "", "Server for --trace: docker, local, a Docker image, or a postgres:// URL, better in STABLGO_TRACE_URL; there it uses a database of its own and drops it")
	htmlPath := fs.String("html", "", "Write a standalone HTML report to this file")
	outputFormat := fs.String("output-format", "", "Comma-separated report formats: json,sarif,markdown,junit,html,gitlab (Code Quality),github (annotations, to stdout)")
	outputFile := fs.String("output-file", "", "File for a single --output-format, or '-' for stdout")
	outputDir := fs.String("output-dir", reporter.DefaultOutputDir, "Directory for reports when --output-file is not set")
	badgePath := fs.String("badge", "", "Write an SVG readiness badge (score and verdict) to this file, e.g. for your README")
	configPath := fs.String("config", "", "Config file (default: .stablgo.yml in the current directory, if present)")
	githubSummary := fs.Bool("github-summary", false, "Append a Markdown summary to $GITHUB_STEP_SUMMARY (automatic when the variable is set)")
	fs.Bool("no-tui", false, "Accepted for compatibility with vulngo and tensgo; a check never opens the interactive view")
	showVersion := fs.Bool("version", false, "Print version and exit")
	fs.BoolVar(showVersion, "v", false, "Print version and exit")

	// The path may stand anywhere: stablgo db/migrations --fail-on high,
	// or stablgo --fail-on high db/migrations.
	var paths []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				printUsage(os.Stdout, fs)
				return exitOK
			}
			return fail("%v (see stablgo -h)", err)
		}
		if rest = fs.Args(); len(rest) == 0 {
			break
		}
		paths, rest = append(paths, rest[0]), rest[1:]
	}
	if *showVersion {
		printVersion()
		return exitOK
	}
	if len(paths) > 1 {
		return fail("expected one folder or migration, got: %s", strings.Join(paths, " "))
	}

	// Validate everything before reading a migration.
	pgSource := "default"
	if *pgVersion != "" {
		pgSource = "--pg-version"
	}
	cfg, err := loadConfig(*configPath)
	if err != nil {
		return fail("%v", err)
	}
	if cfg != nil && *dbURL != "" {
		delete(cfg.values, "stats-file") // the command line wins
	}
	if err := applyConfig(fs, cfg); err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(*lang) != "" {
		if err := i18n.SetLang(*lang); err != nil {
			return fail("--lang: %v", err)
		}
	}
	target := "."
	if len(paths) == 1 {
		target = paths[0]
	} else if cfg != nil && cfg.values["migrations"] != "" {
		target = cfg.values["migrations"]
	}
	opts := analyze.Options{Target: target, Only: splitCSV(*only), Skip: splitCSV(*skip), Enable: splitCSV(*enable),
		Ignore: ignore.Options{RequireReason: *requireReason, OwnOnly: !*otherComments, Now: time.Now()}}
	if *pgVersion != "" {
		v, err := analyze.ParsePostgres(*pgVersion)
		if err != nil {
			return fail("%v", err)
		}
		if pgSource == "default" {
			pgSource = cfg.path
		}
		opts.Postgres = scanner.Postgres{TargetVersion: v, Source: pgSource}
	}
	if cfg != nil {
		opts.Own, opts.Settings = cfg.own, cfg.lists["require-settings"]
	}
	if _, err := analyze.Select(opts.Only, opts.Skip, opts.Enable, opts.Own...); err != nil {
		return fail("%v", err)
	}
	gateEnabled, threshold := strings.TrimSpace(*failOn) != "", scanner.SeverityHigh
	if gateEnabled {
		if threshold, err = scanner.ParseSeverity(*failOn); err != nil {
			return fail("--fail-on: %v", err)
		}
	}
	coverage := -1
	if *minCoverage != "" {
		if coverage, err = strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(*minCoverage), "%")); err != nil || coverage < 0 || coverage > 100 {
			return fail("--min-coverage must be a whole number from 0 to 100, got %q", *minCoverage)
		}
	}
	minSev, err := scanner.ParseSeverity(*minSeverity)
	if err != nil {
		return fail("--min-severity: %v", err)
	}
	formats, err := reporter.ParseFormats(*outputFormat)
	if err != nil {
		return fail("%v", err)
	}
	if strings.TrimSpace(*outputFile) != "" && len(formats) != 1 {
		return fail("--output-file needs exactly one --output-format; use --output-dir for several")
	}
	summaryPath := strings.TrimSpace(os.Getenv("GITHUB_STEP_SUMMARY"))
	if *githubSummary && summaryPath == "" {
		return fail("--github-summary was set but GITHUB_STEP_SUMMARY is empty")
	}
	var baseline map[string]bool
	if strings.TrimSpace(*baselinePath) != "" {
		if baseline, err = reporter.LoadBaseline(*baselinePath); err != nil {
			return fail("%v", err)
		}
	}

	if opts.Stats, err = tableSizes(ctx, *statsFile, *dbURL, cfg); err != nil {
		return fail("%v", err)
	}
	set, err := sources.Load(target)
	if err != nil {
		return fail("%v", err)
	}
	if opts.Base = strings.TrimSpace(*base); opts.Base != "" {
		dir := target
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			dir = filepath.Dir(target)
		}
		changes, err := gitctx.Changed(ctx, dir, opts.Base)
		if err != nil {
			return fail("--base: %v", err)
		}
		opts.Changed, opts.Edited = changes.All, changes.Edited
	}
	if *tryIt {
		if opts.Trace, err = tryMigrations(ctx, *traceServer, set, opts); err != nil {
			return fail("--trace: %v", err)
		}
	} else if *traceServer != "" {
		return fail("--trace-server only works with --trace")
	}
	rep, err := analyze.Run(ctx, set, opts)
	if err != nil {
		return fail("%v", err)
	}
	reporter.Localize(rep)
	if cfg != nil {
		for _, s := range rep.ApplySuppressions(cfg.ignore, time.Now()) {
			fmt.Fprintf(os.Stderr, "Warning: the ignore entry for %s in %s expired on %s, so its findings are reported again\n", s.Rule, cfg.path, s.Until.Format("2006-01-02"))
		}
	}
	rep.ApplyBaseline(baseline)
	gates := scanner.Gates{Severity: scanner.EvaluateGate(rep, gateEnabled, threshold)}
	if coverage >= 0 {
		gates.Limits = append(gates.Limits, scanner.MinCoverage(rep, coverage))
	}

	// When a report goes to stdout, everything for people moves to stderr so
	// `--output-file - | jq` reads valid JSON.
	toStdout := strings.TrimSpace(*outputFile) == "-"
	human := os.Stdout
	if toStdout {
		human = os.Stderr
	}
	st := theme.New(lipgloss.NewRenderer(human))
	reporter.RenderTerminal(human, st, rep, gates, reporter.TerminalOptions{Width: reporter.TerminalWidth(human), MinSeverity: minSev})

	code := exitOK
	write := func(what, path string, data []byte, err error) {
		if err == nil {
			err = reporter.WriteFile(path, data)
		}
		if err != nil {
			code = fail("%s: %v", what, err)
			return
		}
		fmt.Fprintf(human, "%s written to %s\n", what, path)
	}
	if *badgePath != "" {
		write("Badge", *badgePath, reporter.RenderBadge(rep), nil)
	}
	if *htmlPath != "" {
		data, err := reporter.RenderHTML(rep, gates)
		write("HTML report", *htmlPath, data, err)
	} else if !toStdout && len(rep.Findings) > 0 && !slices.Contains(formats, "html") {
		fmt.Fprintln(human, st.Hint.Render(" "+i18n.T("Tip: Save an interactive report with filters using --html report.html")))
	}
	written, err := reporter.ExportReports(rep, gates, formats, *outputFile, *outputDir, os.Stdout)
	if err != nil {
		code = fail("%v", err)
	}
	for _, dest := range written {
		if dest != "stdout" {
			fmt.Fprintf(human, "Report written to %s\n", dest)
		}
	}
	if summaryPath != "" {
		if err := reporter.AppendGitHubStepSummary(rep, gates, summaryPath); err != nil {
			code = fail("%v", err)
		}
	}

	switch {
	case code != exitOK:
		return code
	case rep.Interrupted:
		fmt.Fprintln(os.Stderr, "Interrupted: the results above are partial.")
		return exitInterrupted
	case rep.Coverage.Analyzed == 0 && !rep.NothingChanged():
		// Finding nothing because nothing was read is not a pass.
		return fail("not a single SQL statement could be analyzed")
	case !gates.Passed():
		return exitGateFailed
	}
	return exitOK
}

func runRules(args []string) int {
	if len(args) > 1 {
		return fail("usage: stablgo rules [ID]")
	}
	for _, r := range analyze.Rules() {
		if len(args) == 1 && args[0] != r.ID && args[0] != string(r.Category) {
			continue
		}
		if t, ok := i18n.Rule(r.ID); ok {
			r.Title, r.Description, r.Remediation = t.Title, t.Description, t.Remediation
		}
		optIn := ""
		if r.OptIn {
			optIn = "  (opt-in)"
		}
		fmt.Printf("%s  %s  [%s]%s\n", r.ID, strings.ToUpper(r.Severity.String()), r.Category.Label(), optIn)
		fmt.Printf("  %s\n  %s\n  %s%s\n", r.Title, r.Description, i18n.T("Fix: "), r.Remediation)
		names := make([]string, 0, len(r.Equivalents))
		for tool, id := range r.Equivalents {
			names = append(names, tool+" "+id)
		}
		slices.Sort(names)
		if len(names) > 0 {
			fmt.Printf("  %s%s\n", i18n.T("Same rule elsewhere: "), strings.Join(names, ", "))
		}
		if len(args) == 1 && args[0] == r.ID {
			return exitOK
		}
	}
	if len(args) == 1 && !slices.ContainsFunc(analyze.Rules(), func(r scanner.Rule) bool { return args[0] == string(r.Category) }) {
		return fail("no rule %q", args[0])
	}
	return exitOK
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "Error: "+format+"\n", a...)
	return exitError
}

func printVersion() {
	fmt.Printf("stablgo %s (by Larch Studios)\n", version.String())
}

func printUsage(w io.Writer, fs *flag.FlagSet) {
	fmt.Fprintf(w, `stablgo %s - preflight check for PostgreSQL migrations (by Larch Studios)

Usage:
  stablgo                               interactive mode (also: double-click stablgo.exe)
  stablgo [check] <path> [flags]        check a migrations folder or one migration
  stablgo db/migrations --fail-on high  CI gate: exit 1 on high/critical findings
  stablgo db/migrations --base main     check only what this branch changed
  stablgo fix db/migrations --base main show the safe version of new migrations; --write saves it
  stablgo rules [ID]                    list the rules, or explain one
  stablgo stats -o stablgo-stats.json   save the table sizes of a database for --stats-file
  stablgo lsp                           language server for your editor
  stablgo mcp                           MCP server for coding agents
  stablgo install                       add stablgo to your command line (user PATH)
  stablgo version

Exit codes: 0 ok, 1 gate failed, 2 error or nothing could be analyzed, 130 interrupted.

Flags:
`, version.String())
	fs.SetOutput(w)
	fs.PrintDefaults()
	fs.SetOutput(io.Discard)
}
