package sqlparse

import "testing"

func TestMeans(t *testing.T) {
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"ALTER TABLE t ADD CHECK ((a > 0))", "alter table t\n  add check (a > 0);", true},
		{"ALTER TABLE t ADD CHECK ((a IN ('x', 'y')) = (b IS NOT NULL))", "ALTER TABLE t ADD CHECK (a IN ('x', 'y') = (b IS NOT NULL))", true},
		{"ALTER TABLE t ADD CHECK ((a OR b) AND c)", "ALTER TABLE t ADD CHECK (a OR b AND c)", false},
		{"ALTER TABLE t ADD CHECK (a = ('x' || b))", "ALTER TABLE t ADD CHECK (a = 'x' || b)", true},
		{"ALTER TABLE t ADD CHECK ((a = 'x') || b)", "ALTER TABLE t ADD CHECK (a = 'x' || b)", false},
		{"CREATE INDEX i ON t (((j -> 'a') ->> 'b'))", "CREATE INDEX i ON t ((j -> 'a' ->> 'b'))", true},
		{"CREATE INDEX i ON t (a)", "CREATE INDEX i ON t USING btree (a)", true},
		{"CREATE INDEX i ON t (a)", "CREATE INDEX i ON t USING hash (a)", false},
		{"CREATE INDEX i ON t (a)", "CREATE INDEX i ON t (a); SELECT 1", false},
		{"CREATE INDEX i ON t (a)", "CREATE INDEX i ON", false},
	} {
		parsed, err := Parse(c.a)
		if err != nil {
			t.Fatal(err)
		}
		if got := Means(c.b, parsed.Statements[0].Node); got != c.same {
			t.Errorf("%s\n%s\n  same = %v, want %v", c.a, c.b, got, c.same)
		}
	}
}
