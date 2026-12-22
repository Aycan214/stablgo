package pgmodel

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Aycan214/stablgo/internal/catalog"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// The model is compared with real servers: every command below runs on
// PostgreSQL, and the locks it takes and the work it does have to be the ones
// locks.json and actions.go say.
//
// STABLGO_PSQL holds the psql commands to use, separated by semicolons:
//
//	docker run -d --name pg17 -e POSTGRES_HOST_AUTH_METHOD=trust postgres:17-alpine
//	STABLGO_PSQL="docker exec -i pg17 psql -U postgres" go test ./internal/pgmodel
//
// The test writes to databases of its own, stablgo_locks and stablgo_probe.

// liveSchema runs on every version. Each table has 1000 rows, so a command that
// reads them all can be told from one that doesn't.
const liveSchema = `
CREATE EXTENSION citext;
CREATE EXTENSION btree_gist;
CREATE TABLE users (id bigint PRIMARY KEY, email varchar(100), name text, age int, nick text NOT NULL DEFAULT 'x', note text, CONSTRAINT note_set CHECK (note IS NOT NULL));
ALTER TABLE users ADD CONSTRAINT age_ok CHECK (age > 0) NOT VALID;
CREATE TABLE orders (id bigint PRIMARY KEY, user_id bigint CONSTRAINT orders_user REFERENCES users (id), buyer_id bigint, total numeric(10,2), status varchar(20),
	due timestamp, code text, span int4range, twice int GENERATED ALWAYS AS (2) STORED, CONSTRAINT code_key UNIQUE (code));
ALTER TABLE orders ADD CONSTRAINT orders_buyer FOREIGN KEY (buyer_id) REFERENCES users (id) NOT VALID;
CREATE INDEX orders_status_idx ON orders (status);
CREATE UNIQUE INDEX orders_total_key ON orders (total);
CREATE TABLE plain (a int, b int NOT NULL, c text);
CREATE UNIQUE INDEX plain_a ON plain (a);
CREATE UNIQUE INDEX plain_b ON plain (b);
CREATE TABLE child (a int, b int NOT NULL, c text);
CREATE TABLE logs (id bigint, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE logs_1 PARTITION OF logs FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
CREATE TABLE logs_rest PARTITION OF logs DEFAULT;
CREATE TABLE logs_2 (id bigint, at date NOT NULL);
CREATE TABLE logs_3 (id bigint, at date NOT NULL, CONSTRAINT fits CHECK (at >= '2026-03-01' AND at < '2026-04-01'));
CREATE TABLE events (id bigint, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE events_1 PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
CREATE TABLE events_2 (id bigint, at date NOT NULL);
CREATE TABLE events_3 (id bigint, at date NOT NULL, CONSTRAINT fits CHECK (at >= '2026-03-01' AND at < '2026-04-01'));
CREATE TABLE days (id bigint, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE days_1 PARTITION OF days FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
CREATE INDEX days_1_id ON days_1 (id);
CREATE TABLE vips (code varchar(10) PRIMARY KEY CHECK (length(code) < 100));
CREATE TABLE vip_orders (code varchar(10) REFERENCES vips CHECK (length(code) < 100));
CREATE TABLE lines (id bigint, order_id bigint REFERENCES orders (id));
CREATE TABLE codes (code varchar(10) PRIMARY KEY, label varchar(10));
CREATE TABLE coded (id bigint, code varchar(10) REFERENCES codes);
CREATE INDEX coded_code ON coded (code);
CREATE TABLE kinds (t time(3), z timestamptz(3), bits varbit(8), addr cidr, fixed char(5), list text[], doc json, day date, gap interval);
CREATE TABLE parts (a varchar(10), b varchar(10), c varchar(10), d varchar(10), e varchar(10), f varchar(10), g varchar(10), state varchar(10), CONSTRAINT d_ok CHECK (length(d) < 100));
ALTER TABLE parts ADD CONSTRAINT e_ok CHECK (length(e) < 100) NOT VALID;
CREATE INDEX parts_a ON parts (a) WHERE state = 'open';
CREATE INDEX parts_b ON parts (lower(b));
CREATE INDEX parts_c ON parts (c);
CREATE INDEX parts_g ON parts (g) INCLUDE (f);
CREATE INDEX child_words ON child USING gin (to_tsvector('simple', c));
CREATE INDEX child_sum ON child ((a + b));
CREATE DOMAIN positive AS int CHECK (VALUE > 0);
CREATE SCHEMA other;
CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER touched BEFORE UPDATE ON plain FOR EACH ROW EXECUTE FUNCTION touch();
CREATE POLICY mine ON plain USING (a > 0);
CREATE RULE quiet AS ON DELETE TO child DO INSTEAD NOTHING;
CREATE MATERIALIZED VIEW stats AS SELECT g AS a FROM generate_series(1, 1000) g;
CREATE UNIQUE INDEX stats_a ON stats (a);
CREATE FUNCTION steady() RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT 1';
CREATE FUNCTION shaky() RETURNS int LANGUAGE plpgsql AS $$ BEGIN RETURN 1; END $$;
`

