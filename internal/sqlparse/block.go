package sqlparse

import (
	"regexp"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
)

var (
	blockEnd     = regexp.MustCompile(`(?i)^end$`)
	blockEndIf   = regexp.MustCompile(`(?i)^end\s+if$`)
	blockHandler = regexp.MustCompile(`(?is)^(exception\s+)?when\s.*?\sthen\s+(?:null|raise\s.*)$`)
)

// single returns the command of a DO block that runs one fixed command:
//
//	DO $$ BEGIN
//	  ALTER TABLE …;
//	EXCEPTION WHEN duplicate_object THEN NULL;
//	END $$;
//
// Drizzle writes its foreign keys that way, and the command may also stand in
// an IF without ELSE. Such a block locks what the command locks. Anything else
// is left as it is: variables, loops, EXECUTE and several commands need a person.
func single(s Statement) (inner Statement, comments []Comment, ok bool) {
	do := s.Node.GetDoStmt()
	if do == nil {
		return s, nil, false
	}
	for _, a := range do.GetArgs() {
		if d := a.GetDefElem(); d.GetDefname() == "language" && !strings.EqualFold(d.GetArg().GetString_().GetSval(), "plpgsql") {
			return s, nil, false
		}
	}
	from := strings.IndexByte(s.Text, '$')
	if from < 0 {
		return s, nil, false
	}
	tag := strings.IndexByte(s.Text[from+1:], '$') + 2
	end := skipDollar(s.Text, from) - tag
	if tag < 2 || end < from+tag {
		return s, nil, false
	}
	from += tag
	body := s.Text[from:end]

	chunks, comments := split(body)
	if len(chunks) < 2 {
		return s, nil, false
	}
	text := func(c chunk) string { return WithoutComments(body[c.start:c.end]) }
	start, conditional := blockStart(body[:chunks[0].end], chunks[0].start)
	if start < 0 {
		return s, nil, false
	}
	rest := chunks[1:]
	if conditional {
		if !blockEndIf.MatchString(text(rest[0])) {
			return s, nil, false
		}
		rest = rest[1:]
	}
	for i := 0; len(rest) > 1; i, rest = i+1, rest[1:] {
		m := blockHandler.FindStringSubmatch(text(rest[0]))
		if m == nil || (m[1] != "") != (i == 0) {
			return s, nil, false
		}
	}
	if len(rest) != 1 || !blockEnd.MatchString(text(rest[0])) {
		return s, nil, false
	}

	sql := body[start:chunks[0].end]
	nodes, err := parseOne(sql)
	if err != nil || len(nodes) != 1 || !fixed(nodes[0].GetStmt()) {
		return s, nil, false
	}
	lines := lineCounter{src: s.Text}
	for i := range comments {
		comments[i].Line += s.Line - 1 + strings.Count(s.Text[:from], "\n")
		comments[i].Start += s.Start + from
	}
	return Statement{Text: sql, Start: s.Start + from + start, Line: s.Line - 1 + lines.at(from+start),
		Node: nodes[0].GetStmt(), Kind: Kind(nodes[0].GetStmt()), Block: true}, comments, true
}

// fixed reports whether a command means the same inside a block as outside.
func fixed(n *pg.Node) bool {
	switch s := n.GetNode().(type) {
	case nil, *pg.Node_ExecuteStmt, *pg.Node_DoStmt, *pg.Node_TransactionStmt, *pg.Node_ReindexStmt, *pg.Node_VacuumStmt:
		return false
	case *pg.Node_IndexStmt:
		return !s.IndexStmt.GetConcurrent() // PostgreSQL refuses it in a block
	case *pg.Node_DropStmt:
		return !s.DropStmt.GetConcurrent()
	}
	return true
}

// blockStart finds the first command after BEGIN, or after IF … THEN. It
// returns -1 when the block starts with something else.
func blockStart(sql string, i int) (start int, conditional bool) {
	word := func() string {
		for i < len(sql) {
			switch {
			case isSpace(sql[i]):
				i++
			case strings.HasPrefix(sql[i:], "--"):
				i = skipLine(sql, i)
			case strings.HasPrefix(sql[i:], "/*"):
				i = skipBlockComment(sql, i)
			case isIdentStart(sql[i:]):
				return strings.ToLower(sql[i:skipIdent(sql, i)])
			default:
				return ""
			}
		}
		return ""
	}
	if word() != "begin" {
		return -1, false
	}
	i += len("begin")
	if word() != "if" {
		return i, false
	}
	i += len("if")
	for paren := 0; i < len(sql); {
		w := word()
		switch {
		case w == "case" && paren == 0:
			return -1, false // it has a THEN of its own
		case w == "then" && paren == 0:
			i += len(w)
			word()
			return i, true
		case w != "":
			i += len(w)
		case i >= len(sql):
		case sql[i] == '\'' || sql[i] == '"':
			i = skipQuoted(sql, i, sql[i], false)
		default:
			switch sql[i] {
			case '(':
				paren++
			case ')':
				paren--
			}
			i++
		}
	}
	return -1, false
}

// WithoutComments returns a statement without its comments.
func WithoutComments(sql string) string {
	var b strings.Builder
	for i := 0; i < len(sql); {
		end := i + 1
		switch {
		case strings.HasPrefix(sql[i:], "--"):
			i = skipLine(sql, i)
			b.WriteByte('\n')
			continue
		case strings.HasPrefix(sql[i:], "/*"):
			i = skipBlockComment(sql, i)
			b.WriteByte(' ')
			continue
		case sql[i] == '\'':
			end = skipQuoted(sql, i, '\'', false)
		}
		b.WriteString(sql[i:end])
		i = end
	}
	return strings.TrimSpace(b.String())
}
