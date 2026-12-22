package sqlparse

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Comment is one SQL comment. Directives (-- stablgo:ignore,
// -- +goose NO TRANSACTION) live in comments, so none is thrown away.
type Comment struct {
	Text  string // including the comment markers
	Start int    // byte offset
	Line  int    // 1-based
}

// chunk is the text between two statement separators, without the leading
// white space and comments.
type chunk struct {
	start, end int
	meta       bool // a psql command such as \connect
}

// copyStdin is a COPY whose rows follow in the file, up to a line "\.".
var copyStdin = regexp.MustCompile(`(?is)^copy\b.*\bfrom\s+stdin\b`)

// split cuts src into statements the way psql does: a semicolon ends one
// unless it is inside quotes, a dollar-quoted body, a comment, parentheses
// (CREATE RULE … DO (a; b)) or a BEGIN ATOMIC function body.
//
// It never fails. An unterminated quote or comment runs to the end of the
// file, and PostgreSQL's parser then rejects that statement.
func split(src string) (chunks []chunk, comments []Comment) {
	var (
		start = -1 // first byte of the current statement
		paren int
		body  atomicBody
		line  = lineCounter{src: src}
	)
	comment := func(from, to int) {
		comments = append(comments, Comment{Text: strings.TrimRight(src[from:to], "\r\n"), Start: from, Line: line.at(from)})
	}
	finish := func(end int) {
		if start >= 0 {
			chunks = append(chunks, chunk{start: start, end: end})
		}
		start, paren, body = -1, 0, atomicBody{}
	}

	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case isSpace(c):
			i++
			continue
		case strings.HasPrefix(src[i:], "--"):
			end := skipLine(src, i)
			comment(i, end)
			i = end
			continue
		case strings.HasPrefix(src[i:], "/*"):
			end := skipBlockComment(src, i)
			comment(i, end)
			i = end
			continue
		case c == ';' && paren <= 0 && body.depth == 0:
			data := start >= 0 && copyStdin.MatchString(src[start:i])
			finish(i)
			i++
			if data {
				i = skipCopyData(src, i)
			}
			continue
		case c == '\\':
			// Outside quotes a backslash always starts a psql command, which
			// lasts until the end of the line.
			finish(i)
			end := skipLine(src, i)
			chunks = append(chunks, chunk{start: i, end: i + len(strings.TrimRight(src[i:end], " \t")), meta: true})
			i = end
			continue
		}
		if start < 0 {
			start = i
		}
		switch {
		case c == '(':
			paren++
			i++
		case c == ')':
			paren--
			i++
		case c == '\'':
			i = skipQuoted(src, i, '\'', false)
		case c == '"':
			i = skipQuoted(src, i, '"', false)
		case c == '$':
			i = skipDollar(src, i)
		case isIdentStart(src[i:]):
			end := skipIdent(src, i)
			word := src[i:end]
			if end < len(src) && src[end] == '\'' && (word == "e" || word == "E") {
				i = skipQuoted(src, end, '\'', true)
				continue
			}
			if paren == 0 {
				body.word(word)
			}
			i = end
		case c >= '0' && c <= '9':
			// "1e5" and "$1" must not leave a stray identifier behind.
			for i < len(src) && (src[i] == '.' || src[i] == '_' || src[i]-'0' < 10 || src[i]|0x20 >= 'a' && src[i]|0x20 <= 'z') {
				i++
			}
		default:
			i++
		}
	}
	finish(len(strings.TrimRight(src, spaces)))
	if n := len(chunks); n > 0 {
		// The last statement may lack its semicolon and be followed by
		// comments; they are not part of it.
		chunks[n-1].end = trimTrailingComments(src, chunks[n-1], comments)
	}
	return chunks, comments
}

func trimTrailingComments(src string, c chunk, comments []Comment) int {
	end := c.end
	for i := len(comments) - 1; i >= 0; i-- {
		cm := comments[i]
		if cm.Start < c.start || cm.Start >= end || strings.Trim(src[min(end, cm.Start+len(cm.Text)):end], spaces) != "" {
			break
		}
		end = cm.Start
	}
	return c.start + len(strings.TrimRight(src[c.start:end], spaces))
}

// atomicBody follows CREATE FUNCTION/PROCEDURE … BEGIN ATOMIC a; b; END, whose
// semicolons do not end the statement. Same method as psql.
type atomicBody struct {
	words   int
	first   [4]string
	depth   int
	pending bool // the last word was BEGIN
}

