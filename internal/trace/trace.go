// Package trace runs migrations on a real PostgreSQL server and writes down
// what every statement locked, scanned and rewrote, and whether it worked.
package trace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/pgwire"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// Lock is what a statement did to a table that existed before the deploy.
type Lock struct {
	Object string `json:"object"` // "public.orders"
	// Mode is the strongest lock that the statement added. It is empty if an
	// earlier statement of the transaction holds it already.
	Mode      pgmodel.Mode `json:"lock,omitempty"`
	Scanned   bool         `json:"scanned"`
	Rewritten bool         `json:"rewritten"`
}

// Statement is the result for one statement.
type Statement struct {
	Ran   bool
	Locks []Lock
	// Watched means that the locks were read from outside, because the
	// statement can't run in a transaction. Very short ones may be missing.
	Watched bool
	// Err is PostgreSQL's answer if the statement failed.
	Err *pgwire.Error
	// Unsure means that the failure may come from the test server: something
	// is missing that no migration creates.
	Unsure bool
	// Follows means that an earlier failure explains this one.
	Follows bool
}

// Result is what a run found.
type Result struct {
	Server  string // "postgres:17-alpine"
	Version string // "17.2"
	Major   int
	// HistoryFailed counts statements of deployed migrations that didn't work
	// on the empty server.
	HistoryFailed int
	// Missing names what the server lacks: "extension vector".
	Missing []string
	Files   map[string][]Statement // by path, one entry for each statement
}

// Of returns the result of statement i in a file.
func (r *Result) Of(path string, i int) Statement {
	if r == nil || i >= len(r.Files[path]) {
		return Statement{}
	}
	return r.Files[path][i]
}

// Ran and Failed count statements.
func (r *Result) Ran() (n, failed int) {
	for _, list := range r.Files {
		for _, s := range list {
			if s.Ran {
				n++
			}
			if s.Err != nil {
				failed++
			}
		}
	}
	return n, failed
}

type tracer struct {
	*Server
	conn, watch *pgwire.Conn
	known       map[string]*relation // by OID: the tables from before the deploy
	held        map[[2]string]bool   // OID and mode
	alone       bool                 // every statement in a transaction of its own, for the tests
	broken      bool                 // something failed, so later statements may miss it
	out         *Result
}

type relation struct {
	name, node string
	scans      string
}

// Run builds the database with the migrations that isNew rejects, then measures
// the others. together means that they are one deploy; otherwise every file is a
// deploy of its own.
func Run(ctx context.Context, s *Server, set sources.Set, isNew func(sources.File) bool, together bool) (*Result, error) {
	return newTracer(s).run(ctx, set, isNew, together)
}

func newTracer(s *Server) *tracer {
	return &tracer{Server: s, out: &Result{Server: s.Name, Version: s.Version, Major: s.Major, Files: map[string][]Statement{}}}
}

func (t *tracer) run(ctx context.Context, set sources.Set, isNew func(sources.File) bool, together bool) (*Result, error) {
	s := t.Server
	var err error
	if t.conn, err = pgwire.Connect(ctx, s.cfg); err != nil {
		return nil, err
	}
	defer t.conn.Close()
	if t.watch, err = pgwire.Connect(ctx, s.cfg); err != nil {
		return nil, err
	}
	defer t.watch.Close()

	parsed := make([]*sqlparse.File, len(set.Files))
	for i, f := range set.Files {
		if parsed[i], err = f.Parse(); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
	}
	if s.throwaway {
		t.createRoles(parsed)
	}
	started := false
	for i, f := range set.Files {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if f.Skip != "" {
			continue // the tool doesn't run it either
		}
		if _, err := t.conn.Query("DISCARD ALL"); err != nil {
			return nil, err
		}
		if !isNew(f) {
			err = t.replay(f, parsed[i])
		} else {
			if !started || !together {
				err = t.snapshot()
				started = true
			}
			if err == nil {
				err = t.measureFile(f, parsed[i])
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Path, err)
		}
	}
	return t.out, nil
}

