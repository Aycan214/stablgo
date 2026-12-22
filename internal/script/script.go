// Package script finds out which SQL a migration written in TypeScript or
// JavaScript sends. Reading the code is not enough: names come from constants of
// other files, statements from loops and from the query builder of a library.
// So it runs the migration in an interpreter that has no files, no network and
// no processes, with stand-ins for the libraries that only write the SQL down.
//
// What a migration does can depend on the database. It is run several times
// with different answers, and code that no run reached is reported instead of
// being left out.
package script

import (
	"embed"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/Aycan214/stablgo/internal/i18n"
)

// Call is one piece of SQL that a migration sends.
type Call struct {
	SQL string
	// Problem says why the SQL is not known; SQL is empty then.
	Problem string
	// Offset is where the SQL is in the source, or else the call that sends it.
	Offset int
	// Literal is set if the SQL stands in the source, so its lines do as well:
	// Lines says how many come after the first.
	Literal bool
	Lines   int
	// Transaction is set if the migration tool holds a transaction open.
	Transaction bool
}

// Migration is what a file does.
type Migration struct {
	Tool     string // "typeorm", "knex"; "" if the file is no migration
	Calls    []Call
	Comments []Comment
}

// Comment is a comment of the source, with its markers.
type Comment struct {
	Text   string
	Offset int
}

// timeLimit ends a migration that loops forever.
var timeLimit = 5 * time.Second

const (
	// forceLimit is for a run that takes a way it might never take.
	forceLimit = 300 * time.Millisecond
	maxCalls   = 5000
	maxRuns    = 40
	maxSame    = 2
	// maxRepeats is how often a loop can do the same thing to the database.
	maxRepeats = 1000
)

//go:embed js/*.js
var files embed.FS

// stage is the program that builds everything a migration can see.
var stage = sync.OnceValue(func() *goja.Program {
	var b strings.Builder
	for _, name := range []string{"core", "typeorm", "knex", "kysely", "sequelize", "others", "drive"} {
		text, err := files.ReadFile("js/" + name + ".js")
		if err != nil {
			panic(err)
		}
		b.Write(text)
	}
	return goja.MustCompile("stablgo", b.String(), true)
})

// Extensions are the files that can hold such a migration.
var Extensions = map[string]bool{".ts": true, ".mts": true, ".cts": true, ".js": true, ".mjs": true, ".cjs": true}

var (
	notOurs   = regexp.MustCompile(`(?i)\.d\.[mc]?ts$|\.(?:test|spec|stories)\.\w+$`)
	hasUp     = regexp.MustCompile(`\bup\b`)
	libraries = []struct {
		tool string
		re   *regexp.Regexp
	}{
		{"node-pg-migrate", regexp.MustCompile(`\bMigrationBuilder\b|['"]node-pg-migrate['"]|\bpgm\s*[).,:]`)},
		{"kysely", regexp.MustCompile(`['"]kysely['"]|\bKysely\s*<`)},
		{"mikro-orm", regexp.MustCompile(`\baddSql\s*\(|mikro-orm/migrations['"]`)},
		{"typeorm", regexp.MustCompile(`\bMigrationInterface\b|\b[qQ]ueryRunner\b`)},
		{"sequelize", regexp.MustCompile(`\b[qQ]ueryInterface\b|['"](?:umzug|sequelize)['"]`)},
		{"knex", regexp.MustCompile(`\b[kK]nex\b`)},
	}
)

// Tool tells from a file's name and words which library it is a migration for, ""
// if it doesn't look like one.
func Tool(path, source string) string {
	if !Extensions[strings.ToLower(filepath.Ext(path))] || notOurs.MatchString(path) || !hasUp.MatchString(source) {
		return ""
	}
	for _, l := range libraries {
		if l.re.MatchString(source) {
			return l.tool
		}
	}
	return ""
}

// Run runs migrations. sources maps absolute paths to their text. Imports are
// followed inside root only.
func Run(root string, sources map[string]string) map[string]*Migration {
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	p := &project{root: root, sources: sources, modules: map[string]*module{}, configs: map[string]*aliases{}, found: map[[2]string]string{}, owners: map[[2]string]string{}}
	out := map[string]*Migration{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for path := range sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			m := follow(p, path)
			mu.Lock()
			defer mu.Unlock()
			out[path] = m
		}()
	}
	wg.Wait()
	return out
}

// world is what the database answers when a migration asks it something: at the
// places listed, the opposite of the usual answer.
type world struct {
	other map[int]bool
}

// usual is what a deploy finds: the tables and rows are there, the new columns
// are not.
var usual = map[string]bool{"table": true, "column": false, "rows": true, "guess": true}

func (w world) with(places ...int) world {
	other := maps.Clone(w.other)
	if other == nil {
		other = map[int]bool{}
	}
	for _, at := range places {
		if other[at] {
			delete(other, at)
		} else {
			other[at] = true
		}
	}
	return world{other}
}

