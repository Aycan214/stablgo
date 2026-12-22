// Package gitctx asks git which files a branch changed.
package gitctx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Changes are the absolute paths of files that a branch changed.
type Changes struct {
	Root string // of the repository
	All  map[string]bool
	// Edited holds those that already exist on the base branch.
	Edited map[string]bool
}

// Changed returns the files that differ from the point where the current
// branch left base, including files not committed yet.
func Changed(ctx context.Context, dir, base string) (*Changes, error) {
	if strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("%q is not a branch, tag or commit", base)
	}
	top, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root := filepath.FromSlash(strings.TrimSpace(top))
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	from, err := git(ctx, dir, "merge-base", base, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("%w (in CI, fetch the full history: fetch-depth: 0)", err)
	}
	// Deleted files are left out: there is nothing in them to check.
	diff, err := git(ctx, root, "diff", "--name-status", "--no-renames", "--diff-filter=d", "-z", strings.TrimSpace(from))
	if err != nil {
		return nil, err
	}
	added, err := git(ctx, root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	out := &Changes{Root: root, All: map[string]bool{}, Edited: map[string]bool{}}
	add := func(name string, edited bool) {
		if name != "" {
			p := filepath.Join(root, filepath.FromSlash(name))
			out.All[p] = true
			if edited {
				out.Edited[p] = true
			}
		}
	}
	// "M", "path", "A", "path", …
	fields := strings.Split(diff, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		add(fields[i+1], fields[i] != "A")
	}
	for _, name := range strings.Split(added, "\x00") {
		add(name, false)
	}
	return out, nil
}

// MainBranch finds the branch that others merge into: the one the remote calls
// its default, or main or master. It returns "" outside of a repository.
func MainBranch(ctx context.Context, dir string) string {
	if out, err := git(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if name := strings.TrimSpace(out); name != "" {
			return name
		}
	}
	for _, name := range []string{"origin/main", "origin/master", "main", "master"} {
		if _, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", name+"^{commit}"); err == nil {
			return name
		}
	}
	return ""
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("--base needs git, which was not found")
		}
		msg, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return stdout.String(), nil
}
