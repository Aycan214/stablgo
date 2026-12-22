// Package fixer writes the safe version of a migration into the project: it
// changes the statement in place, or moves a step that needs a file of its own
// into a new migration, named the way the project's tool expects.
//
// Every change is analyzed again before it is offered. One that doesn't remove
// its finding, or brings a new one, is dropped.
package fixer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Change is one file as it would be after the fixes.
type Change struct {
	Path string // for people
	abs  string
	Old  string // "" for a new file
	New  string
}

// Abs is the absolute path of the file.
func (c Change) Abs() string { return c.abs }

// Created reports whether the file doesn't exist yet.
func (c Change) Created() bool { return c.Old == "" }

// Left is a finding that takes a person, and why.
type Left struct {
	Finding scanner.Finding
	Why     string
}

// Plan is what would change.
type Plan struct {
	Changes []Change
	Fixed   []scanner.Finding
	Left    []Left
}

// maxRounds bounds how often fixing one thing may show the next.
const maxRounds = 6

// Build works out the changes for the migrations that are not deployed yet,
// which are the ones editable says yes to.
func Build(ctx context.Context, set sources.Set, opts analyze.Options, editable func(sources.File) bool) (*Plan, error) {
	return BuildSome(ctx, set, opts, editable, func(scanner.Finding) bool { return true })
}

// BuildSome is Build for the findings that wanted accepts.
func BuildSome(ctx context.Context, set sources.Set, opts analyze.Options, editable func(sources.File) bool, wanted func(scanner.Finding) bool) (*Plan, error) {
	b := &builder{ctx: ctx, wanted: wanted, set: set, opts: opts, editable: editable, edits: map[string]string{}, raw: map[string]string{}, refused: map[string]string{}}
	for _, f := range set.Files {
		if editable(f) {
			text, err := set.Read(f.Abs)
			if err != nil {
				return nil, err
			}
			b.raw[f.Abs] = text
		}
	}
	b.use(b.edits)
	rep, err := b.analyze(b.edits)
	if err != nil {
		return nil, err
	}
	plan := &Plan{}
	for range maxRounds {
		next, fixed, after, err := b.round(rep)
		if err != nil {
			return nil, err
		}
		if len(fixed) == 0 {
			break
		}
		b.use(next)
		rep = after
		plan.Fixed = append(plan.Fixed, fixed...)
	}
	for _, f := range rep.Findings {
		if file, ok := b.file(f.URL); ok && b.mayEdit(file) && f.Severity >= scanner.SeverityMedium {
			plan.Left = append(plan.Left, Left{f, b.why(f)})
		}
	}
	for abs, content := range b.edits {
		plan.Changes = append(plan.Changes, Change{Path: sources.Display(abs), abs: abs, Old: b.raw[abs], New: content})
	}
	slices.SortFunc(plan.Changes, func(x, y Change) int { return strings.Compare(x.abs, y.abs) })
	return plan, nil
}

type builder struct {
	ctx      context.Context
	set      sources.Set
	opts     analyze.Options
	editable func(sources.File) bool
	wanted   func(scanner.Finding) bool
	raw      map[string]string       // the files as they are on disk
	edits    map[string]string       // as they will be
	refused  map[string]string       // fingerprint → why there is no automatic fix
	files    map[string]sources.File // with the edits, by the path that reports use
}

// use makes edits the current state.
func (b *builder) use(edits map[string]string) {
	b.edits, b.files = edits, map[string]sources.File{}
	for _, f := range b.set.Edit(edits).Files {
		b.files[f.Path] = f
	}
}

func (b *builder) mayEdit(f sources.File) bool {
	_, created := b.edits[f.Abs]
	return created || b.editable(f)
}

func (b *builder) file(path string) (sources.File, bool) {
	f, ok := b.files[path]
	return f, ok
}

