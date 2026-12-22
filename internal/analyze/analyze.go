// Package analyze runs the checks over migration files and builds the report.
package analyze

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/ignore"
	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/secrets"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
	"github.com/Aycan214/stablgo/internal/stats"
	"github.com/Aycan214/stablgo/internal/trace"
)

// PostgreSQL versions a project can target.
const (
	MinPostgres     = 12
	MaxPostgres     = 19
	DefaultPostgres = 17
)

// Rules lists every rule, in category order.
func Rules() []scanner.Rule { return rules.All() }

// Options selects what to check.
type Options struct {
	Target   string // as the user wrote it, for the report
	Postgres scanner.Postgres
	Only     []string // categories or rule IDs; empty means all
	Skip     []string
	Enable   []string // opt-in rules to run as well
	// Own are the rules of the project's config, and Settings the names that
	// every migration has to SET before it locks something.
	Own      []rules.Own
	Settings []string
	// Base is the branch the changes are compared with, and Changed the
	// absolute paths that differ from it. Without a base every file counts as
	// changed, each one as a deploy of its own.
	Base    string
	Changed map[string]bool
	// Edited holds the changed files that already exist on the base branch.
	Edited map[string]bool
	Ignore ignore.Options
	// Stats knows how big the tables are; nil if nobody said.
	Stats *stats.Stats
	// Trace is what a real server did with the statements, nil if none ran them.
	Trace *trace.Result
	Now   time.Time // for the age of the statistics; zero means now
}

// Selection is the result of --only and --skip.
type Selection struct {
	categories []scanner.Category
	rules      map[string]bool
}

// Select resolves --only, --skip and --enable. An unknown name is an error, so
// a typo never turns a check off.
func Select(only, skip, enable []string, own ...rules.Own) (Selection, error) {
	all := withOwn(own)
	known := map[string]bool{}
	for _, c := range scanner.AllCategories {
		known[string(c)] = true
	}
	for _, r := range all {
		known[r.ID] = true
	}
	for _, name := range slices.Concat(only, skip, enable) {
		if !known[name] {
			return Selection{}, fmt.Errorf("unknown check or rule %q (see stablgo rules)", name)
		}
	}
	sel := Selection{rules: map[string]bool{}}
	for _, r := range all {
		cat := string(r.Category)
		wanted := len(only) == 0 || slices.Contains(only, cat) || slices.Contains(only, r.ID)
		if r.OptIn {
			wanted = slices.Contains(only, r.ID) || slices.Contains(enable, r.ID)
		}
		sel.rules[r.ID] = wanted && !slices.Contains(skip, cat) && !slices.Contains(skip, r.ID)
	}
	for _, c := range scanner.AllCategories {
		wanted := len(only) == 0 || slices.ContainsFunc(only, func(name string) bool {
			return name == string(c) || strings.HasPrefix(name, string(c)+".")
		})
		if wanted && !slices.Contains(skip, string(c)) {
			sel.categories = append(sel.categories, c)
		}
	}
	if len(sel.categories) == 0 {
		return sel, fmt.Errorf("--only and --skip leave nothing to check")
	}
	return sel, nil
}

// withOwn adds the project's rules to stablgo's.
func withOwn(own []rules.Own) []scanner.Rule {
	all := Rules()
	for _, o := range own {
		all = append(all, o.Rule)
	}
	return all
}

// checkedFile is a migration whose late questions are still open.
type checkedFile struct {
	checker *rules.File
	ignores *ignore.File
	keep    func(scanner.Finding)
}

// maxSQL limits a statement's text in the report; a data load can be megabytes.
const maxSQL = 4000

