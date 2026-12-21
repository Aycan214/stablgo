package pgwasm

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The first run compiles the parser; later runs must load it from the cache.
func TestCompilationCache(t *testing.T) {
	dir := t.TempDir()
	begin := time.Now()
	if _, err := start(dir); err != nil {
		t.Fatal(err)
	}
	cold := time.Since(begin)
	files := 0
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
		}
		return nil
	})
	if files == 0 {
		t.Fatal("nothing was cached")
	}
	begin = time.Now()
	if _, err := start(dir); err != nil {
		t.Fatal(err)
	}
	warm := time.Since(begin)
	t.Logf("cold %v, cached %v", cold, warm)
	if warm > cold/2 {
		t.Errorf("cached start took %v, uncached %v: the cache is not used", warm, cold)
	}
}

func TestUnusableCacheFallsBack(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-folder")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := start(file); err != nil {
		t.Fatalf("an unusable cache folder must not stop the parser: %v", err)
	}
}
