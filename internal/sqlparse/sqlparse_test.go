package sqlparse

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, src string) *File {
	t.Helper()
	f, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestSplit(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want []string
	}{
		"plain":            {"SELECT 1; SELECT 2;", []string{"SELECT 1", "SELECT 2"}},
		"no final":         {"SELECT 1;\nSELECT 2 -- done\n", []string{"SELECT 1", "SELECT 2"}},
		"only comments":    {"-- nothing\n/* here; */ ;;", nil},
		"empty":            {"", nil},
		"quoted semicolon": {`SELECT 'a;b''c;', "x;""y"; SELECT 2`, []string{`SELECT 'a;b''c;', "x;""y"`, "SELECT 2"}},
		"backslash plain":  {`SELECT 'a\'; SELECT 2`, []string{`SELECT 'a\'`, "SELECT 2"}},
		"escape string":    {`SELECT E'a\';b'; SELECT 2`, []string{`SELECT E'a\';b'`, "SELECT 2"}},
		"dollar":           {"DO $$ BEGIN PERFORM 1; END $$; SELECT 2", []string{"DO $$ BEGIN PERFORM 1; END $$", "SELECT 2"}},
		"dollar tag":       {"DO $a$ x; $$ y; $b$ $a$; SELECT 2", []string{"DO $a$ x; $$ y; $b$ $a$", "SELECT 2"}},
		"dollar in name":   {"SELECT a$b; SELECT c$d", []string{"SELECT a$b", "SELECT c$d"}},
		"nested comment":   {"SELECT /* a /* b; */ c; */ 1; SELECT 2", []string{"SELECT /* a /* b; */ c; */ 1", "SELECT 2"}},
		"line comment":     {"SELECT 1 -- a; b's\n; SELECT 2", []string{"SELECT 1 -- a; b's", "SELECT 2"}},
		"parentheses":      {"CREATE RULE r AS ON DELETE TO t DO (SELECT 1; SELECT 2); SELECT 3", []string{"CREATE RULE r AS ON DELETE TO t DO (SELECT 1; SELECT 2)", "SELECT 3"}},
		"atomic": {"CREATE OR REPLACE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END; SELECT 3",
			[]string{"CREATE OR REPLACE FUNCTION f() RETURNS int BEGIN ATOMIC SELECT CASE WHEN true THEN 1 END; SELECT 2; END", "SELECT 3"}},
		"crlf":  {"SELECT 1;\r\n-- x\r\nSELECT 2;\r\n", []string{"SELECT 1", "SELECT 2"}},
		"begin": {"BEGIN; SELECT 1; COMMIT;", []string{"BEGIN", "SELECT 1", "COMMIT"}},
	} {
		t.Run(name, func(t *testing.T) {
			chunks, _ := split(tc.src)
			var got []string
			for _, c := range chunks {
				got = append(got, strings.TrimSpace(tc.src[c.start:c.end]))
			}
			if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
				t.Errorf("got  %q\nwant %q", got, tc.want)
			}
			for _, s := range mustParse(t, tc.src).Statements {
				if s.Err != nil {
					t.Errorf("PostgreSQL rejects %q: %v", s.Text, s.Err)
				}
			}
		})
	}
}

// psql's own commands and COPY rows must not swallow the SQL after them.
func TestPsqlCommandsAndCopyData(t *testing.T) {
	f := mustParse(t, "\\connect app\nSELECT 1;\nCOPY t FROM stdin;\na;b\t'x\n\\.\nSELECT 2 \\gexec\nSELECT 'a\\b';")
	var got []string
	for _, s := range f.Statements {
		if s.Err != nil {
			t.Errorf("%q: %v", s.Text, s.Err)
		}
		got = append(got, s.Kind)
	}
	if want := `psql \connect, SELECT, COPY, SELECT, psql \gexec, SELECT`; strings.Join(got, ", ") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(got, ", "), want)
	}
	if s := f.Statements[5]; s.Line != 7 {
		t.Errorf("last statement on line %d", s.Line)
	}
}