// liveSchema18 comes on top from PostgreSQL 18 on.
const liveSchema18 = `
ALTER TABLE users ADD CONSTRAINT name_there NOT NULL name NOT VALID;
CREATE TABLE modern (id bigint, half int, twice int GENERATED ALWAYS AS (half * 2) VIRTUAL, owner bigint CONSTRAINT modern_owner REFERENCES users (id) NOT ENFORCED);
`

const liveRows = `
INSERT INTO codes SELECT g, g FROM generate_series(1, 1000) g;
INSERT INTO coded SELECT g, g FROM generate_series(1, 1000) g;
INSERT INTO users SELECT g, 'a' || g, 'n', 1, 'x', 'n' FROM generate_series(1, 1000) g;
INSERT INTO orders (id, user_id, buyer_id, total, status, due, code, span) SELECT g, g, g, g, 's', now(), g, int4range(g, g + 1) FROM generate_series(1, 1000) g;
INSERT INTO days SELECT g, '2026-01-05' FROM generate_series(1, 1000) g;
INSERT INTO vips SELECT g FROM generate_series(1, 1000) g;
INSERT INTO vip_orders SELECT g FROM generate_series(1, 1000) g;
INSERT INTO parts SELECT g, g, g, g, g, g, g, 'open' FROM generate_series(1, 1000) g;
INSERT INTO plain SELECT g, g, 'c' FROM generate_series(1, 1000) g;
INSERT INTO child SELECT g, g, 'c' FROM generate_series(1, 1000) g;
INSERT INTO logs SELECT g, '2026-01-05' FROM generate_series(1, 1000) g;
INSERT INTO logs SELECT g, '2020-01-05' FROM generate_series(1, 1000) g;
INSERT INTO logs_2 SELECT g, '2026-02-05' FROM generate_series(1, 1000) g;
INSERT INTO logs_3 SELECT g, '2026-03-05' FROM generate_series(1, 1000) g;
INSERT INTO events SELECT g, '2026-01-05' FROM generate_series(1, 1000) g;
INSERT INTO events_2 SELECT g, '2026-02-05' FROM generate_series(1, 1000) g;
INSERT INTO events_3 SELECT g, '2026-03-05' FROM generate_series(1, 1000) g;
INSERT INTO kinds SELECT '10:00', now(), '1', '10.0.0.0/8', 'x', '{a}', '{}', now(), '1 day' FROM generate_series(1, 1000) g;
INSERT INTO lines SELECT g, g FROM generate_series(1, 1000) g;
ANALYZE;
`

const liveRows18 = "INSERT INTO modern (id, half, owner) SELECT g, g, g FROM generate_series(1, 1000) g;\n"

// liveCase is a command. since is the first version that has it.
type liveCase struct {
	since int
	sql   string
	undo  string // for commands that can't be rolled back
}

