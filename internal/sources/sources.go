// Package sources finds migration files and knows how each migration tool
// lays them out and runs them.
package sources

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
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
	// Skip says why the migration tool will not run the file, "" if it does.
	Skip string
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
}

// ErrNoFiles means there was nothing to check, which is never a pass.
var ErrNoFiles = errors.New("no .sql files found")

// skipDirs are folders that never hold the project's own migrations; testdata
// is where Go projects keep test files. Hidden folders are skipped as well.
var skipDirs = map[string]bool{"node_modules": true, "vendor": true, "testdata": true}

// Load reads a .sql file, or every .sql file under a folder in the order a
// migration tool runs them. A
// file that can't be read is an error: leaving it out would hide it.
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
	exists := onDisk()
	all := map[string]bool{}
	for _, p := range paths {
		all[p] = true
	}
	var out Set
	for _, p := range paths {
		if info.IsDir() {
			if undoes(p, all) {
				out.Undo = append(out.Undo, display(p))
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
		f := File{Path: display(p), Abs: abs, SQL: string(data)}
		identify(&f, p, exists)
		out.Files = append(out.Files, f)
	}
	markSkipped(out.Files, exists)
	if len(out.Files) == 0 {
		return Set{}, fmt.Errorf("%w under %s", ErrNoFiles, target)
	}
	return out, nil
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
		if strings.EqualFold(filepath.Ext(p), ".sql") {
			out = append(out, p)
			links[p] = d.Type()&fs.ModeSymlink != 0
		}
		return nil
	})
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(natural(a, b), strings.Compare(a, b)) })
	return out, links, err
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

func display(p string) string {
	if wd, err := os.Getwd(); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			if rel, err := filepath.Rel(wd, abs); err == nil && filepath.IsLocal(rel) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(filepath.Clean(p))
}
