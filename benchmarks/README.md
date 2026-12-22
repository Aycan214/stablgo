# Benchmarks

**How well does a migration checker tell a dangerous migration from a safe one?**
stablgo and 12 other free tools got the same files on the same machine, each at a
fixed version, with PostgreSQL 17 as the target: 2,791 real migrations that a server
judged, and 62 small ones that other people's documents judge.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/assets/scorecard-dark.svg">
  <img alt="stablgo against 12 other migration checkers; every number is in the tables below" src="../docs/assets/scorecard-light.svg" width="760">
</picture>

## Real migrations, judged by PostgreSQL

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../docs/assets/measured-dark.svg">
  <img alt="F1 on 2,791 real migrations: stablgo 0.976, migration-guard 0.971, pg-lockguard 0.914, pg-migration-lint 0.887, safemigrate-lint 0.861, pgfence 0.816, migrate-safe 0.757, Eugene 0.742, pgrubic 0.694, LockLint 0.693, Squawk 0.616, migrationpilot 0.594, postgres-migration-safety-lint 0.592" src="../docs/assets/measured-light.svg" width="760">
</picture>

**A real server says which migrations are dangerous, not we.** PostgreSQL 17 ran every
migration of 13 open-source projects, one after the other, and we asked it after each
statement: which locks do you hold, which tables did you read from start to end, which
did you write anew, which indexes did you build, which names are gone? A file is
dangerous when it stops writes while it does work that grows with the table, when it
takes away a name that the running application uses, or when it changes all rows. The
rules are in [`measured/truth.py`](measured/truth.py).

The projects were chosen, and stablgo was frozen, before any tool ran on them. This is
the first try, 2,791 files:

| Tool | Version | Dangerous, caught (599) | Safe, no alarm (1,609) | F1 |
|---|---|---:|---:|---:|
| **stablgo** | first try, `e865563` | **599** | 1,579 (98.1 %) | **0.976** |
| migration-guard | `a39ab3d` | 585 | 1,588 (98.7 %) | 0.971 |
| pg-lockguard | 1.0.0 | 540 | 1,566 (97.3 %) | 0.914 |
| pg-migration-lint | 3.0.0 | 588 | 1,470 (91.4 %) | 0.887 |
| safemigrate-lint | 1.4.0 | 588 | 1,430 (88.9 %) | 0.861 |
| pgfence | 0.9.0 | 563 | 1,391 (86.5 %) | 0.816 |
| migrate-safe | `88abaec` | 538 | 1,324 (82.3 %) | 0.757 |
| Eugene | 0.8.5 | 554 | 1,269 (78.9 %) | 0.742 |
| pgrubic | 4.2.0 | 585 | 1,108 (68.9 %) | 0.694 |
| LockLint | 1.0.2 | 482 | 1,298 (80.7 %) | 0.693 |
| Squawk | 2.75.0 | 574 | 919 (57.1 %) | 0.616 |
| migrationpilot | 1.6.4 | 595 | 798 (49.6 %) | 0.594 |
| postgres-migration-safety-lint | `55e1351` | 575 | 840 (52.2 %) | 0.592 |

- **Left out: 583 files** where the answer depends on the data or on whom you ask,
  such as `UPDATE … WHERE`, DO blocks and whatever is dropped, and files that failed
  here. A project is out when more than a tenth of its files fail on an empty database.
- **20 of stablgo's 30 false alarms** are `DROP … CASCADE`, UNIQUE on a table that may
  hold duplicates, and row level security without a policy. The server ran them
  without trouble on its empty tables, so they count against us.
- **LockLint** refuses a folder that has a file above 100 KiB in it, so it gave nothing
  for 2 of the 13 projects. On the other 11 its F1 is 0.750.

### The three rounds before

The fourth round is the first one that stablgo won. Each round found mistakes, we fixed
them, and the next round used projects that we had not looked at:

| Round | Projects | Files | stablgo, first try | Best other tool | What it taught us |
|---|---:|---:|---:|---:|---|
| 1 | 9 | 3,202 | 0.969, 98.6 % caught | **migration-guard 0.972**, 97.8 % | type changes that rebuild a partial index or check every row; indexes on partitions |
| 2 | 10 | 3,646 | 0.933, 100 % caught | **migration-guard 0.970**, 96.2 % | `COMMIT` is a normal way out of Drizzle's transaction; `json` in a new table is a note |
| 3 | 11 | 2,105 | 0.926, 100 % caught | **migration-guard 0.962**, 95.0 % | a project can have a runner of its own, and its history shows that |
| 4 | 13 | 2,791 | **0.976**, 100 % caught | migration-guard 0.971, 97.7 % | |

- **In every round after the first, stablgo caught all dangerous files.** What it lost
  were false alarms.
- **The rules for the labels changed once,** after round 2: files that PostgreSQL would
  refuse the way the project's tool sends them, and new `json` columns, are left out
  since then. The table shows rounds 1 and 2 by the rules of that time. By today's rules
  they are 0.974 against 0.971 and 0.960 against 0.971. In round 4 the change left out
  3 files.
- **In round 3 we first believed that stablgo had 0.998.** We had assumed that one
  project runs its files with Drizzle's own migrator. It has a runner of its own, which
  made 94 of stablgo's alarms wrong. Since then we read how a project runs its
  migrations before we measure.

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

## Speed

Cal.com's 595 migrations, two CPU cores, median of five runs:

| Squawk | **stablgo** | LockLint | pgfence |
|---:|---:|---:|---:|
| 0.08 s | **0.50 s** | 0.58 s | 1.20 s |

The first run on a new machine takes stablgo 1.6 s, because it compiles the
PostgreSQL parser once and keeps it in your cache folder.

## Where the other tools are better

- **migration-guard** gave fewer false alarms than stablgo in all four rounds: 21 on the
  1,609 safe files of the last one, stablgo 30. It misses more.
- **Squawk** is about six times as fast, and it formats SQL as well. So does pgrubic.
- **LockLint** takes rules of your own as code. stablgo's own rules are a pattern and a
  message.
- **migrate-safe** can measure a migration on a copy of your database while traffic
  runs against it. stablgo's `--trace` uses an empty database, so it shows the
  locks but not how long they last.

Not compared: Atlas, whose migration checks need a paid plan, and strong_migrations
and django-migration-linter, which read Rails and Django code instead of SQL.

## Limits

- We wrote stablgo, and we chose the projects, the cases and what counts as dangerous.
- On real migrations the two best tools are close: 14 missed files or 9 false alarms
  decide between them.
- The server ran the files on empty tables. It shows which work grows with the table,
  not how long it takes in yours.
- 62 labelled migrations are few. With more cases the order in the middle can change.
- The tools' own modes that connect to a database were not tried.
- Measured on 22 December 2026 on one Windows 11 computer, in Docker containers
  without network.

## Run it yourself

Docker, git, Go and Python are enough:

```bash
benchmarks/run.sh measured fourth           # real migrations, all 13 tools; about an hour
benchmarks/run.sh measured third stablgo    # another round, the tools you name
benchmarks/run.sh labelled                  # the labelled ones, all 13 tools
benchmarks/run.sh code                      # TypeScript and JavaScript
benchmarks/run.sh speed
python benchmarks/charts.py                 # draws the pictures from results.json
```

The first run builds three images with the fixed versions and downloads the
migrations at fixed commits into `../stablgo-bench`.