// inTransaction is rolled back after each command.
var inTransaction = []liveCase{
	{sql: "CREATE INDEX i ON orders (due)"},
	{sql: "CREATE UNIQUE INDEX i ON orders (due, id)"},
	{sql: "DROP INDEX orders_status_idx"},
	{sql: "REINDEX TABLE orders"},
	{sql: "REINDEX INDEX orders_status_idx"},

	{sql: "ALTER TABLE orders ADD COLUMN x int"},
	{sql: "ALTER TABLE orders ADD COLUMN x int NOT NULL DEFAULT 5"},
	{sql: "ALTER TABLE orders ADD COLUMN x timestamptz DEFAULT now()"},
	{sql: "ALTER TABLE orders ADD COLUMN x int DEFAULT steady()"},
	{sql: "ALTER TABLE orders ADD COLUMN x int DEFAULT shaky()"},
	{sql: "ALTER TABLE orders ADD COLUMN x float8 DEFAULT random()"},
	{sql: "ALTER TABLE orders ADD COLUMN x uuid DEFAULT gen_random_uuid()", since: 13},
	{sql: "ALTER TABLE orders ADD COLUMN x bigserial"},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint GENERATED ALWAYS AS IDENTITY"},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint GENERATED ALWAYS AS (id + 1) STORED"},
	{sql: "ALTER TABLE orders ADD COLUMN x positive"},
	{sql: "ALTER TABLE orders ADD COLUMN x int CHECK (x > 0)"},
	{sql: "ALTER TABLE orders ADD COLUMN x int DEFAULT 1 CHECK (x > 0)"},
	{sql: "ALTER TABLE orders ADD COLUMN x text UNIQUE"},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint REFERENCES users (id)"},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint DEFAULT 1 REFERENCES users (id)"},
	{sql: "ALTER TABLE plain ADD COLUMN x bigserial PRIMARY KEY"},

	{sql: "ALTER TABLE orders DROP COLUMN total"},
	{sql: "ALTER TABLE orders DROP COLUMN user_id"},
	{sql: "ALTER TABLE orders ALTER COLUMN total SET DEFAULT 1"},
	{sql: "ALTER TABLE users ALTER COLUMN nick DROP DEFAULT"},
	{sql: "ALTER TABLE users ALTER COLUMN name SET NOT NULL"},
	{sql: "ALTER TABLE users ALTER COLUMN age SET NOT NULL"},
	{sql: "ALTER TABLE users ALTER COLUMN note SET NOT NULL"},
	{sql: "ALTER TABLE users ALTER COLUMN nick SET NOT NULL"},
	{sql: "ALTER TABLE users ALTER COLUMN note SET NOT NULL, DROP CONSTRAINT note_set"},
	{sql: "ALTER TABLE users ALTER COLUMN nick DROP NOT NULL"},

	{sql: "ALTER TABLE users ALTER COLUMN age TYPE bigint"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE varchar(50)"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE varchar(200)"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE varchar"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE text"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE text USING email::text"},
	{sql: "ALTER TABLE users ALTER COLUMN email TYPE text USING lower(email)"},
	{sql: "ALTER TABLE users ALTER COLUMN name TYPE varchar(100)"},
	{sql: "ALTER TABLE orders ALTER COLUMN status TYPE text"},
	{sql: "ALTER TABLE orders ALTER COLUMN status TYPE varchar(40)"},
	{sql: `ALTER TABLE orders ALTER COLUMN status TYPE varchar(20) COLLATE "C"`},
	{sql: "ALTER TABLE orders ALTER COLUMN status TYPE citext"},
	{sql: "ALTER TABLE users ALTER COLUMN name TYPE citext"},
	{sql: "ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,2)"},
	{sql: "ALTER TABLE orders ALTER COLUMN total TYPE numeric"},
	{sql: "ALTER TABLE orders ALTER COLUMN total TYPE numeric(12,4)"},
	{sql: "ALTER TABLE orders ALTER COLUMN due TYPE timestamp(6)"},
	{sql: "ALTER TABLE orders ALTER COLUMN due TYPE timestamp(3)"},
	{sql: "ALTER TABLE orders ALTER COLUMN due TYPE date"},
	{sql: "ALTER TABLE kinds ALTER COLUMN t TYPE time"},
	{sql: "ALTER TABLE parts ALTER COLUMN a TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN b TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN c TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN d TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN e TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN f TYPE varchar(20)"},
	{sql: "ALTER TABLE parts ALTER COLUMN g TYPE text"},
	{sql: "ALTER TABLE parts ALTER COLUMN state TYPE text"},
	{sql: "ALTER TABLE vips ALTER COLUMN code TYPE varchar(20)"},
	{sql: "ALTER TABLE vip_orders ALTER COLUMN code TYPE varchar(20)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN t TYPE time(6)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN t TYPE time(0)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN z TYPE timestamptz"},
	{sql: "ALTER TABLE kinds ALTER COLUMN bits TYPE varbit(16)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN bits TYPE varbit(4)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN addr TYPE inet"},
	{sql: "ALTER TABLE kinds ALTER COLUMN fixed TYPE char(8)"},
	{sql: "ALTER TABLE kinds ALTER COLUMN fixed TYPE text"},
	{sql: "ALTER TABLE kinds ALTER COLUMN list TYPE varchar[]"},
	{sql: "ALTER TABLE kinds ALTER COLUMN doc TYPE jsonb"},
	{sql: "ALTER TABLE kinds ALTER COLUMN day TYPE timestamp"},
	{sql: "ALTER TABLE kinds ALTER COLUMN gap TYPE interval(3)"},
	{sql: "SET LOCAL timezone = 'Europe/Istanbul'; ALTER TABLE orders ALTER COLUMN due TYPE timestamptz"},
	{sql: "ALTER TABLE orders ALTER COLUMN twice SET EXPRESSION AS (3)", since: 17},

	{sql: "ALTER TABLE users ADD CONSTRAINT c CHECK (age < 9)"},
	{sql: "ALTER TABLE users ADD CONSTRAINT c CHECK (age < 9) NOT VALID"},
	{sql: "ALTER TABLE users VALIDATE CONSTRAINT age_ok"},
	{sql: "ALTER TABLE orders ADD CONSTRAINT c FOREIGN KEY (user_id) REFERENCES users (id)"},
	{sql: "ALTER TABLE orders ADD CONSTRAINT c FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID"},
	{sql: "ALTER TABLE orders VALIDATE CONSTRAINT orders_buyer"},
	{sql: "ALTER TABLE orders DROP CONSTRAINT orders_user"},
	{sql: "ALTER TABLE orders DROP CONSTRAINT code_key"},
	{sql: "ALTER TABLE users DROP CONSTRAINT note_set"},
	{sql: "ALTER TABLE orders ALTER CONSTRAINT orders_user DEFERRABLE"},
	{sql: "ALTER TABLE plain ADD CONSTRAINT c UNIQUE (b, a)"},
	{sql: "ALTER TABLE plain ADD PRIMARY KEY (b)"},
	{sql: "ALTER TABLE orders ADD CONSTRAINT c EXCLUDE USING gist (span WITH &&)"},
	{sql: "ALTER TABLE plain ADD CONSTRAINT c UNIQUE USING INDEX plain_a"},
	{sql: "ALTER TABLE plain ADD CONSTRAINT c PRIMARY KEY USING INDEX plain_b"},
	{sql: "ALTER TABLE plain ADD CONSTRAINT c PRIMARY KEY USING INDEX plain_a"},

	{sql: "ALTER TABLE users ADD CONSTRAINT c NOT NULL age", since: 18},
	{sql: "ALTER TABLE users ADD CONSTRAINT c NOT NULL note", since: 18},
	{sql: "ALTER TABLE users ADD CONSTRAINT c NOT NULL age NOT VALID", since: 18},
	{sql: "ALTER TABLE users VALIDATE CONSTRAINT name_there", since: 18},
	{sql: "ALTER TABLE users ALTER CONSTRAINT name_there NO INHERIT", since: 18},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint GENERATED ALWAYS AS (id + 1)", since: 18},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint GENERATED ALWAYS AS (id + 1) VIRTUAL", since: 18},
	{sql: "ALTER TABLE modern ALTER COLUMN twice SET EXPRESSION AS (half * 3)", since: 18},
	{sql: "ALTER TABLE users ADD CONSTRAINT c CHECK (age < 9) NOT ENFORCED", since: 18},
	{sql: "ALTER TABLE orders ADD CONSTRAINT c FOREIGN KEY (user_id) REFERENCES users (id) NOT ENFORCED", since: 18},
	{sql: "ALTER TABLE modern ALTER CONSTRAINT modern_owner ENFORCED", since: 18},
	{sql: "ALTER TABLE orders ADD COLUMN x int CHECK (x > 0) NOT ENFORCED", since: 18},
	{sql: "ALTER TABLE orders ADD COLUMN x bigint DEFAULT 1 REFERENCES users (id) NOT ENFORCED", since: 18},
	{sql: "ALTER TABLE orders ALTER CONSTRAINT orders_user NOT ENFORCED", since: 18},
	{sql: "ALTER TABLE orders ADD CONSTRAINT c UNIQUE (id, span WITHOUT OVERLAPS)", since: 18},

	{sql: "ALTER TABLE codes ALTER COLUMN code TYPE varchar(20)"},
	{sql: "ALTER TABLE codes ALTER COLUMN code TYPE text"},
	{sql: "ALTER TABLE codes ALTER COLUMN code TYPE text COLLATE \"C\""},
	{sql: "ALTER TABLE codes ALTER COLUMN code TYPE varchar(5)"},
	{sql: "ALTER TABLE codes ALTER COLUMN label TYPE text"},
	{sql: "ALTER TABLE coded ALTER COLUMN code TYPE varchar(20)"},
	{sql: "ALTER TABLE coded ALTER COLUMN code TYPE text COLLATE \"C\""},
	{sql: "ALTER TABLE coded ALTER COLUMN code TYPE varchar(5)"},
	{sql: "ALTER TABLE coded ALTER COLUMN id TYPE numeric"},
	{sql: "ALTER TABLE users ALTER COLUMN id TYPE numeric"},
	{sql: "ALTER TABLE orders ALTER COLUMN user_id TYPE int"},

	{sql: "ALTER TABLE plain DISABLE TRIGGER touched"},
	{sql: "ALTER TABLE plain ENABLE ALWAYS TRIGGER touched"},
	{sql: "ALTER TABLE logs ATTACH PARTITION logs_2 FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')"},
	{sql: "ALTER TABLE logs ATTACH PARTITION logs_3 FOR VALUES FROM ('2026-03-01') TO ('2026-04-01')"},
	{sql: "ALTER TABLE events ATTACH PARTITION events_2 FOR VALUES FROM ('2026-02-01') TO ('2026-03-01')"},
	{sql: "ALTER TABLE events ATTACH PARTITION events_3 FOR VALUES FROM ('2026-03-01') TO ('2026-04-01')"},
	{sql: "ALTER TABLE logs DETACH PARTITION logs_1"},
	{sql: "ALTER TABLE events DETACH PARTITION events_1"},
	{sql: "ALTER TABLE orders ALTER COLUMN total SET STATISTICS 500"},
	{sql: "ALTER TABLE orders ALTER COLUMN total SET (n_distinct = 5)"},
	{sql: "ALTER TABLE orders CLUSTER ON orders_status_idx"},
	{sql: "ALTER TABLE orders SET WITHOUT CLUSTER"},
	{sql: "ALTER TABLE orders SET (fillfactor = 70)"},
	{sql: "ALTER TABLE orders SET (autovacuum_enabled = false)"},
	{sql: "ALTER TABLE orders SET (toast.autovacuum_enabled = false)"},
	{sql: "ALTER TABLE orders SET (parallel_workers = 2)"},
	{sql: "ALTER TABLE orders SET (toast_tuple_target = 256)"},
	{sql: "ALTER TABLE orders SET (vacuum_truncate = false)"},
	{sql: "ALTER TABLE orders SET (log_autovacuum_min_duration = 5)"},
	{sql: "ALTER TABLE orders RESET (fillfactor)"},
	{sql: "ALTER TABLE orders SET (user_catalog_table = true)"},
	{sql: "ALTER TABLE plain SET UNLOGGED"},
	{sql: "ALTER TABLE plain SET ACCESS METHOD heap2", since: 15},
	{sql: "ALTER TABLE orders REPLICA IDENTITY FULL"},
	{sql: "ALTER TABLE orders ENABLE ROW LEVEL SECURITY"},
	{sql: "ALTER TABLE orders ALTER COLUMN code SET STORAGE EXTERNAL"},
	{sql: "ALTER TABLE orders OWNER TO someone"},
	{sql: "ALTER TABLE orders ALTER COLUMN twice DROP EXPRESSION", since: 13},
	{sql: "ALTER TABLE users ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY"},
	{sql: "ALTER TABLE child INHERIT plain"},

	{sql: "ALTER INDEX orders_status_idx RENAME TO x"},
	{sql: "ALTER INDEX orders_status_idx SET (fillfactor = 70)"},
	{sql: "ALTER INDEX orders_status_idx RESET (fillfactor)"},
	{sql: "ALTER INDEX orders_status_idx SET (deduplicate_items = off)", since: 13},
	{sql: "ALTER INDEX child_words SET (fastupdate = off)"},
	{sql: "ALTER INDEX child_words SET (fastupdate = off, gin_pending_list_limit = 128)"},
	{sql: "ALTER INDEX child_sum ALTER COLUMN 1 SET STATISTICS 500"},
	{sql: "ALTER INDEX orders_status_idx SET TABLESPACE pg_default"},
	{sql: "ALTER TABLE orders RENAME TO x"},
	{sql: "ALTER TABLE orders RENAME COLUMN total TO x"},
	{sql: "ALTER TABLE orders RENAME CONSTRAINT orders_user TO x"},
	{sql: "ALTER TABLE orders SET SCHEMA other"},
	{sql: "ALTER TRIGGER touched ON plain RENAME TO x"},
	{sql: "ALTER POLICY mine ON plain RENAME TO x"},
	{sql: "ALTER RULE quiet ON child RENAME TO x"},
	{sql: "ALTER MATERIALIZED VIEW stats RENAME TO x"},
	{sql: "CREATE TRIGGER t BEFORE INSERT ON orders FOR EACH ROW EXECUTE FUNCTION touch()"},
	{sql: "DROP TRIGGER touched ON plain"},
	{sql: "CREATE POLICY p ON orders USING (true)"},
	{sql: "ALTER POLICY mine ON plain USING (true)"},
	{sql: "DROP POLICY mine ON plain"},
	{sql: "CREATE RULE r AS ON DELETE TO plain DO INSTEAD NOTHING"},
	{sql: "DROP RULE quiet ON child"},

	{sql: "CREATE TABLE x PARTITION OF logs FOR VALUES FROM ('2026-05-01') TO ('2026-06-01')"},
	{sql: "CREATE TABLE x PARTITION OF events FOR VALUES FROM ('2026-05-01') TO ('2026-06-01')"},
	{sql: "CREATE TABLE x (d int) INHERITS (plain)"},
	{sql: "CREATE TABLE x (a bigint REFERENCES users (id), b bigint, FOREIGN KEY (b) REFERENCES orders (id))"},
	{sql: "CREATE INDEX i ON logs (id)"},
	{sql: "CREATE INDEX i ON ONLY logs (id)"},
	{sql: "CREATE INDEX i ON days (id)"},
	{sql: "CREATE INDEX i ON days (id, at)"},
	{sql: "ALTER TABLE logs ADD COLUMN x int"},
	{sql: "ALTER TABLE logs ALTER COLUMN id SET NOT NULL"},
	{sql: "ALTER TABLE logs ALTER COLUMN id TYPE numeric"},
	{sql: "ALTER TABLE logs ADD CONSTRAINT c CHECK (id > 0)"},
	{sql: "ALTER TABLE logs ADD PRIMARY KEY (id, at)"},
	{sql: "ALTER TABLE logs ADD CONSTRAINT c FOREIGN KEY (id) REFERENCES users (id)"},
	{sql: "TRUNCATE logs"},
	{sql: "DROP TABLE logs"},
	{sql: "DROP TABLE plain"},
	{sql: "DROP TABLE lines"},
	{sql: "DROP TABLE events_1"},
	{sql: "DROP TABLE logs_1"},
	{sql: "DROP TABLE orders CASCADE"},
	{sql: "DROP MATERIALIZED VIEW stats"},
	{sql: "TRUNCATE plain"},
	{sql: "TRUNCATE orders CASCADE"},
	{sql: "CLUSTER orders USING orders_pkey"},
	{sql: "ANALYZE orders"},
	{sql: "CREATE STATISTICS s ON total, status FROM orders"},
	{sql: "COMMENT ON TABLE orders IS 'x'"},
	{sql: "COMMENT ON COLUMN orders.total IS 'x'"},
	{sql: "REFRESH MATERIALIZED VIEW stats"},
	{sql: "REFRESH MATERIALIZED VIEW CONCURRENTLY stats"},
	{sql: "INSERT INTO plain VALUES (0, 0, 'x')"},
	{sql: "UPDATE plain SET c = 'y'"},
	{sql: "DELETE FROM plain"},
	{sql: "MERGE INTO plain p USING child c ON p.a = c.a WHEN MATCHED THEN UPDATE SET c = 'z'", since: 15},
	{sql: "LOCK TABLE plain IN SHARE MODE"},
}

