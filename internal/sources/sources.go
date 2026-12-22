// Package sources finds migration files and knows how each migration tool
// lays them out and runs them.
package sources

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// File is one migration file.
type File struct {
	// Path is slash-separated and relative to the working directory when the
	// file is inside it, so CI can link it to the repository.
	Path string
	// Abs is the file's absolute path with links resolved.
	Abs  string
	Tool string // "prisma", "goose"; "sql" if no tool was recognized
	// SQL is the part that a deploy runs. A "down" section is replaced by
	// spaces, so positions still match the file.
	SQL      string
	Sections []Section
	// TxUnsure is set when the transaction behavior depends on the tool's
	// version, and the project doesn't say which one it uses.
	TxUnsure bool
	// Skip says why the migration tool will not run the file, "" if it does.
	Skip string
	// Code is set for a migration in TypeScript or JavaScript. SQL is what it
	// sends then.
	Code *Code
}

// ModeAt returns how the tool runs the statement at a byte offset.
func (f File) ModeAt(offset int) (mode TxMode, section int) {
	section = -1
	for i, s := range f.Sections {
		if s.Start <= offset {
			mode, section = s.Mode, i
		}
	}
	return mode, section
}

// Set is what Load found.
type Set struct {
	Files []File
	// Undo lists the files that only revert a migration. A deploy doesn't run
	// them, so they are not checked.
	Undo []string
	// Foreign lists the migrations of other databases.
	Foreign []Foreign
	// Unread lists files that look like migrations of a tool that stablgo
	// doesn't know.
	Unread []string
	// Server is the PostgreSQL version that the project's files name.
	Server Server
	edited map[string]string // text that replaces a file, by absolute path
}

// Read returns a file of the set as it is on disk, or as it was edited.
func (s Set) Read(abs string) (string, error) {
	if text, ok := s.edited[abs]; ok {
		return text, nil
	}
	data, err := os.ReadFile(abs)
	return string(data), err
}

// Draft adds SQL that has no file yet as the last migration. It runs the way
// most of the project's migrations run.
func (s Set) Draft(name, sql string) Set {
	f := File{Path: name, Abs: name, Tool: "sql", SQL: sql, Sections: []Section{{Mode: TxUnknown}}}
	if n := len(s.Files); n > 0 {
		last := s.Files[n-1]
		f.Tool = last.Tool
		votes := map[TxMode]int{}
		for _, o := range s.Files {
			if o.Tool == last.Tool && len(o.Sections) > 0 {
				mode := o.Sections[0].Mode
				if votes[mode]++; votes[mode] > votes[f.Sections[0].Mode] || f.Sections[0].Mode == TxUnknown {
					f.Sections[0].Mode, f.TxUnsure = mode, o.TxUnsure
				}
			}
		}
	}
	out := s
	out.Files = append(slices.Clone(s.Files), f)
	return out
}

// ErrNoFiles means there was nothing to check, which is never a pass.
var ErrNoFiles = errors.New("no migrations found")

// ErrOtherDatabase means that no migration is for PostgreSQL. That is no pass
// either.
var ErrOtherDatabase = errors.New("stablgo checks PostgreSQL migrations only, so nothing was checked")

// skipDirs are folders that never hold the project's own migrations; testdata
// is where Go projects keep test files. Hidden folders are skipped as well.
var skipDirs = map[string]bool{"node_modules": true, "vendor": true, "testdata": true}

// Load reads a migration, or every migration under a folder in the order a
// migration tool runs them: .sql files, and TypeScript or JavaScript of the
// libraries that package script knows. A file that can't be read is an error:
// leaving it out would hide it.
func Load(target string) (Set, error) {
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Set{}, fmt.Errorf("%s does not exist", target)
		}
		return Set{}, err
	}
	paths, links := []string{target}, map[string]bool{}
	if info.IsDir() {
		if paths, links, err = find(target); err != nil {
			return Set{}, err
		}
	}
	root := resolve(target)
	exists, prisma := onDisk(), once(prismaMode)
	all := map[string]bool{}
	for _, p := range paths {
		all[p] = true
	}
	var out Set
	var code []File
	for _, p := range paths {
		if info.IsDir() {
			if undoes(p, all) {
				out.Undo = append(out.Undo, Display(p))
				continue
			}
			if links[p] {
				if err := insideRoot(target, p); err != nil {
					return Set{}, err
				}
			}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return Set{}, err
		}
		// Looking links up is slow, and only root can contain any that the
		// walk followed.
		abs := root
		if rel, err := filepath.Rel(target, p); err == nil && rel != "." {
			abs = filepath.Join(root, rel)
		}
		f := File{Path: Display(p), Abs: abs, SQL: string(data)}
		if isCode(p) {
			code = append(code, f)
			continue
		}
		identify(&f, p, exists, prisma)
		out.Files = append(out.Files, f)
	}
	if len(code) > 0 {
		dir := root
		if !info.IsDir() {
			dir = filepath.Dir(root)
		}
		out.Files = append(out.Files, out.runCode(dir, code)...)
		out.order()
	}
	if len(out.Files) == 0 {
		return Set{}, fmt.Errorf("%w under %s", ErrNoFiles, target)
	}
	sortForTools(out.Files)
	if out.setApart(root); len(out.Files) == 0 {
		f := out.Foreign[0]
		return Set{}, fmt.Errorf("%w: %s is written for %s (%s)", ErrOtherDatabase, f.Path, f.Database, f.Why)
	}
	markSkipped(out.Files, exists)
	dir := root
	if !info.IsDir() {
		dir = filepath.Dir(root)
	}
	out.Server = postgresOf(dir)
	return out, nil
}