func (b *builder) why(f scanner.Finding) string {
	file, _ := b.file(f.URL)
	switch {
	case b.refused[f.Fingerprint] != "":
		return b.refused[f.Fingerprint]
	case file.Code != nil && f.Fix != nil:
		return i18n.T("the migration is code, so put the SQL of the fix into it yourself")
	case f.Fix == nil:
		return i18n.T("there is no automatic fix for this")
	case f.RuleID == "perf.fk-without-index":
		return i18n.T("add the index yourself: the schema file of an ORM has to know about it as well")
	case f.Fix.Autofix != "safe" || f.NeedsReview():
		return i18n.T("a person has to decide something first")
	}
	return i18n.T("the statement does several things at once, or stands in a block")
}

// analyze runs the checks as if the edits were on disk.
func (b *builder) analyze(edits map[string]string) (*scanner.Report, error) {
	opts := b.opts
	opts.Changed = map[string]bool{}
	for abs := range b.opts.Changed {
		opts.Changed[abs] = true
	}
	for abs := range edits {
		opts.Changed[abs] = true
	}
	return analyze.Run(b.ctx, b.set.Edit(edits), opts)
}

// Fixable reports whether a finding has a fix that needs no decision.
func Fixable(f scanner.Finding) bool {
	return f.Fix != nil && f.Fix.Autofix == "safe" && f.Fix.Apply != "" && !f.NeedsReview()
}

// round applies one fix per statement and keeps those that hold up.
func (b *builder) round(rep *scanner.Report) (map[string]string, []scanner.Finding, *scanner.Report, error) {
	var todo []scanner.Finding
	taken := map[string]bool{}
	for _, f := range rep.Findings { // the worst first
		file, ok := b.file(f.URL)
		place := fmt.Sprint(f.URL, "#", f.Statement)
		if !ok || !Fixable(f) || !b.wanted(f) || b.refused[f.Fingerprint] != "" || !b.mayEdit(file) || taken[place] {
			continue
		}
		taken[place] = true
		todo = append(todo, f)
	}
	if len(todo) == 0 {
		return b.edits, nil, rep, nil
	}
	// All at once is the usual case. If something goes wrong, take them one by
	// one to find out which fix it was.
	if edits, fixed := b.apply(b.edits, todo); len(fixed) > 0 {
		after, err := b.analyze(edits)
		if err != nil {
			return nil, nil, nil, err
		}
		if problem(rep, after, fixed) == "" {
			return edits, fixed, after, nil
		}
	}
	edits, current := b.edits, rep
	var fixed []scanner.Finding
	for _, f := range todo {
		// The statement may have moved because of the fix before.
		i := slices.IndexFunc(current.Findings, func(x scanner.Finding) bool { return x.Fingerprint == f.Fingerprint && x.URL == f.URL })
		if i < 0 {
			continue
		}
		b.use(edits)
		next, done := b.apply(edits, []scanner.Finding{current.Findings[i]})
		if len(done) == 0 {
			continue
		}
		after, err := b.analyze(next)
		if err != nil {
			return nil, nil, nil, err
		}
		if p := problem(current, after, done); p != "" {
			b.refused[f.Fingerprint] = p
			continue
		}
		edits, current, fixed = next, after, append(fixed, done...)
	}
	b.use(edits)
	return edits, fixed, current, nil
}