// alone can't run in a transaction. Another session holds a lock instead, and
// what the command then waits for shows the lock it asks for.
var alone = []liveCase{
	{sql: "CREATE INDEX CONCURRENTLY i ON orders (due)", undo: "DROP INDEX i"},
	{sql: "DROP INDEX CONCURRENTLY orders_status_idx", undo: "CREATE INDEX orders_status_idx ON orders (status)"},
	{sql: "REINDEX TABLE CONCURRENTLY orders"},
	{sql: "REINDEX INDEX CONCURRENTLY orders_status_idx"},
	{sql: "ALTER TABLE events DETACH PARTITION events_1 CONCURRENTLY", since: 14,
		undo: "ALTER TABLE events ATTACH PARTITION events_1 FOR VALUES FROM ('2026-01-01') TO ('2026-02-01'); ALTER TABLE events_1 DROP CONSTRAINT IF EXISTS events_1_at_check"},
	{sql: "VACUUM orders"},
	{sql: "VACUUM FULL orders"},
}

// liveHelpers: _objects remembers what the tables were before a command, and
// _seen reports what became of them.
const liveHelpers = `
CREATE TABLE _objects AS SELECT c.oid, n.nspname || '.' || c.relname AS name, c.relkind::text AS kind, pg_relation_filenode(c.oid) AS node, i.indrelid AS tab
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_index i ON i.indexrelid = c.oid
	WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'm', 'i', 'I');
CREATE FUNCTION _mode(m text) RETURNS int LANGUAGE sql IMMUTABLE AS $$ SELECT array_position(ARRAY['AccessShareLock', 'RowShareLock', 'RowExclusiveLock',
	'ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'], m) $$;
CREATE VIEW _seen AS SELECT json_object_agg(name, json_build_object('kind', kind, 'lock', lock, 'work', work)) AS seen FROM (
	SELECT o.name, o.kind, coalesce((SELECT max(_mode(l.mode)) FROM pg_locks l WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.granted AND l.relation = o.oid), 0) AS lock,
		CASE WHEN c.oid IS NOT NULL AND pg_relation_filenode(o.oid) IS DISTINCT FROM o.node THEN 'rewrite'
			WHEN EXISTS (SELECT 1 FROM pg_index i WHERE i.indrelid = o.oid AND pg_relation_filenode(i.indexrelid) NOT IN (SELECT node FROM _objects WHERE node IS NOT NULL)) THEN 'index-build'
			WHEN pg_stat_get_xact_tuples_returned(o.oid) - (current_setting('stablgo.read')::json->>o.name)::bigint >= 1000 THEN 'scan' ELSE 'instant' END AS work
	FROM _objects o LEFT JOIN pg_class c ON c.oid = o.oid) x WHERE lock > 0;
`

