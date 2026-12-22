package sources

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Server is the PostgreSQL version that a project's own files name.
type Server struct {
	Major int    // 0 if no file says it
	From  string // the file, for the report
	// Image is the Docker image it runs, if it is a common one. It has the
	// extensions that the project needs.
	Image string
	// Others lists files next to it that name another version.
	Others []string
}

// serverFiles are the places where projects write their database version down.
// The first group describes the real servers, the second one development
// machines and CI.
var serverFiles = [2][]string{
	{"*.tf", "terraform/*.tf", "infra/*.tf", "infrastructure/*.tf", "deploy/*.tf", "render.yaml", "supabase/config.toml", "config.toml"},
	{"*compose*.yml", "*compose*.yaml", "docker/*compose*.yml", "docker/*compose*.yaml", "docker/*/*compose*.yml", "docker-compose/*/*compose*.yml", "docker/*/*compose*.yaml", ".devcontainer/*compose*.yml", ".devcontainer/*compose*.yaml",
		".github/workflows/*.yml", ".github/workflows/*.yaml", ".gitlab-ci.yml", ".tool-versions", "mise.toml", ".mise.toml"},
}

const maxServerFile = 1 << 20 // larger ones are not written by hand

// postgresOf looks for the version from the migrations upwards to the end of
// the repository. The nearest folder that names one wins, and in it a file
// about the real servers. If files of one kind disagree, the oldest version
// counts, because the migrations have to work there too.
func postgresOf(dir string) Server {
	above := 0 // folders above the migrations, if this is no repository
	if !inRepository(dir) {
		above = 2
	} else {
		above = 12
	}
	for ; above >= 0; above-- {
		for _, group := range serverFiles {
			if s := oldest(dir, group); s.Major > 0 {
				return s
			}
		}
		if onDiskNow(filepath.Join(dir, ".git")) {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return Server{}
}

func inRepository(dir string) bool {
	for range 13 {
		if onDiskNow(filepath.Join(dir, ".git")) {
			return true
		}
		dir = filepath.Dir(dir)
	}
	return false
}

func onDiskNow(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func oldest(dir string, patterns []string) Server {
	type found struct {
		named
		path string
	}
	var all []found
	for _, pattern := range patterns {
		paths, _ := filepath.Glob(filepath.Join(globQuote(dir), filepath.FromSlash(pattern)))
		for _, p := range paths {
			info, err := os.Stat(p)
			if err != nil || !info.Mode().IsRegular() || info.Size() > maxServerFile {
				continue
			}
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			for _, v := range versionsIn(filepath.Base(p), string(data)) {
				all = append(all, found{v, Display(p)})
			}
		}
	}
	if len(all) == 0 {
		return Server{}
	}
	least := slices.MinFunc(all, func(a, b found) int { return a.major - b.major })
	out := Server{Major: least.major, From: least.path}
	for _, f := range all {
		// An image with extensions says more than the plain one.
		if f.major == least.major && f.image != "" && (out.Image == "" || !strings.Contains(out.Image, "/") && strings.Contains(f.image, "/")) {
			out.Image = f.image
		}
	}
	for _, f := range all {
		if other := f.path + " (" + strconv.Itoa(f.major) + ")"; f.major != least.major && !slices.Contains(out.Others, other) {
			out.Others = append(out.Others, other)
		}
	}
	return out
}

// globQuote keeps a folder name such as "[id]" from being read as a pattern.
func globQuote(dir string) string {
	if filepath.Separator == '\\' {
		return dir // Windows has no escape character in patterns
	}
	return regexp.MustCompile(`[*?\[\\]`).ReplaceAllString(dir, `\$0`)
}

var (
	// An image: registry/owner/name:tag, where the tag may be ${VERSION:-16}
	// or a value of a CI matrix.
	image = regexp.MustCompile(`(?i)(?:^|[\s"'=])((?:[\w.-]+(?::\d+)?/)*)(postgres|postgresql|postgis|timescaledb|timescaledb-ha|pgvector|pgvecto-rs|vchord-postgres|paradedb):(\$\{\{[^}]+\}\}|\$\{[^}]+\}|[\w.-]+)([\w.-]*)`)
	// numbered images have PostgreSQL's version first; the others say pg16.
	numbered = map[string]bool{"postgres": true, "postgresql": true, "postgis": true}
	// owners publish images that work like the official one. Others are never
	// started, because a pull request can write any name into a file.
	owners     = regexp.MustCompile(`^(?:docker\.io/)?(?:library/|postgis/|pgvector/|timescale/|paradedb/)?$|^ghcr\.io/immich-app/$`)
	firstMajor = regexp.MustCompile(`^v?(\d{1,2})(?:[.\-_]|$)`)
	pgMajor    = regexp.MustCompile(`(?i)(?:^|[.\-_])pg(\d{2})(?:[.\-_]|$)`)
	fallback   = regexp.MustCompile(`^\$\{\w+:?-([^}]*)\}$`)
	plainTag   = regexp.MustCompile(`^[\w][\w.-]*$`)
	matrixName = regexp.MustCompile(`matrix\.([\w-]+)`)

	supabaseMajor = regexp.MustCompile(`(?m)^[ \t]*major_version[ \t]*=[ \t]*"?(\d{2})\b`)
	renderMajor   = regexp.MustCompile(`(?m)^[ \t-]*postgresMajorVersion:[ \t]*["']?(\d{2})\b`)
	toolVersions  = regexp.MustCompile(`(?m)^[ \t]*"?postgres(?:ql)?"?[ \t=]+["']?(\d{2})\b`)
	tfEngine      = regexp.MustCompile(`(?m)^[ \t]*engine[ \t]*=[ \t]*"([\w-]+)"`)
	tfVersion     = regexp.MustCompile(`(?m)^[ \t]*engine_version[ \t]*=[ \t]*"(\d{2})\b`)
	tfCloudSQL    = regexp.MustCompile(`"POSTGRES_(\d{2})"`)
	hashComment   = regexp.MustCompile(`(?m)^[ \t]*(?:#|//).*$|[ \t]#.*$`)
)

// named is a version in a file, and the image it is the version of.
type named struct {
	major int
	image string
}

// versionsIn returns the PostgreSQL major versions a file names.
func versionsIn(name, text string) []named {
	text = hashComment.ReplaceAllString(text, "")
	var out []named
	from := ""
	add := func(matches [][]string) {
		for _, m := range matches {
			if v, err := strconv.Atoi(m[1]); err == nil && v >= 9 && !slices.Contains(out, named{v, from}) {
				out = append(out, named{v, from})
			}
		}
	}
	switch {
	case strings.HasSuffix(name, ".tf"):
		add(tfCloudSQL.FindAllStringSubmatch(text, -1))
		engines := tfEngine.FindAllStringSubmatch(text, -1)
		postgres := func(m []string) bool { return strings.Contains(m[1], "postgres") }
		if len(engines) > 0 && !slices.ContainsFunc(engines, func(m []string) bool { return !postgres(m) }) {
			add(tfVersion.FindAllStringSubmatch(text, -1))
		}
	case name == "config.toml":
		add(supabaseMajor.FindAllStringSubmatch(text, -1))
	case name == "render.yaml":
		add(renderMajor.FindAllStringSubmatch(text, -1))
	case strings.HasSuffix(name, "mise.toml"), name == ".tool-versions":
		add(toolVersions.FindAllStringSubmatch(text, -1))
	default:
		for _, m := range image.FindAllStringSubmatch(text, -1) {
			tags := []string{m[3] + m[4]}
			if f := fallback.FindStringSubmatch(m[3]); f != nil {
				tags = []string{f[1] + m[4]}
			} else if x := matrixName.FindStringSubmatch(m[3]); x != nil {
				tags = matrixValues(text, x[1])
			}
			for _, tag := range tags {
				if from = ""; owners.MatchString(strings.ToLower(m[1])) && plainTag.MatchString(tag) {
					from = strings.ToLower(m[1]+m[2]) + ":" + tag
				}
				if v := pgMajor.FindAllStringSubmatch(tag, 1); v != nil {
					add(v)
				} else if numbered[strings.ToLower(m[2])] {
					add(firstMajor.FindAllStringSubmatch(tag, 1))
				}
			}
		}
	}
	return out
}

// matrixValues returns the values of a GitHub Actions matrix entry, written as
// [14, 15] or as a list below it.
func matrixValues(text, name string) []string {
	m := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(name) + `:[ \t]*(?:\[([^\]]*)\]|\r?\n((?:[ \t]*-[ \t].*\r?\n?)+))`).FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	var out []string
	for _, v := range strings.FieldsFunc(m[1]+m[2], func(r rune) bool { return r == ',' || r == '\n' }) {
		// A value can be a whole image name as well.
		v = strings.Trim(strings.TrimPrefix(strings.TrimSpace(v), "- "), " \t\r\"'")
		out = append(out, v[strings.LastIndex(v, ":")+1:])
	}
	return out
}
