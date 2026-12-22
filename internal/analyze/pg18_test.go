package analyze

import (
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/sources"
)

// What PostgreSQL 18 brought, on top of the usual schema.
func TestPostgres18(t *testing.T) {
	schema := base + `ALTER TABLE orders ADD CONSTRAINT owner FOREIGN KEY (user_id) REFERENCES users (id) NOT ENFORCED;
ALTER TABLE users ADD CONSTRAINT name_there NOT NULL name NOT VALID;`
	for _, c := range []struct{ sql, want, fix string }{
		{"ALTER TABLE users ALTER COLUMN age SET NOT NULL", "set-not-null", "ALTER TABLE users ADD CONSTRAINT users_age_not_null NOT NULL age NOT VALID;\nALTER TABLE users VALIDATE CONSTRAINT users_age_not_null;"},
		{"ALTER TABLE users ADD CONSTRAINT c NOT NULL age", "set-not-null", "NOT NULL age NOT VALID"},
		{"ALTER TABLE users ADD CONSTRAINT c NOT NULL age NOT VALID", "", ""},
		{"ALTER TABLE users VALIDATE CONSTRAINT name_there; ALTER TABLE users ALTER COLUMN name SET NOT NULL", "", ""},
		{"ALTER TABLE users ALTER COLUMN name SET NOT NULL", "set-not-null", ""}, // not valid yet, so it proves nothing
		{"ALTER TABLE users ADD COLUMN next int GENERATED ALWAYS AS (age + 1)", "", ""},
		{"ALTER TABLE users ADD COLUMN next int GENERATED ALWAYS AS (age + 1) VIRTUAL; ALTER TABLE users ALTER COLUMN next SET EXPRESSION AS (age + 2)", "", ""},
		{"ALTER TABLE users ADD COLUMN next int GENERATED ALWAYS AS (age + 1) STORED", "generated-or-identity-rewrite", ""},
		{"ALTER TABLE users ADD CONSTRAINT c CHECK (age > 0) NOT ENFORCED", "", ""},
		{"ALTER TABLE orders ADD FOREIGN KEY (user_id) REFERENCES users (id) NOT ENFORCED", "", ""},
		{"ALTER TABLE orders ALTER CONSTRAINT owner ENFORCED", "constraint-enforced-in-one-step", ""},
		{"ALTER TABLE orders ALTER CONSTRAINT owner NOT ENFORCED", "", ""},
	} {
		findings := onlyLocks(checkOn(t, schema, "sql", sources.TxUnknown, "18", t2+c.sql))
		if got := strings.Join(ruleIDs(findings), " "); got != c.want {
			t.Errorf("%s\n  got  %q\n  want %q", c.sql, got, c.want)
			continue
		}
		if c.fix != "" && (findings[0].Fix == nil || !strings.Contains(findings[0].Fix.SQL, c.fix)) {
			t.Errorf("%s\n  fix %+v lacks %q", c.sql, findings[0].Fix, c.fix)
		}
	}
	// An older or unknown server doesn't know the short form.
	for _, version := range []string{"", "17"} {
		if f := onlyLocks(checkSQL(t, "sql", "", version, t2+"ALTER TABLE users ALTER COLUMN age SET NOT NULL")); len(f) != 1 || !strings.Contains(f[0].Fix.SQL, "CHECK (age IS NOT NULL) NOT VALID") {
			t.Errorf("version %q: %+v", version, f)
		}
	}
}

func TestNeedsNewerPostgres(t *testing.T) {
	for _, c := range []struct {
		version, sql, evidence string
	}{
		{"14", "MERGE INTO users u USING orders o ON u.id = o.user_id WHEN MATCHED THEN DELETE", "MERGE needs PostgreSQL 15; the migrations run on 14"},
		{"15", "MERGE INTO users u USING orders o ON u.id = o.user_id WHEN MATCHED THEN DELETE", ""},
		{"17", "ALTER TABLE users ADD COLUMN k uuid DEFAULT uuidv7()", "uuidv7() needs PostgreSQL 18"},
		{"", "ALTER TABLE users ADD COLUMN k uuid DEFAULT uuidv7()", ""}, // nobody said which version it is
	} {
		var got string
		for _, f := range checkSQL(t, "sql", "", c.version, c.sql) {
			if f.RuleID == "needs-newer-postgres" || f.RuleID == "process.needs-newer-postgres" {
				got = f.Evidence
			}
		}
		if c.evidence == "" && got != "" || !strings.Contains(got, c.evidence) {
			t.Errorf("PostgreSQL %s: %s: %q, want %q", c.version, c.sql, got, c.evidence)
		}
	}
}