// liveProbe runs a command while another session holds a lock on obj, and
// returns the lock the command had to wait for. It lives in a database of its
// own, because CONCURRENTLY waits for every open transaction in its database.
const liveProbe = `
CREATE EXTENSION dblink;
CREATE FUNCTION probe(cmd text, obj text, hold text) RETURNS json LANGUAGE plpgsql AS $f$
DECLARE
	conn text := 'dbname=stablgo_locks options=-cstatement_timeout=10s user=' || current_user;
	runner int; found text; waits text; oid0 oid; node0 oid; node1 oid; began timestamptz := clock_timestamp();
BEGIN
	PERFORM dblink_connect('hold', conn), dblink_connect('run', conn);
	SELECT * INTO runner, oid0, node0 FROM dblink('run', format('SELECT pg_backend_pid(), %L::regclass::oid, pg_relation_filenode(%L)', obj, obj)) AS x(a int, b oid, c oid);
	PERFORM dblink_exec('hold', 'BEGIN');
	PERFORM dblink_exec('hold', format('LOCK TABLE %s IN %s MODE', obj, hold));
	PERFORM dblink_send_query('run', cmd);
	WHILE dblink_is_busy('run') = 1 AND clock_timestamp() < began + interval '5 seconds' LOOP
		SELECT l.mode, l.locktype INTO found, waits FROM pg_locks l WHERE l.pid = runner AND NOT l.granted AND (l.locktype <> 'relation' OR l.relation = oid0) LIMIT 1;
		EXIT WHEN waits IS NOT NULL;
		PERFORM pg_sleep(0.002);
	END LOOP;
	PERFORM dblink_exec('hold', 'ROLLBACK');
	PERFORM * FROM dblink_get_result('run') AS x(s text);
	PERFORM * FROM dblink_get_result('run') AS x(s text);
	SELECT * INTO node1 FROM dblink('run', format('SELECT pg_relation_filenode(%L)', obj)) AS x(c oid);
	PERFORM dblink_disconnect('hold'), dblink_disconnect('run');
	RETURN json_build_object('lock', CASE WHEN waits = 'relation' THEN array_position(ARRAY['AccessShareLock', 'RowShareLock', 'RowExclusiveLock',
		'ShareUpdateExclusiveLock', 'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'], found) ELSE 0 END, 'rewritten', node1 IS DISTINCT FROM node0);
END $f$;
`

