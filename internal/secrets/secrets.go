// Package secrets finds credentials in SQL and masks them. Reports are
// uploaded, commented on pull requests and mailed around, so a credential in a
// migration must never leave the file through them.
package secrets

import (
	"regexp"
	"strings"
)

// Found is one kind of credential.
type Found struct {
	// Kind names it: "password", "AWS access key".
	Kind string
	// Hash is set for a password that is stored hashed.
	Hash bool
}

const quoted = `e?'(?:[^']|'')*(?:'|$)`

var (
	// CREATE ROLE … PASSWORD 'x', and foreign server OPTIONS (password 'x')
	passwordLiteral = regexp.MustCompile(`(?is)\b(password)(\s*=?\s*)(` + quoted + `)`)
	passwordDollar  = regexp.MustCompile(`(?is)\b(password)(\s*=?\s*)\$(\w*)\$(.*?)(?:\$\w*\$|$)`)
	// connection strings: password=x and scheme://user:x@host
	passwordParam = regexp.MustCompile(`(?i)\b(password=)([^\s'"&;*]+)`)
	passwordURL   = regexp.MustCompile(`(://[^\s:/@'"]*:)([^\s@'"]+)@`)
	placeholder   = regexp.MustCompile(`(?i)^(?:\*+|\$\{.*|\{\{.*|<.*>|%.*%|:.*|.*change_?me.*|)$`)
	hash          = regexp.MustCompile(`^(?:SCRAM-SHA-256\$|md5[0-9a-f]{32}$)`)
)

// tokens are credentials that are recognizable by their form alone.
var tokens = []struct {
	kind string
	re   *regexp.Regexp
}{
	{"AWS access key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})`)},
	{"Stripe key", regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{16,}`)},
	{"Slack token", regexp.MustCompile(`\bxox[abeoprs]-[A-Za-z0-9-]{10,}`)},
	{"Google API key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"OpenAI or Anthropic key", regexp.MustCompile(`\bsk-(?:ant-|proj-)[A-Za-z0-9_-]{20,}`)},
	{"private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[^-]*(?:-----END [A-Z ]*PRIVATE KEY-----)?`)},
	{"JSON web token", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
}

// Redact replaces every credential in sql with ***.
func Redact(sql string) string {
	sql = passwordLiteral.ReplaceAllString(sql, `$1$2'***'`)
	sql = passwordDollar.ReplaceAllString(sql, `$1$2'***'`)
	sql = passwordParam.ReplaceAllString(sql, `$1***`)
	sql = passwordURL.ReplaceAllString(sql, `$1***@`)
	for _, t := range tokens {
		sql = t.re.ReplaceAllString(sql, "***")
	}
	return sql
}

// Find lists the credentials in sql. Placeholders such as ${DB_PASSWORD} are
// not credentials.
func Find(sql string) []Found {
	var out []Found
	add := func(value string) {
		if value = strings.TrimSpace(value); !placeholder.MatchString(value) {
			out = append(out, Found{Kind: "password", Hash: hash.MatchString(value)})
		}
	}
	for _, m := range passwordLiteral.FindAllStringSubmatch(sql, -1) {
		add(strings.Trim(strings.TrimLeft(m[3], "eE"), "'"))
	}
	for _, m := range passwordDollar.FindAllStringSubmatch(sql, -1) {
		add(m[4])
	}
	for _, re := range []*regexp.Regexp{passwordParam, passwordURL} {
		for _, m := range re.FindAllStringSubmatch(sql, -1) {
			if re == passwordURL && strings.Contains(m[2], "/") {
				continue // https://host:8080/a@b has a port and a path
			}
			add(m[2])
		}
	}
	for _, t := range tokens {
		if t.re.MatchString(sql) {
			out = append(out, Found{Kind: t.kind})
		}
	}
	return out
}
