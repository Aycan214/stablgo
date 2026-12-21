package secrets

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	const secret = "s3cr'et" // written doubled inside quotes
	for _, sql := range []string{
		`CREATE ROLE a LOGIN PASSWORD 's3cr''et'`,
		`ALTER ROLE a WITH ENCRYPTED PASSWORD E's3cr''et' VALID UNTIL 'infinity'`,
		`ALTER ROLE a PASSWORD $$s3cr'et$$`,
		`CREATE USER MAPPING FOR a SERVER s OPTIONS (user 'u', password 's3cr''et')`,
		`SELECT dblink_connect('host=h password=s3cr')`,
		`CREATE SUBSCRIPTION s CONNECTION 'postgres://u:s3cr@h/db' PUBLICATION p`,
		`ALTER ROLE a PASSWORD 's3cr''et never closed`,
		`ALTER ROLE a PASSWORD's3cr''et'`,
		`CREATE USER MAPPING FOR a SERVER s OPTIONS (user 'password',password's3cr''et')`,
		`UPDATE u SET kind = 'password', password='s3cr''et'`,
		`UPDATE u SET kind = 'password' /* don't */, "it's" = 1, password='s3cr''et'`,
		"ALTER TABLE a ADD b text; -- it isn't\nALTER ROLE a PASSWORD's3cr''et'",
		`SELECT format('ALTER ROLE a PASSWORD ''s3cr''')`,
	} {
		if got := Redact(sql); strings.Contains(got, secret[:4]) || strings.Contains(got, "never closed") {
			t.Errorf("%s\n  leaked: %s", sql, got)
		}
	}
	for _, sql := range []string{`ALTER TABLE users ADD COLUMN password text NOT NULL`, `ALTER TABLE users DROP COLUMN password`,
		`CREATE TYPE login AS ENUM ('password', 'github', 'reset password', 'oidc')`,
		`UPDATE users SET login_type = 'password' WHERE login_type = 'none'`} {
		if got := Redact(sql); got != sql {
			t.Errorf("%q became %q", sql, got)
		}
	}
}

func TestFind(t *testing.T) {
	// Put together here, so scanners don't take this file for a leak.
	aws, stripe := "AKIA"+"IOSFODNN7EXAMPLE", "sk_"+"live_"+strings.Repeat("a1B2", 6)
	for sql, want := range map[string]string{
		"CREATE ROLE a PASSWORD 'hunter2'":                        "password",
		"CREATE ROLE a PASSWORD 'SCRAM-SHA-256$4096:x$y:z'":       "password hash",
		"CREATE ROLE a PASSWORD '${DB_PASSWORD}'":                 "",
		"CREATE ROLE a PASSWORD 'CHANGE_ME'":                      "",
		"CREATE ROLE a PASSWORD NULL":                             "",
		"CREATE ROLE a PASSWORD ''":                               "",
		"CREATE TYPE login AS ENUM ('password', 'github')":        "",
		"INSERT INTO t VALUES ('password','x')":                   "",
		"SELECT format('ALTER ROLE a PASSWORD ''hunter2''')":      "password",
		"SELECT dblink_connect('host=h password=x1')":             "password",
		"SELECT 'postgres://u:pw1@h/db'":                          "password",
		"SELECT 'https://example.com:8080/a@b'":                   "",
		"INSERT INTO k VALUES ('" + aws + "')":                    "AWS access key",
		"INSERT INTO k VALUES ('" + stripe + "')":                 "Stripe key",
		"ALTER TABLE users ADD COLUMN password text DEFAULT 'x'":  "",
		"ALTER TABLE users ALTER COLUMN password SET DEFAULT 'x'": "",
	} {
		got := ""
		for _, f := range Find(sql) {
			got = f.Kind
			if f.Hash {
				got += " hash"
			}
		}
		if got != want {
			t.Errorf("%s: %q, want %q", sql, got, want)
		}
		if want != "" && strings.Contains(Redact(sql), strings.Trim(sql[strings.IndexByte(sql, '\'')+1:], "')")) {
			t.Errorf("not masked: %s", Redact(sql))
		}
	}
}
