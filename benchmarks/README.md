# Benchmarks

**How well does a migration checker tell a dangerous migration from a safe one?**
stablgo and 12 other free tools got the same files on the same machine, each at a
fixed version, with PostgreSQL 17 as the target.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/assets/scorecard-dark.svg">
  <img alt="stablgo against 12 other migration checkers; every number is in the tables below" src="../docs/assets/scorecard-light.svg" width="760">
</picture>

## Labelled migrations

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/assets/accuracy-dark.svg">
  <img alt="F1 on 62 labelled migrations: stablgo 0.97, pgfence 0.88, pg-migration-lint 0.88, migrationpilot 0.85, LockLint 0.84, pgrubic 0.77, migrate-safe 0.77, Squawk 0.76, migration-guard 0.72, safemigrate-lint 0.71, postgres-migration-safety-lint 0.61, Eugene 0.59, pg-lockguard 0.56" src="../docs/assets/accuracy-light.svg" width="760">
</picture>

69 small migrations, each on top of the same schema. The labels come from other
people's documents, never from stablgo's rules: the operation table of
django-pg-zero-downtime-migrations, the README of strong_migrations, the rule
pages of Squawk, the hints of Eugene and the PostgreSQL documentation. 36 are
dangerous and 26 are safe. For the other 7 the documents disagree, so they are
not scored. The source of every label is in [`cases.py`](cases.py).

| Tool | Version | Dangerous, caught (36) | Safe, no alarm (26) | F1 |
|---|---|---:|---:|---:|
| **stablgo** | first run | **34** | **26** | **0.97** |
| pgfence | 0.9.0 | 33 | 20 | 0.88 |
| pg-migration-lint | 3.0.0 | 29 | 25 | 0.88 |
| migrationpilot | 1.6.4 | 32 | 19 | 0.85 |
| LockLint | 1.0.2 | 33 | 16 | 0.84 |
| pgrubic | 4.2.0 | 27 | 19 | 0.77 |
| migrate-safe | `88abaec` | 23 | 25 | 0.77 |
| Squawk | 2.75.0 | 27 | 18 | 0.76 |
| migration-guard | `a39ab3d` | 23 | 21 | 0.72 |
| safemigrate-lint | 1.4.0 | 24 | 18 | 0.71 |
| postgres-migration-safety-lint | `55e1351` | 21 | 14 | 0.61 |
| Eugene | 0.8.5 | 17 | 21 | 0.59 |
| pg-lockguard | 1.0.0 | 15 | 23 | 0.56 |

- **First run** means stablgo as it was before anyone looked at its mistakes in
  this test. It missed a JSON column and a renamed schema. Both are fixed, and
  today's version gets all 62 right, but the test showed us what to fix, so that
  is not an independent number. Compare with 0.97.
- **What counts as an alarm:** a finding that names a danger. Rules that ask for a
  habit (a missing `lock_timeout`, `IF NOT EXISTS`, bigint keys, naming) and each
  tool's own "just a hint" level don't count, for stablgo as for the others. The
  list is in [`tools.py`](tools.py).
- **stablgo reads the earlier migrations.** So do pg-migration-lint and
  migrate-safe; the other ten only see the new file. Five of the safe cases can't
  be judged without the old column type. Leave them out and the best are stablgo
  0.97, pgfence 0.94 and migrationpilot 0.91.
- **Most common false alarms of the others:** type changes that don't rewrite the
  table (`varchar(100)` to `varchar(200)`, `varchar` to `text`), `SET NOT NULL`
  after a validated CHECK, and an index on a table that the same file creates.

## Migrations written in TypeScript and JavaScript

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/assets/code-dark.svg">
  <img alt="Share of the commands analyzed. Infisical: stablgo 98.0 percent, pgfence 3.4. ToolJet: 92.8 and 48.2. Outline: 100 and 82.9. Immich: 99.7 and 95.0. Directus: 97.7 and 70.7." src="../docs/assets/code-light.svg" width="760">
</picture>

