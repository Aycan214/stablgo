package pgmodel

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/catalog"
)

const featureSchema = `CREATE TABLE a (id bigint PRIMARY KEY, x int, t text, j jsonb, g int GENERATED ALWAYS AS (1) STORED, r int4range);
CREATE TABLE b (id bigint PRIMARY KEY, a_id bigint CONSTRAINT b_a REFERENCES a (id), x int);
CREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER t BEFORE INSERT ON a FOR EACH ROW EXECUTE FUNCTION f();
CREATE EXTENSION btree_gist;
`

// features holds a statement for every entry, with the first version that
// accepts it. 12 stands for "always worked".
var features = []struct {
	since int
	sql   string
}{
	{15, "MERGE INTO a USING b ON a.id = b.a_id WHEN MATCHED THEN UPDATE SET x = b.x"},
	{17, "MERGE INTO a USING b ON a.id = b.a_id WHEN MATCHED THEN UPDATE SET x = b.x RETURNING a.id"},
	{17, "MERGE INTO a USING b ON a.id = b.a_id WHEN NOT MATCHED BY SOURCE THEN DELETE"},
	{15, "ALTER TABLE a ADD CONSTRAINT u UNIQUE NULLS NOT DISTINCT (x)"},
	{15, "CREATE UNIQUE INDEX i ON a (x) NULLS NOT DISTINCT"},
	{15, "ALTER TABLE b ADD FOREIGN KEY (a_id) REFERENCES a (id) ON DELETE SET NULL (a_id)"},
	{12, "ALTER TABLE a ADD COLUMN y int GENERATED ALWAYS AS (x + 1) STORED"},
	{18, "ALTER TABLE a ADD COLUMN y int GENERATED ALWAYS AS (x + 1) VIRTUAL"},
	{18, "ALTER TABLE a ADD COLUMN y int GENERATED ALWAYS AS (x + 1)"},
	{18, "ALTER TABLE a ADD CONSTRAINT n NOT NULL x"},
	{18, "ALTER TABLE a ADD CONSTRAINT c CHECK (x > 0) NOT ENFORCED"},
	{18, "ALTER TABLE a ADD COLUMN y int CHECK (y > 0) NOT ENFORCED"},
	{18, "ALTER TABLE b ALTER CONSTRAINT b_a NOT ENFORCED"},
	{18, "ALTER TABLE a ADD CONSTRAINT o UNIQUE (id, r WITHOUT OVERLAPS)"},
	{14, "CREATE TABLE c (t text COMPRESSION pglz)"},
	{14, "ALTER TABLE a ALTER COLUMN t SET COMPRESSION pglz"},
	{16, "CREATE TABLE c (t text STORAGE EXTERNAL)"},
	{13, "ALTER TABLE a ALTER COLUMN g DROP EXPRESSION"},
	{17, "ALTER TABLE a ALTER COLUMN g SET EXPRESSION AS (2)"},
	{15, "ALTER TABLE a SET ACCESS METHOD heap"},
	{14, "CREATE OR REPLACE TRIGGER t BEFORE INSERT ON a FOR EACH ROW EXECUTE FUNCTION f()"},
	{14, "CREATE FUNCTION h() RETURNS int LANGUAGE sql RETURN 1"},
	{14, "CREATE STATISTICS s ON (x + 1) FROM a"},
	{15, "CREATE VIEW v WITH (security_invoker = true) AS SELECT * FROM a"},
	{12, "CREATE VIEW v WITH (security_barrier = true) AS SELECT * FROM a"},
	{13, "CREATE TABLE c AS SELECT * FROM a ORDER BY x FETCH FIRST 1 ROW WITH TIES"},
	{14, "CREATE VIEW v AS SELECT x FROM a GROUP BY DISTINCT ROLLUP (x), ROLLUP (x)"},
	{14, "CREATE TABLE c AS WITH RECURSIVE r (n) AS (SELECT 1 UNION ALL SELECT n FROM r) CYCLE n SET c USING p SELECT n FROM r"},
	{16, "CREATE TABLE c AS SELECT * FROM (SELECT 1 AS one)"},
	{16, "CREATE VIEW v AS SELECT JSON_OBJECT('a': 1) AS o"},
	{16, "CREATE VIEW v AS SELECT t IS JSON AS o FROM a"},
	{17, "CREATE VIEW v AS SELECT JSON_VALUE(j, '$.a') AS o FROM a"},
	{17, "CREATE VIEW v AS SELECT q.* FROM a, JSON_TABLE(j, '$[*]' COLUMNS (n int PATH '$.n')) q"},
	{17, "CREATE VIEW v AS SELECT JSON_SCALAR(1) AS o"},
	{14, "ALTER TABLE a ALTER COLUMN x SET DEFAULT bit_count('\\x01'::bytea)"},
	{16, "CREATE VIEW v AS SELECT any_value(x) AS o FROM a"},
	{17, "ALTER TABLE a ALTER COLUMN t SET DEFAULT to_bin(5)"},
	{18, "ALTER TABLE a ADD COLUMN u uuid DEFAULT uuidv7()"},
	{15, "ALTER TABLE a ADD CONSTRAINT c CHECK (regexp_like(t, 'x'))"},
	{14, "CREATE VIEW v AS SELECT date_bin('15 minutes', now(), timestamptz '2020-01-01') AS d"},
	{12, "CREATE INDEX i ON a (x) INCLUDE (t)"},
	{12, "UPDATE a SET x = 1 WHERE id = 2"},
}