// Edit returns the set with other contents: edits maps absolute paths to the
// whole new text of a file. A path that is not in the set yet is a new file.
func (s Set) Edit(edits map[string]string) Set {
	exists, prisma := onDisk(), once(prismaMode)
	out := Set{Undo: s.Undo, Foreign: s.Foreign, Unread: s.Unread, Server: s.Server, edited: map[string]string{}}
	var code []File
	add := func(abs, shown string) {
		f := File{Path: shown, Abs: abs, SQL: edits[abs]}
		if isCode(abs) {
			code = append(code, f)
			return
		}
		identify(&f, abs, exists, prisma)
		out.Files = append(out.Files, f)
	}
	maps.Copy(out.edited, s.edited)
	maps.Copy(out.edited, edits)
	seen := map[string]bool{}
	for _, f := range s.Files {
		if _, edited := edits[f.Abs]; edited {
			seen[f.Abs] = true
			add(f.Abs, f.Path)
			continue
		}
		out.Files = append(out.Files, f)
	}
	for abs := range edits {
		if !seen[abs] && !strings.HasSuffix(abs, ".down.sql") {
			add(abs, Display(abs))
		}
	}
	if len(code) > 0 {
		out.Files = append(out.Files, out.runCode(filepath.Dir(code[0].Abs), code)...)
	}
	out.order()
	sortForTools(out.Files)
	markSkipped(out.Files, exists)
	return out
}

func (s *Set) order() {
	slices.SortStableFunc(s.Files, func(a, b File) int { return cmp.Or(runOrder(a.Abs, b.Abs), strings.Compare(a.Abs, b.Abs)) })
}

// Resolve returns the absolute path with links resolved, as File.Abs has it. The
// file itself need not exist.
func Resolve(p string) string {
	if _, err := os.Lstat(p); err != nil {
		return filepath.Join(resolve(filepath.Dir(p)), filepath.Base(p))
	}
	return resolve(p)
}

func resolve(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	return p
}

// onDisk returns a cached check for a file, as every migration of a folder
// asks for the same few.
func onDisk() func(parts ...string) bool {
	seen := map[string]bool{}
	return func(parts ...string) bool {
		p := filepath.Join(parts...)
		found, known := seen[p]
		if !known {
			_, err := os.Stat(p)
			found = err == nil
			seen[p] = found
		}
		return found
	}
}

// once remembers prismaMode's answer, as every migration of a folder asks.
func once(find func(string) (TxMode, bool)) func(string) (TxMode, bool) {
	type answer struct {
		mode  TxMode
		known bool
	}
	seen := map[string]answer{}
	return func(dir string) (TxMode, bool) {
		a, ok := seen[dir]
		if !ok {
			full, err := filepath.Abs(dir)
			if err != nil {
				full = dir
			}
			a.mode, a.known = find(full)
			seen[dir] = a
		}
		return a.mode, a.known
	}
}

func find(root string) (files []string, links map[string]bool, err error) {
	var out []string
	links = map[string]bool{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (skipDirs[d.Name()] || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(p), ".sql") || likelyCode(p) && !inside(root, p, skipCode) {
			out = append(out, p)
			links[p] = d.Type()&fs.ModeSymlink != 0
		}
		return nil
	})
	// Next to its source, a compiled file is a copy.
	all := map[string]bool{}
	for _, p := range out {
		all[p] = true
	}
	out = slices.DeleteFunc(out, func(p string) bool {
		ext := filepath.Ext(p)
		return strings.HasSuffix(ext, "js") && all[strings.TrimSuffix(p, ext)+strings.TrimSuffix(ext, "js")+"ts"]
	})
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(runOrder(a, b), strings.Compare(a, b)) })
	return out, links, err
}

// inside reports whether a folder with one of the names is between root and p.
func inside(root, p string, names map[string]bool) bool {
	rel, err := filepath.Rel(root, filepath.Dir(p))
	return err == nil && slices.ContainsFunc(strings.Split(rel, string(filepath.Separator)), func(d string) bool { return names[d] })
}

// insideRoot rejects a link that leaves the folder. In CI the folder can come
// from a stranger's pull request, and a "migration" linked to a file of the
// build machine would end up quoted in the report.
func insideRoot(root, p string) error {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	realPath, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(realRoot, realPath); err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("%s is a link to a file outside %s", p, root)
	}
	return nil
}

// Display writes a path the way reports do: relative to the working directory
// when it is inside.
func Display(p string) string {
	if wd, err := os.Getwd(); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			if rel, err := filepath.Rel(wd, abs); err == nil && filepath.IsLocal(rel) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(filepath.Clean(p))
}
