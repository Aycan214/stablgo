package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/trace"
)

// traceURLVariable holds the URL of a test server for --trace.
const traceURLVariable = "STABLGO_TRACE_URL"

// tryMigrations runs the migrations on a test server. It can't be turned on in
// the config file: a pull request can change that file, and this runs its SQL.
func tryMigrations(ctx context.Context, where string, set sources.Set, opts analyze.Options) (*trace.Result, error) {
	if where == "" {
		where = os.Getenv(traceURLVariable)
	}
	major, image := analyze.DefaultPostgres, ""
	if v, err := strconv.Atoi(opts.Postgres.TargetVersion); err == nil {
		major = v
	} else if s := opts.Stats; s != nil && s.ServerVersion > 0 {
		major = s.ServerVersion / 10000
	} else if set.Server.Major >= analyze.MinPostgres && set.Server.Major <= analyze.MaxPostgres {
		major = set.Server.Major
	}
	if set.Server.Major == major {
		image = set.Server.Image
	}
	server, err := trace.Start(ctx, where, major, image, func(s string) { fmt.Fprintln(os.Stderr, s) })
	if err != nil && ctx.Err() != nil {
		err = errors.New(i18n.T("cancelled"))
	}
	if err != nil {
		return nil, err
	}
	defer server.Stop()
	if server.Major != major {
		fmt.Fprintln(os.Stderr, i18n.Tf("The test server runs PostgreSQL %d, the migrations are for %d", server.Major, major))
	}
	isNew := func(f sources.File) bool { return opts.Base == "" || opts.Changed[f.Abs] }
	result, err := trace.Run(ctx, server, set, isNew, opts.Base != "")
	if err != nil && ctx.Err() != nil {
		err = errors.New(i18n.T("cancelled"))
	}
	return result, err
}
