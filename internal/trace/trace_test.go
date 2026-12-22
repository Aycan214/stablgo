package trace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

func TestModeName(t *testing.T) {
	for in, want := range map[string]pgmodel.Mode{"AccessShareLock": pgmodel.AccessShare, "ShareUpdateExclusiveLock": pgmodel.ShareUpdateExclusive,
		"ShareRowExclusiveLock": pgmodel.ShareRowExclusive, "ExclusiveLock": pgmodel.Exclusive, "AccessExclusiveLock": pgmodel.AccessExclusive} {
		var got pgmodel.Mode
		if err := got.UnmarshalText([]byte(modeName(in))); err != nil || got != want {
			t.Errorf("%s = %s (%v), want %s", in, got, err, want)
		}
	}
}

func TestServerNames(t *testing.T) {
	for name, ok := range map[string]bool{"postgres:17-alpine": true, "pgvector/pgvector:pg17": true, "ghcr.io/immich-app/postgres:16@sha256:" + strings.Repeat("a", 64): true,
		"localhost:5000/pg": true, "--privileged": false, "-v /:/x postgres": false, "postgres:17 --privileged": false, "": false} {
		if imageName.MatchString(name) != ok {
			t.Errorf("%q: %v", name, !ok)
		}
	}
	if _, err := Start(context.Background(), "--privileged", 17, "", func(string) {}); err == nil || !strings.Contains(err.Error(), "must be docker") {
		t.Error(err)
	}
}

