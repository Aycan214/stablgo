// Package project is what the editor and the agent server ask for: a check or a
// fix of the migrations in the working directory, with the project's config.
package project

import (
	"context"

	"github.com/Aycan214/stablgo/internal/fixer"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

// Request says what to look at.
type Request struct {
	// Path is a folder or a .sql file. Empty takes the folder from the config,
	// or the folder of File, or the working directory.
	Path string
	// File is the absolute path of the one migration the caller is interested
	// in. The others give its context.
	File string
	// Edits holds text that is not saved yet, by absolute path.
	Edits map[string]string
	// Draft is SQL without a file, taken as the next migration.
	Draft string
	// Base is the branch that has the deployed migrations. Empty takes it from
	// the config, "auto" finds the main branch, "none" compares with nothing.
	Base     string
	Postgres string
	Only     []string
}

// DraftPath is the name of a Draft in the report.
const DraftPath = "draft.sql"

// Result is a finished check.
type Result struct {
	Report *scanner.Report
	Set    sources.Set
	// Deployed is set if File exists on the base branch without a change, so
	// nobody can change it anymore.
	Deployed bool
}

// Project checks and fixes migrations.
type Project interface {
	Check(ctx context.Context, r Request) (*Result, error)
	// Fix works out the changes for r.File, limited to the findings that
	// wanted accepts. It writes nothing.
	Fix(ctx context.Context, r Request, wanted func(scanner.Finding) bool) (*fixer.Plan, error)
}
