package pgmodel

import (
	_ "embed"
	"encoding/json"
	"fmt"
)

// Row is one fact of the lock table: what a command does to one object.
type Row struct {
	Op string `json:"op"`
	// Role is the object the lock is on: "table" is the one the command
	// names, others are pulled in ("referenced", "parent", "partition").
	// The rows are checked against real servers in postgres_test.go.
	Role string `json:"role"`
	Lock Mode   `json:"lock"`
	Work Work   `json:"work"`
	// Since and Until limit the row to PostgreSQL versions; 0 is no limit.
	Since int    `json:"since,omitempty"`
	Until int    `json:"until,omitempty"`
	Note  string `json:"note,omitempty"`
	// Doc is the page of the PostgreSQL documentation that says so.
	Doc string `json:"doc"`
}

//go:embed locks.json
var locksJSON []byte

var table = func() []Row {
	var rows []Row
	if err := json.Unmarshal(locksJSON, &rows); err != nil {
		panic(fmt.Sprintf("locks.json: %v", err))
	}
	return rows
}()

// Table returns the lock table for a PostgreSQL version.
func Table(version int) []Row {
	var out []Row
	for _, r := range table {
		if (r.Since == 0 || version >= r.Since) && (r.Until == 0 || version <= r.Until) {
			out = append(out, r)
		}
	}
	return out
}

// lookup returns what op does to the object in role.
func lookup(op, role string, version int) (Row, bool) {
	for _, r := range table {
		if r.Op == op && r.Role == role && (r.Since == 0 || version >= r.Since) && (r.Until == 0 || version <= r.Until) {
			return r, true
		}
	}
	return Row{}, false
}

// Effect is what a statement does to one object.
type Effect struct {
	Object string `json:"object"` // "public.orders"
	Role   string `json:"role"`
	Lock   Mode   `json:"lock"`
	Work   Work   `json:"work"`
	Blocks Blocks `json:"blocks"`
	Op     string `json:"-"`
}

// Blocks says whose work waits while the lock is held.
type Blocks struct {
	Reads  bool `json:"reads"`
	Writes bool `json:"writes"`
	DDL    bool `json:"ddl"`
}

// effect looks op up in the lock table. An op without a row is a programming
// error that the tests catch.
func effect(op, role, object string, version int) Effect {
	r, ok := lookup(op, role, version)
	if !ok {
		// Not available in this version (REPACK before 19): the newest known
		// behavior is the closest answer.
		if r, ok = lookup(op, role, 1<<30); !ok {
			panic(fmt.Sprintf("locks.json has no %s for %s", op, role))
		}
	}
	return newEffect(op, role, object, r.Lock, r.Work)
}

func newEffect(op, role, object string, lock Mode, work Work) Effect {
	return Effect{Object: object, Role: role, Lock: lock, Work: work, Op: op,
		Blocks: Blocks{Reads: lock.BlocksReads(), Writes: lock.BlocksWrites(), DDL: lock.BlocksDDL()}}
}