func TestImageWithMissing(t *testing.T) {
	for in, want := range map[string]string{"extension vector": "pgvector/pgvector:pg17", "extension postgis,extension postgis_topology": "postgis/postgis:17-3.5",
		"extension timescaledb": "timescale/timescaledb:latest-pg17", "extension vector,extension pg_jsonschema": "", "role x": "", "extension vector,extension postgis": ""} {
		if got := (&Result{Major: 17, Missing: strings.Split(in, ",")}).ImageWithMissing(); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// start returns the server in STABLGO_TEST_DB, which these tests need.
func start(t *testing.T) *Server {
	t.Helper()
	url := os.Getenv("STABLGO_TEST_DB")
	if url == "" {
		t.Skip("STABLGO_TEST_DB is not set")
	}
	s, err := Start(context.Background(), url, 17, "", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	return s
}

func files(mode sources.TxMode, sql ...string) sources.Set {
	var set sources.Set
	for i, s := range sql {
		name := fmt.Sprintf("%d.sql", i)
		set.Files = append(set.Files, sources.File{Path: name, Abs: name, Tool: "sql", SQL: s, Sections: []sources.Section{{Mode: mode}}})
	}
	return set
}

func TestTrace(t *testing.T) {
	s := start(t)
	const schema = `CREATE TABLE a (id bigint PRIMARY KEY, x int); CREATE TABLE b (id bigint, a_id bigint);
CREATE FUNCTION f() RETURNS void LANGUAGE sql AS 'ALTER TABLE a ADD COLUMN y int';`
	result := func(mode sources.TxMode, sql string) []string {
		t.Helper()
		set := files(mode, schema, sql)
		r, err := Run(context.Background(), &Server{Name: s.Name, Version: s.Version, Major: s.Major, cfg: s.cfg}, set, func(f sources.File) bool { return f.Path == "1.sql" }, true)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range r.Files["1.sql"] {
			line := "ran"
			if !x.Ran {
				line = "left out"
			}
			if x.Err != nil {
				line = "error " + x.Err.Code
				if x.Follows {
					line += " follows"
				}
				if x.Unsure {
					line += " unsure"
				}
			}
			for _, l := range x.Locks {
				line += fmt.Sprintf(" %s:%s", l.Object, l.Mode)
				if l.Scanned {
					line += ":scanned"
				}
				if l.Rewritten {
					line += ":rewritten"
				}
			}
			out = append(out, line)
		}
		c := newTracer(s)
		if err := clean(c); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct {
		mode sources.TxMode
		sql  string
		want []string
	}{
		{sources.TxFile, "ALTER TABLE a ALTER COLUMN x TYPE bigint; ALTER TABLE a ADD CHECK (x > 0)",
			[]string{"ran public.a:ACCESS EXCLUSIVE:scanned:rewritten", "ran public.a::scanned"}},
		{sources.TxNone, "ALTER TABLE a ADD COLUMN z int; CREATE INDEX i ON a (x)",
			[]string{"ran public.a:ACCESS EXCLUSIVE", "ran public.a:SHARE:scanned"}},
		{sources.TxNone, "SELECT f()", []string{"ran public.a:ACCESS EXCLUSIVE"}},
		{sources.TxNone, "CREATE TABLE c (id int); ALTER TABLE c ADD COLUMN d int", []string{"ran", "ran"}}, // new in this deploy
		{sources.TxNone, "TRUNCATE a", []string{"ran public.a:ACCESS EXCLUSIVE"}},
		{sources.TxNone, "VACUUM FULL a", []string{"rewritten"}},
		{sources.TxUnknown, "BEGIN; SET TRANSACTION ISOLATION LEVEL SERIALIZABLE; ALTER TABLE a ADD z int; COMMIT", []string{"ran", "ran", "ran public.a:ACCESS EXCLUSIVE", "ran"}},
		{sources.TxFile, "CREATE INDEX CONCURRENTLY i ON a (x)", []string{"error 25001"}},
		{sources.TxSingleSend, "ALTER TABLE a ADD z int; CREATE INDEX CONCURRENTLY i ON a (x)", []string{"ran public.a:ACCESS EXCLUSIVE", "error 25001"}},
		{sources.TxNone, "ALTER TABEL a ADD z int", []string{"error 42601"}},
		{sources.TxNone, "ALTER TABLE nothing ADD z int; ALTER TABLE nothing ADD y int; ALTER TABLE a ADD z int", []string{"error 42P01 unsure", "error 42P01 follows unsure", "ran public.a:ACCESS EXCLUSIVE"}},
		{sources.TxFile, "CREATE TABLE d (id int); SELECT 1/0; INSERT INTO d VALUES (1)", []string{"ran", "error 22012", "ran"}},
		{sources.TxNone, "COPY a FROM STDIN", []string{"error 57014"}},
		{sources.TxNone, "ALTER SYSTEM SET work_mem = '1MB'; CREATE ROLE stablgo_never", []string{"left out", "left out"}}, // belongs to the whole server
	} {
		got := result(c.mode, c.sql)
		if c.sql == "VACUUM FULL a" && strings.HasSuffix(got[0], ":rewritten") {
			got[0] = "rewritten" // the lock itself may be gone before anyone sees it
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s, %s\n  got  %q\n  want %q", c.mode, c.sql, got, c.want)
		}
	}
	// A concurrent build is seen from outside.
	if got := result(sources.TxNone, "CREATE INDEX CONCURRENTLY i ON a (x)"); len(got) != 1 || !strings.HasPrefix(got[0], "ran") || strings.Contains(got[0], "SHARE:") {
		t.Errorf("%q", got)
	}
}

// clean empties the database for the next case.
func clean(t *tracer) error {
	r, err := newTracer(t.Server).run(context.Background(), files(sources.TxNone, "DROP SCHEMA public CASCADE; CREATE SCHEMA public"), func(sources.File) bool { return false }, true)
	if err == nil && r.HistoryFailed > 0 {
		err = fmt.Errorf("the database is not clean")
	}
	return err
}

// TestModelOnProject runs every migration of a real project, each statement in
// a transaction of its own, and compares the locks with the model.
func TestModelOnProject(t *testing.T) {
	dir := os.Getenv("STABLGO_TEST_MIGRATIONS")
	if dir == "" {
		t.Skip("STABLGO_TEST_MIGRATIONS is not set")
	}
	s := start(t)
	set, err := sources.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tr := newTracer(s)
	tr.throwaway, tr.alone = true, true // a test server may get the missing roles
	r, err := tr.run(ctx, set, func(sources.File) bool { return true }, false)
	if err != nil {
		t.Fatal(err)
	}
	cat := catalog.New()
	same, different := 0, 0
	for _, f := range set.Files {
		parsed, err := sqlparse.Parse(f.SQL)
		if err != nil {
			t.Fatal(err)
		}
		cat.StartFile()
		// In a transaction of its own a file may hold the lock already.
		explicit := slices.ContainsFunc(parsed.Statements, func(s sqlparse.Statement) bool { return s.Node.GetTransactionStmt() != nil })
		for i, st := range parsed.Statements {
			if st.Node == nil {
				continue
			}
			got := r.Of(f.Path, i)
			expected := map[string]pgmodel.Mode{}
			rewrites := map[string]bool{}
			for _, a := range pgmodel.Actions(st, cat, s.Major) {
				for _, e := range a.Effects {
					expected[e.Object] = max(expected[e.Object], e.Lock)
					rewrites[e.Object] = rewrites[e.Object] || e.Work == pgmodel.Rewrite
				}
			}
			cat.Apply(st.Node, f.Path)
			if !got.Ran {
				continue
			}
			for _, l := range got.Locks {
				switch want := expected[l.Object]; {
				case (got.Watched || explicit) && l.Mode <= want, !l.Mode.BlocksWrites() && want == pgmodel.NoLock:
				case l.Mode != want || l.Rewritten != rewrites[l.Object]:
					different++
					sql := strings.Join(strings.Fields(st.Text), " ")
					t.Errorf("%s:%d %s\n  %s: the model says %s, rewritten %v; the server %s, rewritten %v", filepath.Base(filepath.Dir(f.Path))+"/"+filepath.Base(f.Path), st.Line, sql[:min(len(sql), 140)],
						l.Object, want, rewrites[l.Object], l.Mode, l.Rewritten)
				default:
					same++
				}
			}
		}
	}
	ran, failed := r.Ran()
	t.Logf("PostgreSQL %s: %d statements ran, %d failed; %d locks as expected, %d not. Missing: %v", s.Version, ran, failed, same, different, r.Missing)
}