func (w world) key() string { return fmt.Sprint(slices.Sorted(maps.Keys(w.other))) }

// follow runs one migration in every world that makes a difference to it.
func follow(p *project, path string) *Migration {
	src := newSource(p.sources[path])
	m := &Migration{Tool: Tool(path, src.text), Comments: src.comments}
	fail := func(at int, reason string) *Migration {
		m.Calls = append(m.Calls, Call{Problem: reason, Offset: at})
		return m
	}
	main := p.load(path)
	if main.err != "" {
		return fail(0, i18n.Tf("stablgo cannot read this file: %s", main.err))
	}
	name := sourceName(path)

	seen, tried := map[int]bool{}, map[string]bool{}
	var runs []*run
	deadline := time.Now().Add(timeLimit)
	start := func(w world, forces []force) *run {
		r := &run{project: p, path: path, name: name, tool: m.Tool, src: src, world: w, asked: map[int]string{}, seen: seen, sent: map[Call]int{}, passed: map[int]bool{}, forces: map[int]bool{}}
		for _, f := range forces {
			r.forces[f.id] = f.yes
		}
		r.start()
		runs = append(runs, r)
		return r
	}
	for queue := []world{{}}; len(queue) > 0 && len(runs) < maxRuns && time.Now().Before(deadline); queue = queue[1:] {
		w := queue[0]
		if tried[w.key()] {
			continue
		}
		tried[w.key()] = true
		before := len(seen)
		r := start(w, nil)
		if len(seen) == before {
			continue // nothing new behind this answer
		}
		places := slices.Sorted(maps.Keys(r.asked))
		for _, kind := range []string{"column", "table"} {
			// Two columns can be asked for in one condition.
			if same := slices.DeleteFunc(slices.Clone(places), func(at int) bool { return r.asked[at] != kind }); len(same) > 1 {
				queue = append(queue, w.with(same...))
			}
		}
		for _, at := range places {
			queue = append(queue, w.with(at))
		}
	}
	if !slices.ContainsFunc(runs, func(r *run) bool { return r.found }) {
		return &Migration{}
	}
	// Other conditions depend on rows, so none of the answers gets past them.
	// Go there directly.
	usual := len(runs)
	for _, s := range missed(main, name, src, seen) {
		if len(s.path.forces) == 0 || seen[s.Offset] || len(runs) >= usual+maxRuns || time.Now().After(deadline) {
			continue
		}
		closest := slices.MaxFunc(runs[:usual], func(a, b *run) int { return a.comesTo(s.path) - b.comesTo(s.path) })
		start(closest.world, s.path.forces)
	}
	m.Calls = merge(runs)
	// An error counts only if there is no world without one.
	if !slices.ContainsFunc(runs, func(r *run) bool { return r.err == "" }) {
		fail(runs[0].errAt, i18n.Tf("stablgo could not follow the code any further: %s", runs[0].err))
	}
	for _, s := range missed(main, name, src, seen) {
		at := len(m.Calls)
		for at > 0 && m.Calls[at-1].Offset > s.Offset {
			at--
		}
		if at > 0 {
			s.Transaction = m.Calls[at-1].Transaction
		} else if len(m.Calls) > 0 {
			s.Transaction = m.Calls[0].Transaction
		}
		m.Calls = slices.Insert(m.Calls, at, s.Call)
	}
	if len(m.Calls) == 0 {
		if at, ok := does(main.tree, name, src); ok {
			return fail(at, i18n.T("stablgo found no SQL in this migration, although it does something"))
		}
	}
	undone := undo(main.tree, name, src)
	src.literals = slices.DeleteFunc(src.literals, func(l text) bool {
		return slices.ContainsFunc(undone, func(r [2]int) bool { return l.at > r[0] && l.at < r[1] })
	})
	for i := range m.Calls {
		src.locate(&m.Calls[i])
	}
	return m
}

// merge puts what the runs sent into one list: the first run, and what others
// sent in addition after the statement they have in common before it.
func merge(runs []*run) []Call {
	var out []Call
	for _, r := range runs {
		counts, used := map[Call]int{}, map[Call]int{}
		for _, c := range out {
			counts[c]++
		}
		at := 0
		for _, c := range r.calls {
			if used[c] < counts[c] {
				used[c]++
				n := 0
				for i, o := range out {
					if o == c {
						if n++; n == used[c] {
							at = max(at, i+1)
							break
						}
					}
				}
				continue
			}
			// What other answers led to comes in the order of the source.
			for at < len(out) && out[at].Offset < c.Offset && !slices.Contains(r.calls, out[at]) {
				at++
			}
			out = slices.Insert(out, at, c)
			at++
		}
	}
	return out
}

// run is one attempt.
type run struct {
	project          *project
	path, name, tool string
	src              *source
	world            world
	asked            map[int]string // what was asked where
	seen             map[int]bool   // calls of the file that ran, by offset
	calls            []Call
	sent             map[Call]int
	repeats          int
	forces, passed   map[int]bool // conditions that must go one way, and those it came to
	last             int
	found, done      bool
	err              string
	errAt            int
}

