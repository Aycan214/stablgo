package lsp

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestPositions(t *testing.T) {
	const s = "a😀b\r\nöz\n\nend"
	for _, inUTF8 := range []bool{false, true} {
		x := newText(s, inUTF8)
		for i := range s {
			if i == 7 {
				continue // between \r and \n there is no position
			}
			if got := x.offset(x.position(i)); got != i {
				t.Errorf("utf8 %v: %d → %v → %d", inUTF8, i, x.position(i), got)
			}
		}
		if got := x.offset(Position{99, 0}); got != len(s) {
			t.Error(got)
		}
		if got := x.offset(Position{0, 99}); got != 6 {
			t.Errorf("past the end of a line: %d", got)
		}
	}
	if got := newText(s, false).position(6); got != (Position{0, 4}) {
		t.Errorf("an emoji is two UTF-16 units: %v", got)
	}
}

func TestDifference(t *testing.T) {
	for _, c := range [][2]string{
		{"a\nb\nc\n", "a\nx\nc\n"}, {"a\nb\nc\n", "a\nc\n"}, {"a\nc\n", "a\nb\nc\n"}, {"", "x\n"}, {"x\n", ""}, {"a", "a"}, {"a\na\na\n", "a\na\n"},
		{"b\n", "ab\n"}, {"ab\n", "b\n"}, {"x\ny", "x\ny\nz"}, {"one\ntwo", "two"}, {"ö\nç\n", "ö\nş\nç\n"},
	} {
		old := newText(c[0], false)
		e := difference(old, c[1])
		if got := c[0][:old.offset(e.Range.Start)] + e.NewText + c[0][old.offset(e.Range.End):]; got != c[1] {
			t.Errorf("%q → %q: %+v makes %q", c[0], c[1], e, got)
		}
	}
	if e := difference(newText("a\nb\nc\n", false), "a\nx\nc\n"); e.NewText != "x\n" || e.Range.Start.Line != 1 || e.Range.End.Line != 2 {
		t.Errorf("more than the line changed: %+v", e)
	}
}

func TestURIs(t *testing.T) {
	paths := map[string]string{"file:///home/a%20b/%C3%B6.sql": "/home/a b/ö.sql"}
	if runtime.GOOS == "windows" {
		paths = map[string]string{"file:///c%3A/Users/a%20b/%C3%B6.sql": `C:\Users\a b\ö.sql`, "file:///D:/x.sql": `D:\x.sql`, "file://server/share/x.sql": `\\server\share\x.sql`}
	}
	for uri, want := range paths {
		got, ok := pathOf(uri)
		if !ok || got != want {
			t.Errorf("%s = %q", uri, got)
		}
		if back, _ := pathOf(uriOf(got)); back != filepath.Clean(want) {
			t.Errorf("%s → %s → %q", want, uriOf(got), back)
		}
	}
	for _, uri := range []string{"untitled:Untitled-1", "git:/a.sql", "", "%"} {
		if _, ok := pathOf(uri); ok {
			t.Errorf("%q is a file", uri)
		}
	}
}
