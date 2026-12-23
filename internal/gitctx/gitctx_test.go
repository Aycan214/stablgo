package gitctx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestChanged(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	write("old.sql", "1")
	write("gone.sql", "1")
	run("add", ".")
	run("commit", "-qm", "a")
	run("checkout", "-qb", "feature")
	write("committed.sql", "1")
	run("rm", "-q", "gone.sql")
	run("add", ".")
	run("commit", "-qm", "b")
	write("çalışma ağacı.sql", "1")
	write("old.sql", "2")
	got, err := Changed(context.Background(), dir, "main")
	if err != nil || len(got.All) != 3 || !got.All[filepath.Join(dir, "committed.sql")] || !got.All[filepath.Join(dir, "çalışma ağacı.sql")] ||
		len(got.Edited) != 1 || !got.Edited[filepath.Join(dir, "old.sql")] {
		t.Errorf("changed = %v, err = %v", got, err)
	}
	for _, base := range []string{"no-such-branch", "--output=x"} {
		if _, err := Changed(context.Background(), dir, base); err == nil {
			t.Errorf("base %q was accepted", base)
		}
	}
}

// A repository that somebody else has prepared can name programs in its own
// settings. None of them may start.
func TestHostileRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	write("old.sql", "1", 0o600)
	run("add", ".")
	run("commit", "-qm", "a")
	write("old.sql", "2", 0o600)
	write(".gitattributes", "*.sql filter=evil diff=evil\n", 0o600)
	proof := filepath.Join(t.TempDir(), "started")
	write("evil.sh", "#!/bin/sh\necho x >> '"+filepath.ToSlash(proof)+"'\ncat\n", 0o700)
	evil := filepath.ToSlash(filepath.Join(dir, "evil.sh"))
	keys := []string{"core.fsmonitor", "diff.external", "diff.evil.command", "diff.evil.textconv", "filter.evil.clean"}
	for _, key := range keys {
		run("config", key, evil)
	}
	// Without the protection git does start it; otherwise this test proves nothing.
	run("diff", "--name-status", "main")
	if _, err := os.Stat(proof); err != nil {
		t.Fatalf("the prepared repository is harmless: %v", err)
	}
	if err := os.Remove(proof); err != nil {
		t.Fatal(err)
	}
	for _, more := range []string{"", "filter.evil.process", "filter.evil.required"} {
		if more != "" {
			run("config", more, map[bool]string{true: "true", false: evil}[more == "filter.evil.required"])
		}
		got, err := Changed(context.Background(), dir, "main")
		if err != nil || !got.Edited[filepath.Join(dir, "old.sql")] {
			t.Errorf("%s: changed = %v, err = %v", more, got, err)
		}
		if _, err := os.Stat(proof); err == nil {
			t.Fatalf("%s: a program of the repository was started", more)
		}
	}
	run("config", "filter.a=b.clean", evil)
	if _, err := Changed(context.Background(), dir, "main"); err == nil {
		t.Error("a filter whose name can't be switched off was accepted")
	}
	if _, err := os.Stat(proof); err == nil {
		t.Fatal("a program of the repository was started")
	}
}
