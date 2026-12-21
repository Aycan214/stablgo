package sources

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("SELECT 1;"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, p := range []string{"db/2.sql", "db/1.SQL", "db/a/migration.sql", "db/readme.md", "db/node_modules/x.sql", "db/.git/y.sql", "db/testdata/fixtures/1.up.sql"} {
		write(t, p)
	}
	files, err := Load("db")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files.Files {
		got = append(got, f.Path)
	}
	if len(got) != 3 || got[0] != "db/1.SQL" || got[1] != "db/2.sql" || got[2] != "db/a/migration.sql" {
		t.Errorf("files = %v", got)
	}
	// An absolute path inside the working directory is shown relative to it.
	if files, err = Load(filepath.Join(dir, "db", "2.sql")); err != nil || files.Files[0].Path != "db/2.sql" {
		t.Errorf("files = %v, err = %v", files, err)
	}
}

func TestLoadNothingIsAnError(t *testing.T) {
	if _, err := Load(t.TempDir()); !errors.Is(err, ErrNoFiles) {
		t.Errorf("err = %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing folder was accepted")
	}
}

func TestLoadRejectsLinksOutside(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "secret.txt"))
	write(t, filepath.Join(dir, "db", "1.sql"))
	if err := os.Symlink(filepath.Join(dir, "secret.txt"), filepath.Join(dir, "db", "2.sql")); err != nil {
		t.Skip("this system does not allow creating links:", err)
	}
	if _, err := Load(filepath.Join(dir, "db")); err == nil {
		t.Error("a link to a file outside the folder was read")
	}
}