// seen is what a server did to one object.
type seen struct {
	Kind string `json:"kind"`
	Lock Mode   `json:"-"`
	Num  int    `json:"lock"`
	Work Work   `json:"work"`
}

func TestAgainstPostgres(t *testing.T) {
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
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v: %s", err, stderr.String())
				}
				return strings.TrimSpace(string(out))
			}
			num, err := strconv.Atoi(psql("postgres", "SHOW server_version_num;"))
			if err != nil {
				t.Fatal(err)
			}
			version := num / 10000
			const stop = "\\set ON_ERROR_STOP 1\nSET client_min_messages = warning;\nSET statement_timeout = '60s';\n"
			const drop = "DROP DATABASE IF EXISTS stablgo_probe;\nDROP DATABASE IF EXISTS stablgo_locks;\nDROP ROLE IF EXISTS stablgo_someone;\n"
			psql("postgres", stop+drop+"CREATE ROLE stablgo_someone;\nCREATE DATABASE stablgo_locks;\nCREATE DATABASE stablgo_probe;")
			defer psql("postgres", stop+drop)
			psql("stablgo_probe", stop+liveProbe)
			psql("stablgo_locks", stop+schemaFor(version)+rowsFor(version)+liveHelpers+"CREATE ACCESS METHOD heap2 TYPE TABLE HANDLER heap_tableam_handler;")
			checkLive(t, version, func(db, script string) string { return psql(db, stop+script) })
		})
	}
}