// Run checks migrations and always returns a report; if ctx is cancelled it is
// marked Interrupted. The error is set only when the parser can't run at all.
func Run(ctx context.Context, set sources.Set, opts Options) (*scanner.Report, error) {
	opts.Own = slices.Clone(opts.Own)
	for i := range opts.Own {
		opts.Own[i].Description = i18n.T("A rule of this project, from its config.")
		opts.Own[i].Remediation = i18n.T("Write the statement another way, or accept the finding with a reason.")
	}
	if len(opts.Settings) > 0 { // to list them is to ask for the rule
		opts.Enable = append(slices.Clone(opts.Enable), "process.missing-setting")
	}
	sel, err := Select(opts.Only, opts.Skip, opts.Enable, opts.Own...)
	if err != nil {
		return nil, err
	}
	rep := &scanner.Report{
		Target: opts.Target, StartedAt: time.Now(), Postgres: opts.Postgres, Rules: withOwn(opts.Own),
		Base: opts.Base, Coverage: scanner.Coverage{Unanalyzable: []scanner.Unanalyzable{}, Undo: set.Undo},
	}
	for _, f := range set.Foreign {
		rep.Coverage.OtherDatabase = append(rep.Coverage.OtherDatabase, scanner.OtherDatabase{Path: f.Path, Database: f.Database, Why: f.Why})
	}
	if n := len(set.Unread); n > 0 {
		rep.Notes = append(rep.Notes, i18n.Tf("%d file(s) look like migrations of a tool that stablgo doesn't know, so they were not checked: %s", n, strings.Join(set.Unread[:min(n, 5)], ", ")))
	}
	if s := opts.Stats; s != nil {
		describeStats(rep, s, cmp.Or(opts.Now, time.Now()))
	}
	if t := opts.Trace; t != nil {
		describeTrace(rep, t)
	}
	versionKnown := rep.Postgres.TargetVersion != ""
	if s := set.Server; !versionKnown && s.Major >= MinPostgres && s.Major <= MaxPostgres {
		rep.Postgres.TargetVersion, rep.Postgres.Source = strconv.Itoa(s.Major), s.From
		if len(s.Others) > 0 {
			rep.Notes = append(rep.Notes, i18n.Tf("The project names several PostgreSQL versions; %d from %s counts, as the oldest. Others: %s. Set pg-version to say which one is right", s.Major, s.From, strings.Join(s.Others[:min(len(s.Others), 4)], ", ")))
		}
	}
	if rep.Postgres.TargetVersion == "" {
		rep.Postgres.TargetVersion, rep.Postgres.Source = strconv.Itoa(DefaultPostgres), "default"
	}
	rep.Postgres.Grammar = strconv.Itoa(sqlparse.GrammarVersion)

	version, err := strconv.Atoi(rep.Postgres.TargetVersion)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL version %q: %w", rep.Postgres.TargetVersion, err)
	}

	cat := catalog.New()
	rep.Schema = cat
	changedPaths := map[string]bool{}
	for _, f := range set.Files {
		if opts.Base != "" && opts.Changed[f.Abs] {
			changedPaths[f.Path] = true
		}
	}
	names := rules.NewNames(set.Files, func(f sources.File) bool { return changedPaths[f.Path] },
		func(f sources.File) bool { return opts.Edited[f.Abs] }, opts.Base != "")
	ahead := parseAhead(set.Files)
	defer ahead.stop()
	var checked []*checkedFile
	tools := map[string]bool{}
	ownRunner := map[string]int{} // by tool: earlier files that it alone could not run
	for _, file := range set.Files {
		if ctx.Err() != nil {
			rep.Interrupted = true
			break
		}
		parsed, err := ahead.next()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.Path, err)
		}
		rep.Coverage.Files++
		if !tools[file.Tool] {
			tools[file.Tool] = true
			rep.Tools = append(rep.Tools, file.Tool)
		}
		cat.StartFile()
		if opts.Base != "" && !changedPaths[file.Path] {
			// Already deployed: it only tells what the schema looks like.
			for _, s := range parsed.Statements {
				if s.Err != nil {
					rep.Coverage.HistoryUnanalyzed++
					continue
				}
				cat.Apply(s.Node, file.Path)
			}
			if rules.NeedsOwnRunner(file, parsed) {
				ownRunner[file.Tool]++
			}
			continue
		}
		rep.Coverage.ChangedFiles++
		thisDeploy := func(path string) bool { return path == file.Path || changedPaths[path] }
		ignores := ignore.Parse(file.Path, parsed, rep.Rules, opts.Ignore)
		keep := func(f scanner.Finding) {
			if !sel.rules[f.RuleID] {
				return
			}
			f.CheckSQL = secrets.Redact(f.CheckSQL)
			if f.Fix != nil {
				f.Fix.SQL = secrets.Redact(f.Fix.SQL)
				if file.Code != nil {
					f.Fix.Apply = "" // nobody but its author can put SQL into the code
				}
			}
			if reason, tool, ok := ignores.Accepts(f); ok {
				rep.Accept(f, reason, tool)
				return
			}
			rep.Findings = append(rep.Findings, f)
		}
		checker := rules.NewFile(file, parsed, cat, version, versionKnown, thisDeploy)
		checker.SetStats(opts.Stats)
		checker.SetProject(opts.Own, opts.Settings)
		checker.SetEarlier(ownRunner[file.Tool])
		if opts.Base == "" && rules.NeedsOwnRunner(file, parsed) {
			ownRunner[file.Tool]++
		}
		if !versionKnown && rep.Postgres.Source == set.Server.From {
			checker.SetVersionFile(set.Server.From)
		}
		for _, f := range names.Check(file) {
			keep(f)
		}
		m := scanner.Migration{Path: file.Path, Tool: file.Tool, Statements: []scanner.Statement{}}
		for i, s := range parsed.Statements {
			rep.Coverage.Statements++
			sql := secrets.Redact(s.Text)
			stmt := scanner.Statement{Index: i + 1, Line: s.Line, Kind: s.Kind, SQL: clip(sql, maxSQL)}
			if s.Err != nil {
				m.Statements = append(m.Statements, stmt)
				unanalyzable(rep, file.Path, i, s, sql, keep)
				continue
			}
			rep.Coverage.Analyzed++
			findings, effects := checker.Check(i)
			stmt.Effects = effects
			if tried := opts.Trace.Of(file.Path, i); tried.Ran || tried.Err != nil {
				stmt.Trace = &scanner.Traced{Locks: tried.Locks}
				if tried.Err != nil {
					stmt.Trace.Error = secrets.Redact(tried.Err.Error())
				}
				findings = checker.Observe(findings, effects, opts.Trace.Version, tried)
			}
			for _, f := range findings {
				keep(f)
			}
			m.Statements = append(m.Statements, stmt)
			cat.Apply(s.Node, file.Path)
		}
		rep.Migrations = append(rep.Migrations, m)
		for _, f := range checker.Finish() {
			keep(f)
		}
		checked = append(checked, &checkedFile{checker, ignores, keep})
	}
	// Some questions need the schema as it is after the last migration.
	for _, c := range checked {
		for _, f := range c.checker.Late() {
			c.keep(f)
		}
		if len(opts.Only) == 0 && len(opts.Skip) == 0 {
			c.ignores.Unused() // with some rules off, "unused" would be wrong
		}
		rep.Notes = append(rep.Notes, c.ignores.Notes...)
	}

	for _, c := range sel.categories {
		rep.Checks = append(rep.Checks, scanner.CheckResult{ID: string(c), Name: c.Name(), Category: c, Status: scanner.StatusOK})
	}
	rep.Finish()
	rep.FinishedAt = time.Now()
	return rep, nil
}