// problem compares two reports. The fixed findings have to be gone, and
// nothing that matters may be new.
func problem(before, after *scanner.Report, fixed []scanner.Finding) string {
	if len(after.Coverage.Unanalyzable) > len(before.Coverage.Unanalyzable) {
		return i18n.T("the result can't be parsed")
	}
	// The strongest check: a fix must not lose anything on the way.
	if before.Schema == nil || after.Schema == nil || before.Schema.Difference(after.Schema) != "" {
		return i18n.T("the fix would lead to a different schema")
	}
	key := func(f scanner.Finding) string { return f.RuleID + " " + f.Object }
	count := func(r *scanner.Report) map[string]int {
		n := map[string]int{}
		for _, f := range r.Findings {
			if f.Severity >= scanner.SeverityMedium {
				n[key(f)]++
			}
		}
		return n
	}
	was, is := count(before), count(after)
	want := map[string]int{}
	for _, f := range fixed {
		if f.Severity >= scanner.SeverityMedium {
			want[key(f)]++
		}
	}
	for k, n := range want {
		if is[k] > was[k]-n {
			return i18n.T("the fix doesn't remove the finding here")
		}
	}
	for k, n := range is {
		// A missing lock_timeout in the new file is fixed in the next round.
		if rule, _, _ := strings.Cut(k, " "); n > was[k] && rule != "lock.missing-lock-timeout" {
			return i18n.Tf("the fix would bring up %s", rule)
		}
	}
	return ""
}

// apply edits the files for some findings. It returns the ones it could apply.
func (b *builder) apply(from map[string]string, todo []scanner.Finding) (map[string]string, []scanner.Finding) {
	edits := map[string]string{}
	for k, v := range from {
		edits[k] = v
	}
	var fixed []scanner.Finding
	byFile := map[string][]scanner.Finding{}
	var order []string
	for _, f := range todo {
		if byFile[f.URL] == nil {
			order = append(order, f.URL)
		}
		byFile[f.URL] = append(byFile[f.URL], f)
	}
	slices.SortFunc(order, func(x, y string) int { return strings.Compare(y, x) })
	for _, url := range order {
		file, ok := b.file(url)
		if !ok {
			continue
		}
		text, isEdited := edits[file.Abs]
		if !isEdited {
			text = b.raw[file.Abs]
		}
		doc, err := openDocument(file, text)
		if err != nil {
			continue
		}
		list := byFile[url]
		// From the end, so that positions before an edit stay valid.
		slices.SortStableFunc(list, func(x, y scanner.Finding) int { return y.Statement - x.Statement })
		var moved []step
		for _, f := range list {
			steps, err := doc.fix(f)
			if err != nil {
				b.refused[f.Fingerprint] = err.Error()
				continue
			}
			moved = append(steps, moved...)
			fixed = append(fixed, f)
		}
		if len(moved) > 0 {
			created, err := newFiles(b.set.Edit(edits), file, moved, text)
			if err != nil {
				for _, f := range list {
					b.refused[f.Fingerprint] = err.Error()
				}
				fixed = slices.DeleteFunc(fixed, func(f scanner.Finding) bool { return f.URL == url })
				continue
			}
			for abs, content := range created {
				edits[abs] = content
			}
		}
		if out := doc.text(); out != text {
			edits[file.Abs] = out
		}
	}
	return edits, fixed
}

// step is SQL that gets a migration of its own.
type step struct {
	sql   string // with semicolons
	alone bool   // PostgreSQL refuses it in a transaction
	name  string // what it does, for the file name
}

// document is a migration that is being edited.
type document struct {
	file       sources.File
	raw        string
	statements []sqlparse.Statement
	cuts       []cut
}

type cut struct {
	from, to int
	with     string
}

func openDocument(file sources.File, raw string) (*document, error) {
	parsed, err := file.Parse() // the down part is blank, positions are the same
	if err != nil {
		return nil, err
	}
	return &document{file: file, raw: raw, statements: parsed.Statements}, nil
}

func (d *document) text() string {
	out := d.raw
	slices.SortStableFunc(d.cuts, func(x, y cut) int { return y.from - x.from })
	for _, c := range d.cuts {
		out = out[:c.from] + c.with + out[c.to:]
	}
	return out
}

// lines writes SQL with the file's own line ends.
func (d *document) lines(sql string) string {
	if strings.Contains(d.raw, "\r\n") {
		return strings.ReplaceAll(sql, "\n", "\r\n")
	}
	return sql
}

