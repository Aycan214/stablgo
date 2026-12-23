// Package gitctx asks git which files a branch changed.
package gitctx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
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
	noFilters, err := withoutFilters(ctx, root)
	if err != nil {
		return nil, err
	}
	diff, err := git(ctx, root, append(noFilters, "diff", "--name-status", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--ignore-submodules=all", "--diff-filter=d", "-z", strings.TrimSpace(from))...)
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

// safety turns off every git feature that could start a program named in the
// repository's own settings: checking a folder that somebody else has sent
// must not run their code. Git's guard against folders of other users stays on.
var safety = []string{
	"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.pager=cat",
	"-c", "diff.external=", "-c", "core.sshCommand=false", "-c", "protocol.allow=never", "--no-pager",
}

// withoutFilters returns the git options that turn off the filters defined in
// the repository's own settings. Git would run them to compare edited files.
// Those of the user, such as Git LFS, keep working.
func withoutFilters(ctx context.Context, dir string) ([]string, error) {
	out, err := git(ctx, dir, "config", "--show-scope", "--name-only", "-z", "--get-regexp", `^filter\.`)
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return nil, nil // there are none
		}
		return nil, err
	}
	var opts []string
	done := map[string]bool{}
	fields := strings.Split(out, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		scope, key := fields[i], fields[i+1]
		if scope != "local" && scope != "worktree" {
			continue
		}
		name := key[:strings.LastIndexByte(key, '.')]
		if strings.ContainsAny(name, "=\n") {
			return nil, fmt.Errorf("the repository defines a git filter with an unsafe name: %q", name)
		}
		if !done[name] {
			done[name] = true
			opts = append(opts, "-c", name+".clean=", "-c", name+".smudge=", "-c", name+".process=", "-c", name+".required=false")
		}
	}
	return opts, nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(append(append([]string{}, safety...), "-C", dir), args...)...)
	// Nothing is fetched either: a repository can say which program does that.
	cmd.Env = append(os.Environ(), "GIT_ALLOW_PROTOCOL=none", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("--base needs git, which was not found")
		}
		msg, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if msg == "" {
			return "", fmt.Errorf("git: %w", err)
		}
		return "", fmt.Errorf("git: %s", msg)
	}
	return stdout.String(), nil
}
