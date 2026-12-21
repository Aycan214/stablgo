// Package pgmodel knows how PostgreSQL behaves: which lock each command takes
// on which table, whom that lock blocks, and whether the table is scanned or
// rewritten while it is held. The facts are data (locks.json), one row per
// command and version range, each with the documentation page it comes from.
package pgmodel

import (
	"fmt"
	"slices"
)

// Mode is a table lock mode, numbered as in PostgreSQL.
type Mode int

const (
	NoLock Mode = iota
	AccessShare
	RowShare
	RowExclusive
	ShareUpdateExclusive
	Share
	ShareRowExclusive
	Exclusive
	AccessExclusive
)

var modeNames = []string{"", "ACCESS SHARE", "ROW SHARE", "ROW EXCLUSIVE", "SHARE UPDATE EXCLUSIVE", "SHARE", "SHARE ROW EXCLUSIVE", "EXCLUSIVE", "ACCESS EXCLUSIVE"}

func (m Mode) String() string {
	if m < NoLock || int(m) >= len(modeNames) {
		return fmt.Sprintf("lock mode %d", int(m))
	}
	return modeNames[m]
}

// MarshalText writes the mode's name.
func (m Mode) MarshalText() ([]byte, error) { return []byte(m.String()), nil }

// UnmarshalText reads a mode's name.
func (m *Mode) UnmarshalText(b []byte) error {
	i := slices.Index(modeNames, string(b))
	if i < 0 {
		return fmt.Errorf("unknown lock mode %q", b)
	}
	*m = Mode(i)
	return nil
}

// conflicts is table 13.2 of the PostgreSQL documentation ("Conflicting Lock
// Modes"): the modes that each mode has to wait for.
var conflicts = [...][]Mode{
	NoLock:               nil,
	AccessShare:          {AccessExclusive},
	RowShare:             {Exclusive, AccessExclusive},
	RowExclusive:         {Share, ShareRowExclusive, Exclusive, AccessExclusive},
	ShareUpdateExclusive: {ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	Share:                {RowExclusive, ShareUpdateExclusive, ShareRowExclusive, Exclusive, AccessExclusive},
	ShareRowExclusive:    {RowExclusive, ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	Exclusive:            {RowShare, RowExclusive, ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
	AccessExclusive:      {AccessShare, RowShare, RowExclusive, ShareUpdateExclusive, Share, ShareRowExclusive, Exclusive, AccessExclusive},
}

// Conflicts reports whether two sessions can't hold a and b on the same table.
func Conflicts(a, b Mode) bool { return slices.Contains(conflicts[a], b) }

// BlocksReads reports whether SELECT has to wait while m is held.
func (m Mode) BlocksReads() bool { return Conflicts(m, AccessShare) }

// BlocksWrites reports whether INSERT, UPDATE and DELETE have to wait.
func (m Mode) BlocksWrites() bool { return Conflicts(m, RowExclusive) }

// BlocksDDL reports whether other schema changes, VACUUM and concurrent index
// builds have to wait.
func (m Mode) BlocksDDL() bool { return Conflicts(m, ShareUpdateExclusive) }

// Work is what a command does while it holds its lock. It decides how long the
// lock lasts: instant work doesn't depend on the table's size.
type Work string

const (
	Instant Work = "instant"
	Scan    Work = "scan"        // reads every row
	Build   Work = "index-build" // reads every row and writes an index
	Rewrite Work = "rewrite"     // writes a new copy of the table and its indexes
	Rows    Work = "rows"        // depends on the rows the statement touches
)

// Long reports whether the work grows with the table.
func (w Work) Long() bool { return w != Instant && w != "" }