// fix edits one statement and returns the steps that need other files.
func (d *document) fix(f scanner.Finding) ([]step, error) {
	i := f.Statement - 1
	if i < 0 || i >= len(d.statements) {
		return nil, errors.New("the statement is gone")
	}
	s := d.statements[i]
	if f.Fix.Apply == "before" {
		at := lineStart(d.raw, s.Start)
		indent := d.raw[at:s.Start]
		if strings.TrimSpace(indent) != "" {
			at, indent = s.Start, ""
		}
		d.cuts = append(d.cuts, cut{at, at, d.lines(indent + f.Fix.SQL + "\n")})
		return nil, nil
	}
	phases, err := split(f.Fix.SQL)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(d.statements, func(s sqlparse.Statement) bool { return s.Node.GetTransactionStmt() != nil }) && slices.ContainsFunc(phases, func(p step) bool { return p.alone }) {
		return nil, errors.New(i18n.T("the file has its own BEGIN and COMMIT"))
	}
	mode, _ := d.file.ModeAt(s.Start)
	if mode == sources.TxNone {
		// Every statement runs on its own already, so all steps can stay here.
		d.replace(i, f.Fix.SQL)
		return nil, nil
	}
	here := ""
	if !phases[0].alone {
		here, phases = phases[0].sql, phases[1:]
	} else if only := d.onlyWork(i); only {
		// The rest of the file is settings, which this step doesn't need.
		for j := range d.statements {
			if j != i {
				d.remove(j)
			}
		}
		here, phases = phases[0].sql, phases[1:]
		d.withoutTransaction()
	}
	if len(phases) > 0 {
		if err := d.movable(i, here != ""); err != nil {
			return nil, err
		}
	}
	if here != "" {
		d.replace(i, here)
	} else {
		d.remove(i)
	}
	return phases, nil
}

func lineStart(s string, i int) int { return strings.LastIndexByte(s[:i], '\n') + 1 }

func (d *document) replace(i int, sql string) {
	s := d.statements[i]
	d.cuts = append(d.cuts, cut{s.Start, s.End(d.raw), d.lines(strings.TrimSuffix(sql, "\n"))})
}

// remove deletes a statement with the comment right above it, such as Prisma's
// "-- CreateIndex", and the line it leaves empty.
func (d *document) remove(i int) {
	s := d.statements[i]
	from, to := lineStart(d.raw, s.Start), s.End(d.raw)
	if strings.TrimSpace(d.raw[from:s.Start]) != "" {
		from = s.Start
	}
	for from > 0 && from == lineStart(d.raw, from) {
		above := lineStart(d.raw, from-1)
		line := strings.TrimSpace(d.raw[above:from])
		if !strings.HasPrefix(line, "--") || strings.Contains(line, "+goose") || strings.Contains(line, "+migrate") || strings.Contains(line, "migrate:") {
			break
		}
		from = above
	}
	if n := strings.IndexByte(d.raw[to:], '\n'); n >= 0 && strings.TrimSpace(d.raw[to:to+n]) == "" {
		to += n + 1
		if m := strings.IndexByte(d.raw[to:], '\n'); m >= 0 && strings.TrimSpace(d.raw[to:to+m]) == "" {
			to += m + 1
		}
	}
	d.cuts = append(d.cuts, cut{from, to, ""})
}

// onlyWork reports whether every other statement only changes a setting.
func (d *document) onlyWork(i int) bool {
	for j, s := range d.statements {
		if j != i && s.Node.GetVariableSetStmt() == nil {
			return false
		}
	}
	return true
}

