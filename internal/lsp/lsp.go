// Package lsp is a language server for migrations: findings while typing, the
// locks of a statement on hover and next to it, and the safe version as a quick
// fix.
package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Aycan214/stablgo/internal/fixer"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/project"
	"github.com/Aycan214/stablgo/internal/rpc"
	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
	"github.com/Aycan214/stablgo/internal/version"
)

// pause is how long the text has to rest before it is checked.
const pause = 250 * time.Millisecond

// Diagnostic severities of the protocol.
const (
	severityError = iota + 1
	severityWarning
	severityInformation
	severityHint
)

// Server holds the open documents.
type Server struct {
	conn    *rpc.Conn
	project project.Project
	ctx     context.Context

	mu      sync.Mutex
	docs    map[string]*document // by URI
	running map[string]context.CancelFunc
	wg      sync.WaitGroup

	// What the client can do, and the settings it sent.
	utf8, resolves, creates, inlay bool
	base, postgres                 string
	shutdown                       bool
	warned                         string // the last problem that was shown
}

type document struct {
	uri     string
	abs     string // "" for a document that has no file yet
	version int
	text    *text
	check   *check
}

// check is the analysis of one version of a document. done is closed when it
// is finished.
type check struct {
	doc        document
	cancel     context.CancelFunc
	done       chan struct{}
	err        error
	deployed   bool
	statements []statement
	findings   []scanner.Finding // of this document only
}

// statement is a statement with its place in the text.
type statement struct {
	start, end int
	kind       string
	effects    []pgmodel.Effect // without those on tables that are new here
}

// Run serves one editor until it says exit or closes the stream. It returns an
// error if the editor left without the shutdown request.
func Run(ctx context.Context, r io.Reader, w io.Writer, p project.Project) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &Server{conn: rpc.NewConn(r, w, false), project: p, ctx: ctx, docs: map[string]*document{}, running: map[string]context.CancelFunc{}}
	defer s.wg.Wait()
	defer cancel()
	for {
		m, err := s.conn.Read()
		var bad *rpc.Error
		switch {
		case errors.As(err, &bad):
			_ = s.conn.Reply(nil, nil, bad)
			continue
		case err != nil && s.shutdown:
			return nil
		case err != nil:
			return fmt.Errorf("the editor closed the connection: %w", err)
		case m.Method == "exit":
			if !s.shutdown {
				return errors.New("the editor left without a shutdown request")
			}
			return nil
		}
		s.handle(m)
	}
}

// handle works on what changes the server's state in order, and on questions
// at the same time, since they may wait for an analysis.
func (s *Server) handle(m *rpc.Message) {
	switch m.Method {
	case "": // an answer to a request of ours; none of them matters
	case "initialize":
		result, err := s.initialize(m.Params)
		_ = s.conn.Reply(m.ID, result, err)
	case "shutdown":
		s.shutdown = true
		_ = s.conn.Reply(m.ID, nil, nil)
	case "textDocument/didOpen", "textDocument/didChange", "textDocument/didSave", "textDocument/didClose":
		s.documentEvent(m)
	case "workspace/didChangeWatchedFiles":
		s.recheck()
	case "workspace/didChangeConfiguration":
		var p struct{ Settings struct{ Stablgo *settings } }
		if json.Unmarshal(m.Params, &p) == nil && p.Settings.Stablgo != nil {
			s.configure(*p.Settings.Stablgo)
			s.recheck()
		}
	case "initialized":
		// Other migrations and the config change what the open ones mean.
		_ = s.conn.Request("client/registerCapability", map[string]any{"registrations": []any{map[string]any{"id": "files", "method": "workspace/didChangeWatchedFiles",
			"registerOptions": map[string]any{"watchers": []any{map[string]any{"globPattern": "**/*.sql"}, map[string]any{"globPattern": "**/.stablgo.{yml,yaml}"}}}}}})
	case "$/cancelRequest":
		var p struct{ ID json.RawMessage }
		_ = json.Unmarshal(m.Params, &p)
		s.mu.Lock()
		if cancel := s.running[string(p.ID)]; cancel != nil {
			cancel()
		}
		s.mu.Unlock()
	case "textDocument/hover":
		s.answer(m, s.hover)
	case "textDocument/codeAction":
		s.answer(m, s.codeActions)
	case "codeAction/resolve":
		s.answer(m, s.resolve)
	case "textDocument/inlayHint":
		s.answer(m, s.inlayHints)
	default:
		if len(m.ID) > 0 {
			_ = s.conn.Reply(m.ID, nil, rpc.Errorf(rpc.MethodNotFound, "%s is not supported", m.Method))
		}
	}
}

