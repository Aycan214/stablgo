package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Aycan214/stablgo/internal/lsp"
	"github.com/Aycan214/stablgo/internal/mcp"
	"github.com/Aycan214/stablgo/internal/project"
	"github.com/Aycan214/stablgo/internal/rpc"
)

// client is an editor or an agent for the tests.
type client struct {
	t        *testing.T
	conn     *rpc.Conn
	messages chan *rpc.Message
	waiting  []*rpc.Message // read, but not asked for yet
	done     chan error
	close    func()
}

func connect(t *testing.T, run func(context.Context, io.Reader, io.Writer, project.Project) error, lines bool) *client {
	t.Helper()
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	c := &client{t: t, conn: rpc.NewConn(toClient, fromClient, lines), messages: make(chan *rpc.Message, 100), done: make(chan error, 1), close: func() { fromClient.Close() }}
	go func() {
		c.done <- run(context.Background(), toServer, fromServer, &workingProject{})
		fromServer.Close()
	}()
	go func() {
		defer close(c.messages)
		for {
			m, err := c.conn.Read()
			if err != nil {
				return
			}
			c.messages <- m
		}
	}()
	t.Cleanup(c.close)
	return c
}

// wait returns the next message that fits.
func (c *client) wait(what string, fits func(*rpc.Message) bool) *rpc.Message {
	c.t.Helper()
	if i := slices.IndexFunc(c.waiting, fits); i >= 0 {
		m := c.waiting[i]
		c.waiting = slices.Delete(c.waiting, i, i+1)
		return m
	}
	timeout := time.After(20 * time.Second)
	for {
		select {
		case m, ok := <-c.messages:
			if !ok {
				c.t.Fatalf("the server is gone, waiting for %s", what)
			}
			if fits(m) {
				return m
			}
			c.waiting = append(c.waiting, m)
		case <-timeout:
			c.t.Fatalf("no answer: %s", what)
		}
	}
}

func (c *client) ask(method string, params, into any) *rpc.Error {
	c.t.Helper()
	if err := c.conn.Request(method, params); err != nil {
		c.t.Fatal(err)
	}
	m := c.wait(method, func(m *rpc.Message) bool { return m.Method == "" })
	if m.Error == nil && into != nil {
		if err := json.Unmarshal(m.Result, into); err != nil {
			c.t.Fatalf("%s: %v in %s", method, err, m.Result)
		}
	}
	return m.Error
}

func (c *client) tell(method string, params any) {
	c.t.Helper()
	if err := c.conn.Notify(method, params); err != nil {
		c.t.Fatal(err)
	}
}

type diagnosticsOf struct {
	URI         string
	Version     int
	Diagnostics []struct {
		Range    lsp.Range
		Severity int
		Code     string
		Message  string
	}
}

func (d diagnosticsOf) codes() string {
	var out []string
	for _, x := range d.Diagnostics {
		out = append(out, x.Code)
	}
	return strings.Join(out, " ")
}

func (c *client) diagnostics(uri string, version int) diagnosticsOf {
	c.t.Helper()
	var d diagnosticsOf
	c.wait("diagnostics of "+uri, func(m *rpc.Message) bool {
		d = diagnosticsOf{}
		return m.Method == "textDocument/publishDiagnostics" && json.Unmarshal(m.Params, &d) == nil && d.URI == uri && d.Version == version
	})
	return d
}

type obj = map[string]any

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	return dir
}

// fileURI writes a path the way VS Code does.
func fileURI(p string) string {
	p = filepath.ToSlash(p)
	if runtime.GOOS == "windows" {
		return "file:///" + strings.ToLower(p[:1]) + "%3A" + p[2:]
	}
	return "file://" + p
}

const goose = "-- +goose Up\n"

