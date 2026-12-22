package sqlparse

import (
	"strings"

	pg "github.com/pganalyze/pg_query_go/v18"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Means reports whether sql is read as exactly the tree n. A tree that was
// written as text and read again must not have changed its meaning on the way,
// for example because of a missing parenthesis.
func Means(sql string, n *pg.Node) bool {
	parsed, err := Parse(sql)
	if err != nil || len(parsed.Statements) != 1 || parsed.Statements[0].Node == nil {
		return false
	}
	return proto.Equal(normal(parsed.Statements[0].Node), normal(n))
}

// normal copies a tree without what doesn't belong to its meaning: positions,
// and values that the parser fills in by itself.
func normal(n *pg.Node) *pg.Node {
	out := proto.Clone(n).(*pg.Node)
	Walk(out, func(m proto.Message) {
		r := m.ProtoReflect()
		r.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if name := string(fd.Name()); fd.Kind() == protoreflect.Int32Kind && (strings.HasSuffix(name, "location") || strings.HasSuffix(name, "list_start") || strings.HasSuffix(name, "list_end")) {
				r.Clear(fd)
			}
			return true
		})
		switch m := m.(type) {
		case *pg.IndexStmt:
			if m.AccessMethod == "btree" {
				m.AccessMethod = ""
			}
		case *pg.Constraint:
			m.InitiallyValid = !m.SkipValidation
		}
	})
	return out
}