func TestParsePositionsAndKinds(t *testing.T) {
	src := "\ufeff-- şema değişikliği\r\n" +
		"CREATE INDEX CONCURRENTLY i ON orders (user_id);\r\n" +
		"\r\n" +
		"ALTER TABLE users DROP COLUMN \"eski_açıklama\";\r\n" +
		"ALTER TABLE users RENAME COLUMN a TO b;\r\n" +
		"DROP TABLE x;\r\n" +
		"SET lock_timeout = '2s';\r\n" +
		"CREATE POLICY p ON t USING (true);\r\n"
	f := mustParse(t, src)
	want := []struct {
		line int
		kind string
	}{{2, "CREATE INDEX"}, {4, "ALTER TABLE"}, {5, "ALTER TABLE"}, {6, "DROP TABLE"}, {7, "SET"}, {8, "CREATE POLICY"}}
	if len(f.Statements) != len(want) {
		t.Fatalf("got %d statements, want %d", len(f.Statements), len(want))
	}
	for i, w := range want {
		s := f.Statements[i]
		if s.Line != w.line || s.Kind != w.kind || s.Err != nil {
			t.Errorf("statement %d: line %d kind %q err %v, want line %d kind %q", i, s.Line, s.Kind, s.Err, w.line, w.kind)
		}
		if !strings.HasPrefix(src[s.Start:], s.Text) {
			t.Errorf("statement %d: Start %d does not point at its text", i, s.Start)
		}
	}
	if !f.Statements[0].Node.GetIndexStmt().GetConcurrent() {
		t.Error("CONCURRENTLY was lost")
	}
	if len(f.Comments) != 1 || f.Comments[0].Text != "-- şema değişikliği" || f.Comments[0].Line != 1 {
		t.Errorf("comments = %+v", f.Comments)
	}
}

// A statement the parser rejects must stay visible and must not take the
// statements around it down.
func TestParseFailsClosed(t *testing.T) {
	f := mustParse(t, "SELECT 1;\nALTER TABLE şşş\n  ADD KOLUMN x int;\nSELECT 2;")
	bad := f.Unparsed()
	if len(f.Statements) != 3 || len(bad) != 1 || f.Statements[2].Kind != "SELECT" {
		t.Fatalf("statements=%d unparsed=%d", len(f.Statements), len(bad))
	}
	if bad[0].Line != 2 || bad[0].ErrLine != 3 || bad[0].Kind != "" {
		t.Errorf("line=%d errLine=%d kind=%q err=%v", bad[0].Line, bad[0].ErrLine, bad[0].Kind, bad[0].Err)
	}
	for _, src := range []string{"SELECT 'never closed; SELECT 2;", "SELECT 1\x00; DROP TABLE t", "SELECT '\xff'", "SELECT 1;\n\u00a0", "SELECT 1\u00a0"} {
		if f := mustParse(t, src); len(f.Unparsed()) == 0 {
			t.Errorf("%q was reported as analyzed", src)
		}
	}
}

func TestParseConcurrently(t *testing.T) {
	t.Parallel()
	for range 8 {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			for range 50 {
				if f, err := Parse("ALTER TABLE a ADD COLUMN b int; SELEKT;"); err != nil || len(f.Unparsed()) != 1 {
					t.Errorf("err=%v", err)
					return
				}
			}
		})
	}
}

func FuzzSplit(f *testing.F) {
	for _, s := range []string{"SELECT 1;", "$a$;$a$", "/*/**/", "E'\\", "'", "$", "((;", "create function begin atomic end;", " \u00a0", "SELECT 1;\n\u00a0/**/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		chunks, comments := split(src)
		last := 0
		for _, c := range chunks {
			if c.start < last || c.end < c.start || c.end > len(src) {
				t.Fatalf("bad chunk %+v after %d", c, last)
			}
			last = c.end
		}
		for _, c := range comments {
			if !strings.HasPrefix(src[c.Start:], c.Text) {
				t.Fatalf("comment %q is not at %d", c.Text, c.Start)
			}
		}
	})
}

func BenchmarkParse(b *testing.B) {
	if _, err := Parse("SELECT 1"); err != nil { // start the parser
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := Parse("ALTER TABLE orders ADD COLUMN note text DEFAULT now();"); err != nil {
			b.Fatal(err)
		}
	}
}