// answer runs a question in the background.
func (s *Server) answer(m *rpc.Message, f func(context.Context, json.RawMessage) (any, error)) {
	ctx, cancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.running[string(m.ID)] = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		result, err := f(ctx, m.Params)
		if ctx.Err() != nil {
			err = rpc.Errorf(rpc.Cancelled, "cancelled")
		}
		s.mu.Lock()
		delete(s.running, string(m.ID))
		s.mu.Unlock()
		_ = s.conn.Reply(m.ID, result, err)
	}()
}

// settings can come with initialize and with a change of the configuration.
type settings struct {
	Base      *string `json:"base"`
	PgVersion any     `json:"pgVersion"` // a number or a string
	Lang      string  `json:"lang"`
}

func (s *Server) configure(o settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o.Base != nil {
		s.base = strings.TrimSpace(*o.Base)
	}
	s.postgres = ""
	if o.PgVersion != nil {
		s.postgres = strings.TrimSpace(fmt.Sprint(o.PgVersion))
	}
	if o.Lang != "" {
		_ = i18n.SetLang(o.Lang)
	}
}

func (s *Server) initialize(raw json.RawMessage) (any, error) {
	var p struct {
		RootURI          string `json:"rootUri"`
		WorkspaceFolders []struct {
			URI string `json:"uri"`
		} `json:"workspaceFolders"`
		InitializationOptions *settings `json:"initializationOptions"`
		Capabilities          struct {
			General struct {
				PositionEncodings []string `json:"positionEncodings"`
			} `json:"general"`
			Workspace struct {
				WorkspaceEdit struct {
					DocumentChanges    bool     `json:"documentChanges"`
					ResourceOperations []string `json:"resourceOperations"`
				} `json:"workspaceEdit"`
			} `json:"workspace"`
			TextDocument struct {
				CodeAction struct {
					ResolveSupport struct {
						Properties []string `json:"properties"`
					} `json:"resolveSupport"`
				} `json:"codeAction"`
			} `json:"textDocument"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.InvalidParams, "initialize: %v", err)
	}
	root := p.RootURI
	if len(p.WorkspaceFolders) > 0 {
		root = p.WorkspaceFolders[0].URI
	}
	// The config file and the paths in messages are relative to the project.
	if dir, ok := pathOf(root); ok {
		if err := os.Chdir(dir); err != nil {
			return nil, rpc.Errorf(rpc.InvalidParams, "%v", err)
		}
	}
	if p.InitializationOptions != nil {
		s.configure(*p.InitializationOptions)
	}
	s.utf8 = slices.Contains(p.Capabilities.General.PositionEncodings, "utf-8")
	s.resolves = slices.Contains(p.Capabilities.TextDocument.CodeAction.ResolveSupport.Properties, "edit")
	edit := p.Capabilities.Workspace.WorkspaceEdit
	s.creates = edit.DocumentChanges && slices.Contains(edit.ResourceOperations, "create")
	encoding := "utf-16"
	if s.utf8 {
		encoding = "utf-8"
	}
	return map[string]any{
		"serverInfo": map[string]string{"name": "stablgo", "version": version.String()},
		"capabilities": map[string]any{
			"positionEncoding":   encoding,
			"textDocumentSync":   map[string]any{"openClose": true, "change": 1, "save": true},
			"hoverProvider":      true,
			"inlayHintProvider":  true,
			"codeActionProvider": map[string]any{"codeActionKinds": []string{"quickfix", fixAllKind}, "resolveProvider": true},
		},
	}, nil
}

func (s *Server) documentEvent(m *rpc.Message) {
	var p struct {
		TextDocument struct {
			URI     string `json:"uri"`
			Version int    `json:"version"`
			Text    string `json:"text"`
		} `json:"textDocument"`
		ContentChanges []struct {
			Range *Range `json:"range"`
			Text  string `json:"text"`
		} `json:"contentChanges"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return
	}
	uri := p.TextDocument.URI
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[uri]
	switch m.Method {
	case "textDocument/didOpen":
		d = &document{uri: uri, version: p.TextDocument.Version, text: newText(p.TextDocument.Text, s.utf8)}
		if file, ok := pathOf(uri); ok {
			d.abs = sources.Resolve(file)
		}
		s.docs[uri] = d
		s.start(d, 0)
	case "textDocument/didChange":
		if d == nil {
			return
		}
		for _, c := range p.ContentChanges {
			content := c.Text
			if c.Range != nil { // not what we asked for, but harmless
				content = d.text.s[:d.text.offset(c.Range.Start)] + c.Text + d.text.s[d.text.offset(c.Range.End):]
			}
			d.text = newText(content, s.utf8)
		}
		d.version = p.TextDocument.Version
		s.start(d, pause)
	case "textDocument/didSave":
		for _, d := range s.docs { // it may matter for the others too
			s.start(d, 0)
		}
	case "textDocument/didClose":
		if d == nil {
			return
		}
		if d.check != nil {
			d.check.cancel()
		}
		delete(s.docs, uri)
		_ = s.conn.Notify("textDocument/publishDiagnostics", map[string]any{"uri": uri, "diagnostics": []any{}})
	}
}

func (s *Server) recheck() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.docs {
		s.start(d, pause)
	}
}

