// Package sqlparse turns a migration file into statements with PostgreSQL's
// own parse tree and their position in the file.
package sqlparse

import (
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"

	"github.com/Aycan214/stablgo/internal/sqlparse/pgwasm"
)

// GrammarVersion is the PostgreSQL major version the parser understands.
const GrammarVersion = pgwasm.GrammarVersion

// Statement is one SQL statement of a file.
type Statement struct {
	Text  string
	Start int // byte offset in the file
	Line  int // 1-based line of its first character
	// Kind is the command, such as "CREATE INDEX". It is empty when the
	// statement could not be parsed.
	Kind string
	// Node is PostgreSQL's parse tree, nil when Err is set.
	Node *pg.Node
	// Repack is set instead of Node for REPACK, which the grammar lacks.
	Repack *Repack
	// Block is set for the single command of a DO block; Text and Node are the
	// command's.
	Block bool
	// Meta is a command for psql itself, such as `\connect`. It is not SQL.
	Meta string
	// Err says why the statement could not be analyzed; ErrLine is the line
	// PostgreSQL pointed at.
	Err     error
	ErrLine int
}

// End returns the offset after the statement and its semicolon in src, the
// text it was parsed from.
func (s Statement) End(src string) int {
	end := s.Start + len(s.Text)
	for i := end; i < len(src); i++ {
		switch src[i] {
		case ';':
			return i + 1
		case ' ', '\t', '\r', '\n':
		default:
			return end
		}
	}
	return end
}

// File is a parsed migration file.
type File struct {
	Statements []Statement
	Comments   []Comment
}

// Unparsed returns the statements PostgreSQL's parser rejected.
func (f *File) Unparsed() []Statement {
	var out []Statement
	for _, s := range f.Statements {
		if s.Err != nil {
			out = append(out, s)
		}
	}
	return out
}

// Parse splits src into statements and parses each one on its own, so one
// statement that can't be parsed doesn't hide the others. The error is set
// only when the parser itself could not run.
func Parse(src string) (*File, error) {
	// Files written by Windows tools may start with a byte order mark.
	bom := len(src) - len(strings.TrimPrefix(src, "\ufeff"))
	src = src[bom:]

	chunks, comments := split(src)
	f := &File{Comments: comments}
	for i := range f.Comments {
		f.Comments[i].Start += bom
	}
	lines := lineCounter{src: src}
	for _, c := range chunks {
		s := Statement{Text: src[c.start:c.end], Start: c.start + bom, Line: lines.at(c.start)}
		if c.meta {
			s.Meta, _, _ = strings.Cut(s.Text, " ")
			s.Kind = "psql " + s.Meta
			f.Statements = append(f.Statements, s)
			continue
		}
		nodes, err := parseOne(s.Text)
		var syntax *pgwasm.SyntaxError
		switch {
		case errors.As(err, &syntax):
			if s.Repack = parseRepack(s.Text); s.Repack != nil {
				s.Kind = "REPACK"
				break
			}
			s.Err, s.ErrLine = err, s.Line+errorLine(s.Text, syntax.Cursor)
		case err != nil:
			return nil, err
		case len(nodes) != 1:
			// The splitter and PostgreSQL disagree on where this ends.
			// Claiming it was analyzed would hide part of it.
			s.Err, s.ErrLine = errSplit, s.Line
		default:
			s.Node, s.Kind = nodes[0].GetStmt(), Kind(nodes[0].GetStmt())
			if inner, comments, ok := single(s); ok {
				s, f.Comments = inner, append(f.Comments, comments...)
			}
		}
		f.Statements = append(f.Statements, s)
	}
	slices.SortStableFunc(f.Comments, func(a, b Comment) int { return a.Start - b.Start })
	return f, nil
}

var errSplit = errors.New("could not tell where this statement ends")

// Deparse writes a single statement back as SQL.
func Deparse(n *pg.Node) (string, error) {
	raw, err := proto.Marshal(&pg.ParseResult{Stmts: []*pg.RawStmt{{Stmt: n}}})
	if err != nil {
		return "", err
	}
	return pgwasm.Deparse(raw)
}

func parseOne(sql string) ([]*pg.RawStmt, error) {
	if !utf8.ValidString(sql) {
		return nil, &pgwasm.SyntaxError{Message: "the SQL is not valid UTF-8"}
	}
	raw, err := pgwasm.Parse(sql)
	if err != nil {
		return nil, err
	}
	var tree pg.ParseResult
	if err := proto.Unmarshal(raw, &tree); err != nil {
		return nil, err
	}
	return tree.GetStmts(), nil
}

// errorLine returns how many lines below the statement's first line the
// 1-based character position cursor is.
func errorLine(sql string, cursor int) int {
	n := 0
	for _, r := range sql {
		if cursor--; cursor <= 0 {
			break
		}
		if r == '\n' {
			n++
		}
	}
	return n
}