// comesTo counts the conditions of a path that the run came to.
func (r *run) comesTo(p path) int {
	n := 0
	for _, f := range p.forces {
		if r.passed[f.id] {
			n++
		}
	}
	return n
}

func (r *run) start() {
	vm := goja.New()
	vm.SetMaxCallStackSize(2000)
	limit := timeLimit
	if len(r.forces) > 0 {
		limit = forceLimit
	}
	timer := time.AfterFunc(limit, func() { vm.Interrupt("time") })
	defer timer.Stop()

	host := vm.NewObject()
	set := func(name string, f any) { _ = host.Set(name, f) }
	set("here", func() int { return r.here(vm) })
	set("ask", func(kind string) bool {
		at := r.here(vm)
		r.asked[at] = kind
		return usual[kind] != r.world.other[at]
	})
	set("emit", func(sql string, at int, problem string, transaction bool) {
		if len(r.calls) >= maxCalls {
			vm.Interrupt("calls")
			return
		}
		if problem != "" {
			problem = i18n.Tf("stablgo doesn't know what this does: %s", problem)
		}
		c := Call{SQL: sql, Problem: problem, Offset: at, Transaction: transaction}
		// A loop over rows sends the same thing again and again.
		if r.sent[c]++; r.sent[c] <= maxSame {
			r.calls = append(r.calls, c)
		} else {
			r.repeats++
		}
	})
	set("branch", func(id int, yes, loop bool) bool {
		way, forced := r.forces[id]
		if !forced || loop && r.passed[id] { // a loop only has to begin
			way = yes
		}
		r.passed[id] = true
		// A loop that works in batches ends when no rows are left. Whether
		// that is so, only the database knows.
		if loop && way && r.repeats > maxRepeats {
			r.repeats = 0
			return false
		}
		return way
	})
	set("again", func() { r.repeats++ })
	set("sqlFile", func(name string) goja.Value {
		if text, ok := readSQL(r.project.root, name); ok {
			return vm.ToValue(text)
		}
		return goja.Undefined()
	})
	set("found", func(tool string) {
		if r.found = tool != ""; !r.found {
			r.done = true
		}
	})
	set("done", func(message, stack string) { r.done = true; r.fail(message, stack) })
	set("resolve", func(from, name string) string { return r.project.resolve(from, name) })
	set("load", func(path string) goja.Value {
		m := r.project.load(path)
		if m.err != "" || m.program == nil && m.data == "" {
			return goja.Undefined()
		}
		o := vm.NewObject()
		_ = o.Set("es", m.es)
		_ = o.Set("data", m.data)
		_ = o.Set("file", filepath.ToSlash(path))
		_ = o.Set("folder", filepath.ToSlash(filepath.Dir(path)))
		return o
	})
	set("run", func(path string) (goja.Value, error) { return vm.RunProgram(r.project.load(path).program) })
	set("owner", func(path, name string) string { return r.project.owner(path, name) })
	_ = vm.Set("host", host)

	r.last = r.src.upAt
	_, err := vm.RunProgram(stage())
	if err == nil {
		if start, ok := goja.AssertFunction(vm.Get("runMigration")); ok {
			_, err = start(goja.Undefined(), vm.ToValue(r.path), vm.ToValue(r.tool))
		}
	}
	switch e := err.(type) {
	case nil:
		if !r.done {
			r.fail(i18n.T("it waits for something that never happens"), "")
		}
	case *goja.InterruptedError:
		r.found = true
		r.fail(i18n.T("it does not come to an end"), "")
	case *goja.Exception:
		r.found = r.found || r.tool != ""
		r.fail(e.Value().String(), e.String())
	default:
		r.fail(err.Error(), "")
	}
}

var place = regexp.MustCompile(`\(?([^\s()]+):(\d+):(\d+)\(\d+\)`)

func (r *run) fail(message, stack string) {
	if message == "" {
		return
	}
	r.err, r.errAt = firstLine(message), r.last
	for _, m := range place.FindAllStringSubmatch(stack, -1) {
		if m[1] == r.name {
			var line, column int
			_, _ = fmt.Sscan(m[2]+" "+m[3], &line, &column)
			r.errAt = r.src.offset(line, column)
			return
		}
	}
}

// here returns the place in the migration that the interpreter is at.
func (r *run) here(vm *goja.Runtime) int {
	at := -1
	for _, f := range vm.CaptureCallStack(0, nil) {
		if p := f.Position(); p.Filename == r.name {
			offset := r.src.offset(p.Line, p.Column)
			r.seen[offset] = true
			if at < 0 {
				at = offset
			}
		}
	}
	if at >= 0 {
		r.last = at
	}
	return r.last
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	return strings.TrimSpace(s)
}