func (b *atomicBody) word(w string) {
	w = strings.ToLower(w)
	if b.words < len(b.first) {
		b.first[b.words] = w
	}
	b.words++
	f := b.first
	if f[0] != "create" || !(isRoutine(f[1]) || f[1] == "or" && f[2] == "replace" && isRoutine(f[3])) {
		return
	}
	switch {
	case w == "begin":
		b.pending = true
		return
	case w == "atomic" && b.pending:
		b.depth++
	case w == "case" && b.depth > 0:
		b.depth++
	case w == "end" && b.depth > 0:
		b.depth--
	}
	b.pending = false
}

func isRoutine(w string) bool { return w == "function" || w == "procedure" }

// LongNames lists the names in a statement that are longer than limit bytes.
// The parse tree has them cut already.
func LongNames(sql string, limit int) []string {
	var out []string
	add := func(name string) {
		if len(name) > limit && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	for i := 0; i < len(sql); {
		switch c := sql[i]; {
		case strings.HasPrefix(sql[i:], "--"):
			i = skipLine(sql, i)
		case strings.HasPrefix(sql[i:], "/*"):
			i = skipBlockComment(sql, i)
		case c == '\'':
			i = skipQuoted(sql, i, '\'', false)
		case c == '"':
			end := skipQuoted(sql, i, '"', false)
			add(strings.ReplaceAll(strings.Trim(sql[i:end], `"`), `""`, `"`))
			i = end
		case c == '$':
			i = skipDollar(sql, i)
		case isIdentStart(sql[i:]):
			end := skipIdent(sql, i)
			if word := sql[i:end]; end < len(sql) && sql[end] == '\'' && (word == "e" || word == "E") {
				end = skipQuoted(sql, end, '\'', true)
			} else {
				add(strings.ToLower(word))
			}
			i = end
		default:
			i++
		}
	}
	return out
}

// spaces is what PostgreSQL skips between words. A no-break space, as copied from
// a web page, is a letter to it.
const spaces = " \t\n\v\f\r"

func isSpace(c byte) bool {
	return c == ' ' || c >= '\t' && c <= '\r'
}

// skipCopyData returns the index after the rows of a COPY … FROM stdin.
func skipCopyData(src string, i int) int {
	for i < len(src) {
		end := skipLine(src, i)
		if src[i:end] == `\.` {
			return end
		}
		for end < len(src) && (src[end] == '\r' || src[end] == '\n') {
			end++
			if src[end-1] == '\n' {
				break
			}
		}
		i = end
	}
	return i
}

func skipLine(src string, i int) int {
	if n := strings.IndexAny(src[i:], "\r\n"); n >= 0 {
		return i + n
	}
	return len(src)
}

// skipBlockComment handles nesting, which PostgreSQL allows.
func skipBlockComment(src string, i int) int {
	depth := 0
	for i < len(src) {
		switch {
		case strings.HasPrefix(src[i:], "/*"):
			depth++
			i += 2
		case strings.HasPrefix(src[i:], "*/"):
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

// skipQuoted returns the index after the closing quote. A doubled quote
// continues the text; a backslash escapes only in escape strings, E"…" with
// single quotes.
func skipQuoted(src string, i int, quote byte, backslash bool) int {
	for i++; i < len(src); i++ {
		switch {
		case backslash && src[i] == '\\':
			i++
		case src[i] == quote:
			if i+1 < len(src) && src[i+1] == quote {
				i++
				continue
			}
			return i + 1
		}
	}
	return len(src)
}

// skipDollar skips a $tag$…$tag$ body, or a single "$" (as in $1).
func skipDollar(src string, i int) int {
	j := i + 1
	if j < len(src) && src[j] != '$' {
		if !isIdentStart(src[j:]) {
			return j
		}
		for j < len(src) && src[j] != '$' && isIdentPart(src[j]) {
			j++
		}
	}
	if j >= len(src) || src[j] != '$' {
		return i + 1
	}
	tag := src[i : j+1]
	if n := strings.Index(src[j+1:], tag); n >= 0 {
		return j + 1 + n + len(tag)
	}
	return len(src)
}

func isIdentStart(s string) bool {
	c := s[0]
	return c == '_' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= utf8.RuneSelf
}

func isIdentPart(c byte) bool {
	return c == '_' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= '0' && c <= '9' || c >= utf8.RuneSelf
}

// skipIdent includes "$", which may appear inside an identifier (a$b), so it
// does not start a dollar quote there.
func skipIdent(src string, i int) int {
	for i < len(src) && (isIdentPart(src[i]) || src[i] == '$') {
		i++
	}
	return i
}

// lineCounter turns increasing byte offsets into 1-based line numbers.
type lineCounter struct {
	src       string
	pos, line int
}

func (l *lineCounter) at(offset int) int {
	if offset < l.pos {
		l.pos, l.line = 0, 0
	}
	l.line += strings.Count(l.src[l.pos:offset], "\n")
	l.pos = offset
	return l.line + 1
}