func schemaFor(version int) string {
	if version >= 18 {
		return liveSchema + liveSchema18
	}
	return liveSchema
}

func rowsFor(version int) string {
	if version >= 18 {
		return liveRows18 + liveRows
	}
	return liveRows
}

func checkLive(t *testing.T, version int, psql func(db, script string) string) {
	base := parse(t, schemaFor(version))
	model := func(sql string) []Effect {
		cat := catalog.New()
		for _, s := range base.Statements {
			cat.Apply(s.Node, "0.sql")
		}
		var out []Effect
		for _, s := range parse(t, sql).Statements {
			for _, a := range Actions(s, cat, version) {
				out = append(out, a.Effects...)
			}
		}
		return out
	}
	covered := map[string]bool{}
	mark := func(effects []Effect) {
		for _, e := range effects {
			covered[e.Op+"/"+e.Role] = true
		}
	}

	var script strings.Builder
	script.WriteString("\\set ON_ERROR_STOP 0\n") // one refused command must not hide the others
	for i, c := range inTransaction {
		if version >= c.since {
			sql := strings.ReplaceAll(c.sql, "someone", "stablgo_someone")
			fmt.Fprintf(&script, "BEGIN;\nSELECT FROM (SELECT set_config('stablgo.read', json_object_agg(name, pg_stat_get_xact_tuples_returned(oid))::text, true) FROM _objects) x \\g /dev/null\n%s;\n\\if :ERROR\n\\echo %d ERROR :LAST_ERROR_MESSAGE\n\\else\nSELECT %d || ' ' || seen::text FROM _seen;\n\\endif\nROLLBACK;\n", sql, i, i)
		}
	}
	answers := 0
	for _, line := range strings.Split(psql("stablgo_locks", script.String()), "\n") {
		n, answer, _ := strings.Cut(strings.TrimSpace(line), " ")
		i, err := strconv.Atoi(n)
		if err != nil {
			t.Fatalf("unexpected output %q", line)
		}
		answers++
		sql := inTransaction[i].sql
		real := map[string]seen{}
		if err := json.Unmarshal([]byte(answer), &real); err != nil {
			t.Errorf("PostgreSQL %d refused %s\n  %s", version, sql, answer)
			continue
		}
		effects := model(sql)
		mark(effects)
		compare(t, version, sql, effects, real)
	}
	if want := count(inTransaction, version); answers != want {
		t.Errorf("PostgreSQL %d answered %d of %d commands", version, answers, want)
	}

	for _, c := range alone {
		if version < c.since {
			continue
		}
		effects := model(c.sql)
		mark(effects)
		var probes strings.Builder
		for _, e := range effects {
			for _, hold := range []Mode{AccessShare, RowShare, RowExclusive, ShareUpdateExclusive, AccessExclusive} {
				fmt.Fprintf(&probes, "\\c stablgo_probe\nSELECT probe($q$%s$q$, '%s', '%s');\n\\c stablgo_locks\n%s;\n", c.sql, e.Object, hold, c.undo)
			}
		}
		lines := strings.Split(psql("stablgo_locks", probes.String()), "\n")
		if len(lines) != 5*len(effects) {
			t.Fatalf("PostgreSQL %d, %s: %q", version, c.sql, lines)
		}
		for i, e := range effects {
			lock, rewritten := NoLock, false
			for _, line := range lines[5*i : 5*i+5] {
				var r struct {
					Lock      int  `json:"lock"`
					Rewritten bool `json:"rewritten"`
				}
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					t.Fatalf("PostgreSQL %d, %s: %q", version, c.sql, line)
				}
				lock, rewritten = max(lock, Mode(r.Lock)), rewritten || r.Rewritten
			}
			if lock != e.Lock || rewritten != (e.Work == Rewrite) {
				t.Errorf("PostgreSQL %d: %s\n  %s: the model says %s, %s; the server took %s, rewritten %v", version, c.sql, e.Object, e.Lock, e.Work, lock, rewritten)
			}
		}
	}

	for _, r := range Table(version) {
		if key := r.Op + "/" + r.Role; !covered[key] && r.Since <= version && !strings.HasPrefix(r.Op, "repack") {
			if r.Op != "alter-table.set-expression-rewrite" || version >= 17 {
				t.Errorf("PostgreSQL %d: no command measures %s", version, key)
			}
		}
	}
}