func editor(t *testing.T, dir string, more obj) *client {
	t.Helper()
	c := connect(t, lsp.Run, false)
	params := obj{"rootUri": fileURI(dir), "capabilities": obj{
		"workspace":    obj{"workspaceEdit": obj{"documentChanges": true, "resourceOperations": []string{"create"}}},
		"textDocument": obj{"codeAction": obj{"resolveSupport": obj{"properties": []string{"edit"}}}}}}
	for k, v := range more {
		params[k] = v
	}
	var got struct{ Capabilities obj }
	if err := c.ask("initialize", params, &got); err != nil || got.Capabilities["hoverProvider"] != true {
		t.Fatalf("%v, %v", err, got)
	}
	c.tell("initialized", obj{})
	c.wait("registration", func(m *rpc.Message) bool { return m.Method == "client/registerCapability" })
	return c
}

func (c *client) open(uri, text string) {
	c.tell("textDocument/didOpen", obj{"textDocument": obj{"uri": uri, "languageId": "sql", "version": 1, "text": text}})
}

func TestEditor(t *testing.T) {
	dir := write(t, map[string]string{
		".stablgo.yml":           "migrations: db\nskip: [lock.missing-lock-timeout]\n",
		"db/00001_orders.sql":    goose + "CREATE TABLE orders (id bigint PRIMARY KEY, total int);\nCREATE TABLE notes (id bigint PRIMARY KEY);\n",
		"db/00002_index.sql":     goose + "-- 😀 ölçüm\nCREATE INDEX orders_total ON orders (total);\nCREATE TABLE new_one (id bigint PRIMARY KEY);\nCREATE INDEX n ON new_one (id);\n",
		"mysql/1_x.mysql.up.sql": "CREATE TABLE `a` (id int) ENGINE=InnoDB;\n",
	})
	c := editor(t, dir, nil)
	uri := fileURI(filepath.Join(dir, "db", "00002_index.sql"))
	data, err := os.ReadFile(filepath.Join(dir, "db", "00002_index.sql"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	c.open(uri, text)
	d := c.diagnostics(uri, 1)
	if !strings.Contains(d.codes(), "lock.index-not-concurrent") || strings.Contains(d.codes(), "lock-timeout") {
		t.Fatalf("%+v", d)
	}
	at := slices.IndexFunc(d.Diagnostics, func(x struct {
		Range    lsp.Range
		Severity int
		Code     string
		Message  string
	}) bool {
		return x.Code == "lock.index-not-concurrent"
	})
	first := d.Diagnostics[at]
	if want := (lsp.Range{Start: lsp.Position{Line: 2}, End: lsp.Position{Line: 2, Character: 44}}); first.Range != want || first.Severity != 1 || !strings.Contains(first.Message, "SHARE on public.orders") {
		t.Errorf("%+v", first)
	}

	doc := obj{"uri": uri}
	var hover struct{ Contents struct{ Value string } }
	c.ask("textDocument/hover", obj{"textDocument": doc, "position": lsp.Position{Line: 2, Character: 10}}, &hover)
	if v := hover.Contents.Value; !strings.Contains(v, "**CREATE INDEX**") || !strings.Contains(v, "SHARE on public.orders: writes wait while the index is built") || !strings.Contains(v, "CREATE INDEX CONCURRENTLY") {
		t.Error(v)
	}
	var hints []struct {
		Position lsp.Position
		Label    string
	}
	c.ask("textDocument/inlayHint", obj{"textDocument": doc, "range": lsp.Range{End: lsp.Position{Line: 99}}}, &hints)
	if len(hints) != 1 || hints[0].Label != "SHARE · builds an index" || hints[0].Position != (lsp.Position{Line: 2, Character: 44}) {
		t.Errorf("a table that is new here needs no hint: %+v", hints)
	}

	// The fix moves the index into a file of its own.
	type action struct {
		Title, Kind string
		Edit        *struct {
			Changes         map[string][]struct{ NewText string }
			DocumentChanges []struct {
				Kind, URI    string
				TextDocument struct{ URI string }
				Edits        []struct {
					Range   lsp.Range
					NewText string
				}
			}
		}
	}
	var raw []json.RawMessage
	c.ask("textDocument/codeAction", obj{"textDocument": doc, "range": first.Range, "context": obj{"diagnostics": []any{}}}, &raw)
	var titles []string
	for _, r := range raw {
		var a action
		if err := json.Unmarshal(r, &a); err != nil {
			t.Fatal(err)
		}
		titles = append(titles, a.Title)
		if a.Edit == nil {
			if err := c.ask("codeAction/resolve", r, &a); err != nil {
				t.Fatalf("%s: %v", a.Title, err)
			}
		}
		switch {
		case strings.HasPrefix(a.Title, "Make it safe"), a.Kind == "source.fixAll.stablgo":
			var all string
			created := 0
			for _, x := range a.Edit.DocumentChanges {
				if x.Kind == "create" {
					created++
				}
				for _, e := range x.Edits {
					all += e.NewText
				}
			}
			if !strings.Contains(all, "CREATE INDEX CONCURRENTLY orders_total") || created == 0 {
				t.Errorf("%s: %+v", a.Title, a.Edit)
			}
		case strings.HasPrefix(a.Title, "Accept"):
			if e := a.Edit.Changes[uri]; len(e) != 1 || !strings.Contains(e[0].NewText, "-- stablgo:ignore ") {
				t.Errorf("%+v", a.Edit)
			}
		}
	}
	if s := strings.Join(titles, "|"); !strings.Contains(s, "Make it safe: ") || !strings.Contains(s, "Accept lock.index-not-concurrent") || !strings.Contains(s, "make this migration safe") {
		t.Error(titles)
	}
	c.ask("textDocument/codeAction", obj{"textDocument": doc, "range": lsp.Range{}, "context": obj{"diagnostics": []any{}, "only": []string{"source.fixAll"}}}, &raw)
	if len(raw) != 1 {
		t.Errorf("fix on save: %s", raw)
	}

	// Typing: the text on disk doesn't count, nor does an answer for old text.
	c.tell("textDocument/didChange", obj{"textDocument": obj{"uri": uri, "version": 2}, "contentChanges": []any{obj{"text": goose + "SELEC 1;"}}})
	c.tell("textDocument/didChange", obj{"textDocument": obj{"uri": uri, "version": 3}, "contentChanges": []any{obj{"text": goose + "ALTER TABLE orders DROP COLUMN total;\r\n"}}})
	if d := c.diagnostics(uri, 3); !strings.Contains(d.codes(), "data.drop-column") {
		t.Errorf("%+v", d)
	}
	// A migration that isn't saved yet is context for the others.
	third := fileURI(filepath.Join(dir, "db", "00003_new.sql"))
	c.open(third, goose+"ALTER TABLE orders ADD COLUMN total bigint;\nALTER TABLE notes ADD COLUMN a int NOT NULL;\n")
	if d := c.diagnostics(third, 1); !strings.Contains(d.codes(), "data.not-null-without-default") {
		t.Errorf("%+v", d)
	}
	// SQL without a file, and files that are none of our business.
	c.open("untitled:Untitled-1", "DROP TABLE orders;")
	if d := c.diagnostics("untitled:Untitled-1", 1); !strings.Contains(d.codes(), "data.drop-table") {
		t.Errorf("%+v", d)
	}
	other := fileURI(filepath.Join(dir, "mysql", "1_x.mysql.up.sql"))
	c.open(other, "CREATE TABLE `a` (id int) ENGINE=InnoDB;\n")
	if d := c.diagnostics(other, 1); len(d.Diagnostics) != 0 {
		t.Errorf("MySQL: %+v", d)
	}
	c.tell("textDocument/didClose", obj{"textDocument": doc})
	if d := c.diagnostics(uri, 0); len(d.Diagnostics) != 0 {
		t.Errorf("%+v", d)
	}

	// A broken config is said once and doesn't end the server.
	if err := os.WriteFile(filepath.Join(dir, ".stablgo.yml"), []byte("nonsense: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c.tell("workspace/didChangeWatchedFiles", obj{"changes": []any{}})
	c.wait("message", func(m *rpc.Message) bool {
		return m.Method == "window/showMessage" && strings.Contains(string(m.Params), "unknown setting")
	})
	if err := c.ask("textDocument/rename", obj{}, nil); err == nil || err.Code != rpc.MethodNotFound {
		t.Error(err)
	}
	if err := c.ask("shutdown", nil, nil); err != nil {
		t.Error(err)
	}
	c.tell("exit", nil)
	if err := <-c.done; err != nil {
		t.Error(err)
	}
}

func TestEditorAndCode(t *testing.T) {
	text := "import { Knex } from 'knex'\n\nexport async function up(knex: Knex) {\n  await knex.schema.createTable('a', t => { t.increments(); t.integer('b') })\n}\n"
	index := "import { Knex } from 'knex'\n\nexport async function up(knex: Knex) {\n  await knex.raw('CREATE INDEX i ON a (b)')\n}\n"
	dir := write(t, map[string]string{"db/migrations/20260101_a.ts": text, "db/migrations/20260102_b.ts": index, "src/app.ts": "export const x = 1\n"})
	c := editor(t, dir, nil)
	uri := fileURI(filepath.Join(dir, "db", "migrations", "20260102_b.ts"))
	c.open(uri, index)
	d := c.diagnostics(uri, 1)
	if !strings.Contains(d.codes(), "lock.index-not-concurrent") || d.Diagnostics[0].Range.Start != (lsp.Position{Line: 3, Character: 2}) {
		t.Errorf("diagnostics = %+v", d.Diagnostics)
	}
	var hover struct{ Contents struct{ Value string } }
	if err := c.ask("textDocument/hover", obj{"textDocument": obj{"uri": uri}, "position": obj{"line": 3, "character": 25}}, &hover); err != nil || !strings.Contains(hover.Contents.Value, "SHARE") {
		t.Errorf("hover = %+v, %v", hover, err)
	}
	c.tell("textDocument/didChange", obj{"textDocument": obj{"uri": uri, "version": 2}, "contentChanges": []obj{{"text": strings.Replace(index, "CREATE INDEX", "SELECT 1 --", 1)}}})
	if d := c.diagnostics(uri, 2); len(d.Diagnostics) != 0 {
		t.Errorf("after the change: %+v", d.Diagnostics)
	}
}

func TestEditorAndDeployedMigrations(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	old := goose + "CREATE TABLE orders (id bigint PRIMARY KEY, total int);\n"
	index := goose + "CREATE INDEX i ON orders (total);\n"
	dir := write(t, map[string]string{"db/00001_orders.sql": old, "db/00002_index.sql": index})
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "x"}, {"switch", "-q", "-c", "work"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	c := editor(t, dir, nil)
	deployed := fileURI(filepath.Join(dir, "db", "00002_index.sql"))
	c.open(deployed, index)
	d := c.diagnostics(deployed, 1)
	if len(d.Diagnostics) == 0 {
		t.Fatal("nothing about the deployed migration")
	}
	for _, x := range d.Diagnostics {
		if x.Severity != 4 {
			t.Errorf("it ran already: %+v", x)
		}
	}
	var actions []any
	c.ask("textDocument/codeAction", obj{"textDocument": obj{"uri": deployed}, "range": d.Diagnostics[0].Range, "context": obj{"diagnostics": []any{}}}, &actions)
	if len(actions) != 0 {
		t.Errorf("a fix for a file that nobody can change: %v", actions)
	}
	next := fileURI(filepath.Join(dir, "db", "00003_more.sql"))
	c.open(next, goose+"CREATE INDEX j ON orders (total);\n")
	if d := c.diagnostics(next, 1); len(d.Diagnostics) == 0 || d.Diagnostics[0].Severity == 4 {
		t.Errorf("%+v", d)
	}
	c.close()
	if err := <-c.done; err == nil {
		t.Error("the editor left without saying so, and that is fine?")
	}
}

func TestAgent(t *testing.T) {
	dir := write(t, map[string]string{
		".stablgo.yml":        "migrations: db\n",
		"db/00001_orders.sql": goose + "CREATE TABLE orders (id bigint PRIMARY KEY, total int);\n",
		"db/00002_index.sql":  goose + "CREATE INDEX i ON orders (total);\n",
	})
	_ = dir
	c := connect(t, mcp.Run, true)
	var hello struct {
		ProtocolVersion string
		Instructions    string
	}
	c.ask("initialize", obj{"protocolVersion": "2025-06-18", "capabilities": obj{}}, &hello)
	if hello.ProtocolVersion != "2025-06-18" || hello.Instructions == "" {
		t.Errorf("%+v", hello)
	}
	c.ask("initialize", obj{"protocolVersion": "2099-01-01"}, &hello)
	if hello.ProtocolVersion != "2025-11-25" {
		t.Errorf("%+v", hello)
	}
	c.tell("notifications/initialized", obj{})
	current := obj{"io.modelcontextprotocol/protocolVersion": "2026-07-28"}
	var found struct {
		ResultType, CacheScope string
		SupportedVersions      []string
	}
	c.ask("server/discover", obj{"_meta": current}, &found)
	if found.ResultType != "complete" || found.CacheScope != "public" || !slices.Contains(found.SupportedVersions, "2026-07-28") {
		t.Errorf("%+v", found)
	}
	if err := c.ask("tools/list", obj{"_meta": obj{"io.modelcontextprotocol/protocolVersion": "1900-01-01"}}, nil); err == nil || err.Code != -32022 {
		t.Error(err)
	}
	var list struct{ Tools []struct{ Name string } }
	c.ask("tools/list", obj{"_meta": current}, &list)
	if len(list.Tools) != 4 {
		t.Errorf("%+v", list)
	}
	call := func(name string, args obj) (string, bool) {
		t.Helper()
		var r struct {
			Content []struct{ Text string }
			IsError bool
		}
		if err := c.ask("tools/call", obj{"name": name, "arguments": args}, &r); err != nil {
			t.Fatal(err)
		}
		return r.Content[0].Text, r.IsError
	}
	for _, x := range []struct {
		name  string
		args  obj
		fails bool
		want  []string
	}{
		{"check_sql", obj{"sql": "ALTER TABLE orders ALTER COLUMN total TYPE bigint;"}, false, []string{"1 statement(s)", "ACCESS EXCLUSIVE on public.orders: reads and writes wait while it is rewritten", "lock.type-change-rewrite", "draft.sql:1"}},
		{"check_sql", obj{"sql": "ALTER TABLE orders ADD COLUMN b int DEFAULT 1", "pg_version": 16}, false, []string{"PostgreSQL 16 (chosen)"}},
		{"check_sql", obj{"sql": " "}, true, []string{"sql is empty"}},
		{"check_sql", obj{"sql": "SELEC 1"}, false, []string{"could NOT be read"}},
		{"check_migrations", obj{}, false, []string{"db/00002_index.sql:2", "lock.index-not-concurrent"}},
		{"check_migrations", obj{"path": "db/00002_index.sql", "min_severity": "critical"}, false, []string{"0 finding(s) in 1 statement(s)", "1 more below critical", "SHARE on public.orders"}},
		{"check_migrations", obj{"path": "nowhere"}, true, []string{"does not exist"}},
		{"check_migrations", obj{"min_severity": "awful"}, true, []string{"awful"}},
		{"fix_migration", obj{"path": "db/00002_index.sql"}, false, []string{"CREATE INDEX CONCURRENTLY i ON orders", "Nothing is saved yet"}},
		{"fix_migration", obj{"path": "db"}, true, []string{"must be a migration"}},
		{"explain_rule", obj{"rule": "lock.index-not-concurrent"}, false, []string{"https://www.postgresql.org"}},
		{"explain_rule", obj{}, false, []string{"data.drop-table"}},
		{"explain_rule", obj{"rule": "x"}, true, []string{"no rule"}},
	} {
		got, failed := call(x.name, x.args)
		if failed != x.fails {
			t.Errorf("%s %v: error %v: %s", x.name, x.args, failed, got)
		}
		for _, w := range x.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s %v: no %q in\n%s", x.name, x.args, w, got)
			}
		}
	}
	if err := c.ask("tools/call", obj{"name": "drop_everything"}, nil); err == nil || err.Code != rpc.InvalidParams {
		t.Error(err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "db"))
	if err != nil || len(files) != 2 {
		t.Errorf("an agent's question changed the folder: %v %v", files, err)
	}
	c.close()
	if err := <-c.done; err != nil {
		t.Error(err)
	}
}
