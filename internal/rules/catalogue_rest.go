package rules

import "github.com/Aycan214/stablgo/internal/scanner"

var (
	secretInMigration = define(scanner.CategorySecurity, "secret-in-migration", scanner.SeverityHigh,
		"Credential is written in the migration",
		"The file is in the Git history, on every developer's machine and in CI logs. Anyone who can read the repository can use the credential, also after the line is deleted.",
		"Change the credential now. Set passwords outside of migrations, or pass them in from the environment when the migration runs.",
		"sql-createrole.html", []string{"leaks-secret"}, nil)
	disableTrigger = define(scanner.CategorySecurity, "disable-trigger", scanner.SeverityMedium,
		"Triggers are switched off",
		"While triggers are off, audit logs and computed columns miss the changes. DISABLE TRIGGER ALL and session_replication_role = replica also switch off the checks of foreign keys, and nothing checks those rows later.",
		"Leave the triggers on and change the rows in small batches. If they must be off, switch them on again in the same transaction and check the foreign keys afterwards.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-DISABLE-ENABLE-TRIGGER", []string{"integrity"},
		ids{"squawk": "ban-disable-trigger", "pg-migration-lint": "PGM020"})
	rlsDisabled = define(scanner.CategorySecurity, "rls-disabled", scanner.SeverityHigh,
		"Row level security is switched off",
		"The policies stay in place but no longer do anything. Every role that may read the table sees all rows, for example those of other customers.",
		"Leave it on. For work that has to see every row, use the table's owner or a role with BYPASSRLS.",
		"ddl-rowsecurity.html", []string{"exposes-data"},
		ids{"splinter": "0007"})
	tableWithoutRLS = define(scanner.CategorySecurity, "table-without-rls", scanner.SeverityHigh,
		"Table is open to anyone who has the app's public key",
		"Supabase serves the public schema over an API, and its key is in every browser and phone that runs the app. Without row level security, the roles anon and authenticated can do with every row whatever they were granted.",
		"Enable row level security in the same migration and add policies for the rows each user may see.",
		"ddl-rowsecurity.html", []string{"exposes-data"},
		ids{"splinter": "0013"})
	definerSearchPath = define(scanner.CategorySecurity, "definer-without-search-path", scanner.SeverityMedium,
		"SECURITY DEFINER function without its own search_path",
		"The function runs with its owner's rights but finds tables and functions through the caller's search_path. A caller who can create objects, temporary ones are enough, can put their own in front and have them used with the owner's rights.",
		"Add SET search_path to the function: the schemas it needs, which only trusted roles can write to, and pg_temp last.",
		"sql-createfunction.html#SQL-CREATEFUNCTION-SECURITY", []string{"privilege-escalation"},
		ids{"splinter": "0011"})
	grantToPublic = define(scanner.CategorySecurity, "grant-to-public", scanner.SeverityMedium,
		"Table is granted to every role",
		"PUBLIC means every role on the server, also those of other apps and ones that are created later. Revoking the right from one role later changes nothing, because it still has it through PUBLIC.",
		"Grant only what is needed, to the role that needs it.",
		"ddl-priv.html", []string{"exposes-data"}, nil)

	fkWithoutIndex = define(scanner.CategoryPerf, "fk-without-index", scanner.SeverityMedium,
		"Foreign key has no index",
		"PostgreSQL doesn't create one. Every DELETE and key change in the referenced table then reads this whole table to look for matching rows, and joins on the column are slow too.",
		"Create an index that starts with the foreign key's columns.",
		"ddl-constraints.html#DDL-CONSTRAINTS-FK", []string{"slow-queries"},
		ids{"eugene": "E15", "pg-migration-lint": "PGM501", "splinter": "0001"})
	duplicateIndex = define(scanner.CategoryPerf, "duplicate-index", scanner.SeverityLow,
		"Two indexes do the same job",
		"Every INSERT and most UPDATEs write both indexes, and both take disk space and cache. An index on (a, b) also serves queries on a alone.",
		"Keep the one that covers more.",
		"indexes-multicolumn.html", []string{"slow-writes"},
		ids{"pg-migration-lint": "PGM508", "splinter": "0009"})
	jsonNotJsonb = define(scanner.CategoryPerf, "json-not-jsonb", scanner.SeverityMedium,
		"json column instead of jsonb",
		"json is stored as plain text: it is parsed again on every access, can't be indexed, and has no equality, so SELECT DISTINCT and GROUP BY fail on it.",
		"Use jsonb. Keep json only if you need the exact text, with its spaces and key order.",
		"datatype-json.html", []string{"slow-queries"},
		ids{"eugene": "E3", "pg-migration-lint": "PGM106", "strong_migrations": "add_column_json"})
	largeBackfill = define(scanner.CategoryPerf, "large-backfill-in-migration", scanner.SeverityLow,
		"Data is moved inside a migration",
		"How long it runs depends on the rows in production, and the deploy waits for it. It is one transaction: its rows stay locked and VACUUM can't clean up behind it.",
		"If it can touch more than a few thousand rows, move it to a background job that works in small batches.",
		"sql-update.html", []string{"long-transaction"},
		ids{"pg-migration-lint": "PGM302"})

	preferTimestamptz = define(scanner.CategoryDesign, "prefer-timestamptz", scanner.SeverityLow,
		"timestamp without a time zone",
		"timestamp stores what the clock showed but not where. The same value means different moments when servers, users or the session's TimeZone differ.",
		"Use timestamptz. It takes the same 8 bytes.",
		"datatype-datetime.html", []string{"design"},
		ids{"squawk": "prefer-timestamp-tz", "pg-migration-lint": "PGM101"})
	preferBigintPK = define(scanner.CategoryDesign, "prefer-bigint-pk", scanner.SeverityMedium,
		"Primary key can run out of numbers",
		"integer ends at about 2.1 billion, smallint at 32,767, and rolled-back inserts use up numbers too. After the last one every INSERT fails, and changing the type then rewrites the table while the app is down.",
		"Use bigint.",
		"datatype-numeric.html#DATATYPE-INT", []string{"design"},
		ids{"squawk": "prefer-bigint-over-int", "pg-migration-lint": "PGM107", "strong_migrations": "primary_key_type"})
	preferIdentity = define(scanner.CategoryDesign, "prefer-identity", scanner.SeverityInfo,
		"serial instead of an identity column",
		"serial creates a separate sequence with its own permissions, and an INSERT can write any number into the column. Identity columns are the SQL standard and don't have these problems.",
		"Use bigint GENERATED BY DEFAULT AS IDENTITY.",
		"ddl-identity-columns.html", []string{"design"},
		ids{"squawk": "prefer-identity", "pg-migration-lint": "PGM105"})
	preferText = define(scanner.CategoryDesign, "prefer-text", scanner.SeverityLow,
		"varchar with a limit instead of text",
		"The limit makes nothing faster or smaller. Lowering it later rewrites the table.",
		"Use text, with a CHECK constraint if a limit is really needed.",
		"datatype-character.html", []string{"design"},
		ids{"squawk": "prefer-text-field", "pg-migration-lint": "PGM108"})
	banChar = define(scanner.CategoryDesign, "ban-char", scanner.SeverityLow,
		"char(n) fills values up with spaces",
		"'ab' in a char(4) becomes 'ab  '. The spaces come back to the app, are ignored in some comparisons and not in others, and take space on disk.",
		"Use text or varchar.",
		"datatype-character.html", []string{"design"},
		ids{"squawk": "ban-char-field", "pg-migration-lint": "PGM103"})
	moneyType = define(scanner.CategoryDesign, "money-type", scanner.SeverityMedium,
		"money depends on a server setting",
		"money doesn't store its currency. The lc_monetary setting decides the symbol and the number of decimals, so the same value reads differently on another server.",
		"Use numeric for the amount and a second column for the currency.",
		"datatype-money.html", []string{"design"},
		ids{"pg-migration-lint": "PGM104"})
	tableWithoutPK = define(scanner.CategoryDesign, "table-without-pk", scanner.SeverityMedium,
		"Table has no primary key",
		"Nothing identifies a row: duplicates can't be told apart, logical replication refuses UPDATE and DELETE, REPACK (CONCURRENTLY) refuses the table, and most ORMs need a key.",
		"Add a primary key, for example id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY.",
		"ddl-constraints.html#DDL-CONSTRAINTS-PRIMARY-KEYS", []string{"design"},
		ids{"pg-migration-lint": "PGM502", "splinter": "0004", "atlas": "BC103"})
	unloggedTable = define(scanner.CategoryDesign, "unlogged-table", scanner.SeverityMedium,
		"UNLOGGED table loses its rows in a crash",
		"After a crash or an unclean shutdown PostgreSQL empties the table. It is not copied to replicas either, so it is empty after a failover.",
		"Use it only for data that can be built again, such as a cache.",
		"sql-createtable.html#SQL-CREATETABLE-UNLOGGED", []string{"deletes-data"},
		ids{"pg-migration-lint": "PGM506"})
	identifierTooLong = define(scanner.CategoryDesign, "identifier-too-long", scanner.SeverityMedium,
		"Name is longer than 63 bytes and gets cut",
		"PostgreSQL silently cuts names after 63 bytes. Letters such as ş, ğ and ı take 2 bytes. Two long names can end up the same, and code that uses the full name may not find the object.",
		"Use a shorter name.",
		"sql-syntax-lexical.html#SQL-SYNTAX-IDENTIFIERS", []string{"design"},
		ids{"squawk": "identifier-too-long"})
	identifierNeedsQuotes = define(scanner.CategoryDesign, "identifier-needs-quoting", scanner.SeverityInfo,
		"Name only works in quotes",
		"PostgreSQL turns names without quotes into lower case, and reserved words can't be used without quotes at all. Everyone who writes SQL by hand has to know which names need them.",
		"Use lower case with underscores, and avoid words such as user and order. Most ORMs can map their own names to such columns.",
		"sql-syntax-lexical.html#SQL-SYNTAX-IDENTIFIERS", []string{"design"},
		ids{"pg-migration-lint": "PGM509"})

	transactionNesting = define(scanner.CategoryProcess, "transaction-nesting", scanner.SeverityMedium,
		"File controls a transaction that the tool already opened",
		"The migration tool runs the file in a transaction of its own. A COMMIT or ROLLBACK in the file ends that one early: what follows runs without protection, and a failure leaves half of the migration behind.",
		"Remove BEGIN, COMMIT and ROLLBACK from the file.",
		"sql-begin.html", []string{"partial-migration"},
		ids{"squawk": "transaction-nesting", "atlas": "TX201"})
	uncommittedTransaction = define(scanner.CategoryProcess, "uncommitted-transaction", scanner.SeverityHigh,
		"BEGIN without COMMIT",
		"The transaction is still open when the file ends. PostgreSQL rolls everything back when the connection closes, although no statement failed.",
		"Add COMMIT at the end, or remove BEGIN.",
		"sql-begin.html", []string{"no-effect"},
		ids{"squawk": "ban-uncommitted-transaction"})
	editedAfterMerge = define(scanner.CategoryProcess, "edited-after-merge", scanner.SeverityHigh,
		"Migration was changed after it was merged",
		"Databases that already ran this file won't run it again. Some tools stop because its checksum changed, others say nothing, and your databases end up with different schemas.",
		"Restore the file and put the change into a new migration.",
		"ddl-alter.html", []string{"no-effect"}, nil)
	versionConflict = define(scanner.CategoryProcess, "version-conflict", scanner.SeverityHigh,
		"Migration version is used twice or out of order",
		"Migration tools remember which version ran last. With a version that is taken, or older than one that already ran, they stop or skip the file. It typically happens when two branches add migrations at the same time.",
		"Give the migration a new, higher version.",
		"ddl-alter.html", []string{"no-effect"},
		ids{"atlas": "MF104"})
	fileSkipped = define(scanner.CategoryProcess, "file-will-be-skipped", scanner.SeverityHigh,
		"Migration tool will not run this file",
		"Its name or content doesn't match what the tool looks for. Most tools leave such files out without an error, so the deploy succeeds and the change is missing.",
		"Rename the file or add the marker the tool needs.",
		"ddl-alter.html", []string{"no-effect"}, nil)
	needsNewer = define(scanner.CategoryProcess, "needs-newer-postgres", scanner.SeverityHigh,
		"Server is too old for this statement",
		"The statement uses something that a later PostgreSQL version introduced. On your servers it fails, and everything after it in the migration doesn't run.",
		"Upgrade the server first, or write it in a way that your version knows.",
		"release.html", []string{"fails"}, nil)
	failsOnServer = define(scanner.CategoryProcess, "fails-on-server", scanner.SeverityCritical,
		"PostgreSQL refuses this statement",
		"The migrations ran on an empty test server up to here, and PostgreSQL answered this statement with an error. In a deploy it would stop there.",
		"Read PostgreSQL's answer and correct the statement.",
		"errcodes-appendix.html", []string{"fails"}, nil)
	psqlMeta = define(scanner.CategoryProcess, "psql-meta-command", scanner.SeverityHigh,
		"Command only works in psql",
		"Commands that start with a backslash belong to the psql program and are not SQL. Migration tools send them to PostgreSQL, which answers with a syntax error.",
		"Remove the command, or write what it does as SQL. Put the content of an included file directly into the migration.",
		"app-psql.html", []string{"fails"}, nil)
)

var securityRules = []scanner.Rule{secretInMigration, disableTrigger, rlsDisabled, tableWithoutRLS, definerSearchPath, grantToPublic}

var perfRules = []scanner.Rule{fkWithoutIndex, duplicateIndex, jsonNotJsonb, largeBackfill}

var designRules = []scanner.Rule{preferTimestamptz, preferBigintPK, preferIdentity, optIn(preferText), banChar, moneyType, tableWithoutPK, unloggedTable,
	identifierTooLong, identifierNeedsQuotes}

var processRules = []scanner.Rule{Unanalyzable, dynamicSQL, transactionNesting, uncommittedTransaction, editedAfterMerge, versionConflict, fileSkipped, needsNewer, failsOnServer, psqlMeta, missingSetting}

// optIn marks a rule that runs only when the project asks for it.
func optIn(r scanner.Rule) scanner.Rule {
	r.OptIn = true
	return r
}