// describeStats notes where the sizes come from and what is odd about them.
func describeStats(rep *scanner.Report, s *stats.Stats, now time.Time) {
	rep.Stats = &scanner.Stats{Source: cmp.Or(s.Source, "config"), CapturedAt: s.CapturedAt, Tables: len(s.Tables)}
	if major := s.ServerVersion / 10000; rep.Postgres.TargetVersion == "" && major >= MinPostgres && major <= MaxPostgres {
		rep.Postgres.TargetVersion, rep.Postgres.Source = strconv.Itoa(major), s.Source
	}
	if s.CapturedAt.IsZero() {
		return // only sizes written by hand
	}
	if days := int(now.Sub(s.CapturedAt).Hours() / 24); now.Sub(s.CapturedAt) > stats.StaleAfter {
		rep.Notes = append(rep.Notes, i18n.Tf("The table sizes are %d days old; run stablgo stats again", days))
	}
	if s.LooksLikeDevelopment() {
		rep.Notes = append(rep.Notes, i18n.T("Not a single table in the statistics has 10,000 rows. This looks like a development database, so small tables don't make findings less serious"))
	}
	if n := len(s.InvalidIndexes); n > 0 {
		rep.Notes = append(rep.Notes, i18n.Tf("The database has %d invalid index(es) from a concurrent build that failed; drop them: %s", n, strings.Join(s.InvalidIndexes[:min(n, 5)], ", ")))
	}
}

// describeTrace notes which server ran the migrations and what it lacked.
func describeTrace(rep *scanner.Report, t *trace.Result) {
	ran, failed := t.Ran()
	rep.Trace = &scanner.Trace{Server: t.Server, Version: t.Version, Statements: ran, Failed: failed, HistoryFailed: t.HistoryFailed, Missing: t.Missing}
	rep.Notes = append(rep.Notes, i18n.Tf("%d statement(s) ran on a test server with PostgreSQL %s (%s)", ran, t.Version, t.Server))
	if len(t.Missing) > 0 {
		note := i18n.Tf("The test server lacks: %s. Give a server that has it with --trace-server", strings.Join(t.Missing, ", "))
		if image := t.ImageWithMissing(); image != "" {
			note += i18n.Tf(", e.g. %s", image)
		}
		rep.Notes = append(rep.Notes, note)
	}
	if t.HistoryFailed > 0 {
		rep.Notes = append(rep.Notes, i18n.Tf("%d statement(s) of earlier migrations failed on the empty test server, so later errors there may have the same cause", t.HistoryFailed))
	}
}

// unanalyzable records a statement the parser rejected.
func unanalyzable(rep *scanner.Report, path string, i int, s sqlparse.Statement, sql string, keep func(scanner.Finding)) {
	reason := scanner.SanitizeEvidence(s.Err.Error())
	if sql != s.Text {
		// The message quotes the text it stopped at, which may be part of the
		// credential.
		reason = "syntax error"
	}
	rep.Coverage.Unanalyzable = append(rep.Coverage.Unanalyzable, scanner.Unanalyzable{Path: path, Line: s.ErrLine, Statement: i + 1, Reason: reason})
	f := scanner.NewFinding(rules.Unanalyzable, path, s.ErrLine, i+1, sql, "", reason+": "+sql)
	f.Confidence = scanner.ConfidenceConfirmed
	keep(f)
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// ParsePostgres reads a version such as "16" or "16.4".
func ParsePostgres(raw string) (string, error) {
	major, _, _ := strings.Cut(strings.TrimSpace(raw), ".")
	v, err := strconv.Atoi(major)
	if err != nil || v < MinPostgres || v > MaxPostgres {
		return "", fmt.Errorf("%s", i18n.Tf("unsupported PostgreSQL version %q (use %d to %d)", raw, MinPostgres, MaxPostgres))
	}
	return strconv.Itoa(v), nil
}