func count(cases []liveCase, version int) int {
	n := 0
	for _, c := range cases {
		if version >= c.since {
			n++
		}
	}
	return n
}

func parse(t *testing.T, sql string) *sqlparse.File {
	t.Helper()
	f, err := sqlparse.Parse(sql)
	if err != nil {
		t.Fatal(err)
	}
	if bad := f.Unparsed(); len(bad) > 0 {
		t.Fatalf("not parsed: %s: %v", bad[0].Text, bad[0].Err)
	}
	return f
}

// compare checks the strongest lock and the slowest work per object. A lock
// that lets reads and writes go on is not worth a row of its own, so the model
// may leave it out.
func compare(t *testing.T, version int, sql string, effects []Effect, real map[string]seen) {
	t.Helper()
	order := []Work{Instant, Scan, Build, Rewrite}
	type fact struct {
		lock Mode
		work Work
	}
	model := map[string]fact{}
	for _, e := range effects {
		f, ok := model[e.Object]
		if !ok {
			f.work = e.Work
		}
		if slices.Index(order, e.Work) > slices.Index(order, f.work) {
			f.work = e.Work
		}
		f.lock = max(f.lock, e.Lock)
		model[e.Object] = f
	}
	// A command on a partitioned table does the same to every partition. The
	// model names only the parent.
	for name, r := range real {
		parent := "public.logs"
		if strings.HasPrefix(name, "public.days") {
			parent = "public.days"
		}
		_, named := model[name]
		p, locked := real[parent]
		if _, ok := model[parent]; !named && ok && locked && strings.HasPrefix(name, parent+"_") && name != "public.logs_2" && name != "public.logs_3" {
			p.Num = max(p.Num, r.Num)
			if slices.Index(order, r.Work) > slices.Index(order, p.Work) {
				p.Work = r.Work
			}
			real[parent] = p
			delete(real, name)
		}
	}
	for name, r := range real {
		if strings.HasPrefix(sql, "TRUNCATE") {
			r.Work = Instant // it swaps in an empty file
		}
		m, ok := model[name]
		lock := Mode(r.Num)
		switch {
		case !ok && (r.Kind == "i" || r.Kind == "I" || !lock.BlocksWrites()):
		case !ok:
			t.Errorf("PostgreSQL %d: %s\n  %s: not in the model; the server took %s, %s", version, sql, name, lock, r.Work)
		case m.lock != lock || m.work != r.Work && m.work != Rows && r.Kind != "i":
			t.Errorf("PostgreSQL %d: %s\n  %s: the model says %s, %s; the server took %s, %s", version, sql, name, m.lock, m.work, lock, r.Work)
		}
	}
	for name, m := range model {
		if _, ok := real[name]; !ok {
			t.Errorf("PostgreSQL %d: %s\n  %s: the model says %s, %s; the server took no lock", version, sql, name, m.lock, m.work)
		}
	}
}