func TestFeatures(t *testing.T) {
	cat := catalog.New()
	for _, s := range parse(t, featureSchema).Statements {
		cat.Apply(s.Node, "0.sql")
	}
	for _, c := range features {
		if got := max(12, Newest(parse(t, c.sql).Statements[0], cat).Since); got != c.since {
			t.Errorf("%s\n  needs %d, want %d", c.sql, got, c.since)
		}
	}
	for sql, want := range map[string]int{"REINDEX (CONCURRENTLY) TABLE a": 14, "REINDEX TABLE CONCURRENTLY a": 0, "ALTER TABLE p DETACH PARTITION q CONCURRENTLY": 14} {
		if got := Newest(parse(t, sql).Statements[0], cat).Since; got != want {
			t.Errorf("%s needs %d, want %d", sql, got, want)
		}
	}
	// A project's own function of the same name works everywhere.
	cat.Apply(parse(t, "CREATE FUNCTION uuidv7() RETURNS uuid LANGUAGE sql AS 'SELECT NULL::uuid'").Statements[0].Node, "1.sql")
	if got := Newest(parse(t, "ALTER TABLE a ADD COLUMN u uuid DEFAULT uuidv7()").Statements[0], cat); got.Since != 0 {
		t.Errorf("%+v", got)
	}
}

// Every server has to accept what it is said to know, and refuse the rest.
func TestFeaturesAgainstPostgres(t *testing.T) {
	servers := os.Getenv("STABLGO_PSQL")
	if servers == "" {
		t.Skip("STABLGO_PSQL is not set")
	}
	for _, server := range strings.Split(servers, ";") {
		t.Run(server, func(t *testing.T) {
			t.Parallel()
			psql := func(db, script string) string {
				args := append(strings.Fields(server), "-X", "-q", "-A", "-t", "-d", db)
				cmd := exec.Command(args[0], args[1:]...)
				cmd.Stdin = strings.NewReader(script)
				out, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(string(out))
			}
			num, err := strconv.Atoi(psql("postgres", "SHOW server_version_num;"))
			if err != nil {
				t.Fatal(err)
			}
			version := num / 10000
			psql("postgres", "DROP DATABASE IF EXISTS stablgo_features;\nCREATE DATABASE stablgo_features;")
			defer psql("postgres", "DROP DATABASE stablgo_features;")
			var script strings.Builder
			script.WriteString(featureSchema)
			for i, c := range features {
				fmt.Fprintf(&script, "BEGIN;\n%s;\n\\if :ERROR\n\\echo %d no :LAST_ERROR_MESSAGE\n\\else\n\\echo %d yes\n\\endif\nROLLBACK;\n", c.sql, i, i)
			}
			for _, line := range strings.Split(psql("stablgo_features", script.String()), "\n") {
				f := strings.SplitN(line, " ", 3)
				i, err := strconv.Atoi(f[0])
				if err != nil {
					continue // rows of a statement
				}
				if accepted := f[1] == "yes"; accepted != (version >= features[i].since) {
					t.Errorf("PostgreSQL %d, since %d: %s\n  %s", version, features[i].since, features[i].sql, line)
				}
			}
		})
	}
}
