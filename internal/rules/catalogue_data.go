package rules

import "github.com/Aycan214/stablgo/internal/scanner"

func define(category scanner.Category, id string, severity scanner.Severity, title, description, remediation, page string, hazards []string, same map[string]string) scanner.Rule {
	return scanner.Rule{ID: string(category) + "." + id, Category: category, Severity: severity, Title: title, Description: description,
		Remediation: remediation, References: []string{docs + page}, Hazards: hazards, Equivalents: same}
}

var (
	dropTable = define(scanner.CategoryData, "drop-table", scanner.SeverityHigh,
		"Table is deleted with all its rows",
		"DROP TABLE can't be undone after the commit; only a backup brings the rows back. App servers that still run the old code fail on every query to the table.",
		"First deploy code that doesn't use the table. Take a backup and drop it in a later release.",
		"sql-droptable.html", []string{"deletes-data", "breaks-app"},
		ids{"squawk": "ban-drop-table", "pg-migration-lint": "PGM201", "atlas": "DS102"})
	dropColumn = define(scanner.CategoryData, "drop-column", scanner.SeverityHigh,
		"Column is deleted with all its values",
		"DROP COLUMN can't be undone after the commit. App servers that still run the old code fail as soon as they read or write the column.",
		"First deploy code that doesn't use the column, then drop it in a later release. Many ORMs name every column in each query, so remove it from the model too.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-DROP-COLUMN", []string{"deletes-data", "breaks-app"},
		ids{"squawk": "ban-drop-column", "pg-migration-lint": "PGM009", "atlas": "DS103"})
	dropSchemaCascade = define(scanner.CategoryData, "drop-schema-cascade", scanner.SeverityCritical,
		"Schema is deleted with everything in it",
		"DROP SCHEMA … CASCADE deletes every table, view, function and type in the schema, and whatever depends on them, without naming any.",
		"Drop the objects one by one by name, then the empty schema without CASCADE.",
		"sql-dropschema.html", []string{"deletes-data"},
		ids{"squawk": "ban-drop-schema", "pg-migration-lint": "PGM205", "atlas": "DS101"})
	truncate = define(scanner.CategoryData, "truncate", scanner.SeverityHigh,
		"All rows of a table are deleted",
		"TRUNCATE empties the table. With CASCADE it also empties every table that has a foreign key to it.",
		"Make sure that this is meant for production and that a backup exists. Leave CASCADE out and name each table.",
		"sql-truncate.html", []string{"deletes-data"},
		ids{"squawk": "ban-truncate-cascade", "pg-migration-lint": "PGM203"})
	cascadeDrop = define(scanner.CategoryData, "cascade-drop", scanner.SeverityHigh,
		"CASCADE deletes objects that are not named",
		"With CASCADE, PostgreSQL also drops everything that depends on the object: views, foreign keys of other tables, even columns that use a dropped type. The migration doesn't show what goes.",
		"Leave CASCADE out. PostgreSQL then lists what depends on the object, and you can drop those by name.",
		"ddl-depend.html", []string{"deletes-data", "breaks-app"}, nil)
	renameAsDropAdd = define(scanner.CategoryData, "rename-as-drop-add", scanner.SeverityCritical,
		"Rename is written as drop and add, so the values are lost",
		"This migration drops a column and adds one of the same type to the same table. ORMs generate that when a field is renamed. The new column starts empty and the old values are gone.",
		"Use RENAME COLUMN to keep the values. To keep the running app working as well, add the new column, copy the values, and drop the old one in a later release.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-RENAME", []string{"deletes-data"}, nil)
	narrowingType = define(scanner.CategoryData, "narrowing-type-change", scanner.SeverityHigh,
		"New type can't hold every old value",
		"If a stored value doesn't fit the new type, the migration fails. Some conversions don't fail and cut the value instead, for example decimals or the time of day.",
		"Look at the existing values in production first and fix the ones that don't fit.",
		"sql-altertable.html", []string{"deletes-data", "fails"}, nil)
	requiredColumn = define(scanner.CategoryData, "not-null-without-default", scanner.SeverityHigh,
		"New NOT NULL column has no default",
		"The existing rows have no value for the column, so the migration fails as soon as the table has a row. It works on an empty development database.",
		"Give the column a default, or add it nullable, fill it in, and make it NOT NULL afterwards.",
		"sql-altertable.html", []string{"fails"},
		ids{"squawk": "adding-required-field", "pg-migration-lint": "PGM008", "atlas": "MF103"})
	unboundedDML = define(scanner.CategoryData, "unbounded-dml", scanner.SeverityMedium,
		"Statement changes every row at once",
		"One statement that touches every row is one long transaction: the rows stay locked for the app until it ends, the table bloats, and replicas fall behind.",
		"Change the rows in batches of a few thousand, each in a transaction of its own, outside the migration.",
		"sql-update.html", []string{"blocks-writes"},
		ids{"pg-migration-lint": "PGM302"})
	dropConstraint = define(scanner.CategoryData, "drop-constraint", scanner.SeverityMedium,
		"Constraint that protects the data is dropped",
		"From now on the database accepts rows that the constraint would have refused. Adding it back later fails if such rows exist.",
		"Check that the app doesn't rely on it, and note the reason. To change a constraint, add the new one before you drop the old one.",
		"ddl-constraints.html", []string{"integrity"},
		ids{"squawk": "ban-drop-constraint", "atlas": "CD101"})
	dropColumnDropsKey = define(scanner.CategoryData, "drop-column-drops-key", scanner.SeverityHigh,
		"Dropping the column also drops a key",
		"PostgreSQL silently drops every index and constraint that includes the column. The table loses its primary key or a uniqueness guarantee, and duplicates become possible.",
		"Create the key that replaces it first, then drop the old constraint by name and the column after that.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-DROP-COLUMN", []string{"integrity"},
		ids{"pg-migration-lint": "PGM010"})
	uniqueOnExisting = define(scanner.CategoryData, "unique-on-existing-data", scanner.SeverityMedium,
		"Uniqueness is required of data that may have duplicates",
		"If the table already has duplicates, the migration fails. A concurrent build also leaves an invalid index behind that has to be dropped by hand.",
		"Look for duplicates in production first and clean them up.",
		"sql-createindex.html#SQL-CREATEINDEX-CONCURRENTLY", []string{"fails"},
		ids{"atlas": "MF101"})

	renameBreaks = define(scanner.CategoryCompat, "rename-breaks-running-app", scanner.SeverityHigh,
		"Rename breaks the running app",
		"During a deploy the old code still runs and still uses the old name. Its queries fail from the moment of the rename until the last old server is gone, and again if you roll back.",
		"Add the new name next to the old one, move the code over, and remove the old name in a later release. For a table, a view with the old name does it.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-RENAME", []string{"breaks-app"},
		ids{"squawk": "renaming-column", "pg-migration-lint": "PGM504", "atlas": "BC102"})
	dropDefaultBreaks = define(scanner.CategoryCompat, "drop-default-breaks-inserts", scanner.SeverityMedium,
		"Dropping the default breaks INSERTs of the running app",
		"INSERTs that leave the column out relied on the default. After this they store NULL, or fail if the column is NOT NULL.",
		"First deploy code that always sets the column, then drop the default in a later release.",
		"sql-altertable.html#SQL-ALTERTABLE-DESC-SET-DROP-DEFAULT", []string{"breaks-app"},
		ids{"squawk": "ban-drop-default"})
	dropBreaks = define(scanner.CategoryCompat, "drop-breaks-running-app", scanner.SeverityMedium,
		"View or function is dropped that the running app may use",
		"No data is lost, but during a deploy the old code still runs. If it uses the view or function, its queries fail from this moment until the last old server is gone, and again if you roll back.",
		"First deploy code that no longer uses it, then drop it in a later release.",
		"sql-dropview.html", []string{"breaks-app"},
		ids{"pgfence": "drop-object"})
	rlsWithoutPolicy = define(scanner.CategoryCompat, "rls-without-policy", scanner.SeverityMedium,
		"Row level security without a policy hides every row",
		"With row level security on and no policy, SELECT returns nothing and INSERT fails, without an error that says why. It applies to every role except the table's owner, superusers and roles with BYPASSRLS, so it often works in development and not in production.",
		"Create the policies in the same transaction, before ENABLE ROW LEVEL SECURITY.",
		"ddl-rowsecurity.html", []string{"breaks-app"},
		ids{"splinter": "0008"})
)

var dataRules = []scanner.Rule{dropTable, dropColumn, dropSchemaCascade, truncate, cascadeDrop, renameAsDropAdd, narrowingType, requiredColumn,
	unboundedDML, dropConstraint, dropColumnDropsKey, uniqueOnExisting}

var compatRules = []scanner.Rule{renameBreaks, dropDefaultBreaks, dropBreaks, rlsWithoutPolicy}
