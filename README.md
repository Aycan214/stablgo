# stablgo

A preflight check for PostgreSQL migrations, by Larch Studios. It will catch
the migrations that lock tables, lose data or break the running app before you
deploy them.

> **Early development.** All rules planned for the first release are in. The
> locks were measured on PostgreSQL 12 to 18; what it says about 19 comes from
> the documentation. Don't rely on it alone for a deploy.

## Try it

```sh
go build -o stablgo .
./stablgo path/to/migrations
```

It is a single binary. It needs no PostgreSQL, Docker or Node, and your files
never leave your machine.

```sh
stablgo db/migrations --fail-on high         # CI gate: exit 1 on high findings
stablgo db/migrations --base origin/main     # only what this branch changed
stablgo db/migrations --min-coverage 100     # every statement must be analyzed
stablgo db/migrations --html report.html     # also json, sarif, markdown, junit, gitlab, github
stablgo fix db/migrations --base origin/main # show the safe version; --write saves it
stablgo db/migrations --lang tr              # Turkish report
stablgo rules                                # list the rules
```

| Exit code | Meaning |
|---|---|
| 0 | OK |
| 1 | A gate failed |
| 2 | Error, or not a single statement could be analyzed |
| 130 | Interrupted |

## What it finds

```
HIGH  Index is built without CONCURRENTLY  lock.index-not-concurrent
  db/migrations/0042_orders.sql:4
  SHARE on public.orders: writes wait while the index is built
  Fix: CREATE INDEX CONCURRENTLY orders_user_id_idx ON orders (user_id);
       goose: a file of its own that starts with `-- +goose NO TRANSACTION`
```

- **Locks:** index builds, foreign keys, NOT NULL, type changes, table rewrites
  and other commands that make your app wait, plus the lock queue behind a
  missing `lock_timeout`.
- **Data loss:** dropped tables and columns, TRUNCATE, CASCADE, values that don't
  fit a new type, and a rename that your ORM wrote as DROP and ADD.
- **Migrations that will fail:** CONCURRENTLY inside a transaction, including the
  hidden one when a tool sends a whole file at once, and NOT NULL or UNIQUE that
  the existing rows don't meet. The finding has a query to check them first.
- **The app that is still running:** renames, dropped defaults, views and
  functions that break the old version while the new one rolls out, and row level
  security that hides every row because it has no policy.
- **Migrations that never run:** files your tool silently skips because of their
  name or a missing marker, versions used twice, merged files that were edited.
- **Who can read the rows:** row level security that is switched off, Supabase
  tables open to anyone with the public key, grants to every role, and SECURITY
  DEFINER functions that a caller can redirect.
- **Security, performance and design:** passwords in the file, foreign keys
  without an index, integer primary keys, names that PostgreSQL cuts, and more.
  `stablgo rules` lists all of them.
