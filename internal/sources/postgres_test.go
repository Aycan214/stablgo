package sources

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestVersionsIn(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       []int
	}{
		{"compose.yml", "services:\n  db:\n    image: postgres:16-alpine", []int{16}},
		{"compose.yml", "image: \"postgres:17.2\"", []int{17}},
		{"compose.yml", "image: postgres", nil},
		{"compose.yml", "image: postgres:latest", nil},
		{"compose.yml", "image: postgres:9.6", []int{9}},
		{"compose.yml", "image: docker.io/bitnami/postgresql:15.4.0-debian", []int{15}},
		{"compose.yml", "image: postgis/postgis:14-3.4", []int{14}},
		{"compose.yml", "image: pgvector/pgvector:pg17", []int{17}},
		{"compose.yml", "image: pgvector/pgvector:0.8.0-pg16", []int{16}},
		{"compose.yml", "image: ankane/pgvector:v0.5.1", nil}, // not PostgreSQL's version
		{"compose.yml", "image: timescale/timescaledb-ha:pg16.2-ts2.14", []int{16}},
		{"compose.yml", "image: timescale/timescaledb:2.14.2-pg15", []int{15}},
		{"compose.yml", "image: ghcr.io/immich-app/postgres:14-vectorchord0.4.3@sha256:12ab", []int{14}},
		{"compose.yml", "image: supabase/postgres:15.8.1.060", []int{15}},
		{"compose.yml", "image: postgres:${POSTGRES_VERSION:-17}", []int{17}},
		{"compose.yml", "image: postgres:${POSTGRES_VERSION}", nil},
		{"compose.yml", "image: quay.io/prometheuscommunity/postgres-exporter:15.0", nil},
		{"compose.yml", "volumes:\n  - postgres:/var/lib/postgresql/data\n  url: postgres://postgres:postgres@db:5432/app", nil},
		{"compose.yml", "# image: postgres:12\nimage: postgres:16 # was postgres:13", []int{16}},
		{"ci.yml", "strategy:\n  matrix:\n    pg: [14, '16', 17]\nimage: postgres:${{ matrix.pg }}", []int{14, 16, 17}},
		{"ci.yml", "matrix:\n  pg:\n    - 15\n    - \"16-alpine\"\nservices:\n  image: postgres:${{ matrix.pg }}", []int{15, 16}},
		{"main.tf", "resource \"aws_db_instance\" \"a\" {\n  engine         = \"postgres\"\n  engine_version = \"16.3\"\n}", []int{16}},
		{"main.tf", "engine = \"mysql\"\nengine_version = \"80.0\"", nil},
		{"main.tf", "engine = \"aurora-postgresql\"\nengine_version = \"15.4\"", []int{15}},
		{"sql.tf", "database_version = \"POSTGRES_17\"", []int{17}},
		{"config.toml", "[db]\nport = 54322\nmajor_version = 15", []int{15}},
		{"render.yaml", "databases:\n  - name: a\n    postgresMajorVersion: \"16\"", []int{16}},
		{".tool-versions", "nodejs 22.1.0\npostgres 16.3\n", []int{16}},
		{"mise.toml", "[tools]\npostgres = \"17\"\n", []int{17}},
	} {
		var got []int
		for _, v := range versionsIn(c.name, c.text) {
			got = append(got, v.major)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q = %v, want %v", c.name, c.text, got, c.want)
		}
	}
}

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestServer(t *testing.T) {
	for name, c := range map[string]struct {
		files  map[string]string
		major  int
		from   string
		others int
	}{
		"nearest folder wins":      {map[string]string{".git/x": "", "compose.yml": "image: postgres:14", "apps/a/compose.yml": "image: postgres:16"}, 16, "apps/a/compose.yml", 0},
		"real servers win":         {map[string]string{".git/x": "", "compose.yml": "image: postgres:14", "terraform/db.tf": `database_version = "POSTGRES_16"`}, 16, "terraform/db.tf", 0},
		"the oldest wins":          {map[string]string{".git/x": "", "compose.yml": "image: postgres:17", ".github/workflows/ci.yml": "image: postgres:15"}, 15, ".github/workflows/ci.yml", 1},
		"not above the repository": {map[string]string{"apps/.git/x": "", "compose.yml": "image: postgres:14"}, 0, "", 0},
		"without a repository":     {map[string]string{"apps/compose.yml": "image: postgres:14"}, 14, "apps/compose.yml", 0},
		"not far above it":         {map[string]string{"compose.yml": "image: postgres:14"}, 0, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			c.files["apps/a/db/1.sql"] = "SELECT 1"
			dir := project(t, c.files)
			set, err := Load(filepath.Join(dir, "apps", "a", "db"))
			if err != nil {
				t.Fatal(err)
			}
			if s := set.Server; s.Major != c.major || !strings.HasSuffix(s.From, c.from) || len(s.Others) != c.others {
				t.Errorf("%+v, want %d from %s", s, c.major, c.from)
			}
		})
	}
}

