package script

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/dop251/goja"
	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/file"
	"github.com/dop251/goja/parser"
	"github.com/evanw/esbuild/pkg/api"
)

// maxImport is the size of the largest file that a migration can import.
const maxImport = 1 << 20

// project holds the files that migrations import. Each is translated once,
// and a migration only runs those that it really uses: many import a constant
// from a file that imports the whole app.
type project struct {
	root    string
	sources map[string]string // text that replaces a file, by absolute path
	mu      sync.Mutex
	modules map[string]*module
	configs map[string]*aliases
	found   map[[2]string]string // file by folder and import
	owners  map[[2]string]string // file that has a name, by file and name
}

// module is a file as plain JavaScript: a program whose value is a function of
// exports, require, module, __filename, __dirname and imp0rt, which stands for
// import().
type module struct {
	once    sync.Once
	program *goja.Program
	tree    *ast.Program
	paths   map[file.Idx]path
	names   []string // what an ES module exports
	stars   []string // the modules it passes on with export *
	es      bool
	data    string // contents of a JSON file
	err     string
}

var loaders = map[string]api.Loader{".ts": api.LoaderTS, ".mts": api.LoaderTS, ".cts": api.LoaderTS, ".tsx": api.LoaderTSX, ".js": api.LoaderJS, ".mjs": api.LoaderJS, ".cjs": api.LoaderJS, ".jsx": api.LoaderJSX}

var (
	exportList = regexp.MustCompile(`(?s)\n__export\(\w+, \{\n(.*?)\n\}\);`)
	exportName = regexp.MustCompile(`(?m)^  (?:"([^"]+)"|([\w$]+)): \(\) =>`)
	exportStar = regexp.MustCompile(`(?m)^__reExport\(\w+, require\("([^"]+)"\)`)
	// The interpreter lacks import(). The name has the same length, so that the
	// source map still fits.
	dynamicImport = regexp.MustCompile(`(^|[^\w$.])import\(`)
	// These helpers of esbuild read a whole module at once, or run what only a
	// framework needs.
	helpers = strings.NewReplacer("var __toESM = (", "var __toESM = toES, __toESM_ = (", "var __reExport = (", "var __reExport = passOn, __reExport_ = (", "var __decorateClass = (", "var __decorateClass = decorate, __decorateClass_ = (")
)

// load translates a file.
func (p *project) load(path string) *module {
	p.mu.Lock()
	m := p.modules[path]
	if m == nil {
		m = &module{}
		p.modules[path] = m
	}
	p.mu.Unlock()
	m.once.Do(func() { p.translate(m, path) })
	return m
}

func (p *project) translate(m *module, path string) {
	text, given := p.sources[path]
	if !given {
		data, err := os.ReadFile(path)
		if err != nil {
			m.err = err.Error()
			return
		}
		text = string(data)
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".json" {
		if m.data = text; !json.Valid([]byte(text)) {
			m.data = "{}"
		}
		return
	}
	result := api.Transform(text, api.TransformOptions{
		Loader: loaders[ext], Format: api.FormatCommonJS, Platform: api.PlatformNode, Target: api.ES2017, LogLevel: api.LogLevelSilent,
		Sourcemap: api.SourceMapInline, SourcesContent: api.SourcesContentExclude, Sourcefile: sourceName(path),
		Define:      map[string]string{"import.meta.url": "__filename", "import.meta.dirname": "__dirname", "import.meta.filename": "__filename"},
		TsconfigRaw: `{"compilerOptions": {"experimentalDecorators": true, "useDefineForClassFields": false}}`,
		Banner:      "(function (exports, require, module, __filename, __dirname, imp0rt) {", Footer: "})",
	})
	if len(result.Errors) > 0 {
		m.err = result.Errors[0].Text
		return
	}
	code := string(result.Code)
	if list := exportList.FindStringSubmatch(code); list != nil {
		m.es = true
		for _, n := range exportName.FindAllStringSubmatch(list[1], -1) {
			m.names = append(m.names, n[1]+n[2])
		}
	}
	for _, s := range exportStar.FindAllStringSubmatch(code, -1) {
		m.es = true
		m.stars = append(m.stars, s[1])
	}
	code = dynamicImport.ReplaceAllString(helpers.Replace(code), "${1}imp0rt(")
	tree, err := parser.ParseFile(nil, "stablgo.js", code, 0)
	if err != nil {
		m.err = firstLine(err.Error())
		return
	}
	if given {
		m.tree, m.paths = tree, branches(tree)
	} else {
		endLoops(tree)
	}
	if m.program, err = goja.CompileAST(tree, false); err != nil {
		m.err = firstLine(err.Error())
	}
}

// resolve finds the file of an import, "" for a package, for what doesn't
// exist and for what lies outside the project.
func (p *project) resolve(from, name string) string {
	return p.remember(p.found, [2]string{filepath.Dir(from), name}, func() string { return p.find(from, name) })
}

// remember asks once for each key. Two migrations may ask at the same time and
// get the same answer.
func (p *project) remember(known map[[2]string]string, key [2]string, find func() string) string {
	p.mu.Lock()
	answer, ok := known[key]
	p.mu.Unlock()
	if !ok {
		answer = find()
		p.mu.Lock()
		known[key] = answer
		p.mu.Unlock()
	}
	return answer
}

// owner returns the file that has an export of a file, which may only pass on
// what others have. It is "" if none does.
func (p *project) owner(path, name string) string {
	return p.remember(p.owners, [2]string{path, name}, func() string { return p.ownerOf(path, name, map[string]bool{}) })
}

func (p *project) ownerOf(path, name string, seen map[string]bool) string {
	if seen[path] {
		return ""
	}
	seen[path] = true
	m := p.load(path)
	if !m.es || slices.Contains(m.names, name) {
		return path
	}
	for _, star := range m.stars {
		if next := p.resolve(path, star); next != "" {
			if owner := p.ownerOf(next, name, seen); owner != "" {
				return owner
			}
		}
	}
	return ""
}

func (p *project) find(from, name string) string {
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") {
		return ""
	}
	if name == "." || name == ".." || strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
		return p.file(filepath.Join(filepath.Dir(from), filepath.FromSlash(name)))
	}
	for _, path := range p.config(filepath.Dir(from)).candidates(name) {
		if found := p.file(path); found != "" {
			return found
		}
	}
	return ""
}

