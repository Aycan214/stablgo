# Security

Please report a vulnerability privately, through
[Report a vulnerability](https://github.com/Aycan214/stablgo/security/advisories/new)
and not in a public issue. You get an answer within a week.

Only the latest release gets fixes.

## What stablgo does with your data

- It sends nothing anywhere. It connects to a database only if you give it one.
- `--db-url` and `stablgo stats` open one read-only transaction and read planner
  statistics, never the rows of a table.
- `--trace` runs the SQL of your migrations on a test server. Use it only for
  migrations you trust, and never with a production server. It can't be switched
  on in the config file, which a pull request could change.
- `stablgo lsp` and `stablgo mcp` only read files. They never write one, run SQL or
  connect to a database, whatever an agent asks for.
- Passwords and keys in a migration are masked in every report.
