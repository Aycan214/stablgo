package rules

import "github.com/Aycan214/stablgo/internal/scanner"

const docs = "https://www.postgresql.org/docs/current/"

func lock(id string, severity scanner.Severity, title, description, remediation, page string, hazards []string, same map[string]string) scanner.Rule {
	return scanner.Rule{ID: "lock." + id, Category: scanner.CategoryLock, Severity: severity, Title: title, Description: description,
		Remediation: remediation, References: []string{docs + page}, Hazards: hazards, Equivalents: same}
}

type ids = map[string]string

var (
	indexNotConcurrent = lock("index-not-concurrent", scanner.SeverityHigh,
		"Index is built without CONCURRENTLY",
		"CREATE INDEX takes a SHARE lock: inserts, updates and deletes on the table wait until the whole index is built. On a large table that is minutes.",
		"Build it with CREATE INDEX CONCURRENTLY, which lets writes continue. It can't run in a transaction, so give it a migration of its own.",
		"sql-createindex.html#SQL-CREATEINDEX-CONCURRENTLY", []string{"blocks-writes", "index-build"},
		ids{"squawk": "require-concurrent-index-creation", "eugene": "E6", "migrationpilot": "MP001", "pg-migration-lint": "PGM001", "strong_migrations": "add_index"})
	dropIndexNotConcurrent = lock("drop-index-not-concurrent", scanner.SeverityMedium,
		"Index is dropped without CONCURRENTLY",
		"DROP INDEX takes an ACCESS EXCLUSIVE lock on the table. Dropping is quick, but the statement first waits for every running query, and all new queries, even SELECTs, wait behind it.",
		"Use DROP INDEX CONCURRENTLY. It can't run in a transaction, so give it a migration of its own.",
		"sql-dropindex.html", []string{"blocks-reads", "blocks-writes"},
		ids{"squawk": "require-concurrent-index-deletion", "pg-migration-lint": "PGM002"})
	reindexNotConcurrent = lock("reindex-not-concurrent", scanner.SeverityHigh,
		"REINDEX without CONCURRENTLY",
		"REINDEX blocks writes to the table and takes an ACCESS EXCLUSIVE lock on each index it rebuilds. The planner looks at every index of a table, so nearly all queries on it wait, SELECTs included.",
		"Use REINDEX … CONCURRENTLY. It can't run in a transaction, so give it a migration of its own.",
		"sql-reindex.html#SQL-REINDEX-CONCURRENTLY", []string{"blocks-reads", "blocks-writes", "index-build"},
		ids{"squawk": "require-concurrent-reindex", "pg-migration-lint": "PGM022"})
	concurrentInTransaction = lock("concurrent-in-transaction", scanner.SeverityHigh,
		"CONCURRENTLY inside a transaction",
		"PostgreSQL refuses to run this command in a transaction block, so the migration fails when it is deployed.",
		"Run it outside a transaction, in a migration of its own.",
		"sql-createindex.html#SQL-CREATEINDEX-CONCURRENTLY", []string{"fails"},
		ids{"squawk": "ban-concurrent-index-creation-in-transaction", "migrationpilot": "MP025", "pg-migration-lint": "PGM003"})
	concurrentInMultiStatement = lock("concurrent-in-multi-statement", scanner.SeverityHigh,
		"CONCURRENTLY next to other statements",
		"This migration tool sends the whole file to PostgreSQL at once. Several statements in one query run as one implicit transaction, and PostgreSQL refuses to run this command in a transaction. Nothing in the file shows it, so it usually surfaces during the deploy.",
		"Put the statement alone in its own migration.",
		"protocol-flow.html#PROTOCOL-FLOW-MULTI-STATEMENT", []string{"fails"}, nil)
	fkNotValid = lock("fk-not-valid", scanner.SeverityHigh,
		"Foreign key is added and checked in one step",
		"Adding a foreign key locks both tables against writes (SHARE ROW EXCLUSIVE) while every existing row is checked.",
		"Add it as NOT VALID, which is instant, and validate it in a later migration. VALIDATE CONSTRAINT lets writes continue.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-ADD-TABLE-CONSTRAINT", []string{"blocks-writes", "scan"},
		ids{"squawk": "adding-foreign-key-constraint", "eugene": "E1", "pg-migration-lint": "PGM014", "strong_migrations": "add_foreign_key", "atlas": "PG306"})
	checkNotValid = lock("check-not-valid", scanner.SeverityHigh,
		"CHECK constraint is added and checked in one step",
		"Adding a CHECK constraint takes an ACCESS EXCLUSIVE lock, so every query on the table waits while all rows are read.",
		"Add it as NOT VALID, which is instant, and validate it in a later migration. VALIDATE CONSTRAINT lets reads and writes continue.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-ADD-TABLE-CONSTRAINT", []string{"blocks-reads", "blocks-writes", "scan"},
		ids{"squawk": "constraint-missing-not-valid", "eugene": "E1", "pg-migration-lint": "PGM015", "strong_migrations": "add_check_constraint", "atlas": "PG305"})
	seenOnServer = lock("seen-on-server", scanner.SeverityHigh,
		"Statement takes a lock that it doesn't show",
		"On a real server the statement locked a table that can't be told from its text, for example through a function, a DO block or a trigger. Queries on that table wait until the transaction ends.",
		"Look at what the statement runs. Move the part that needs the lock into a migration of its own and set a lock_timeout.",
		"explicit-locking.html", []string{"blocks-reads", "blocks-writes"}, nil)
	enforceConstraint = lock("constraint-enforced-in-one-step", scanner.SeverityHigh,
		"Constraint is enforced and checked in one step",
		"ALTER CONSTRAINT … ENFORCED checks every existing row under an ACCESS EXCLUSIVE lock on the table, and writes to the referenced table wait as well.",
		"Drop the constraint and add it again as NOT VALID, both of which are instant, and validate it in a later migration. VALIDATE CONSTRAINT lets writes continue.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-ALTER-CONSTRAINT", []string{"blocks-reads", "blocks-writes", "scan"}, nil)
	setNotNull = lock("set-not-null", scanner.SeverityHigh,
		"SET NOT NULL reads the whole table under a lock",
		"SET NOT NULL takes an ACCESS EXCLUSIVE lock, so every query on the table waits while all rows are checked for NULLs.",
		"Prove it first with a CHECK constraint: add it NOT VALID, validate it in a later migration, then SET NOT NULL skips the scan and the constraint can go.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-SET-DROP-NOT-NULL", []string{"blocks-reads", "blocks-writes", "scan"},
		ids{"squawk": "adding-not-nullable-field", "eugene": "E2", "migrationpilot": "MP002", "pg-migration-lint": "PGM013", "strong_migrations": "change_column_null", "atlas": "PG303"})
	uniqueWithoutIndex = lock("unique-without-index", scanner.SeverityHigh,
		"UNIQUE constraint builds its index under a lock",
		"Adding a UNIQUE constraint takes an ACCESS EXCLUSIVE lock, so every query on the table waits while the index is built.",
		"Build a unique index with CONCURRENTLY first, then attach it with ADD CONSTRAINT … USING INDEX, which is instant.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-ADD-TABLE-CONSTRAINT-USING-INDEX", []string{"blocks-reads", "blocks-writes", "index-build"},
		ids{"squawk": "disallowed-unique-constraint", "eugene": "E7", "migrationpilot": "MP027", "pg-migration-lint": "PGM017", "strong_migrations": "add_unique_constraint"})
	primaryKeyWithoutIndex = lock("primary-key-without-index", scanner.SeverityHigh,
		"PRIMARY KEY builds its index under a lock",
		"Adding a primary key takes an ACCESS EXCLUSIVE lock, so every query on the table waits while the index is built. If a column is nullable, all rows are also checked for NULLs.",
		"Make the columns NOT NULL safely first, build a unique index with CONCURRENTLY, then attach it with ADD CONSTRAINT … PRIMARY KEY USING INDEX.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-ADD-TABLE-CONSTRAINT-USING-INDEX", []string{"blocks-reads", "blocks-writes", "index-build"},
		ids{"pg-migration-lint": "PGM016", "atlas": "PG304"})
	exclusionConstraint = lock("exclusion-constraint", scanner.SeverityHigh,
		"EXCLUDE constraint blocks the table while it is built",
		"Adding an exclusion constraint takes an ACCESS EXCLUSIVE lock, so every query on the table waits while the index is built. PostgreSQL has no concurrent way to do it.",
		"Do it in a maintenance window, or create a new table with the constraint and move the data over.",
		"sql-altertable.html", []string{"blocks-reads", "blocks-writes", "index-build"},
		ids{"eugene": "E8", "pg-migration-lint": "PGM019", "strong_migrations": "add_exclusion_constraint"})
	typeChangeRewrite = lock("type-change-rewrite", scanner.SeverityHigh,
		"Column type change rewrites the table",
		"PostgreSQL writes a new copy of the table and all its indexes under an ACCESS EXCLUSIVE lock, so every query on the table waits until it is done.",
		"Add a new column with the new type, write to both, copy the old rows in batches, switch the app over, and drop the old column in a later release.",
		"sql-altertable.html#SQL-ALTERTABLE-NOTES", []string{"blocks-reads", "blocks-writes", "rewrite"},
		ids{"squawk": "changing-column-type", "eugene": "E5", "migrationpilot": "MP007", "pg-migration-lint": "PGM007", "strong_migrations": "change_column", "atlas": "PG301"})
	volatileDefault = lock("volatile-default-rewrite", scanner.SeverityHigh,
		"New column's default rewrites the table",
		"A default that differs per row can't be stored once for all rows. PostgreSQL writes a new copy of the table and its indexes under an ACCESS EXCLUSIVE lock, so every query on the table waits.",
		"Add the column without the default, set the default for new rows, and fill the old rows in batches.",
		"sql-altertable.html#SQL-ALTERTABLE-NOTES", []string{"blocks-reads", "blocks-writes", "rewrite"},
		ids{"squawk": "adding-field-with-default", "migrationpilot": "MP003", "pg-migration-lint": "PGM006", "strong_migrations": "add_column_default", "atlas": "PG302"})
	generatedOrIdentity = lock("generated-or-identity-rewrite", scanner.SeverityHigh,
		"New generated, identity or serial column rewrites the table",
		"The new column gets a value for every existing row, so PostgreSQL writes a new copy of the table and its indexes under an ACCESS EXCLUSIVE lock. Every query on the table waits.",
		"Add a plain nullable column, fill it in batches, then add the default, identity or trigger. On PostgreSQL 18 and later a virtual generated column needs no rewrite.",
		"sql-altertable.html#SQL-ALTERTABLE-NOTES", []string{"blocks-reads", "blocks-writes", "rewrite"},
		ids{"squawk": "adding-serial-primary-key-field", "eugene": "E11", "pg-migration-lint": "PGM006", "strong_migrations": "add_column_generated_stored"})
	missingLockTimeout = lock("missing-lock-timeout", scanner.SeverityMedium,
		"No lock_timeout before a blocking lock",
		"If a long query is running, this statement waits for its lock, and every new query on the table waits behind it. That takes a site down even when the table is tiny and the change itself is instant.",
		"Set a short lock_timeout first. The migration then fails fast instead of blocking everyone, and can be run again.",
		"runtime-config-client.html#GUC-LOCK-TIMEOUT", []string{"lock-queue"},
		ids{"squawk": "require-lock-timeout", "eugene": "E9", "migrationpilot": "MP004"})
	concurrentIfNotExists = lock("concurrent-if-not-exists", scanner.SeverityMedium,
		"IF NOT EXISTS can keep a broken index",
		"If a concurrent build fails, it leaves an invalid index with this name behind. When the migration runs again, IF NOT EXISTS sees the name, skips the build and the migration counts as done. Queries never use the broken index, a UNIQUE one guarantees nothing, and every write still pays for it.",
		"Drop the index first with DROP INDEX CONCURRENTLY IF EXISTS, then create it without IF NOT EXISTS. If you build it in production by hand before the deploy, IF NOT EXISTS is right: check that the index is valid and accept the finding.",
		"sql-createindex.html#SQL-CREATEINDEX-CONCURRENTLY", []string{"slow-queries", "slow-writes"},
		ids{"pgfence": "create-index-concurrent-if-not-exists"})
	concurrentStatementTimeout = lock("concurrent-short-statement-timeout", scanner.SeverityMedium,
		"statement_timeout can stop a concurrent build halfway",
		"A concurrent build takes long on purpose. If statement_timeout stops it, it leaves an invalid index behind that slows down writes and has to be dropped by hand.",
		"Run SET statement_timeout = 0 right before it.",
		"runtime-config-client.html#GUC-STATEMENT-TIMEOUT", []string{"fails"}, nil)
	longHold = lock("long-hold-in-transaction", scanner.SeverityHigh,
		"Slow statement while a blocking lock is held",
		"A lock lasts until its transaction ends. An earlier statement of this transaction took a blocking lock, and this one takes longer the more rows there are; other queries wait the whole time.",
		"Move the slow statement to a migration of its own, or run it before the one that takes the lock.",
		"explicit-locking.html#LOCKING-TABLES", []string{"blocks-reads", "blocks-writes"},
		ids{"eugene": "E4", "migrationpilot": "MP008"})
	vacuumFull = lock("vacuum-full-or-cluster", scanner.SeverityHigh,
		"VACUUM FULL or CLUSTER blocks the table",
		"These commands write a new copy of the table under an ACCESS EXCLUSIVE lock. Every query on it waits until they finish.",
		"On PostgreSQL 19 use REPACK (CONCURRENTLY). On older versions use the pg_repack extension or a maintenance window. A plain VACUUM is often enough.",
		"sql-vacuum.html", []string{"blocks-reads", "blocks-writes", "rewrite"},
		ids{"squawk": "prefer-repack", "pg-migration-lint": "PGM018"})
	repackNotConcurrent = lock("repack-not-concurrent", scanner.SeverityHigh,
		"REPACK blocks the table or can't run",
		"Without CONCURRENTLY, REPACK holds an ACCESS EXCLUSIVE lock from start to end. With it, PostgreSQL refuses tables that are partitioned, unlogged or without a primary key, and refuses to run in a transaction.",
		"Use REPACK (CONCURRENTLY), outside a transaction, on a table with a primary key.",
		"sql-repack.html", []string{"blocks-reads", "blocks-writes", "rewrite"}, nil)
	attachPartitionScan = lock("attach-partition-scan", scanner.SeverityMedium,
		"Adding a partition reads existing rows under a lock",
		"ATTACH PARTITION checks every row of the partition under an ACCESS EXCLUSIVE lock. If there is a default partition, PostgreSQL checks all of its rows the same way, even when the new partition is empty.",
		"First add a CHECK constraint that matches the partition's bounds as NOT VALID and validate it; PostgreSQL then skips the scan. On the default partition the CHECK has to rule those bounds out.",
		"sql-altertable.html#SQL-ALTERTABLE-ATTACH-PARTITION", []string{"blocks-reads", "blocks-writes", "scan"},
		ids{"pg-migration-lint": "PGM005"})
	detachPartition = lock("detach-partition-not-concurrent", scanner.SeverityMedium,
		"DETACH PARTITION without CONCURRENTLY",
		"DETACH PARTITION takes an ACCESS EXCLUSIVE lock on the whole partitioned table. It is quick, but it first waits for every running query, and all new queries wait behind it.",
		"Use DETACH PARTITION … CONCURRENTLY, outside a transaction. It doesn't work when there is a default partition.",
		"sql-altertable.html#SQL-ALTERTABLE-DETACH-PARTITION", []string{"blocks-reads", "blocks-writes"},
		ids{"squawk": "require-concurrent-partition-detach", "pg-migration-lint": "PGM004"})
	refreshMatview = lock("refresh-matview-not-concurrent", scanner.SeverityHigh,
		"Materialized view is refreshed without CONCURRENTLY",
		"REFRESH MATERIALIZED VIEW takes an ACCESS EXCLUSIVE lock, so nobody can read the view until the new contents are ready.",
		"Use REFRESH MATERIALIZED VIEW CONCURRENTLY. The view needs a unique index on plain columns that covers all rows.",
		"sql-refreshmaterializedview.html", []string{"blocks-reads"}, nil)
	tableRewriteOther = lock("table-rewrite-other", scanner.SeverityHigh,
		"Storage change rewrites the table",
		"SET TABLESPACE, SET ACCESS METHOD, SET LOGGED, SET UNLOGGED and SET EXPRESSION write a new copy of the data under an ACCESS EXCLUSIVE lock. Every query on the table waits.",
		"Do it in a maintenance window, or create a new table and move the data over in batches.",
		"sql-altertable.html", []string{"blocks-reads", "blocks-writes", "rewrite"}, nil)
	explicitLockTable = lock("explicit-lock-table", scanner.SeverityMedium,
		"LOCK TABLE in a migration",
		"The table stays locked until the transaction ends, whatever the statements after it need.",
		"Remove it, or take the weakest mode that works. ALTER TABLE takes the lock it needs by itself.",
		"sql-lock.html", []string{"blocks-writes"}, nil)
	enumAddValue = lock("enum-add-value-in-transaction", scanner.SeverityHigh,
		"New enum value is used before it is committed",
		"A value added with ALTER TYPE … ADD VALUE can't be used until its transaction has been committed, so the migration fails.",
		"Add the value in one migration and use it in the next.",
		"sql-altertype.html#SQL-ALTERTYPE-NOTES", []string{"fails"}, nil)
)

var lockRules = []scanner.Rule{enforceConstraint, seenOnServer, indexNotConcurrent, dropIndexNotConcurrent, reindexNotConcurrent, concurrentInTransaction, concurrentInMultiStatement,
	fkNotValid, checkNotValid, setNotNull, uniqueWithoutIndex, primaryKeyWithoutIndex, exclusionConstraint, typeChangeRewrite, volatileDefault,
	generatedOrIdentity, missingLockTimeout, concurrentStatementTimeout, concurrentIfNotExists, longHold, vacuumFull, repackNotConcurrent, attachPartitionScan, detachPartition,
	refreshMatview, tableRewriteOther, explicitLockTable, enumAddValue}