// start checks a document after a delay, and forgets the check before. The
// caller holds the lock.
func (s *Server) start(d *document, delay time.Duration) {
	if d.check != nil {
		d.check.cancel()
	}
	ctx, cancel := context.WithCancel(s.ctx)
	c := &check{doc: *d, cancel: cancel, done: make(chan struct{})}
	d.check = c
	r := s.request(d)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		defer close(c.done)
		select {
		case <-ctx.Done():
			c.err = ctx.Err()
			return
		case <-time.After(delay):
		}
		if c.err = s.run(ctx, c, r); ctx.Err() != nil {
			c.err = ctx.Err()
			return
		}
		s.mu.Lock()
		current := s.docs[d.uri] != nil && s.docs[d.uri].check == c
		s.mu.Unlock()
		if current {
			s.publish(c)
		}
	}()
}

// request describes a document, with the unsaved text of all of them.
func (s *Server) request(d *document) project.Request {
	r := project.Request{File: d.abs, Edits: map[string]string{}, Base: s.base, Postgres: s.postgres}
	for _, o := range s.docs {
		if o.abs != "" {
			r.Edits[o.abs] = o.text.s
		}
	}
	if d.abs == "" {
		r.Draft = d.text.s
	}
	return r
}

func (s *Server) run(ctx context.Context, c *check, r project.Request) error {
	result, err := s.project.Check(ctx, r)
	if err != nil {
		if errors.Is(err, sources.ErrOtherDatabase) || errors.Is(err, sources.ErrNoFiles) {
			return nil // nothing for us to say about this file
		}
		return err
	}
	at := slices.IndexFunc(result.Set.Files, func(f sources.File) bool {
		return f.Abs == c.doc.abs || c.doc.abs == "" && f.Abs == project.DraftPath
	})
	if at < 0 {
		return nil // for another database, or it only reverts a migration
	}
	file := result.Set.Files[at]
	parsed, err := sqlparse.Parse(file.SQL)
	if err != nil {
		return err
	}
	c.deployed = result.Deployed
	for _, st := range parsed.Statements {
		c.statements = append(c.statements, statement{start: st.Start, end: st.End(file.SQL), kind: st.Kind})
	}
	for _, m := range result.Report.Migrations {
		if m.Path != file.Path {
			continue
		}
		for i, st := range m.Statements {
			if i >= len(c.statements) {
				break
			}
			for _, e := range st.Effects {
				if t := result.Report.Schema.TableNamed(e.Object); t == nil || t.CreatedIn != file.Path {
					c.statements[i].effects = append(c.statements[i].effects, e)
				}
			}
		}
	}
	for _, f := range result.Report.Findings {
		if f.URL == file.Path {
			c.findings = append(c.findings, f)
		}
	}
	return nil
}

// rangeOf is the first line of the statement, or the line of the finding.
func (c *check) rangeOf(f scanner.Finding) Range {
	t := c.doc.text
	line := max(0, min(f.Line, len(t.lines))-1)
	if i := f.Statement - 1; i >= 0 && i < len(c.statements) {
		st := c.statements[i]
		first := t.position(st.start).Line
		if f.Line == 0 || first == line {
			return t.span(st.start, min(st.end, t.lineEnd(first)))
		}
	}
	start := t.lines[line]
	end := t.lineEnd(line)
	indent := len(t.s[start:end]) - len(strings.TrimLeft(t.s[start:end], " \t"))
	return t.span(start+indent, end)
}

