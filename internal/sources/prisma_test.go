package sources

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrismaVersion(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		mode  TxMode
		known bool
	}{
		"nothing":             {nil, TxSingleSend, false},
		"exact old":           {map[string]string{"package.json": `{"devDependencies":{"prisma":"7.3.0"}}`}, TxSingleSend, true},
		"exact new":           {map[string]string{"package.json": `{"devDependencies":{"prisma":"7.4.0"}}`}, TxNone, true},
		"caret below 7":       {map[string]string{"package.json": `{"devDependencies":{"prisma":"^6.19.0"}}`}, TxSingleSend, true},
		"caret across":        {map[string]string{"package.json": `{"devDependencies":{"prisma":"^7.2.0"}}`}, TxSingleSend, false},
		"tilde":               {map[string]string{"package.json": `{"dependencies":{"@prisma/client":"~7.3.1"}}`}, TxSingleSend, true},
		"caret new":           {map[string]string{"package.json": `{"dependencies":{"prisma":"^7.5.0"}}`}, TxNone, true},
		"next major":          {map[string]string{"package.json": `{"dependencies":{"prisma":"^8.0.0"}}`}, TxNone, true},
		"latest":              {map[string]string{"package.json": `{"dependencies":{"prisma":"latest"}}`}, TxSingleSend, false},
		"wildcard":            {map[string]string{"package.json": `{"dependencies":{"prisma":"7.x"}}`}, TxSingleSend, false},
		"broken":              {map[string]string{"package.json": `{`}, TxSingleSend, false},
		"installed wins":      {map[string]string{"package.json": `{"devDependencies":{"prisma":"^7.2.0"}}`, "node_modules/prisma/package.json": `{"version":"7.9.1"}`}, TxNone, true},
		"npm lock":            {map[string]string{"package.json": `{"devDependencies":{"prisma":"^7.2.0"}}`, "package-lock.json": "{\"packages\":{\"node_modules/prisma\": {\n \"version\": \"7.6.0\"}}}"}, TxNone, true},
		"pnpm lock above":     {map[string]string{"packages/db/package.json": `{"devDependencies":{"prisma":"^7.2.0"}}`, "pnpm-lock.yaml": "packages:\n\n  prisma@7.3.0:\n    resolution: {}\n"}, TxSingleSend, true},
		"pnpm two versions":   {map[string]string{"pnpm-lock.yaml": "packages:\n\n  prisma@6.1.0:\n    x: 1\n\n  prisma@7.5.0:\n    x: 1\n"}, TxSingleSend, false},
		"yarn lock":           {map[string]string{"yarn.lock": "\"prisma@npm:^7.0.0\":\n  version: 7.8.0\n  resolution: x\n"}, TxNone, true},
		"yarn classic":        {map[string]string{"yarn.lock": "prisma@^5.0.0:\n  version \"5.22.0\"\n"}, TxSingleSend, true},
		"bun lock":            {map[string]string{"bun.lock": `{"packages":{"prisma": ["prisma@7.7.0", "", {}]}}`}, TxNone, true},
		"outside the project": {map[string]string{"../package.json": `{"devDependencies":{"prisma":"7.9.0"}}`}, TxSingleSend, false},
	} {
		repo := filepath.Join(t.TempDir(), "repo")
		dir := filepath.Join(repo, "packages", "db", "prisma", "migrations")
		if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(dir, 0o755)
		for p, content := range c.files {
			p = filepath.Join(repo, filepath.FromSlash(p))
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if mode, known := prismaMode(dir); mode != c.mode || known != c.known {
			t.Errorf("%s: %q known=%v, want %q known=%v", name, mode, known, c.mode, c.known)
		}
	}
}
