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

// quoted is 'x', or ”x” for SQL that is itself inside a text.
const quoted = `''[^'\s;,)](?:[^']|'''')*(?:''|$)|e?'(?:[^']|'')*(?:'|$)`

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
//
// Reading a text with all of them takes longer than PostgreSQL's parser needs
// for it, so each one names the words without which it can't match.
var tokens = []struct {
	kind  string
	words []string
	re    *regexp.Regexp
}{
	{"AWS access key", []string{"AKIA", "ASIA"}, regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"GitHub token", []string{"gh", "github_pat_"}, regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{50,})`)},
	{"Stripe key", []string{"k_live_"}, regexp.MustCompile(`\b(?:sk|rk)_live_[A-Za-z0-9]{16,}`)},
	{"Slack token", []string{"xox"}, regexp.MustCompile(`\bxox[abeoprs]-[A-Za-z0-9-]{10,}`)},
	{"Google API key", []string{"AIza"}, regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"OpenAI or Anthropic key", []string{"sk-"}, regexp.MustCompile(`\bsk-(?:ant-|proj-)[A-Za-z0-9_-]{20,}`)},
	{"private key", []string{"PRIVATE KEY"}, regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[^-]*(?:-----END [A-Z ]*PRIVATE KEY-----)?`)},
	{"JSON web token", []string{"eyJ"}, regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
}

func contains(sql string, words []string) bool {
	for _, w := range words {
		if strings.Contains(sql, w) {
			return true
		}
	}
	return false
}

// saysPassword reports whether the word can be in sql, in any case. To a
// regular expression that ignores case, ſ is an s as well.
func saysPassword(sql string) bool {
	for i := 4; i+4 <= len(sql); i++ {
		if sql[i]|0x20 == 'w' && strings.EqualFold(sql[i-4:i+4], "password") {
			return true
		}
	}
	return strings.Contains(sql, "ſ")
}

// passwords finds PASSWORD 'x', as the positions FindSubmatchIndex returns. In
// ENUM ('password', 'github') the quote after the word ends a text instead.
// Matches can overlap: with a stray quote in the file it is not clear where a
// password starts, and then all of it has to go.
func passwords(sql string) [][]int {
	var out [][]int
	quotes := quoteReader{sql: sql}
	for from := 0; from < len(sql); {
		m := passwordLiteral.FindStringSubmatchIndex(sql[from:])
		if m == nil {
			break
		}
		for i := range m {
			m[i] += from
		}
		if m[4] == m[5] && quotes.closes(m[6]) {
			from = m[6] + 1
			continue
		}
		out = append(out, m)
		from = m[6] + 1
	}
	return out
}

func redactPasswords(sql string) string {
	var b strings.Builder
	last := 0
	for _, m := range passwords(sql) {
		if m[6] < last {
			last = max(last, m[7])
			continue
		}
		b.WriteString(sql[last:m[6]])
		if strings.HasPrefix(sql[m[6]:], "''") && m[7]-m[6] > 2 {
			b.WriteString("''***''")
		} else {
			b.WriteString("'***'")
		}
		last = m[7]
	}
	return b.String() + sql[last:]
}

// quoteReader tells which quotes end a text. It reads the SQL once, so ask in
// ascending order.
type quoteReader struct {
	sql    string
	pos    int
	inside bool
}

// closes reports whether the character at i is the quote that ends a text.
func (q *quoteReader) closes(i int) bool {
	for ; q.pos < i; q.pos++ {
		rest := q.sql[q.pos:i]
		switch {
		case rest[0] == '\'':
			q.inside = !q.inside // '' closes and opens again
		case q.inside:
		case rest[0] == '"':
			if n := strings.IndexByte(rest[1:], '"'); n >= 0 {
				q.pos += n + 1
			}
		case strings.HasPrefix(rest, "--"):
			if n := strings.IndexByte(rest, '\n'); n >= 0 {
				q.pos += n
			} else {
				q.pos = i - 1
			}
		case strings.HasPrefix(rest, "/*"):
			if n := strings.Index(rest, "*/"); n >= 0 {
				q.pos += n + 1
			} else {
				q.pos = i - 1
			}
		}
	}
	return q.inside && q.sql[i] == '\'' && !strings.HasPrefix(q.sql[i:], "''")
}

// Redact replaces every credential in sql with ***.
func Redact(sql string) string {
	if saysPassword(sql) {
		sql = redactPasswords(sql)
		sql = passwordDollar.ReplaceAllString(sql, `$1$2'***'`)
		sql = passwordParam.ReplaceAllString(sql, `$1***`)
	}
	if strings.Contains(sql, "://") {
		sql = passwordURL.ReplaceAllString(sql, `$1***@`)
	}
	for _, t := range tokens {
		if contains(sql, t.words) {
			sql = t.re.ReplaceAllString(sql, "***")
		}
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
	if saysPassword(sql) {
		end := 0
		for _, m := range passwords(sql) {
			if m[6] < end {
				continue
			}
			end = m[7]
			add(strings.Trim(strings.TrimLeft(sql[m[6]:m[7]], "eE"), "'"))
		}
		for _, m := range passwordDollar.FindAllStringSubmatch(sql, -1) {
			add(m[4])
		}
		for _, m := range passwordParam.FindAllStringSubmatch(sql, -1) {
			add(m[2])
		}
	}
	if strings.Contains(sql, "://") {
		for _, m := range passwordURL.FindAllStringSubmatch(sql, -1) {
			if !strings.Contains(m[2], "/") { // https://host:8080/a@b has a port and a path
				add(m[2])
			}
		}
	}
	for _, t := range tokens {
		if contains(sql, t.words) && t.re.MatchString(sql) {
			out = append(out, Found{Kind: t.kind})
		}
	}
	return out
}
