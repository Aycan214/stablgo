package stats

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/Aycan214/stablgo/internal/pgwire"
)

func TestSizes(t *testing.T) {
	for _, c := range []struct {
		table Table
		want  Size
	}{{Table{}, Small}, {Table{Rows: 9_999}, Small}, {Table{Rows: 10_000}, Medium}, {Table{Rows: 1_000_001}, Large}, {Table{Rows: 10_000_001}, Huge},
		{Table{Rows: 10, Bytes: 6 << 30}, Huge}, {Table{Rows: 1e9, Hint: Small}, Small}} {
		if got := c.table.Size(); got != c.want {
			t.Errorf("%+v is %s, want %s", c.table, got, c.want)
		}
	}
	for n, want := range map[int64]string{0: "0", 850: "850", 1_000: "1K", 12_345: "12K", 999_600: "1M", 3_400_000: "3.4M", 2_500_000_000: "2.5B"} {
		if got := Rows(n); got != want {
			t.Errorf("Rows(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	for content, want := range map[string]string{
		`{"stablgo_stats":1,"captured_at":"2026-12-01T10:00:00Z","server_version_num":160004,"tables":{"public.a":{"rows":5}}}`: "",
		`{"tables":{}}`: "not a stablgo stats file",
		`[]`:            "not a stablgo stats file",
		`{"stablgo_stats":2,"captured_at":"2026-12-01T10:00:00Z"}`: "update stablgo",
		`{"stablgo_stats":1}`: "when it was made",
	} {
		p := filepath.Join(dir, "s.json")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(p)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", content, err, want)
		}
	}
}

func TestPowerShellFile(t *testing.T) {
	text := `{"stablgo_stats":1,"captured_at":"2026-12-01T10:00:00Z","tables":{"public.ölçüm":{"rows":5}}}` + "\r\n"
	data := []byte{0xff, 0xfe}
	for _, u := range utf16.Encode([]rune(text)) {
		data = append(data, byte(u), byte(u>>8))
	}
	s, err := Parse(data)
	if err != nil || s.Tables["public.ölçüm"].Rows != 5 {
		t.Errorf("%+v, %v", s, err)
	}
}

func TestHintsAndDevelopment(t *testing.T) {
	s := &Stats{Tables: map[string]Table{"public.a": {Rows: 3}}}
	if !s.LooksLikeDevelopment() {
		t.Error("a database with three rows passed for production")
	}
	s.Hint("a", Huge)
	s.Hint("app.b", Small)
	s.Hint("default", Large)
	for name, want := range map[string]Size{"public.a": Huge, "app.b": Small, "public.other": Large} {
		if got, ok := s.Table(name); !ok || got.Size() != want {
			t.Errorf("%s: %s", name, got.Size())
		}
	}
	if _, ok := (*Stats)(nil).Table("x"); ok {
		t.Error("no statistics, but a table")
	}
	if (&Stats{Tables: map[string]Table{"a": {Hint: Small}}}).LooksLikeDevelopment() {
		t.Error("sizes written by hand don't say anything about the database")
	}
}

// statsTables is what TestFetch reads: a big table with 75% NULL phones, a
// small one, a nested partition, one that was never analyzed and a view.
const statsTables = `
CREATE TABLE big (id bigint PRIMARY KEY, phone text);
INSERT INTO big SELECT g, CASE WHEN g % 4 = 0 THEN 'x' || g END FROM generate_series(1, 200000) g;
CREATE TABLE small AS SELECT g AS id FROM generate_series(1, 50) g;
CREATE TABLE logs (id bigint, at int) PARTITION BY RANGE (at);
CREATE TABLE logs_1 PARTITION OF logs FOR VALUES FROM (0) TO (100) PARTITION BY RANGE (id);
CREATE TABLE logs_1a PARTITION OF logs_1 FOR VALUES FROM (0) TO (1000000);
INSERT INTO logs SELECT g, g % 100 FROM generate_series(1, 30000) g;
CREATE MATERIALIZED VIEW mv AS SELECT id FROM big;
CREATE TABLE never_analyzed (id int);
ANALYZE big; ANALYZE small; ANALYZE logs; ANALYZE mv`

// testDatabase fills a database of its own on a server and returns its URL.
func testDatabase(t *testing.T, server string) string {
	t.Helper()
	cfg, err := pgwire.ParseURL(server)
	if err != nil {
		t.Fatal(err)
	}
	run := func(cfg pgwire.Config, statements ...string) {
		t.Helper()
		c, err := pgwire.Connect(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		for _, s := range statements {
			if _, err := c.Query(s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	name := fmt.Sprintf("stablgo_stats_%d", time.Now().UnixNano())
	run(cfg, "CREATE DATABASE "+name)
	t.Cleanup(func() { run(cfg, "DROP DATABASE "+name) })
	run(cfg.WithDatabase(name), strings.Split(statsTables, ";")...)
	time.Sleep(1500 * time.Millisecond) // the server collects its counters with a delay
	u, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// TestFetch reads real servers; STABLGO_TEST_DB lists their URLs, separated by
// spaces. The user must be allowed to create a database.
func TestFetch(t *testing.T) {
	urls := strings.Fields(os.Getenv("STABLGO_TEST_DB"))
	if len(urls) == 0 {
		t.Skip("STABLGO_TEST_DB is not set")
	}
	for i := range urls {
		urls[i] = testDatabase(t, urls[i])
	}
	for i, url := range urls {
		s, data, err := Fetch(context.Background(), url, 0)
		if err != nil {
			t.Fatalf("server %d: %v", i, err)
		}
		again, err := Parse(data)
		if err != nil || len(again.Tables) != len(s.Tables) {
			t.Fatalf("the file can't be read back: %v", err)
		}
		for name, rows := range map[string]int64{"public.big": 200000, "public.small": 50, "public.logs": 30000, "public.logs_1": 30000, "public.logs_1a": 30000, "public.never_analyzed": 0, "public.mv": 200000} {
			if got, ok := s.Table(name); !ok || got.Rows < rows*9/10 || got.Rows > rows*11/10 {
				t.Errorf("server %d: %s has %d rows, want about %d (%v)", i, name, got.Rows, rows, ok)
			}
		}
		if big := s.Tables["public.big"]; big.NullFraction["phone"] < 0.7 || big.NullFraction["phone"] > 0.8 || big.Bytes < 5<<20 || big.WritesPerSecond <= 0 {
			t.Errorf("server %d: big = %+v", i, big)
		}
		if s.LooksLikeDevelopment() || s.ServerVersion < 120000 || time.Since(s.CapturedAt) > time.Hour || strings.Contains(string(data), "stablgo-test-only") || strings.Contains(s.Source, "stablgo-test-only") {
			t.Errorf("server %d: %d tables, %s, %s", i, len(s.Tables), s.CapturedAt, s.Source)
		}
		if !strings.Contains(url, "stablgo-test-only") {
			t.Log("no password to get wrong")
		} else if _, _, err := Fetch(context.Background(), strings.Replace(url, "stablgo-test-only", "wrong", 1), 0); err == nil || strings.Contains(err.Error(), "wrong") {
			t.Errorf("server %d with a wrong password: %v", i, err)
		} else {
			t.Log(err)
		}
		if _, _, err := Fetch(context.Background(), url+"?sslmode=require", 0); err == nil || !strings.Contains(err.Error(), "TLS") {
			t.Errorf("server %d without TLS: %v", i, err)
		}
	}
	if s, _, err := Fetch(context.Background(), urls[0], time.Second); err != nil || s.Tables["public.big"].WritesPerSecond != 0 {
		t.Errorf("an idle second has writes: %v", err)
	}
}
