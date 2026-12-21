package secrets

import (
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
