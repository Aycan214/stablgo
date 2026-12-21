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
