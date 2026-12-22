// Package stats knows how big and how busy the tables in production are. It
// reads planner statistics only, never a row of anyone's data.
package stats

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Format is the version of the stats file.
const Format = 1

// Table is what the server's statistics say about one table.
type Table struct {
	Rows  int64 `json:"rows"`
	Bytes int64 `json:"bytes"` // with indexes and TOAST
	// WritesPerSecond and ScansPerSecond are averages since the statistics were
	// last reset, or over the sample.
	WritesPerSecond float64 `json:"writes_per_second"`
	ScansPerSecond  float64 `json:"scans_per_second"`
	// NullFraction is the share of NULLs per column, as the planner sees it.
	NullFraction map[string]float64 `json:"null_fraction,omitempty"`
	// Hint is set for a size that somebody wrote in the config by hand.
	Hint Size `json:"-"`
}

// Stats describes one database.
type Stats struct {
	Format        int              `json:"stablgo_stats"`
	CapturedAt    time.Time        `json:"captured_at"`
	ServerVersion int              `json:"server_version_num"`
	Tables        map[string]Table `json:"tables"` // "public.orders"
	// InvalidIndexes are left behind by a CREATE INDEX CONCURRENTLY that failed.
	InvalidIndexes []string `json:"invalid_indexes,omitempty"`

	// Source says where the numbers come from, for the report.
	Source string `json:"-"`
	// Default is the size of every table without numbers, "" if unknown.
	Default Size `json:"-"`
}

// Size is how long work that reads or rewrites a table takes, roughly.
type Size string

const (
	Unknown Size = ""
	Small   Size = "small"  // under 10,000 rows
	Medium  Size = "medium" // up to a million
	Large   Size = "large"  // up to ten million
	Huge    Size = "huge"   // more, or over 5 GB
)

const (
	smallRows, mediumRows, largeRows = 10_000, 1_000_000, 10_000_000
	hugeBytes                        = 5 << 30
	// StaleAfter is how old a stats file may get before the report says so.
	StaleAfter = 30 * 24 * time.Hour
)

// ParseSize reads a size written by hand.
func ParseSize(s string) (Size, error) {
	switch v := Size(strings.ToLower(strings.TrimSpace(s))); v {
	case Small, Medium, Large, Huge:
		return v, nil
	}
	return Unknown, fmt.Errorf("unknown table size %q (use small, medium, large or huge)", s)
}

// Size sorts a table into a class.
func (t Table) Size() Size {
	switch {
	case t.Hint != Unknown:
		return t.Hint
	case t.Rows > largeRows || t.Bytes > hugeBytes:
		return Huge
	case t.Rows > mediumRows:
		return Large
	case t.Rows >= smallRows:
		return Medium
	}
	return Small
}

// Measured reports whether the numbers come from a server.
func (t Table) Measured() bool { return t.Hint == Unknown }

// Table returns what is known about a table. Without statistics every table
// has an unknown size. It accepts a nil receiver.
func (s *Stats) Table(name string) (Table, bool) {
	if s == nil {
		return Table{}, false
	}
	if t, ok := s.Tables[name]; ok {
		return t, true
	}
	if s.Default != Unknown {
		return Table{Hint: s.Default}, true
	}
	return Table{}, false
}

// LooksLikeDevelopment reports whether not a single table has 10,000 rows.
// Such numbers rarely come from production, so nothing should be called
// harmless because of them.
func (s *Stats) LooksLikeDevelopment() bool {
	measured := false
	for _, t := range s.Tables {
		if t.Measured() {
			if t.Size() != Small {
				return false
			}
			measured = true
		}
	}
	return measured
}

// Hint sets a table's size by hand. "default" stands for every table that has
// no numbers.
func (s *Stats) Hint(table string, size Size) {
	if table == "default" {
		s.Default = size
		return
	}
	if !strings.Contains(table, ".") {
		table = "public." + table
	}
	if s.Tables == nil {
		s.Tables = map[string]Table{}
	}
	t := s.Tables[table]
	t.Hint = size
	s.Tables[table] = t
}

// Parse reads the JSON that Query returns.
func Parse(data []byte) (*Stats, error) {
	s := &Stats{}
	// Windows PowerShell writes UTF-16 when it redirects output into a file.
	if len(data) >= 2 && data[0] == 0xff && data[1] == 0xfe {
		units := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
		}
		data = []byte(string(utf16.Decode(units)))
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(string(data), "\ufeff")), s); err != nil {
		return nil, fmt.Errorf("not a stablgo stats file: %w", err)
	}
	switch {
	case s.Format == 0:
		return nil, errors.New("not a stablgo stats file: create one with `stablgo stats`")
	case s.Format > Format:
		return nil, fmt.Errorf("the stats file has format %d, this stablgo reads up to %d; update stablgo", s.Format, Format)
	case s.CapturedAt.IsZero():
		return nil, errors.New("the stats file doesn't say when it was made")
	}
	return s, nil
}

// Load reads a stats file.
func Load(path string) (*Stats, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.Source = path
	return s, nil
}

// Rows writes a row count the way people say it: 850, 12K, 3.4M.
func Rows(n int64) string {
	short := func(v float64, unit string) string {
		s := strconv.FormatFloat(v, 'f', 1, 64)
		if v >= 10 {
			s = strconv.FormatFloat(v, 'f', 0, 64)
		}
		return strings.TrimSuffix(s, ".0") + unit
	}
	switch v := float64(n); {
	case n >= 999_500_000:
		return short(v/1e9, "B")
	case n >= 999_500:
		return short(v/1e6, "M")
	case n >= 1_000:
		return short(v/1e3, "K")
	}
	return strconv.FormatInt(n, 10)
}

// Bytes writes a size in MB or GB.
func Bytes(n int64) string {
	switch {
	case n >= 1<<30:
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64), ".0") + " GB"
	case n >= 1<<20:
		return strconv.FormatInt(n>>20, 10) + " MB"
	}
	return "< 1 MB"
}