// createRoles adds the roles that the migrations mention and don't create. They
// belong to the server and not to the database, so no migration has them.
func (t *tracer) createRoles(files []*sqlparse.File) {
	created, wanted := map[string]bool{}, map[string]bool{}
	for _, f := range files {
		for _, s := range f.Statements {
			if s.Node == nil {
				continue
			}
			if c := s.Node.GetCreateRoleStmt(); c != nil {
				created[c.GetRole()] = true
			}
			sqlparse.Walk(s.Node, func(m proto.Message) {
				if r, ok := m.(*pg.RoleSpec); ok && r.GetRoletype() == pg.RoleSpecType_ROLESPEC_CSTRING {
					wanted[r.GetRolename()] = true
				}
			})
		}
	}
	for name := range wanted {
		if !created[name] {
			_, _ = t.conn.Query("CREATE ROLE " + quote(name)) // fails if it is there
		}
	}
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// answer tells PostgreSQL's answer from a broken connection, which ends the run.
func answer(err error) (*pgwire.Error, error) {
	var refused *pgwire.Error
	if err == nil || errors.As(err, &refused) {
		return refused, nil
	}
	return nil, err
}

// replay runs a deployed migration as a whole, and only if that fails step by
// step, to get as much of the schema as possible.
func (t *tracer) replay(f sources.File, parsed *sqlparse.File) error {
	if f.Code == nil && !slices.ContainsFunc(parsed.Statements, func(s sqlparse.Statement) bool { return s.Meta != "" || t.forServer(s) }) {
		refused, err := answer(second(t.conn.Query(f.SQL)))
		if err != nil {
			return err
		}
		if refused == nil && t.conn.Status == 'I' {
			return nil
		}
		if err := t.rollback(); err != nil {
			return err
		}
	}
	for _, s := range parsed.Statements {
		if s.Meta != "" || t.forServer(s) {
			continue
		}
		refused, err := answer(second(t.conn.Query(s.Text)))
		if err != nil {
			return err
		}
		// Parts of the file may have been saved by its own COMMIT.
		if refused != nil && !slices.Contains([]string{"42P07", "42701", "42710", "42723", "42P06"}, refused.Code) {
			t.note(refused)
			t.broken = true
			t.out.HistoryFailed++
		}
		if t.conn.Status == 'E' {
			if err := t.rollback(); err != nil {
				return err
			}
		}
	}
	return t.rollback()
}

func second[T any](_ T, err error) error { return err }

func (t *tracer) rollback() error {
	if t.conn.Status == 'I' {
		return nil
	}
	return second(t.conn.Query("ROLLBACK"))
}

// forServer reports whether a statement changes the whole server. On one that
// others use as well it is left out.
func (t *tracer) forServer(s sqlparse.Statement) bool {
	if t.throwaway || s.Node == nil {
		return false
	}
	switch s.Node.GetNode().(type) {
	case *pg.Node_CreateRoleStmt, *pg.Node_AlterRoleStmt, *pg.Node_AlterRoleSetStmt, *pg.Node_DropRoleStmt, *pg.Node_GrantRoleStmt,
		*pg.Node_CreatedbStmt, *pg.Node_DropdbStmt, *pg.Node_AlterDatabaseStmt, *pg.Node_AlterDatabaseSetStmt, *pg.Node_AlterDatabaseRefreshCollStmt,
		*pg.Node_CreateTableSpaceStmt, *pg.Node_DropTableSpaceStmt, *pg.Node_AlterSystemStmt, *pg.Node_CreateSubscriptionStmt:
		return true
	}
	return false
}

// snapshot remembers the tables from before the deploy.
func (t *tracer) snapshot() error {
	rows, err := t.conn.Query(`SELECT c.oid, n.nspname || '.' || c.relname, c.relfilenode, coalesce(pg_catalog.pg_stat_get_xact_numscans(c.oid), 0)
FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p', 'm') AND c.oid >= 16384 AND n.nspname <> 'information_schema'`)
	if err != nil {
		return err
	}
	t.known = make(map[string]*relation, len(rows))
	for _, r := range rows {
		t.known[r[0]] = &relation{name: r[1], node: r[2], scans: r[3]}
	}
	return nil
}

const ownLocks = `SELECT l.relation, l.mode, c.relfilenode, coalesce(pg_catalog.pg_stat_get_xact_numscans(l.relation), 0), n.nspname || '.' || c.relname
FROM pg_catalog.pg_locks l LEFT JOIN pg_catalog.pg_class c ON c.oid = l.relation LEFT JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE l.pid = pg_catalog.pg_backend_pid() AND l.locktype = 'relation' AND l.relation >= 16384`

// locks returns what the last statement took on top of what was held before.
func (t *tracer) locks() ([]Lock, error) {
	rows, err := t.conn.Query(ownLocks)
	if err != nil {
		return nil, err
	}
	return t.compare(rows), nil
}

func (t *tracer) compare(rows [][]string) []Lock {
	found := map[string]*Lock{}
	for _, r := range rows {
		rel := t.known[r[0]]
		var mode pgmodel.Mode
		if rel == nil || mode.UnmarshalText([]byte(modeName(r[1]))) != nil {
			continue
		}
		l := found[r[0]]
		if l == nil {
			l = &Lock{Object: rel.name}
			found[r[0]] = l
		}
		if key := [2]string{r[0], r[1]}; !t.held[key] {
			t.held[key] = true
			l.Mode = max(l.Mode, mode)
		}
		// A dropped table has no file any more.
		l.Rewritten = l.Rewritten || r[2] != "" && r[2] != rel.node
		l.Scanned = l.Scanned || r[3] != rel.scans && r[3] != "0"
	}
	for _, r := range rows {
		if rel := t.known[r[0]]; rel != nil {
			rel.node, rel.scans = r[2], r[3]
			if r[4] != "" {
				rel.name = r[4] // it may have a new one
			}
		}
	}
	var out []Lock
	for _, l := range found {
		if l.Mode > pgmodel.NoLock || l.Rewritten || l.Scanned {
			out = append(out, *l)
		}
	}
	slices.SortFunc(out, func(a, b Lock) int { return strings.Compare(a.Object, b.Object) })
	return out
}

var wordStart = regexp.MustCompile(`([a-z])([A-Z])`)

// modeName turns "ShareUpdateExclusiveLock" into "SHARE UPDATE EXCLUSIVE".
func modeName(s string) string {
	return strings.ToUpper(wordStart.ReplaceAllString(strings.TrimSuffix(s, "Lock"), "$1 $2"))
}

// measureFile runs a migration the way its tool does.
func (t *tracer) measureFile(f sources.File, parsed *sqlparse.File) error {
	results := make([]Statement, len(parsed.Statements))
	t.out.Files[f.Path] = results
	t.held = map[[2]string]bool{}
	section, failed := -1, false
	var ours bool // the transaction is ours and not the file's
	end := func() error {
		if !ours || t.conn.Status == 'I' {
			return nil
		}
		ours = false
		refused, err := answer(second(t.conn.Query("COMMIT")))
		if err == nil && refused != nil { // a deferred constraint
			t.broken, failed = true, true
		}
		t.held = map[[2]string]bool{}
		return err
	}
	runnable := 0
	explicit := false
	for _, s := range parsed.Statements {
		if s.Meta == "" {
			runnable++
		}
		explicit = explicit || s.Node.GetTransactionStmt() != nil
	}
	for i, s := range parsed.Statements {
		mode, now := f.ModeAt(s.Start)
		if now != section {
			if err := end(); err != nil {
				return err
			}
			section = now
		}
		if s.Meta != "" || t.forServer(s) {
			continue
		}
		whole := (mode == sources.TxFile || mode == sources.TxSingleSend && runnable > 1) && !explicit && !failed && !t.alone
		if t.conn.Status == 'I' && s.Node.GetTransactionStmt() == nil {
			if _, err := t.conn.Query("BEGIN"); err != nil {
				return err
			}
			ours, t.held = true, map[[2]string]bool{}
		}
		refused, err := answer(second(t.conn.Query(s.Text)))
		if err != nil {
			return err
		}
		r := &results[i]
		if refused != nil && refused.Code == "25001" && ours && !whole {
			// It can't run in a transaction, and the tool doesn't use one.
			if err := t.rollback(); err != nil {
				return err
			}
			ours = false
			if *r, refused, err = t.watched(s.Text); err != nil {
				return err
			}
		}
		if refused != nil {
			r.Err = refused
			r.Unsure, r.Follows = t.judge(refused)
			t.broken = true
			if err := t.rollback(); err != nil {
				return err
			}
			if whole && !failed {
				// The tool stops here and nothing is saved. The rest runs step
				// by step anyway, so that later migrations have their tables.
				failed = true
				if err := t.again(parsed.Statements[:i]); err != nil {
					return err
				}
			}
			ours = false
			continue
		}
		r.Ran = true
		// A query right after BEGIN would be too much for SET TRANSACTION.
		quiet := s.Node.GetTransactionStmt() != nil || s.Node.GetVariableSetStmt() != nil
		if t.conn.Status == 'T' && !r.Watched && !quiet {
			if r.Locks, err = t.locks(); err != nil {
				return err
			}
			if s.Node.GetTruncateStmt() != nil {
				for i := range r.Locks {
					r.Locks[i].Rewritten, r.Locks[i].Scanned = false, false // a new empty file is no work
				}
			}
		}
		if !whole {
			if err := end(); err != nil {
				return err
			}
		}
	}
	if err := end(); err != nil {
		return err
	}
	return t.rollback()
}

// again repeats statements whose transaction was rolled back.
func (t *tracer) again(statements []sqlparse.Statement) error {
	for _, s := range statements {
		if s.Meta != "" || t.forServer(s) || s.Node.GetTransactionStmt() != nil {
			continue
		}
		if _, err := answer(second(t.conn.Query(s.Text))); err != nil {
			return err
		}
	}
	return nil
}

// watched runs a statement outside a transaction, while a second connection
// looks at its locks.
func (t *tracer) watched(sql string) (Statement, *pgwire.Error, error) {
	query := strings.Replace(ownLocks, "pg_catalog.pg_backend_pid()", fmt.Sprint(t.conn.PID), 1)
	var done atomic.Bool
	seen := map[[2]string][]string{}
	finished := make(chan error, 1)
	go func() {
		for !done.Load() {
			rows, err := t.watch.Query(query)
			if err != nil {
				finished <- err
				return
			}
			for _, r := range rows {
				seen[[2]string{r[0], r[1]}] = r
			}
		}
		finished <- nil
	}()
	refused, err := answer(second(t.conn.Query(sql)))
	done.Store(true)
	if err := errors.Join(err, <-finished); err != nil {
		return Statement{}, nil, err
	}
	var rows [][]string
	for _, r := range seen {
		// The other session's scan counts are not visible here.
		rows = append(rows, []string{r[0], r[1], r[2], "0", r[4]})
	}
	t.held = map[[2]string]bool{}
	out := Statement{Ran: refused == nil, Watched: true, Locks: t.compare(rows)}
	t.held = map[[2]string]bool{}
	// Only now other sessions see a new file, as VACUUM FULL writes one.
	old := t.known
	if err := t.snapshot(); err != nil {
		return out, refused, err
	}
	for oid, rel := range t.known {
		switch before := old[oid]; {
		case before == nil:
			delete(t.known, oid) // made by this deploy
		case before.node != rel.node:
			if i := slices.IndexFunc(out.Locks, func(l Lock) bool { return l.Object == rel.name }); i >= 0 {
				out.Locks[i].Rewritten = true
			} else {
				out.Locks = append(out.Locks, Lock{Object: rel.name, Rewritten: true}) // too quick to see the lock
			}
		}
	}
	return out, refused, nil
}

var (
	missingExtension = regexp.MustCompile(`extension "([^"]+)" is not available|could not open extension control file ".*/([^/"]+)\.control"`)
	missingRole      = regexp.MustCompile(`role "([^"]+)" does not exist`)
)

// note writes down what the server lacks.
func (t *tracer) note(e *pgwire.Error) bool {
	var what string
	if m := missingExtension.FindStringSubmatch(e.Message); m != nil {
		what = "extension " + m[1] + m[2]
	} else if m := missingRole.FindStringSubmatch(e.Message); m != nil {
		what = "role " + m[1]
	}
	if what != "" && !slices.Contains(t.out.Missing, what) {
		t.out.Missing = append(t.out.Missing, what)
	}
	return what != ""
}

// judge says how much a failure tells about the migration. unsure means that the
// empty test server may be the cause, follows that an earlier failure is.
func (t *tracer) judge(e *pgwire.Error) (unsure, follows bool) {
	if t.note(e) {
		return true, true // said once, with the server's name
	}
	switch e.Code {
	case "42601", "25001", "55P04": // syntax, transactions and new enum values
		return false, false
	case "42P01", "42703", "42704", "42883", "3F000", // something doesn't exist
		"42501", "P0001": // no permission, or the migration's own RAISE
		return true, t.broken
	}
	return t.broken, t.broken
}

// ImageWithMissing returns a public image with every extension that the server
// lacked, or "".
func (r *Result) ImageWithMissing() string {
	image := ""
	for _, m := range r.Missing {
		name, isExtension := strings.CutPrefix(m, "extension ")
		one := ""
		switch {
		case !isExtension:
		case name == "vector":
			one = fmt.Sprintf("pgvector/pgvector:pg%d", r.Major)
		case name == "timescaledb":
			one = fmt.Sprintf("timescale/timescaledb:latest-pg%d", r.Major)
		case strings.HasPrefix(name, "postgis"):
			one = fmt.Sprintf("postgis/postgis:%d-3.%d", r.Major, 5+max(0, r.Major-17))
		}
		if one == "" || image != "" && image != one {
			return ""
		}
		image = one
	}
	return image
}