func (c *check) severity(f scanner.Finding) int {
	switch {
	case c.deployed:
		return severityHint // it ran already, and nobody can change it now
	case f.Severity >= scanner.SeverityHigh && !f.NeedsReview():
		return severityError
	case f.Severity >= scanner.SeverityMedium:
		return severityWarning
	}
	return severityInformation
}

type diagnostic struct {
	Range           Range           `json:"range"`
	Severity        int             `json:"severity"`
	Code            string          `json:"code"`
	CodeDescription *link           `json:"codeDescription,omitempty"`
	Source          string          `json:"source"`
	Message         string          `json:"message"`
	Data            json.RawMessage `json:"data,omitempty"`
}

type link struct {
	Href string `json:"href"`
}

func (c *check) diagnostic(f scanner.Finding) diagnostic {
	message := f.Title
	if f.Evidence != "" {
		message += "\n" + f.Evidence
	}
	message += "\n" + i18n.T("Fix: ") + f.Remediation
	if f.NeedsReview() {
		message += "\n" + i18n.T("Check this one by hand before you change the migration.")
	}
	d := diagnostic{Range: c.rangeOf(f), Severity: c.severity(f), Code: f.RuleID, Source: "stablgo", Message: message}
	if len(f.References) > 0 {
		d.CodeDescription = &link{f.References[0]}
	}
	return d
}

func (s *Server) publish(c *check) {
	if c.err != nil {
		// A broken config, for example. Say it once, not after every key.
		s.mu.Lock()
		known := s.warned == c.err.Error()
		s.warned = c.err.Error()
		s.mu.Unlock()
		if !known {
			_ = s.conn.Notify("window/showMessage", map[string]any{"type": 1, "message": "stablgo: " + c.err.Error()})
		}
		return
	}
	s.mu.Lock()
	s.warned = ""
	s.mu.Unlock()
	list := make([]diagnostic, 0, len(c.findings))
	for _, f := range c.findings {
		list = append(list, c.diagnostic(f))
	}
	_ = s.conn.Notify("textDocument/publishDiagnostics", map[string]any{"uri": c.doc.uri, "version": c.doc.version, "diagnostics": list})
}

// result waits for the check of a document's current text.
func (s *Server) result(ctx context.Context, uri string) (*check, error) {
	for {
		s.mu.Lock()
		var c *check
		if d := s.docs[uri]; d != nil {
			c = d.check
		}
		s.mu.Unlock()
		if c == nil {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.done:
		}
		s.mu.Lock()
		current := s.docs[uri] == nil || s.docs[uri].check == c
		s.mu.Unlock()
		if current {
			if c.err != nil {
				return nil, nil // it was shown already
			}
			return c, nil
		}
	}
}

