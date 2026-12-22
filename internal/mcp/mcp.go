// Package mcp lets coding agents check migrations while they write them. It
// speaks the Model Context Protocol over standard input and output, both the
// stateless revision of 2026-07-28 and the older ones with a handshake.
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/Aycan214/stablgo/internal/analyze"
	"github.com/Aycan214/stablgo/internal/i18n"
	"github.com/Aycan214/stablgo/internal/pgmodel"
	"github.com/Aycan214/stablgo/internal/project"
	"github.com/Aycan214/stablgo/internal/rpc"
	"github.com/Aycan214/stablgo/internal/rules"
	"github.com/Aycan214/stablgo/internal/scanner"
	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/version"
)

// modern is the revision where every request names its version; the others
// start with an initialize request. Newest first.
const modern = "2026-07-28"

var legacy = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const unsupportedVersion = -32022

const instructions = `stablgo checks PostgreSQL migrations: which locks a statement takes and for how long, whether it loses data or breaks the version of the app that is still running, and how to do the same thing safely.

- Before you write a migration, pass its SQL to check_sql. It knows the project's earlier migrations, so it also finds conflicts with the schema.
- After you wrote one, call check_migrations with the path of the file. fix_migration returns the safe version, split into several files where that is needed.
- "confirmed" and "likely" findings are real; fix them. For "review" findings, ask the person: stablgo could not see everything, such as how big a table is.
- Don't accept a finding with a stablgo:ignore comment on your own. That is the person's decision.`

// Server answers one agent.
type Server struct {
	conn    *rpc.Conn
	project project.Project
	ctx     context.Context
	mu      sync.Mutex
	running map[string]context.CancelFunc
	wg      sync.WaitGroup
}

// Run serves until the client closes the stream.
func Run(ctx context.Context, r io.Reader, w io.Writer, p project.Project) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &Server{conn: rpc.NewConn(r, w, true), project: p, ctx: ctx, running: map[string]context.CancelFunc{}}
	defer s.wg.Wait() // finish the answers that are on their way
	for {
		m, err := s.conn.Read()
		var bad *rpc.Error
		switch {
		case errors.As(err, &bad):
			_ = s.conn.Reply(nil, nil, bad)
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		default:
			s.handle(m)
		}
	}
}

type meta struct {
	Meta struct {
		Version string `json:"io.modelcontextprotocol/protocolVersion"`
	} `json:"_meta"`
}