- **Migrations written as code:** TypeORM, Knex, Kysely, Sequelize, MikroORM and
  node-pg-migrate, see [below](#migrations-in-typescript-or-javascript).
- **Context:** earlier migrations are replayed, so tables created in the same
  deploy raise no alarm.

Every fix goes back through PostgreSQL's parser, and the tests check that it
doesn't cause the same finding again. The lock table itself is data with a
source for each row, `internal/pgmodel/locks.json`, and a test compares it with
real servers.

## Let it write the fix

`stablgo fix` rewrites the migrations that are new on your branch. A step that
needs a file of its own gets one, named and marked the way your tool expects:

```
0042_orders.sql                       ADD CONSTRAINT … NOT VALID
0043_orders_index.sql      (new)      CREATE INDEX CONCURRENTLY …
0044_orders_validate.sql   (new)      VALIDATE CONSTRAINT …
```

- It never touches a migration that is on the base branch, because tools refuse
  files that change after they ran.
- Every change is analyzed again. If it doesn't remove the finding, brings a new
  one or leads to a different schema, it is dropped and you are told why.
- It writes files for goose, dbmate, sql-migrate, golang-migrate, Flyway, Prisma,
  Supabase and numbered `.sql` files. Drizzle, Atlas and Liquibase keep records
  of their own; there it changes only what fits into the existing file.

On a pull request, the GitHub Action writes the fixes on the lines themselves,
ready to accept with a click. If a fix needs a second migration, the comment
shows both files and the command that writes them.

## Migrations in TypeScript or JavaScript

stablgo reads the migrations of **TypeORM, Knex, Kysely, Sequelize, MikroORM and
node-pg-migrate** as they are, without Node and without your `node_modules`:

```sh
stablgo src/migrations
```

It runs each one in a small interpreter, with stand-ins for these libraries that
only write down the SQL they would send. So it sees what `createTable()` and
`t.string('name').alter()` do, names that come from a loop or another file, and
transactions that a migration switches off.

- A migration often asks the database first: is the table there, are there rows?
  stablgo tries both answers, and goes behind conditions that depend on the rows.
- What it still can't follow is reported and counts against the coverage. It is
  never left out silently.
- The interpreter has no access to files (except `.sql` files and imports inside
  the project), the network, environment variables or programs.
- `stablgo fix` shows the SQL, but doesn't change code. To accept a finding, write
  `// stablgo:ignore <rule>` above the statement.

A query builder of your own, on top of these, is not understood unless its code is
in the project.

## Table sizes

An index on 500 rows is no problem, on 50 million it is an outage. Give stablgo
the sizes and it says which one you have:

```sh
stablgo stats --sql | psql -At "$DATABASE_URL" > stablgo-stats.json
stablgo db/migrations --stats-file stablgo-stats.json
```

Or let it connect itself: set `STABLGO_DB_URL` (or use `--db-url`). It opens one
read-only transaction and reads planner statistics, never the rows of a table.
`stablgo stats --sample 60s` measures the traffic as well.

Use the production database. If not one table has 10,000 rows, stablgo takes the
numbers for a development database and doesn't call anything harmless because of
them. Without a database, write the sizes into the config.

## Try it on a real server

Some locks can't be seen in the text: a function that alters a table, or a `DO`
block that builds its commands. With `--trace`, stablgo starts an empty
PostgreSQL, runs your migrations there and reads which locks each statement took
and which tables it read or rewrote:

```sh
stablgo db/migrations --base main --trace
```

- Without anything else it uses Docker, or the PostgreSQL that is installed. The
  server only listens on this computer and is removed afterwards.
- `--trace-server pgvector/pgvector:pg17` uses another image. Images of known
  projects are found in your compose file.
- With a URL in `STABLGO_TRACE_URL` it makes a database of its own on that server
  and drops it at the end. Don't use a production server.
- What the server did decides: a lock nobody could see becomes a finding, a
  statement that fails is reported with PostgreSQL's message.

This runs the SQL of your migrations, so use it only for migrations you trust. A
pull request can't switch it on: the config file has no setting for it.

## In your editor

`stablgo lsp` is a language server. While you type, it shows

- the findings, on the statement they belong to;
- the lock next to each statement that others would wait for, and the details
  when you point at it;
- quick fixes: make this statement safe, make the whole migration safe, or
  accept the finding with a reason. A step that needs a migration of its own gets
  one.

It knows the migrations around the file, saved or not. Those that are on your
main branch already are only marked faintly, because nobody can change them
anymore.

**VS Code:** the extension is in [`editors/vscode`](editors/vscode). Build it with
`npm ci && npm run package` and install `dist/stablgo.vsix`.

**Neovim** (0.11 or newer):

```lua
vim.lsp.config('stablgo', { cmd = { 'stablgo', 'lsp' }, filetypes = { 'sql', 'typescript', 'javascript' }, root_markers = { '.stablgo.yml', '.git' } })
vim.lsp.enable('stablgo')
```

**Helix** (`languages.toml`):

```toml
[language-server.stablgo]
command = "stablgo"
args = ["lsp"]

[[language]]
name = "sql"
language-servers = ["stablgo"]
```

Settings go into `initializationOptions`: `base` (the branch with the deployed
migrations; found by itself), `pgVersion` and `lang`. The rest comes from
`.stablgo.yml`.

## For coding agents

`stablgo mcp` is an MCP server, so an agent can check a migration before it
writes one:

```sh
claude mcp add stablgo -- stablgo mcp
```

Other agents take the same command in their own settings:

```json
{ "mcpServers": { "stablgo": { "command": "stablgo", "args": ["mcp"] } } }
```

| Tool | What it does |
|---|---|
| `check_sql` | checks SQL that isn't in a file yet against the project's schema |
| `check_migrations` | checks a file or a folder |
| `fix_migration` | returns the safe version, as complete files |
| `explain_rule` | explains a rule and names its sources |

It only reads the project's SQL files. It never writes a file, connects to a
database or runs SQL, and it tells the agent to leave the decision about unclear
findings to you.

## Accepting a finding

```sql
-- stablgo:ignore data.drop-table reason="empty since the move to Redis" until=2027-03-31
DROP TABLE legacy_sessions;
```

The comment covers the next statement, or the one on its line.
`stablgo:ignore-file` covers the file, and `data.*` a whole group. An accepted
finding no longer counts, but it stays in the report with its reason. A typo, an
expired date and a comment that matches nothing are reported.

Comments of squawk, eugene and pg-migration-lint (`-- squawk-ignore …`) work as
well. `compat-ignore-comments: false` turns that off, and
`require-ignore-reason: true` makes a reason mandatory.

## Config

`.stablgo.yml` in the working directory; the command line wins over it.

```yaml
migrations: db/migrations
pg-version: 16
fail-on: high
skip: [design.identifier-needs-quoting]
enable: [design.prefer-text]   # opt-in rules
stats-file: stablgo-stats.json
tables:                        # small, medium, large or huge
  settings: small
  app.events: huge
ignore:
  - rule: process.unanalyzable-statement
    url: "db/migrations/0042_*.sql"
    reason: "checked by hand"
    until: 2027-03-31
```

## Good to know

- A `DO` block that runs one fixed command, as Drizzle writes its foreign keys,
  is checked like the command itself. Other blocks are marked for a check by
  hand; `--trace` shows what they do.
- Folders named `testdata`, `node_modules` and `vendor` are left out.
- Prisma runs a migration's statements together up to 7.3 and one by one since
  7.4. stablgo reads the version from `node_modules`, the lock file or
  `package.json`.
- SQL is read with the PostgreSQL 18 grammar. Syntax that only exists in 19 is
  reported as not analyzed. With `--pg-version`, statements that your server is
  too old for are reported as well.
- The compiled parser is cached in your user cache folder. Set
  `STABLGO_CACHE_DIR` to move it, or to `off` to disable it.

## License

[MIT](LICENSE). The embedded PostgreSQL parser and the Go modules have their own
licenses; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
