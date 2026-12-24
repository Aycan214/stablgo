# Changelog

## [Unreleased]

Security: `--base` could start a program named in the git settings of the folder
that is checked (`core.fsmonitor`, `diff.external`, a `filter`). Somebody could have
sent you a folder with its `.git` prepared that way; a cloned repository has no such
settings. stablgo now switches all of them off, and git fetches nothing.

New: [`benchmarks/`](benchmarks/README.md), a comparison with 12 other tools, with
the script that repeats it.

- While there is no release, the GitHub Action builds stablgo from its source.
- Rules of your own in `.stablgo.yml` (`own-rules`): a pattern, a message and a
  severity. No code runs, so a pull request can't use them for anything else.
- `require-settings` names the settings that every migration must set before it
  locks a table, such as `application_name`.

Compared with what a real PostgreSQL 17 does with 2,520 migrations of seven public
projects, and then with 3,202 more of nine others, file by file. That led to:

- Less than half the time: files are parsed ahead on all processors.
- `CREATE INDEX IF NOT EXISTS` for an index that an earlier migration has created
  is no finding any more.
- `design.prefer-bigint-pk` is a note (low) for `integer`: most tables never come near
  2.1 billion rows. For `smallint`, which ends at 32,767, it stays medium.
- `lock.concurrent-if-not-exists` is a note (low) and no longer an alarm, and so is
  a `json` column in a table that is only being created.
- The fix for `CREATE INDEX IF NOT EXISTS` drops a broken index first.
- A column type change that keeps the table as it is can still be slow, and stablgo
  now says so: an index with WHERE or an expression is built again, and a CHECK
  constraint on the column is checked for all rows. Compared with real servers.
- `CREATE INDEX … ON ONLY` a partitioned table, and an index that every partition
  already has, are instant and no finding any more.
- A file that leaves Drizzle's transaction with `COMMIT` may build indexes
  concurrently; stablgo warned of every one of them. `BEGIN` and `COMMIT` that do
  no harm there are a note.
- When two or more earlier migrations build an index concurrently although the
  tool opens a transaction, and others came after them, the project has its own way
  to run such files. One more of them is a note, not an alarm.
- `DEFAULT "Status"('open')` on an enum column is a cast and rewrites nothing.

PostgreSQL 18 is understood, not only read:

- Virtual generated columns, NOT NULL constraints that are added as NOT VALID,
  NOT ENFORCED constraints and WITHOUT OVERLAPS. Locks and scans of each were
  compared with real servers from 12 to 18.
- With `--pg-version 18`, the fix for SET NOT NULL is two statements instead of
  four.
- New rule `lock.constraint-enforced-in-one-step`.
- New rule `process.needs-newer-postgres`: syntax and functions that the target
  version doesn't have, such as MERGE on 14 or uuidv7() on 17.
- A generated fix is only offered if it reads back as the statement it was made
  from.

New: `--trace` runs the migrations on an empty PostgreSQL (Docker, an installed
one, or a server you name) and compares its locks, table reads and rewrites with
the analysis.

- New rules `lock.seen-on-server`, for locks that no text shows, and
  `process.fails-on-server`, for statements that PostgreSQL refuses.
- The analysis itself was compared with PostgreSQL 17 on 11,500 statements of
  seven public projects. That found and fixed three gaps: a type change also
  locks the tables with a foreign key to the column, table names with a dot in
  them, and the order of Prisma, Atlas, dbmate and Supabase migrations, which
  those tools compare as text.

New: `stablgo lsp`, a language server with findings while you type, the lock next
to each statement, and quick fixes that can add a migration. There is an
extension for VS Code in `editors/vscode`.

New: `stablgo mcp`, an MCP server that lets coding agents check SQL before they
write a migration. It speaks the 2026-07-28 revision and those before it.

New: migrations in TypeScript and JavaScript, for TypeORM, Knex, Kysely,
Sequelize, MikroORM and node-pg-migrate. They run in an interpreter with
stand-ins for these libraries, so loops, conditions and helpers from other files
are followed. What can't be followed is reported.

- Tried on 1,800 migrations of six public projects. What the stand-ins write was
  compared with what the real libraries send to PostgreSQL.
- The transaction of each tool is known, including one that is switched off in
  the migration.

New rules:

- `lock.concurrent-if-not-exists`: IF NOT EXISTS skips the broken index that a
  failed concurrent build left behind.
- `compat.drop-breaks-running-app`: a dropped view or function that the old
  version may still use.
- `compat.rls-without-policy`, `security.rls-disabled` and, for Supabase,
  `security.table-without-rls`.
- `security.definer-without-search-path` and `security.grant-to-public`.