func (s *Server) handle(m *rpc.Message) {
	if len(m.ID) == 0 {
		if m.Method == "notifications/cancelled" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			_ = json.Unmarshal(m.Params, &p)
			s.mu.Lock()
			if cancel := s.running[string(p.RequestID)]; cancel != nil {
				cancel()
			}
			s.mu.Unlock()
		}
		return
	}
	if m.Method == "" {
		return // an answer; we never ask
	}
	var about meta
	_ = json.Unmarshal(m.Params, &about)
	v := about.Meta.Version
	if v != "" && v != modern && !slices.Contains(legacy, v) {
		_ = s.conn.Reply(m.ID, nil, &rpc.Error{Code: unsupportedVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": append([]string{modern}, legacy...), "requested": v}})
		return
	}
	// Clients of the older revisions don't expect the new fields, but have to
	// ignore them; those of the new one need them.
	reply := func(result map[string]any, cacheable bool) {
		if v == modern || m.Method == "server/discover" {
			result["resultType"] = "complete"
			result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": info()}
			if cacheable {
				result["ttlMs"], result["cacheScope"] = 3600000, "public"
			}
		}
		_ = s.conn.Reply(m.ID, result, nil)
	}
	switch m.Method {
	case "server/discover":
		reply(map[string]any{"supportedVersions": append([]string{modern}, legacy...), "capabilities": map[string]any{"tools": map[string]any{}}, "instructions": instructions}, true)
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		if !slices.Contains(legacy, p.ProtocolVersion) {
			p.ProtocolVersion = legacy[0]
		}
		_ = s.conn.Reply(m.ID, map[string]any{"protocolVersion": p.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": info(), "instructions": instructions}, nil)
	case "ping":
		reply(map[string]any{}, false)
	case "tools/list":
		reply(map[string]any{"tools": tools}, true)
	case "tools/call":
		ctx, cancel := context.WithCancel(s.ctx)
		s.mu.Lock()
		s.running[string(m.ID)] = cancel
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer cancel()
			text, err := s.call(ctx, m.Params)
			s.mu.Lock()
			delete(s.running, string(m.ID))
			s.mu.Unlock()
			var bad *rpc.Error
			switch {
			case ctx.Err() != nil && s.ctx.Err() == nil:
				return // nobody waits for the answer to a cancelled request
			case errors.As(err, &bad):
				_ = s.conn.Reply(m.ID, nil, bad)
				return
			case err != nil:
				text = "Error: " + err.Error()
			}
			reply(map[string]any{"content": []any{map[string]string{"type": "text", "text": text}}, "isError": err != nil}, false)
		}()
	default:
		_ = s.conn.Reply(m.ID, nil, rpc.Errorf(rpc.MethodNotFound, "%s is not supported", m.Method))
	}
}

func info() map[string]string {
	return map[string]string{"name": "stablgo", "title": "stablgo", "version": version.String()}
}

type tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations"`
}

func object(required []string, properties map[string]any) map[string]any {
	out := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func property(kind, description string) map[string]any {
	return map[string]any{"type": kind, "description": description}
}

// Nothing here writes a file, connects to a database or runs SQL.
var readOnly = map[string]any{"readOnlyHint": true, "openWorldHint": false}

var tools = func() []tool {
	pgVersion := property("string", "PostgreSQL major version the migrations run on, such as 16. Leave it out to take it from the project.")
	folder := property("string", "Migrations folder, relative to the project. Leave it out to take it from .stablgo.yml.")
	return []tool{
		{"check_sql", "Check SQL before writing it", "Checks SQL that is not in a file yet, as the project's next migration. Says for each statement which locks it takes and who waits for them, what is unsafe, and the safe SQL.",
			object([]string{"sql"}, map[string]any{"sql": property("string", "The statements of the planned migration."), "folder": folder, "pg_version": pgVersion}), readOnly},
		{"check_migrations", "Check migrations", "Checks a migration file, or a folder with all of them, for locks that stop the app, data loss, changes that break the running version of the app, and more.",
			object(nil, map[string]any{"path": property("string", "A migration (.sql, or TypeScript/JavaScript for TypeORM, Knex, Kysely, Sequelize, MikroORM or node-pg-migrate) or a migrations folder. Leave it out to take the folder from .stablgo.yml, or the whole project."),
				"base": property("string", "Check only what changed since this branch or commit, such as main."), "pg_version": pgVersion,
				"min_severity": map[string]any{"type": "string", "enum": []string{"info", "low", "medium", "high", "critical"}, "description": "Leave out findings below this one."}}), readOnly},
		{"fix_migration", "Get the safe version of a migration", "Returns the safe version of a migration that is not deployed yet, as complete files. Some steps get a file of their own. It writes nothing: save the files yourself.",
			object([]string{"path"}, map[string]any{"path": property("string", "The migration."), "base": property("string", "The branch that holds the deployed migrations. Found by itself if you leave it out."), "pg_version": pgVersion}), readOnly},
		{"explain_rule", "Explain a rule", "Explains a stablgo rule: what goes wrong, how to do it safely, sources. Without an ID it lists all rules.",
			object(nil, map[string]any{"rule": property("string", "The rule's ID, such as lock.index-not-concurrent.")}), readOnly},
	}
}()

// maxFindings keeps an answer readable; the rest is only counted.
const maxFindings = 40

func (s *Server) call(ctx context.Context, raw json.RawMessage) (string, error) {
	var p struct {
		Name      string `json:"name"`
		Arguments struct {
			SQL, Folder, Path, Base, Rule string
			PgVersion                     any    `json:"pg_version"`
			MinSeverity                   string `json:"min_severity"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", rpc.Errorf(rpc.InvalidParams, "the arguments don't fit: %v", err)
	}
	a := p.Arguments
	r := project.Request{Base: a.Base}
	if a.PgVersion != nil {
		r.Postgres = strings.TrimSpace(fmt.Sprint(a.PgVersion))
	}
	switch p.Name {
	case "check_sql":
		if strings.TrimSpace(a.SQL) == "" {
			return "", errors.New("sql is empty")
		}
		r.Draft, r.Path = a.SQL, a.Folder
		result, err := s.project.Check(ctx, r)
		if err != nil {
			return "", err
		}
		return describe(result.Report, func(path string) bool { return path == project.DraftPath }, scanner.SeverityInfo, true), nil
	case "check_migrations":
		least := scanner.SeverityInfo
		if a.MinSeverity != "" {
			var err error
			if least, err = scanner.ParseSeverity(a.MinSeverity); err != nil {
				return "", err
			}
		}
		r.Path = a.Path
		only := ""
		if sources.IsMigration(a.Path) {
			r.Path, r.File = "", sources.Resolve(a.Path)
			only = sources.Display(r.File)
		}
		result, err := s.project.Check(ctx, r)
		if err != nil {
			return "", err
		}
		out := describe(result.Report, func(path string) bool { return only == "" || path == only }, least, only != "")
		if result.Deployed {
			out += "\nThis file is on the base branch already. Migration tools refuse a file that changes after it ran: don't edit it, write a new migration.\n"
		}
		return out, nil
	case "fix_migration":
		if !sources.IsMigration(a.Path) {
			return "", errors.New("path must be a migration: .sql, .ts or .js")
		}
		r.File = sources.Resolve(a.Path)
		return s.fix(ctx, r)
	case "explain_rule":
		return explain(a.Rule)
	}
	return "", rpc.Errorf(rpc.InvalidParams, "there is no tool %q", p.Name)
}

// describe writes a report the way an agent reads it best: short, complete,
// with the SQL that solves the problem.
func describe(rep *scanner.Report, include func(path string) bool, least scanner.Severity, withLocks bool) string {
	var b strings.Builder
	var list []scanner.Finding
	hidden := 0
	for _, f := range rep.Findings {
		switch {
		case !include(f.URL):
		case f.Severity < least:
			hidden++
		default:
			list = append(list, f)
		}
	}
	statements, unread := 0, 0
	for _, m := range rep.Migrations {
		if include(m.Path) {
			statements += len(m.Statements)
		}
	}
	for _, u := range rep.Coverage.Unanalyzable {
		if include(u.Path) {
			unread++
		}
	}
	fmt.Fprintf(&b, "%d finding(s) in %d statement(s), PostgreSQL %s (%s)", len(list), statements, rep.Postgres.TargetVersion, rep.Postgres.Source)
	if hidden > 0 {
		fmt.Fprintf(&b, ", %d more below %s", hidden, least)
	}
	b.WriteString("\n")
	if unread > 0 {
		fmt.Fprintf(&b, "%d statement(s) could NOT be read, so this result is incomplete.\n", unread)
	}
	if withLocks {
		first := true
		for _, m := range rep.Migrations {
			if !include(m.Path) {
				continue
			}
			for _, st := range m.Statements {
				for _, e := range st.Effects {
					if t := rep.Schema.TableNamed(e.Object); t != nil && t.CreatedIn == m.Path || e.Lock == pgmodel.NoLock || !e.Blocks.Writes {
						continue
					}
					if first {
						b.WriteString("\nLocks that others wait for:\n")
						first = false
					}
					fmt.Fprintf(&b, "- line %d, %s: %s\n", st.Line, st.Kind, rules.Wait(e))
				}
			}
		}
	}
	for i, f := range list {
		if i == maxFindings {
			fmt.Fprintf(&b, "\n… and %d more, less serious. Check one file, or set min_severity.\n", len(list)-i)
			break
		}
		fmt.Fprintf(&b, "\n%s (%s) %s\n%s: %s\n", strings.ToUpper(f.Severity.String()), f.Confidence, f.RuleID, f.Location(), f.Title)
		if f.Evidence != "" {
			fmt.Fprintf(&b, "%s\n", f.Evidence)
		}
		fmt.Fprintf(&b, "Fix: %s\n", f.Remediation)
		if f.Fix != nil && f.Fix.SQL != "" {
			if f.Fix.Autofix != "safe" {
				b.WriteString("A person has to decide something before this can be used:\n")
			}
			fmt.Fprintf(&b, "```sql\n%s\n```\n", strings.TrimSpace(f.Fix.SQL))
			if f.Fix.RunnerNote != "" {
				fmt.Fprintf(&b, "%s\n", f.Fix.RunnerNote)
			}
		}
		if f.CheckSQL != "" {
			fmt.Fprintf(&b, "This query shows whether the existing data is a problem:\n```sql\n%s\n```\n", strings.TrimSpace(f.CheckSQL))
		}
	}
	if len(rep.Notes) > 0 {
		b.WriteString("\nNotes:\n")
		for _, n := range rep.Notes {
			fmt.Fprintf(&b, "- %s\n", n)
		}
	}
	return b.String()
}

func (s *Server) fix(ctx context.Context, r project.Request) (string, error) {
	plan, err := s.project.Fix(ctx, r, func(scanner.Finding) bool { return true })
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if len(plan.Changes) == 0 {
		b.WriteString("Nothing to change.\n")
	} else {
		fmt.Fprintf(&b, "%d finding(s) fixed in %d file(s). Nothing is saved yet; these are the complete contents.\n", len(plan.Fixed), len(plan.Changes))
	}
	for _, c := range plan.Changes {
		what := "replace"
		if c.Created() {
			what = "new file"
		}
		fmt.Fprintf(&b, "\n%s (%s)\n```sql\n%s\n```\n", c.Path, what, strings.TrimRight(c.New, "\r\n"))
	}
	if len(plan.Left) > 0 {
		b.WriteString("\nLeft for a person:\n")
		for _, l := range plan.Left {
			fmt.Fprintf(&b, "- %s: %s (%s): %s\n", l.Finding.Location(), l.Finding.Title, l.Finding.RuleID, l.Why)
		}
	}
	return b.String(), nil
}

func explain(id string) (string, error) {
	var b strings.Builder
	for _, r := range analyze.Rules() {
		if t, ok := i18n.Rule(r.ID); ok {
			r.Title, r.Description, r.Remediation = t.Title, t.Description, t.Remediation
		}
		if id == "" {
			fmt.Fprintf(&b, "%s (%s): %s\n", r.ID, r.Severity, r.Title)
			continue
		}
		if r.ID != id {
			continue
		}
		fmt.Fprintf(&b, "%s (%s): %s\n\n%s\n\nFix: %s\n", r.ID, r.Severity, r.Title, r.Description, r.Remediation)
		for _, ref := range r.References {
			fmt.Fprintf(&b, "Source: %s\n", ref)
		}
		return b.String(), nil
	}
	if id != "" {
		return "", fmt.Errorf("there is no rule %q; call explain_rule without an ID for the list", id)
	}
	return b.String(), nil
}