func TestImage(t *testing.T) {
	for text, want := range map[string]string{
		"image: postgres:16-alpine":                                    "postgres:16-alpine",
		"image: pgvector/pgvector:pg17":                                "pgvector/pgvector:pg17",
		"image: docker.io/postgis/postgis:16-3.4":                      "docker.io/postgis/postgis:16-3.4",
		"image: ghcr.io/immich-app/postgres:16-vectorchord1@sha256:12": "ghcr.io/immich-app/postgres:16-vectorchord1",
		"image: postgres:${V:-16}":                                     "postgres:16",
		"image: someone/postgres:16":                                   "", // may be anything
		"image: evil.example/library/postgres:16":                      "",
		"image: bitnami/postgresql:16":                                 "", // starts differently
		"image: postgres:16\nimage: pgvector/pgvector:pg16":            "pgvector/pgvector:pg16",
	} {
		dir := project(t, map[string]string{"compose.yml": strings.ReplaceAll(text, `\n`, "\n")})
		if s := oldest(dir, []string{"*compose*.yml"}); s.Image != want || s.Major == 0 {
			t.Errorf("%s: %+v, want %q", text, s, want)
		}
	}
}

func TestOtherDatabases(t *testing.T) {
	const lock = "# don't edit\nprovider = \"mysql\"\n"
	for name, c := range map[string]struct {
		files   map[string]string
		kept    int
		foreign string // database of the first one
		why     string
	}{
		"Prisma on MySQL":       {map[string]string{"migration_lock.toml": lock, "1_a/migration.sql": "CREATE TABLE a (id INT)"}, 0, "MySQL", "migration_lock.toml"},
		"Prisma on PostgreSQL":  {map[string]string{"migration_lock.toml": "provider = \"postgresql\"", "1_a/migration.sql": "CREATE TABLE a (id INT AUTO_INCREMENT)"}, 1, "", ""},
		"Drizzle on SQLite":     {map[string]string{"meta/_journal.json": `{"version":"6","dialect":"sqlite","entries":[]}`, "0000_a.sql": "CREATE TABLE a (id integer)"}, 0, "SQLite", "_journal.json"},
		"SQLite by its words":   {map[string]string{"1.sql": "CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT)", "2.sql": "ALTER TABLE a ADD COLUMN b TEXT"}, 0, "SQLite", "AUTOINCREMENT"},
		"MySQL by its words":    {map[string]string{"1.sql": "CREATE TABLE `a` (`id` int)", "2.sql": "CREATE TABLE b (id int) ENGINE=InnoDB"}, 0, "MySQL", "ENGINE=InnoDB"},
		"SQL Server":            {map[string]string{"1.sql": "CREATE TABLE [dbo].[a] (id int IDENTITY(1,1))\nGO\n"}, 0, "SQL Server", "[dbo]."},
		"a mistake in one file": {map[string]string{"1.sql": "CREATE TABLE a (id bigserial)", "2.sql": "CREATE TABLE b (id int AUTO_INCREMENT)"}, 2, "", ""},
		"only in text":          {map[string]string{"1.sql": "-- was AUTO_INCREMENT, ENGINE=InnoDB\nCOMMENT ON TABLE a IS 'uses `x` AUTOINCREMENT'"}, 1, "", ""},
		"nothing says it":       {map[string]string{"1.sql": "CREATE TABLE a (id integer PRIMARY KEY)"}, 1, "", ""},
		"by the file's name":    {map[string]string{"1_a.mysql.up.sql": "ALTER TABLE a ADD b int", "1_a.postgres.up.sql": "ALTER TABLE a ADD b int", "1_a.cockroach.up.sql": "ALTER TABLE a ADD b jsonb"}, 1, "CockroachDB", "cockroach"},
		"by the folder's name":  {map[string]string{"sqlite/26.1/1.sql": "ALTER TABLE a ADD b int", "postgres/26.1/1.sql": "ALTER TABLE a ADD b int"}, 1, "SQLite", "sqlite"},
		"a neighbor's words":    {map[string]string{"1_a.mysql.up.sql": "CREATE TABLE a (b int) ENGINE=InnoDB", "1_a.postgres.up.sql": "CREATE TABLE a (b int)"}, 1, "MySQL", "mysql"},
		"next to each other":    {map[string]string{"my/1.sql": "CREATE TABLE a (id int) ENGINE=InnoDB", "postgres/1.sql": "CREATE TABLE a (id bigserial)"}, 1, "MySQL", "ENGINE=InnoDB"},
	} {
		t.Run(name, func(t *testing.T) {
			set, err := Load(project(t, c.files))
			if c.kept == 0 {
				if err == nil || !strings.Contains(err.Error(), "PostgreSQL migrations only") || !strings.Contains(err.Error(), c.foreign) || !strings.Contains(err.Error(), c.why) {
					t.Errorf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(set.Files) != c.kept || (len(set.Foreign) > 0) != (c.foreign != "") || c.foreign != "" && (set.Foreign[0].Database != c.foreign || set.Foreign[0].Why != c.why) {
				t.Errorf("kept %d, foreign %+v", len(set.Files), set.Foreign)
			}
		})
	}
}
