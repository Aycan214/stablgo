# stablgo for VS Code

Shows what a PostgreSQL migration does to the database while you write it: which
locks each statement takes and who waits for them, what loses data, and what
breaks the version of the app that is still running. Quick fixes rewrite it, into
several migrations where that is needed.

It works in `.sql` files and in TypeScript or JavaScript migrations of TypeORM,
Knex, Kysely, Sequelize, MikroORM and node-pg-migrate.

It needs the `stablgo` program on your PATH, or its place in `stablgo.path`. See
[github.com/Aycan214/stablgo](https://github.com/Aycan214/stablgo).

| Setting | Meaning |
|---|---|
| `stablgo.path` | The program. Only your own settings can change it, not a workspace's. |
| `stablgo.base` | The branch that holds the deployed migrations. `auto` finds it. |
| `stablgo.pgVersion` | The PostgreSQL version, if the project doesn't say. |
| `stablgo.lang` | `en` or `tr` |

Everything else comes from the project's `.stablgo.yml`. The extension never
connects to a database and never runs SQL.