// movable makes sure that nothing later in the file needs statement i. With
// begun its first step stays, such as a constraint that is NOT VALID yet but
// holds for new rows already. In doubt the statement stays where it is.
func (d *document) movable(i int, begun bool) error {
	s := d.statements[i]
	tables := relations(s.Node)
	drops := s.Node.GetDropStmt() != nil
	plainIndex := s.Node.GetIndexStmt() != nil && !s.Node.GetIndexStmt().GetUnique()
	names := []string{strings.ToLower(s.Node.GetIndexStmt().GetIdxname()), droppedName(s.Node)}
	for _, c := range s.Node.GetAlterTableStmt().GetCmds() {
		names = append(names, strings.ToLower(c.GetAlterTableCmd().GetDef().GetConstraint().GetConname()))
	}
	for _, later := range d.statements[i+1:] {
		if later.Node == nil {
			return errors.New(i18n.T("a later statement in the file could not be read, and it may depend on this one"))
		}
		text := strings.ToLower(later.Text)
		same := slices.ContainsFunc(relations(later.Node), func(t string) bool { return slices.Contains(tables, t) })
		needs := slices.ContainsFunc(names, func(n string) bool { return n != "" && strings.Contains(text, n) }) || takesAway(later.Node, tables)
		switch {
		case later.Node.GetVariableSetStmt() != nil, later.Node.GetCommentStmt() != nil:
		case drops:
			// What the dropped index forbade may come next, or something that
			// takes the index away as well.
			needs = needs || later.Node.GetDropStmt() != nil || later.Node.GetRenameStmt() != nil || changesColumns(later.Node) ||
				later.Node.GetInsertStmt() != nil || later.Node.GetUpdateStmt() != nil || later.Node.GetIndexStmt() != nil
		case later.Node.GetIndexStmt() != nil:
		case plainIndex || begun:
			needs = needs || same && changesColumns(later.Node)
		default:
			needs = needs || same
		}
		if needs {
			return errors.New(i18n.Tf("line %d of the file may depend on it, so it can't move to a later migration", later.Line))
		}
	}
	return nil
}

// takesAway reports whether a statement drops or renames one of the tables, or
// something else that SQL can name, such as a type or a function.
func takesAway(n *pg.Node, tables []string) bool {
	if r := n.GetRenameStmt(); r != nil {
		return r.GetRelation() == nil || slices.Contains(tables, r.GetRelation().GetRelname())
	}
	if m := n.GetAlterObjectSchemaStmt(); m != nil {
		return m.GetRelation() == nil || slices.Contains(tables, m.GetRelation().GetRelname())
	}
	if n.GetAlterEnumStmt().GetOldVal() != "" {
		return true
	}
	d := n.GetDropStmt()
	switch d.GetRemoveType() {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_MATVIEW:
		for _, o := range d.GetObjects() {
			if items := o.GetList().GetItems(); len(items) > 0 && slices.Contains(tables, items[len(items)-1].GetString_().GetSval()) {
				return true
			}
		}
		return d.GetBehavior() == pg.DropBehavior_DROP_CASCADE
	case pg.ObjectType_OBJECT_INDEX, pg.ObjectType_OBJECT_TRIGGER, pg.ObjectType_OBJECT_POLICY, pg.ObjectType_OBJECT_RULE, pg.ObjectType_OBJECT_VIEW:
		return false
	}
	return d != nil
}

func droppedName(n *pg.Node) string {
	for _, o := range n.GetDropStmt().GetObjects() {
		if items := o.GetList().GetItems(); len(items) > 0 {
			return strings.ToLower(items[len(items)-1].GetString_().GetSval())
		}
	}
	return ""
}

func changesColumns(n *pg.Node) bool {
	return slices.ContainsFunc(n.GetAlterTableStmt().GetCmds(), func(c *pg.Node) bool {
		t := c.GetAlterTableCmd().GetSubtype()
		switch t {
		case pg.AlterTableType_AT_DropColumn, pg.AlterTableType_AT_AlterColumnType, pg.AlterTableType_AT_DropConstraint, pg.AlterTableType_AT_AddIdentity:
			return true
		}
		return c.GetAlterTableCmd().GetDef().GetConstraint().GetContype() == pg.ConstrType_CONSTR_PRIMARY
	})
}
