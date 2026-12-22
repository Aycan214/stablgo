package lsp

import (
	"net/url"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode/utf8"
)

// Position is a place in a document. Character counts UTF-16 code units, or
// bytes if the client agreed to UTF-8.
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is the text between two positions.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

func (r Range) touches(o Range) bool {
	before := func(a, b Position) bool { return a.Line < b.Line || a.Line == b.Line && a.Character < b.Character }
	return !before(r.End, o.Start) && !before(o.End, r.Start)
}

// text converts between byte offsets and positions.
type text struct {
	s     string
	lines []int // offset of each line's first byte
	utf8  bool
}

func newText(s string, inUTF8 bool) *text {
	t := &text{s: s, lines: []int{0}, utf8: inUTF8}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\n':
			t.lines = append(t.lines, i+1)
		case s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n'):
			t.lines = append(t.lines, i+1)
		}
	}
	return t
}

func (t *text) position(offset int) Position {
	offset = max(0, min(offset, len(t.s)))
	line := sort.SearchInts(t.lines, offset+1) - 1
	before := t.s[t.lines[line]:offset]
	if t.utf8 {
		return Position{line, len(before)}
	}
	return Position{line, units(before)}
}

// units counts UTF-16 code units.
func units(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xffff {
			n++
		}
	}
	return n
}

func (t *text) offset(p Position) int {
	if p.Line < 0 {
		return 0
	}
	if p.Line >= len(t.lines) {
		return len(t.s)
	}
	start, end := t.lines[p.Line], t.lineEnd(p.Line)
	if t.utf8 {
		return min(start+max(0, p.Character), end)
	}
	i := start
	for n := 0; i < end && n < p.Character; {
		r, size := utf8.DecodeRuneInString(t.s[i:])
		if n++; r > 0xffff {
			n++
		}
		i += size
	}
	return i
}

// lineEnd is the offset after the last character of a line.
func (t *text) lineEnd(line int) int {
	end := len(t.s)
	if line+1 < len(t.lines) {
		end = t.lines[line+1]
	}
	return t.lines[line] + len(strings.TrimRight(t.s[t.lines[line]:end], "\r\n"))
}

func (t *text) span(from, to int) Range { return Range{t.position(from), t.position(to)} }

// pathOf returns the file behind a file: URI.
func pathOf(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.Path == "" {
		return "", false
	}
	p := u.Path
	if runtime.GOOS == "windows" {
		if u.Host != "" { // \\server\share
			return filepath.FromSlash("//" + u.Host + p), true
		}
		if len(p) > 2 && p[0] == '/' && p[2] == ':' {
			p = strings.ToUpper(p[1:2]) + p[2:]
		}
	}
	return filepath.FromSlash(p), true
}

func uriOf(path string) string {
	p := filepath.ToSlash(path)
	host := ""
	if rest, ok := strings.CutPrefix(p, "//"); ok {
		host, p, _ = strings.Cut(rest, "/")
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Host: host, Path: p}).String()
}