pgfence is the only other tool here that reads this kind of migration. The numbers
are what each tool says about itself. The totals differ, because stablgo counts
every SQL command that one `createTable()` sends.

| Project | Library | stablgo | pgfence 0.9.0 |
|---|---|---:|---:|
| Infisical | Knex | **98.0 %** of 5,495 | 3.4 % of 1,923 |
| ToolJet | TypeORM | **92.8 %** of 2,039 | 48.2 % of 1,516 |
| Outline | Sequelize | **100 %** of 771 | 82.9 % of 129 |
| Immich | Kysely | **99.7 %** of 1,284 | 95.0 % of 1,239 |
| Directus | Knex | **97.7 %** of 431 | 70.7 % of 280 |

stablgo also reads the 233 migrations of Medusa (MikroORM, 99.5 % of 1,743), where
pgfence stops with an error. n8n has a migration language of its own, and stablgo
understands only a small part of it.

## Real SQL migrations

2,520 migrations of Cal.com, Langfuse, Documenso, Coder, Mattermost, LobeChat and
Supabase. stablgo read all 11,819 commands.

| Tool | Alarms per 100 files | Commands not read | Stopped in |
|---|---:|---:|---|
| pg-migration-lint ¹ | 52 | 0 | |
| pg-lockguard | 85 | 0 | |
| migration-guard | 94 | 0 | |
| migrate-safe | 113 | 0 | |
| **stablgo** | **120** | **0** | |
| safemigrate-lint | 156 | 0 | |
| LockLint | 223 | 0 | |
| postgres-migration-safety-lint | 227 | 56 | |
| Eugene | 228 | 0 | |
| pgrubic | 277 | 0 | Langfuse, Supabase |
| pgfence | 285 | 0 | |
| migrationpilot | 321 | 0 | |
| Squawk | 359 | 0 | |

¹ 1,550 of the files; it reads the whole history again for each one.

**Nobody labelled these files, so a low number is not a good grade.** A tool can be
quiet because it is precise or because it misses things. What we checked: in 219
files at least four of Squawk, pgfence, LockLint, migrationpilot, Eugene and
migration-guard warn and stablgo doesn't. In 170 of them the table is created in
the same file, so nobody can be waiting for it. We read some of the other 49, not
all.

## Speed

Cal.com's 595 migrations, two CPU cores, median of five runs:

| Squawk | LockLint | **stablgo** | pgfence |
|---:|---:|---:|---:|
| 0.07 s | 0.47 s | **0.84 s** | 0.97 s |

The first run on a new machine takes stablgo 1.3 s, because it compiles the
PostgreSQL parser once and keeps it in your cache folder.

## Where the other tools are better

- **Squawk** is more than ten times as fast, and it formats SQL as well. So does
  pgrubic.
- **LockLint** gives more of the dangerous cases its highest severity (31 of 36,
  stablgo 30 in the first run) and takes rules of your own as plugins.
- **migrate-safe** can measure a migration on a copy of your database while traffic
  runs against it. stablgo's `--trace` uses an empty database, so it shows the
  locks but not how long they last.
- **pgfence** has a policy for `application_name` and
  `idle_in_transaction_session_timeout`.

Not compared: Atlas, whose migration checks need a paid plan, and strong_migrations
and django-migration-linter, which read Rails and Django code instead of SQL.

## Limits

- We chose the cases and wrote stablgo. The labels are other people's, but which
  operations are in the test was our choice.
- 62 is a small number. With more cases the order in the middle can change.
- The tools' own modes that connect to a database were not tried.
- Measured on 22 December 2026 on one Windows 11 computer, in Docker containers
  without network.

## Run it yourself

Docker, git, Go and Python are enough:

```bash
benchmarks/run.sh labelled                  # all 13 tools
benchmarks/run.sh projects stablgo squawk   # real SQL migrations, the tools you name
benchmarks/run.sh code                      # TypeScript and JavaScript
benchmarks/run.sh speed
python benchmarks/charts.py                 # draws the pictures from results.json
```

The first run builds three images with the fixed versions and downloads the
migrations at fixed commits into `../stablgo-bench`.
