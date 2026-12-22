package stats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Aycan214/stablgo/internal/pgwire"
)

// Query asks for the statistics of every table. It returns one JSON document
// and reads only the catalogs and statistics views. A partitioned table gets
// the sum of its partitions. Rates are averages since the last reset.
const Query = `WITH age AS (
  SELECT greatest(extract(epoch FROM now() - coalesce(d.stats_reset, pg_postmaster_start_time())), 1)::float8 AS seconds
  FROM pg_stat_database d WHERE d.datname = current_database()
), leaf AS (
  SELECT c.oid, coalesce(p.root, c.oid) AS root,
    CASE WHEN c.reltuples > 0 THEN c.reltuples::float8 ELSE coalesce(s.n_live_tup, 0)::float8 END AS n,
    pg_total_relation_size(c.oid) AS bytes,
    (coalesce(s.n_tup_ins, 0) + coalesce(s.n_tup_upd, 0) + coalesce(s.n_tup_del, 0))::float8 AS writes,
    (coalesce(s.seq_scan, 0) + coalesce(s.idx_scan, 0))::float8 AS scans
  FROM pg_class c
  LEFT JOIN pg_stat_user_tables s ON s.relid = c.oid
  LEFT JOIN LATERAL (SELECT r.relid::oid AS root FROM pg_partition_ancestors(c.oid) r WHERE c.relispartition) p ON true
  WHERE c.relkind IN ('r', 'm')
), named AS (
  SELECT oid, root, n, bytes, writes, scans FROM leaf
  UNION SELECT oid, oid, n, bytes, writes, scans FROM leaf
), size AS (
  SELECT root, sum(n) AS n, sum(bytes) AS bytes, sum(writes) AS writes, sum(scans) AS scans FROM named GROUP BY root
), nulls AS (
  SELECT schemaname, tablename, json_object_agg(attname, round(null_frac::numeric, 4)) AS cols
  FROM (SELECT DISTINCT ON (schemaname, tablename, attname) schemaname, tablename, attname, null_frac
        FROM pg_stats ORDER BY schemaname, tablename, attname, inherited DESC) x GROUP BY 1, 2
)
SELECT json_build_object(
  'stablgo_stats', 1,
  'captured_at', to_char(now() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'server_version_num', current_setting('server_version_num')::int,
  'tables', coalesce((SELECT json_object_agg(n.nspname || '.' || c.relname, json_build_object(
      'rows', size.n::bigint, 'bytes', size.bytes::bigint,
      'writes_per_second', round((size.writes / age.seconds)::numeric, 3), 'scans_per_second', round((size.scans / age.seconds)::numeric, 3),
      'null_fraction', nulls.cols, 'writes', size.writes, 'scans', size.scans))
    FROM size JOIN pg_class c ON c.oid = size.root JOIN pg_namespace n ON n.oid = c.relnamespace CROSS JOIN age
    LEFT JOIN nulls ON nulls.schemaname = n.nspname AND nulls.tablename = c.relname
    WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_%'), '{}'::json),
  'invalid_indexes', coalesce((SELECT json_agg(n.nspname || '.' || c.relname ORDER BY 1) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
    JOIN pg_namespace n ON n.oid = c.relnamespace WHERE NOT i.indisvalid AND n.nspname NOT LIKE 'pg\_%'
    AND NOT EXISTS (SELECT 1 FROM pg_stat_progress_create_index p WHERE p.index_relid = i.indexrelid)), '[]'::json)
)`

// Fetch reads the statistics of a live database. With sample it waits that
// long between two looks and reports the rates in between.
func Fetch(ctx context.Context, url string, sample time.Duration) (*Stats, []byte, error) {
	cfg, err := pgwire.ParseURL(url)
	if err != nil {
		return nil, nil, err
	}
	conn, err := pgwire.Connect(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	read := func() (*Stats, []byte, error) {
		// One read-only transaction, which also works through PgBouncer.
		rows, err := conn.Query("BEGIN READ ONLY; SET LOCAL statement_timeout = '30s'; SET LOCAL lock_timeout = '2s'; " + Query + "; COMMIT")
		if err != nil {
			_, _ = conn.Query("ROLLBACK")
			return nil, nil, fmt.Errorf("reading the statistics of %s: %w", cfg.Where(), err)
		}
		if len(rows) != 1 || len(rows[0]) != 1 {
			return nil, nil, errors.New("the server returned no statistics")
		}
		s, err := Parse([]byte(rows[0][0]))
		return s, []byte(rows[0][0]), err
	}
	s, raw, err := read()
	if err != nil {
		return nil, nil, err
	}
	if sample > 0 {
		began := time.Now()
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(sample):
		}
		before := counts(raw)
		later, rawLater, err := read()
		if err != nil {
			return nil, nil, err
		}
		s = later
		s.rates(before, counts(rawLater), time.Since(began))
	}
	s.Source = cfg.Where()
	data, err := json.MarshalIndent(s, "", " ")
	return s, append(data, '\n'), err
}

// counter holds a table's totals, which only a sample needs.
type counter struct {
	Writes float64 `json:"writes"`
	Scans  float64 `json:"scans"`
}

func counts(raw []byte) map[string]counter {
	var s struct {
		Tables map[string]counter `json:"tables"`
	}
	_ = json.Unmarshal(raw, &s) // Parse has read it already
	return s.Tables
}

func (s *Stats) rates(before, after map[string]counter, elapsed time.Duration) {
	for name, t := range s.Tables {
		a, b := before[name], after[name]
		t.WritesPerSecond = max(0, b.Writes-a.Writes) / elapsed.Seconds()
		t.ScansPerSecond = max(0, b.Scans-a.Scans) / elapsed.Seconds()
		s.Tables[name] = t
	}
}
