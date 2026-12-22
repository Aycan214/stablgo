package secrets

import (
	"regexp"
	"strings"
	"testing"
)

// Whatever stands before it, a password in the usual form is masked.
func FuzzRedact(f *testing.F) {
	for _, s := range []string{"", "SELECT 'password', 'x';", `UPDATE u SET a = 'it''s', "b'" = 1;`, "-- don't\n", "/* ' */", "password'"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, before string) {
		if strings.Contains(before, "Zq9") {
			return
		}
		if got := Redact(before + "\nALTER ROLE a PASSWORD 'Zq9x'"); strings.Contains(got, "Zq9") {
			t.Errorf("leaked: %q", got)
		}
		Find(before)
	})
}

// The words that are looked for first must never hide a credential: without
// them the answer is the same.
func FuzzWords(f *testing.F) {
	for _, s := range []string{"", "PASSWORD 'x1'", "paſſword 'x1'", "Password $a$x1$a$", "password=x1", "postgres://u:x1@h/d",
		"AKIA" + strings.Repeat("A", 16) + " ASIA" + strings.Repeat("A", 16), "ghp_" + strings.Repeat("a", 36), "github_pat_" + strings.Repeat("a", 50), "rk_live_" + strings.Repeat("a", 16),
		"xox" + "b-1234567890", "AIza" + strings.Repeat("a", 35), "sk-ant-" + strings.Repeat("a", 20), "-----BEGIN RSA PRIVATE KEY-----a", "eyJ" + strings.Repeat("a", 10) + ".eyJ" + strings.Repeat("a", 10) + "." + strings.Repeat("a", 10)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, sql string) {
		slow := redactPasswords(sql)
		slow = passwordDollar.ReplaceAllString(slow, `$1$2'***'`)
		slow = passwordParam.ReplaceAllString(slow, `$1***`)
		slow = passwordURL.ReplaceAllString(slow, `$1***@`)
		for _, k := range tokens {
			slow = k.re.ReplaceAllString(slow, "***")
		}
		if got := Redact(sql); got != slow {
			t.Errorf("Redact(%q) = %q, want %q", sql, got, slow)
		}
		for _, re := range []*regexp.Regexp{passwordLiteral, passwordDollar, passwordParam} {
			if re.MatchString(sql) && !saysPassword(sql) {
				t.Errorf("no password in %q", sql)
			}
		}
	})
}
