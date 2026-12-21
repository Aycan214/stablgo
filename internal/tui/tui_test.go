package tui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/theme"
)

func press(t *testing.T, m tea.Model, key tea.KeyMsg) (tea.Model, bool) {
	t.Helper()
	next, cmd := m.Update(key)
	quit := false
	if cmd != nil {
		_, quit = cmd().(tea.QuitMsg)
	}
	return next, quit
}

func TestForm(t *testing.T) {
	enter := tea.KeyMsg{Type: tea.KeyEnter}
	m, quit := press(t, newForm("no/such/folder"), enter)
	if f := m.(form); quit || f.submitted || !strings.Contains(f.View(), "does not exist") {
		t.Error("a missing folder was accepted")
	}
	m, quit = press(t, newForm(`"`+t.TempDir()+`"`), enter) // as "Copy as path" pastes it
	if f := m.(form); !quit || !f.submitted || strings.Contains(f.path(), `"`) {
		t.Errorf("a quoted path was rejected: %s", m.(form).errMsg)
	}
	m, _ = press(t, newForm(""), tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a\r\nb"), Paste: true})
	if f := m.(form); f.submitted || f.path() != "ab" {
		t.Errorf("paste gave %q", f.path())
	}
}

func TestAfterSavesReports(t *testing.T) {
	t.Chdir(t.TempDir())
	rep := &scanner.Report{Target: "x"}
	m, _ := press(t, after{st: theme.New(nil), rep: rep, width: 80}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("h")})
	if a := m.(after); a.savedMsg == "" || a.errMsg != "" {
		t.Errorf("saved=%q err=%q", a.savedMsg, a.errMsg)
	}
	if _, quit := press(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("q")}); !quit {
		t.Error("q does not quit")
	}
}
