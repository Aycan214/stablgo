package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/fixer"
	"github.com/Aycan214/stablgo/internal/gitctx"
	"github.com/Aycan214/stablgo/internal/ignore"
	"github.com/Aycan214/stablgo/internal/project"
	"github.com/Aycan214/stablgo/internal/reporter"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
)

// workingProject checks the migrations of the working directory with its
// config file, for the editor and the agent server. It never connects to a
// database and never runs SQL: nobody asked for that by opening a file.
type workingProject struct {
	mu      sync.Mutex
	changes map[string]*changesAt // by folder and base branch
}

type changesAt struct {
	at      time.Time
	changes *gitctx.Changes
	err     error
}

// changesFor is how long the answer of git stays good. An editor asks after
// every pause in typing.
const changesFor = 5 * time.Second

// changed asks git, or takes the last answer unless that says that file is
// deployed: it may have been saved since.
func (p *workingProject) changed(ctx context.Context, dir, base, file string) (*gitctx.Changes, error) {
	key := dir + "\x00" + base
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.changes[key]; c != nil && time.Since(c.at) < changesFor && (c.err != nil || file == "" || c.changes.All[file]) {
		return c.changes, c.err
	}
	changes, err := gitctx.Changed(ctx, dir, base)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if p.changes == nil {
		p.changes = map[string]*changesAt{}
	}
	p.changes[key] = &changesAt{time.Now(), changes, err}
	return changes, err
}

// prepare loads the migrations and the settings for a request.
func (p *workingProject) prepare(ctx context.Context, r project.Request) (sources.Set, analyze.Options, *fileConfig, bool, error) {
	none := func(err error) (sources.Set, analyze.Options, *fileConfig, bool, error) {
		return sources.Set{}, analyze.Options{}, nil, false, err
	}
	cfg, err := loadConfig("")
	if err != nil {
		return none(err)
	}
	value := func(key string) string {
		if cfg == nil {
			return ""
		}
		return cfg.values[key]
	}
	target := r.Path
	if folder := value("migrations"); target == "" && folder != "" && (r.File == "" || inside(folder, r.File)) {
		target = folder
	}
	if info, err := os.Stat(target); target != "" && err == nil && !info.IsDir() && r.File == "" {
		r.File, target = sources.Resolve(target), ""
	}
	if target == "" {
		target = "."
		if r.File != "" {
			target = filepath.Dir(r.File)
			if filepath.Base(r.File) == "migration.sql" {
				target = filepath.Dir(target) // Prisma: one folder per migration
			}
		}
	}
	opts := analyze.Options{Target: sources.Display(target), Only: r.Only}
	opts.Ignore = ignore.Options{Now: time.Now(), RequireReason: value("require-ignore-reason") == "true", OwnOnly: value("compat-ignore-comments") == "false"}
	if cfg != nil {
		opts.Skip, opts.Enable = cfg.lists["skip"], cfg.lists["enable"]
		opts.Own, opts.Settings = cfg.own, cfg.lists["require-settings"]
		if len(opts.Only) == 0 {
			opts.Only = cfg.lists["only"]
		}
	}
	if v, from := r.Postgres, "chosen"; v != "" || value("pg-version") != "" {
		if v == "" {
			v, from = value("pg-version"), cfg.path
		}
		if v, err = analyze.ParsePostgres(v); err != nil {
			return none(err)
		}
		opts.Postgres = scanner.Postgres{TargetVersion: v, Source: from}
	}
	if file := value("stats-file"); file != "" || cfg != nil && len(cfg.tables) > 0 {
		if opts.Stats, err = savedSizes(file, cfg); err != nil {
			return none(err)
		}
	}

	set, err := sources.Load(target)
	switch {
	case err != nil && (len(r.Edits) == 0 && r.Draft == "" || errors.Is(err, sources.ErrOtherDatabase)):
		return none(err)
	case err != nil:
		set = sources.Set{} // nothing is saved yet
	}
	if len(r.Edits) > 0 {
		leftOut := map[string]bool{}
		for _, f := range set.Foreign {
			leftOut[f.Path] = true
		}
		for _, p := range set.Undo {
			leftOut[p] = true
		}
		edits := map[string]string{}
		for abs, text := range r.Edits {
			if (abs == r.File || inside(target, abs)) && !leftOut[sources.Display(abs)] {
				edits[abs] = text
			}
		}
		set = set.Edit(edits)
	}

	// What is new? That decides which migrations belong together, and which
	// can still be changed.
	base := r.Base
	if base == "" {
		if base = value("base"); base == "" && r.File != "" {
			base = "auto"
		}
	}
	if base == "auto" {
		if base = gitctx.MainBranch(ctx, target); base == "" {
			base = "none"
		}
	}
	deployed := false
	if base != "none" && base != "" {
		changes, err := p.changed(ctx, target, base, r.File)
		if err != nil && r.Base != "" && r.Base != "auto" {
			return none(err)
		}
		if err == nil {
			opts.Base, opts.Changed, opts.Edited = base, map[string]bool{}, changes.Edited
			for abs := range changes.All {
				opts.Changed[abs] = true
			}
			for abs := range r.Edits {
				if _, err := os.Stat(abs); err != nil {
					opts.Changed[abs] = true // git can't know a file that isn't saved
				}
			}
			deployed = r.File != "" && !opts.Changed[r.File]
		}
	}
	if r.Draft != "" {
		set = set.Draft(project.DraftPath, r.Draft)
		if opts.Base == "" {
			opts.Base, opts.Changed = "none", map[string]bool{}
		}
		opts.Changed[project.DraftPath] = true
	} else if r.File != "" && (opts.Base == "" || deployed) {
		// The file and all that come after it count as one deploy: they tell
		// whether a foreign key gets its index later, for example.
		opts.Base, opts.Changed, opts.Edited = "none", map[string]bool{}, nil
		after := false
		for _, f := range set.Files {
			if after = after || f.Abs == r.File; after {
				opts.Changed[f.Abs] = true
			}
		}
	}
	return set, opts, cfg, deployed, nil
}

func (p *workingProject) Check(ctx context.Context, r project.Request) (*project.Result, error) {
	set, opts, cfg, deployed, err := p.prepare(ctx, r)
	if err != nil {
		return nil, err
	}
	rep, err := analyze.Run(ctx, set, opts)
	if err != nil {
		return nil, err
	}
	if rep.Interrupted {
		return nil, ctx.Err()
	}
	reporter.Localize(rep)
	if cfg != nil {
		rep.ApplySuppressions(cfg.ignore, time.Now())
	}
	return &project.Result{Report: rep, Set: set, Deployed: deployed}, nil
}

func (p *workingProject) Fix(ctx context.Context, r project.Request, wanted func(scanner.Finding) bool) (*fixer.Plan, error) {
	set, opts, _, deployed, err := p.prepare(ctx, r)
	if err != nil {
		return nil, err
	}
	if deployed || opts.Edited[r.File] {
		return nil, fmt.Errorf("%s is on the base branch already. Migration tools refuse a file that changes after it ran, so write a new migration instead", sources.Display(r.File))
	}
	return fixer.BuildSome(ctx, set, opts, func(f sources.File) bool { return f.Abs == r.File }, wanted)
}

// inside reports whether a file lies in a folder.
func inside(folder, file string) bool {
	rel, err := filepath.Rel(sources.Resolve(folder), file)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