// file adds what an import may leave out: the extension, or /index.
func (p *project) file(path string) string {
	try := []string{path}
	switch ext := filepath.Ext(path); ext {
	case ".js", ".mjs", ".cjs", ".jsx": // TypeScript names the file it will become
		try = append(try, strings.TrimSuffix(path, ext)+strings.Replace(ext, "js", "ts", 1))
	}
	for _, ext := range []string{".ts", ".tsx", ".js", ".mts", ".mjs", ".cts", ".cjs", ".json"} {
		try = append(try, path+ext)
	}
	for _, ext := range []string{".ts", ".js", ".mjs", ".cjs"} {
		try = append(try, filepath.Join(path, "index"+ext))
	}
	for _, f := range try {
		ext := strings.ToLower(filepath.Ext(f))
		if _, known := loaders[ext]; !known && ext != ".json" {
			continue
		}
		if _, given := p.sources[f]; given || readable(p.root, f) {
			return f
		}
	}
	return ""
}

// aliases are the names that a tsconfig.json gives to folders.
type aliases struct {
	base  string // baseUrl
	paths map[string][]string
	from  string // the folder that paths are relative to
}

func (a *aliases) candidates(name string) []string {
	if a == nil {
		return nil
	}
	var out []string
	for pattern, targets := range a.paths {
		before, after, wild := strings.Cut(pattern, "*")
		if !wild && name != pattern || wild && (!strings.HasPrefix(name, before) || !strings.HasSuffix(name, after) || len(name) < len(before)+len(after)) {
			continue
		}
		for _, t := range targets {
			if wild {
				t = strings.Replace(t, "*", name[len(before):len(name)-len(after)], 1)
			}
			out = append(out, filepath.Join(a.from, filepath.FromSlash(t)))
		}
	}
	if a.base != "" {
		out = append(out, filepath.Join(a.base, filepath.FromSlash(name)))
	}
	return out
}

// config returns the aliases of the nearest tsconfig.json.
func (p *project) config(dir string) *aliases {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.configOf(dir)
}

func (p *project) configOf(dir string) *aliases {
	if a, known := p.configs[dir]; known {
		return a
	}
	var a *aliases
	if path := filepath.Join(dir, "tsconfig.json"); readable(p.root, path) {
		a = readConfig(p.root, path, 0)
	} else if dir != p.root && filepath.Dir(dir) != dir {
		a = p.configOf(filepath.Dir(dir))
	}
	p.configs[dir] = a
	return a
}

var jsonExtras = regexp.MustCompile(`(?s)("(?:[^"\\]|\\.)*")|//[^\n]*|/\*.*?\*/|,(\s*[}\]])`)

func readConfig(root, path string, depth int) *aliases {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var c struct {
		Extends         any `json:"extends"`
		CompilerOptions struct {
			BaseURL string              `json:"baseUrl"`
			Paths   map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
	}
	// Comments and commas at the end are allowed there. One round removes the
	// comments, the next the commas that were before one.
	plain := string(data)
	for range 2 {
		plain = jsonExtras.ReplaceAllString(plain, "$1$2")
	}
	if json.Unmarshal([]byte(plain), &c) != nil {
		return nil
	}
	a := &aliases{}
	var parents []string
	switch e := c.Extends.(type) {
	case string:
		parents = []string{e}
	case []any:
		for _, x := range e {
			if s, ok := x.(string); ok {
				parents = append(parents, s)
			}
		}
	}
	for _, e := range parents {
		up := filepath.Join(filepath.Dir(path), filepath.FromSlash(e))
		if filepath.Ext(up) != ".json" {
			up += ".json"
		}
		if strings.HasPrefix(e, ".") && depth < 5 && readable(root, up) {
			if b := readConfig(root, up, depth+1); b != nil {
				a = b
			}
		}
	}
	dir := filepath.Dir(path)
	if c.CompilerOptions.BaseURL != "" {
		a.base = filepath.Join(dir, filepath.FromSlash(c.CompilerOptions.BaseURL))
	}
	if c.CompilerOptions.Paths != nil {
		a.paths = c.CompilerOptions.Paths
		if a.from = dir; a.base != "" {
			a.from = a.base
		}
	}
	return a
}

// readable keeps imports inside the project. In CI a migration can come from
// a stranger's pull request.
func readable(root, path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxImport {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, real)
	return err == nil && filepath.IsLocal(rel)
}

// readSQL reads a .sql file that a migration loads.
func readSQL(root, name string) (string, bool) {
	path := filepath.FromSlash(name)
	if !strings.EqualFold(filepath.Ext(path), ".sql") || !filepath.IsAbs(path) || !readable(root, path) {
		return "", false
	}
	data, err := os.ReadFile(path)
	return string(data), err == nil
}

// sourceName is how a file is called in its source map.
func sourceName(path string) string { return url.PathEscape(filepath.Base(path)) }