New: the GitHub Action writes the fixes on the lines of the pull request, ready
to accept with a click (`suggestions: false` turns it off). `stablgo fix
--review` saves the same comments in a file.

Changed: a `statement_timeout` of half an hour or more no longer counts as too
short for a concurrent index build.

stablgo finds out more by itself:

- The PostgreSQL version comes from the project if you don't give one: from
  Terraform, Supabase or Render files, then compose files, CI workflows and
  tool versions. If they disagree, the oldest counts and the report says so.
- Migrations for SQLite, MySQL and other databases are left out and listed. If
  a folder has nothing else, stablgo stops with exit code 2 and names the
  database, instead of giving PostgreSQL advice about it.

All 63 rules planned for the first release. A clean folder can be "ready" now.

- Security: credentials written in a migration, and triggers that are switched
  off. Passwords and API keys are masked in every report.
- Performance: foreign keys without an index, duplicate indexes, json instead of
  jsonb, data moved inside a migration.
- Design: integer primary keys, tables without one, timestamp without a time
  zone, char, money, serial, unlogged tables, names over 63 bytes (counted in
  bytes, so Turkish letters count twice) and names that need quotes.
  `design.prefer-text` is opt-in: `--enable design.prefer-text`.
- Process: files your migration tool silently skips, versions used twice or out
  of order, merged migrations that were edited, BEGIN without COMMIT, COMMIT
  inside a tool's transaction, and psql commands.
- Questions that need the whole picture, such as "is there an index for this
  foreign key", are asked after the last migration.
- 12 data rules: dropped tables and columns, TRUNCATE, CASCADE with the names of
  what goes with it, types that can't hold the old values, NOT NULL without a
  default, uniqueness on data that may have duplicates. Where the data decides,
  the finding has a query to run on production first.
- A rename that an ORM wrote as DROP and ADD is recognized, because it silently
  loses the column's values.
- 2 compatibility rules: renames and dropped defaults that break the app version
  still running during the deploy.
- `-- stablgo:ignore rule reason="…" until=2027-03-31` accepts a finding. It
  stays in the report with its reason. The ignore comments of squawk, eugene and
  pg-migration-lint work too.

- 25 lock rules, each with the SQL that does the same thing safely, written for
  your migration tool. They know which lock every command takes, whom it
  blocks, and what differs between PostgreSQL 12 and 19 (REPACK included).
- The schema is rebuilt from earlier migrations, so a new table or a widened
  varchar causes no false alarm.
- goose, dbmate, sql-migrate, Atlas, Liquibase, Prisma, Drizzle,
  golang-migrate, Flyway and Supabase files are recognized; "down" sections and
  undo files are left out.
- `--base main` checks only what a branch changed.

- `DO` blocks that run one fixed command are checked like the command itself.
- The lock table was measured on PostgreSQL 12 to 18, and a test compares it
  with real servers. Locks found that way: dropping a table or a foreign key
  column also locks the table it points to; `TRUNCATE … CASCADE` locks the
  tables it empties; a new partition makes PostgreSQL read the whole default
  partition, which is now reported.
- `stablgo fix` writes the safe version of new migrations, split into as many
  files as it takes, for seven migration tools and numbered `.sql` files. A fix that would lead to a
  different schema is dropped.
- Table sizes from a stats file, a read-only connection or the config make
  findings more or less serious, and say how many rows or values would be lost.
  The PostgreSQL version comes from there as well.
- `--output-format gitlab` for GitLab's Code Quality widget and `github` for
  annotations on the changed lines; the GitHub Action uses them in private
  repositories.
- Prisma 7.4 and later run every statement on its own, so `CONCURRENTLY` next to
  other statements is no longer reported there.
- Flyway versions are ordered as Flyway does: V2, V2.1, V10, and R files last.
- A json column and a materialized view refreshed without CONCURRENTLY count
  more than before.
- `ALTER SCHEMA … RENAME` is reported as breaking the running app.
- No finding for `DROP DEFAULT` on a column that has no default, nor for type
  changes such as `timestamp` to `timestamp(6)` that keep every value.
- PostgreSQL 18's own parser, embedded as WebAssembly: no CGO, no PostgreSQL
  install. The compiled parser is cached, so only the first run is slow.
- Reads `.sql` files statement by statement. A statement that can't be parsed
  is reported with its line and never hides the ones around it.
- Reports as terminal output, JSON, SARIF, Markdown, JUnit, HTML and an SVG
  badge, in English or Turkish. Passwords in migrations are masked.
- CI gates `--fail-on` and `--min-coverage`, baselines, and a
  `.stablgo.yml` config with expiring ignore entries.
- An interactive mode when started by double-click, and `stablgo install`.
