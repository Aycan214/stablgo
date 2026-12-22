package script

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// source is the text of a migration with what is needed to find SQL in it.
type source struct {
	text     string
	lines    []int // offset of each line
	literals []text
	comments []Comment
	upAt     int
}

// text is a string or a template of the source.
type text struct {
	at, end int      // of its contents, without the quotes
	parts   []string // between the ${…} of a template
}

func newSource(s string) *source {
	src := &source{text: s, lines: []int{0}}
	for i := range len(s) {
		if s[i] == '\n' {
			src.lines = append(src.lines, i+1)
		}
	}
	src.scan(0, false)
	if at := hasUp.FindStringIndex(s); at != nil {
		src.upAt = at[0]
	}
	return src
}

// offset converts a line and a column in UTF-16 units, as source maps have
// them.
func (s *source) offset(line, column int) int {
	if line < 1 || line > len(s.lines) {
		return 0
	}
	at := s.lines[line-1]
	for column > 0 && at < len(s.text) && s.text[at] != '\n' {
		r, size := utf8.DecodeRuneInString(s.text[at:])
		at += size
		if column--; r > 0xFFFF {
			column--
		}
	}
	return at
}

// scan reads the source from i on and notes strings and comments. It returns
// where it ended: at the } that closes a ${ if inside is set.
func (s *source) scan(i int, inside bool) int {
	t := s.text
	depth := 0
	before := byte(0) // the last character that counts, to tell a division from a pattern
	for i < len(t) {
		c := t[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case strings.HasPrefix(t[i:], "//"):
			end := i + len(t[i:])
			if n := strings.IndexByte(t[i:], '\n'); n >= 0 {
				end = i + n
			}
			s.comments = append(s.comments, Comment{Text: strings.TrimRight(t[i:end], "\r"), Offset: i})
			i = end
			continue
		case strings.HasPrefix(t[i:], "/*"):
			end := len(t)
			if n := strings.Index(t[i+2:], "*/"); n >= 0 {
				end = i + 2 + n + 2
			}
			s.comments = append(s.comments, Comment{Text: t[i:end], Offset: i})
			i = end
			continue
		case c == '\'' || c == '"':
			i = s.quoted(i)
		case c == '`':
			i = s.template(i)
		case c == '/' && (before == 0 || strings.IndexByte("(,=:[!&|?{};+-*%~^<>\n", before) >= 0):
			i = pattern(t, i)
		case c == '{':
			depth++
			i++
		case c == '}':
			if inside && depth == 0 {
				return i
			}
			depth--
			i++
		default:
			i++
		}
		before = c
	}
	return i
}

func (s *source) quoted(i int) int {
	t, quote, start := s.text, s.text[i], i+1
	for i++; i < len(t) && t[i] != quote && t[i] != '\n'; i++ {
		if t[i] == '\\' {
			i++
		}
	}
	i = min(i, len(t))
	s.literals = append(s.literals, text{at: start, end: i, parts: []string{unescape(t[start:i])}})
	return min(i+1, len(t))
}

func (s *source) template(i int) int {
	t := s.text
	n := len(s.literals)
	s.literals = append(s.literals, text{at: i + 1})
	var parts []string
	from := i + 1
	for i++; i < len(t) && t[i] != '`'; {
		switch {
		case t[i] == '\\':
			i += 2
		case strings.HasPrefix(t[i:], "${"):
			parts = append(parts, unescape(t[from:i]))
			i = min(s.scan(i+2, true)+1, len(t))
			from = i
		default:
			i++
		}
	}
	i = min(i, len(t))
	s.literals[n].end = i
	s.literals[n].parts = append(parts, unescape(t[min(from, i):i]))
	return min(i+1, len(t))
}

// pattern skips a regular expression.
func pattern(t string, i int) int {
	set := false
	for i++; i < len(t) && t[i] != '\n'; i++ {
		switch t[i] {
		case '\\':
			i++
		case '[':
			set = true
		case ']':
			set = false
		case '/':
			if !set {
				return i + 1
			}
		}
	}
	return i
}

func unescape(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case '\n':
		case 'u', 'x':
			n := 4
			if s[i] == 'x' {
				n = 2
			}
			if v, err := strconv.ParseUint(s[min(i+1, len(s)):min(i+1+n, len(s))], 16, 32); err == nil {
				b.WriteRune(rune(v))
				i += n
			}
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// locate moves a call from the place that sends the SQL to the SQL itself, if
// it stands in the source.
func (s *source) locate(c *Call) {
	if c.Problem != "" {
		return
	}
	best, distance := -1, 0
	for i, l := range s.literals {
		if !l.matches(c.SQL) {
			continue
		}
		// The same text can stand there twice, for example in "down". It is
		// query(`…`), or sql`…`.execute(), where the call comes after it.
		d := max(l.at-c.Offset, c.Offset-l.end)
		if best < 0 || d < distance {
			best, distance = i, d
		}
	}
	if best >= 0 {
		l := s.literals[best]
		c.Offset, c.Literal, c.Lines = l.at, true, strings.Count(s.text[l.at:l.end], "\n")
	}
}

// matches reports whether the literal makes this text, with anything in place of
// its ${…}.
func (l text) matches(sql string) bool {
	if len(l.parts) == 1 {
		return l.parts[0] == sql && strings.TrimSpace(sql) != ""
	}
	if !strings.HasPrefix(sql, l.parts[0]) || !strings.HasSuffix(sql, l.parts[len(l.parts)-1]) || len(strings.TrimSpace(strings.Join(l.parts, ""))) < 8 {
		return false
	}
	rest := sql[len(l.parts[0]):]
	for _, p := range l.parts[1:] {
		i := strings.Index(rest, p)
		if i < 0 {
			return false
		}
		rest = rest[i+len(p):]
	}
	return true
}

// Line returns the 1-based line of an offset.
func Line(text string, offset int) int {
	return 1 + strings.Count(text[:min(max(offset, 0), len(text))], "\n")
}
