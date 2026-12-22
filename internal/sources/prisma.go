package sources

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Up to 7.3 Prisma sends a migration.sql as one query, which PostgreSQL runs
// as one implicit transaction. Since 7.4 its schema engine splits the script
// and sends every statement on its own (prisma-engines #5767).
var prismaSplits = [2]int{7, 4}

// prismaMode finds out how the project's Prisma runs a migration. known is
// false when neither the installed version, the lock file nor package.json
// tells whether it is older than 7.4.
func prismaMode(dir string) (mode TxMode, known bool) {
	for range 12 {
		if v, ok := installedPrisma(dir); ok {
			return modeOf(v), true
		}
		if v, ok := lockedPrisma(dir); ok {
			return modeOf(v), true
		}
		if mode, known, listed := declaredPrisma(dir); listed && known {
			return mode, true
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break // the end of the repository
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return TxSingleSend, false
}

func modeOf(v [2]int) TxMode {
	if v[0] > prismaSplits[0] || v[0] == prismaSplits[0] && v[1] >= prismaSplits[1] {
		return TxNone
	}
	return TxSingleSend
}

var versionStart = regexp.MustCompile(`^v?(\d+)(?:\.(\d+))?`)

func parseVersion(s string) (v [2]int, ok bool) {
	m := versionStart.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return v, false
	}
	v[0], _ = strconv.Atoi(m[1])
	v[1], _ = strconv.Atoi(m[2])
	return v, true
}

func installedPrisma(dir string) ([2]int, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "node_modules", "prisma", "package.json"))
	if err != nil {
		return [2]int{}, false
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return [2]int{}, false
	}
	return parseVersion(pkg.Version)
}

// lockFiles tells how each package manager writes down the version of the
// prisma package.
var lockFiles = map[string]*regexp.Regexp{
	"package-lock.json": regexp.MustCompile(`"node_modules/prisma":\s*\{\s*"version":\s*"([^"]+)"`),
	"pnpm-lock.yaml":    regexp.MustCompile(`(?m)^  ['"/]*prisma[@/](\d[\w.-]*)`),
	"yarn.lock":         regexp.MustCompile(`(?m)^"?prisma@[^\n]*:\r?\n\s+version:?\s+"?(\d[\w.-]*)`),
	"bun.lock":          regexp.MustCompile(`"prisma":\s*\["prisma@(\d[^"]*)"`),
}

// lockedPrisma reads the lock file. If a monorepo has several versions on both
// sides of the change, nobody can tell which one runs the migrations.
func lockedPrisma(dir string) (found [2]int, ok bool) {
	for name, re := range lockFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, m := range re.FindAllSubmatch(data, -1) {
			v, valid := parseVersion(string(m[1]))
			if !valid {
				continue
			}
			if ok && modeOf(v) != modeOf(found) {
				return found, false
			}
			found, ok = v, true
		}
	}
	return found, ok
}

// declaredPrisma reads package.json. A range such as ^7.2.0 allows versions
// from before and after the change, so it doesn't tell.
func declaredPrisma(dir string) (mode TxMode, known, listed bool) {
	data, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return "", false, false
	}
	var pkg struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return "", false, false
	}
	for _, deps := range []map[string]string{pkg.DevDependencies, pkg.Dependencies} {
		for _, name := range []string{"prisma", "@prisma/client"} {
			want, there := deps[name]
			if !there {
				continue
			}
			bare := strings.TrimLeft(want, "^~=v ")
			v, ok := parseVersion(bare)
			if !ok {
				return "", false, true // latest, workspace:*, >=6
			}
			from := modeOf(v)
			switch {
			case from == TxNone, !strings.HasPrefix(want, "^"), v[0] < prismaSplits[0]:
				return from, !strings.ContainsAny(bare, "x*|< "), true
			}
			return "", false, true
		}
	}
	return "", false, false
}