func (s *Server) hover(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Position Position `json:"position"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.InvalidParams, "%v", err)
	}
	c, err := s.result(ctx, p.TextDocument.URI)
	if c == nil {
		return nil, err
	}
	at := c.doc.text.offset(p.Position)
	for i, st := range c.statements {
		if at < st.start || at >= st.end {
			continue
		}
		var b strings.Builder
		title := st.kind
		if title == "" {
			title = "SQL"
		}
		fmt.Fprintf(&b, "**%s**\n", title)
		for _, e := range st.effects {
			fmt.Fprintf(&b, "- %s\n", locks(e))
		}
		if len(st.effects) == 0 && st.kind != "" {
			b.WriteString("- " + i18n.T("locks no table that others use") + "\n")
		}
		for _, f := range c.findings {
			if f.Statement != i+1 {
				continue
			}
			fmt.Fprintf(&b, "\n---\n**%s** · %s · `%s`\n\n%s\n", f.Title, f.Severity.Label(), f.RuleID, f.Description)
			if f.Fix != nil && f.Fix.SQL != "" {
				fmt.Fprintf(&b, "\n%s\n```sql\n%s\n```\n", i18n.T("The safe way:"), strings.TrimSpace(f.Fix.SQL))
			}
			if f.CheckSQL != "" {
				fmt.Fprintf(&b, "\n%s\n```sql\n%s\n```\n", i18n.T("Is the data a problem? Ask production:"), strings.TrimSpace(f.CheckSQL))
			}
		}
		return map[string]any{"contents": map[string]string{"kind": "markdown", "value": b.String()}, "range": c.doc.text.span(st.start, st.end)}, nil
	}
	return nil, nil
}

// locks describes an effect. Weak locks need no words about who waits.
func locks(e pgmodel.Effect) string {
	if e.Lock == pgmodel.NoLock || !e.Blocks.Writes {
		return i18n.Tf("%s on %s: reads and writes go on", e.Lock, e.Object)
	}
	return rules.Wait(e)
}

func (s *Server) inlayHints(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Range Range `json:"range"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.InvalidParams, "%v", err)
	}
	out := []any{}
	c, err := s.result(ctx, p.TextDocument.URI)
	if c == nil {
		return out, err
	}
	for _, st := range c.statements {
		var worst *pgmodel.Effect
		var all []string
		for i, e := range st.effects {
			all = append(all, "- "+locks(e))
			if e.Blocks.Writes && (worst == nil || e.Lock > worst.Lock || e.Lock == worst.Lock && worst.Work == pgmodel.Instant) {
				worst = &st.effects[i]
			}
		}
		at := c.doc.text.position(st.end)
		if worst == nil || !p.Range.touches(Range{at, at}) {
			continue
		}
		label := worst.Lock.String()
		if words := map[pgmodel.Work]string{pgmodel.Scan: i18n.T("reads all rows"), pgmodel.Build: i18n.T("builds an index"), pgmodel.Rewrite: i18n.T("rewrites the table")}[worst.Work]; words != "" {
			label += " · " + words
		}
		out = append(out, map[string]any{"position": at, "label": label, "paddingLeft": true,
			"tooltip": map[string]string{"kind": "markdown", "value": strings.Join(all, "\n")}})
	}
	return out, nil
}

const fixAllKind = "source.fixAll.stablgo"

type codeAction struct {
	Title       string         `json:"title"`
	Kind        string         `json:"kind"`
	Diagnostics []diagnostic   `json:"diagnostics,omitempty"`
	IsPreferred bool           `json:"isPreferred,omitempty"`
	Edit        *workspaceEdit `json:"edit,omitempty"`
	Data        *actionData    `json:"data,omitempty"`
}

// actionData finds the fix again when the client wants to apply it.
type actionData struct {
	URI         string `json:"uri"`
	Version     int    `json:"version"`
	Fingerprint string `json:"fingerprint,omitempty"` // empty for all of them
}

type workspaceEdit struct {
	Changes         map[string][]textEdit `json:"changes,omitempty"`
	DocumentChanges []any                 `json:"documentChanges,omitempty"`
}

type textEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

func (s *Server) codeActions(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Range   Range `json:"range"`
		Context struct {
			Only []string `json:"only"`
		} `json:"context"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.InvalidParams, "%v", err)
	}
	wants := func(kind string) bool {
		return len(p.Context.Only) == 0 || slices.ContainsFunc(p.Context.Only, func(o string) bool { return o == kind || strings.HasPrefix(kind, o+".") })
	}
	out := []codeAction{}
	c, err := s.result(ctx, p.TextDocument.URI)
	if c == nil || c.deployed {
		return out, err
	}
	fixable := 0
	for _, f := range c.findings {
		canFix := fixer.Fixable(f) && c.doc.abs != ""
		if canFix {
			fixable++
		}
		where := c.rangeOf(f)
		if !where.touches(p.Range) || !wants("quickfix") {
			continue
		}
		if canFix {
			out = append(out, codeAction{Title: i18n.Tf("Make it safe: %s", f.Title), Kind: "quickfix", Diagnostics: []diagnostic{c.diagnostic(f)}, IsPreferred: true,
				Data: &actionData{c.doc.uri, c.doc.version, f.Fingerprint}})
		}
	}
	for _, f := range c.findings {
		if where := c.rangeOf(f); where.touches(p.Range) && wants("quickfix") {
			line := where.Start.Line
			start := c.doc.text.lines[line]
			rest := c.doc.text.s[start:c.doc.text.lineEnd(line)]
			indent := rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))]
			at := c.doc.text.position(start)
			out = append(out, codeAction{Title: i18n.Tf("Accept %s here, with a reason", f.RuleID), Kind: "quickfix", Diagnostics: []diagnostic{c.diagnostic(f)},
				Edit: &workspaceEdit{Changes: map[string][]textEdit{c.doc.uri: {{Range{at, at}, fmt.Sprintf("%s-- stablgo:ignore %s reason=\"TODO\"%s", indent, f.RuleID, newline(c.doc.text.s))}}}}})
		}
	}
	if fixable > 0 && wants(fixAllKind) {
		out = append(out, codeAction{Title: i18n.T("stablgo: make this migration safe"), Kind: fixAllKind, Data: &actionData{URI: c.doc.uri, Version: c.doc.version}})
	}
	if !s.resolves {
		// The client can't ask for the edit later. Those without one would do
		// nothing, so they are left out.
		out = slices.DeleteFunc(out, func(a codeAction) bool {
			if a.Edit != nil {
				return false
			}
			a2, err := s.withEdit(ctx, a)
			return err != nil || a2.Edit == nil
		})
		for i := range out {
			if out[i].Edit == nil {
				out[i], _ = s.withEdit(ctx, out[i])
			}
		}
	}
	return out, nil
}

func newline(s string) string {
	if strings.Contains(s, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func (s *Server) resolve(ctx context.Context, raw json.RawMessage) (any, error) {
	var a codeAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, rpc.Errorf(rpc.InvalidParams, "%v", err)
	}
	if a.Edit != nil || a.Data == nil {
		return a, nil
	}
	out, err := s.withEdit(ctx, a)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// withEdit works the fix out.
func (s *Server) withEdit(ctx context.Context, a codeAction) (codeAction, error) {
	s.mu.Lock()
	d := s.docs[a.Data.URI]
	if d == nil || d.version != a.Data.Version {
		s.mu.Unlock()
		return a, rpc.Errorf(rpc.InvalidRequest, "%s", i18n.T("the file has changed since; try again"))
	}
	r, doc := s.request(d), *d
	s.mu.Unlock()
	plan, err := s.project.Fix(ctx, r, func(f scanner.Finding) bool { return a.Data.Fingerprint == "" || f.Fingerprint == a.Data.Fingerprint })
	if err != nil {
		return a, err
	}
	if len(plan.Changes) == 0 {
		why := i18n.T("Nothing to change.")
		if len(plan.Left) > 0 {
			why = plan.Left[0].Why
		}
		return a, errors.New(why)
	}
	edit := &workspaceEdit{}
	for _, c := range plan.Changes {
		uri := uriOf(c.Abs())
		if c.Created() {
			if !s.creates {
				return a, errors.New(i18n.T("this fix needs a new file, which your editor can't create; run stablgo fix"))
			}
			edit.DocumentChanges = append(edit.DocumentChanges, map[string]any{"kind": "create", "uri": uri},
				map[string]any{"textDocument": map[string]any{"uri": uri, "version": nil}, "edits": []textEdit{{NewText: c.New}}})
			continue
		}
		if c.Abs() == doc.abs {
			uri = doc.uri
		}
		changes := []textEdit{difference(newText(c.Old, s.utf8), c.New)}
		if s.creates {
			edit.DocumentChanges = append(edit.DocumentChanges, map[string]any{"textDocument": map[string]any{"uri": uri, "version": doc.version}, "edits": changes})
		} else {
			edit.Changes = map[string][]textEdit{uri: changes}
		}
	}
	a.Edit = edit
	return a, nil
}

// difference replaces the lines that changed, so the cursor stays where it is.
func difference(old *text, next string) textEdit {
	a, b := old.s, next
	from := 0
	for i := 0; i < len(a) && i < len(b) && a[i] == b[i]; i++ {
		if a[i] == '\n' {
			from = i + 1
		}
	}
	end := 0 // bytes in common at the end, whole lines
	for i := 1; i <= len(a)-from && i <= len(b)-from && a[len(a)-i] == b[len(b)-i]; i++ {
		if i == len(a)-from || i == len(b)-from || a[len(a)-i-1] == '\n' && b[len(b)-i-1] == '\n' {
			end = i
		}
	}
	if end == len(a)-from || end == len(b)-from {
		// One side has nothing left: cut only at the start of a line.
		if n := len(a) - end; n > 0 && a[n-1] != '\n' {
			end = 0
		}
		if n := len(b) - end; n > 0 && b[n-1] != '\n' {
			end = 0
		}
	}
	return textEdit{old.span(from, len(a)-end), b[from : len(b)-end]}
}
