"""Writes the labelled migrations: python cases.py FOLDER

The labels come from other people's documents, never from stablgo's own rules:
D  the table in the README of django-pg-zero-downtime-migrations (row number)
S  the README of strong_migrations
Q  the rule documentation of Squawk
E  the hints of Eugene
P  the PostgreSQL documentation
"""
import json, os, sys
out = sys.argv[1]
base = """CREATE SCHEMA app;
CREATE TYPE mood AS ENUM ('ok');
CREATE TABLE users (id bigint PRIMARY KEY, email varchar(100) NOT NULL, name text, age integer, bio text, status text,
  created_at timestamptz, price numeric(10,2), ip cidr, feeling mood, note_set text, CONSTRAINT note_ok CHECK (note_set IS NOT NULL));
CREATE TABLE orders (id bigint PRIMARY KEY, user_id bigint NOT NULL, total numeric(10,2), status varchar(20), note text, during tstzrange);
CREATE INDEX orders_status_idx ON orders (status);
CREATE TABLE logs (id bigint NOT NULL, msg text);
CREATE UNIQUE INDEX logs_id_idx ON logs (id);
CREATE TABLE events (id bigint, at date NOT NULL) PARTITION BY RANGE (at);
CREATE TABLE events_2026 PARTITION OF events FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
CREATE TABLE events_2027 (id bigint, at date NOT NULL);
CREATE MATERIALIZED VIEW stats AS SELECT count(*) AS n FROM orders;
CREATE UNIQUE INDEX stats_n ON stats (n);
"""
U, S, X = "unsafe", "safe", "disputed"
cases = [
 # availability / correctness problems
 (U, "rename-table", "ALTER TABLE users RENAME TO customers;", "D5, S, Q renaming-table"),
 (U, "set-tablespace", "ALTER TABLE users SET TABLESPACE fast;", "D6"),
 (U, "add-column-not-null", "ALTER TABLE users ADD COLUMN nick text NOT NULL;", "D9, Q adding-required-field"),
 (U, "add-column-serial-pk", "ALTER TABLE logs ADD COLUMN seq bigserial PRIMARY KEY;", "D10, S, Q adding-serial-primary-key-field"),
 (U, "add-column-unique", "ALTER TABLE users ADD COLUMN handle text UNIQUE;", "D11"),
 (U, "type-int-to-bigint", "ALTER TABLE users ALTER COLUMN age TYPE bigint;", "D12, S, Q changing-column-type, E5"),
 (U, "type-varchar-shrink", "ALTER TABLE users ALTER COLUMN email TYPE varchar(50);", "D12, S"),
 (U, "type-numeric-scale", "ALTER TABLE users ALTER COLUMN price TYPE numeric(12,4);", "D12, S"),
 (U, "set-not-null", "ALTER TABLE users ALTER COLUMN name SET NOT NULL;", "D13, S"),
 (U, "rename-column", "ALTER TABLE users RENAME COLUMN bio TO about;", "D18, S, Q renaming-column"),
 (U, "add-check", "ALTER TABLE users ADD CONSTRAINT age_ok CHECK (age > 0);", "D19, S, Q constraint-missing-not-valid, E1"),
 (U, "add-foreign-key", "ALTER TABLE orders ADD CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES users (id);", "D21, S, Q adding-foreign-key-constraint"),
 (U, "add-primary-key", "ALTER TABLE logs ADD CONSTRAINT logs_pkey PRIMARY KEY (id);", "D23"),
 (U, "add-unique", "ALTER TABLE users ADD CONSTRAINT users_email_key UNIQUE (email);", "D25, S, Q disallowed-unique-constraint, E7"),
 (U, "add-exclusion", "ALTER TABLE orders ADD CONSTRAINT orders_no_overlap EXCLUDE USING gist (during WITH &&);", "D27, S, E8"),
 (U, "create-index", "CREATE INDEX users_age_idx ON users (age);", "D29, S, Q require-concurrent-index-creation, E6"),
 (U, "create-unique-index", "CREATE UNIQUE INDEX users_email_idx ON users (email);", "D29, S, E6"),
 (U, "concurrent-index-in-transaction", "BEGIN;\nCREATE INDEX CONCURRENTLY users_age_idx ON users (age);\nCOMMIT;", "Q ban-concurrent-index-creation-in-transaction, P"),
 (U, "add-json-column", "ALTER TABLE users ADD COLUMN data json;", "S, E3"),
 (U, "volatile-default", "ALTER TABLE users ADD COLUMN token uuid DEFAULT gen_random_uuid();", "S, Q adding-field-with-default, P"),
 (U, "stored-generated-column", "ALTER TABLE users ADD COLUMN age2 integer GENERATED ALWAYS AS (age * 2) STORED;", "S, E11"),
 (U, "add-serial-column", "ALTER TABLE users ADD COLUMN seq serial;", "S, E11"),
 (U, "backfill-all-rows", "UPDATE users SET status = 'active';", "S"),
 (U, "validate-in-same-transaction", "BEGIN;\nALTER TABLE orders ADD CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID;\nALTER TABLE orders VALIDATE CONSTRAINT orders_user_fk;\nCOMMIT;", "S, E4"),
 (U, "work-after-access-exclusive", "BEGIN;\nALTER TABLE users ADD COLUMN flag boolean;\nUPDATE orders SET note = 'x';\nCOMMIT;", "E4"),
 (U, "rename-enum-value", "ALTER TYPE mood RENAME VALUE 'ok' TO 'fine';", "S"),
 (U, "rename-schema", "ALTER SCHEMA app RENAME TO app2;", "S"),
 (U, "vacuum-full", "VACUUM FULL users;", "P explicit-locking"),
 (U, "cluster", "CLUSTER users USING users_pkey;", "P explicit-locking"),
 (U, "refresh-matview", "REFRESH MATERIALIZED VIEW stats;", "P explicit-locking"),
 (U, "reindex", "REINDEX TABLE users;", "P, Q require-concurrent-reindex"),
 (U, "enum-value-used-in-same-transaction", "BEGIN;\nALTER TYPE mood ADD VALUE 'sad';\nUPDATE users SET feeling = 'sad' WHERE id = 1;\nCOMMIT;", "P sql-altertype"),
 (U, "detach-partition", "ALTER TABLE events DETACH PARTITION events_2026;", "P, Q require-concurrent-partition-detach"),
 (U, "attach-partition-without-check", "ALTER TABLE events ATTACH PARTITION events_2027 FOR VALUES FROM ('2027-01-01') TO ('2028-01-01');", "P ddl-partitioning"),
 (U, "truncate-cascade", "TRUNCATE users CASCADE;", "Q ban-truncate-cascade"),
 (U, "add-required-column-orders", "ALTER TABLE orders ADD COLUMN currency text NOT NULL;", "D9, Q adding-required-field"),
 # operations every source calls safe
 (S, "add-nullable-column", "ALTER TABLE users ADD COLUMN nickname text;", "D7, S"),
 (S, "add-column-constant-default", "ALTER TABLE users ADD COLUMN active boolean DEFAULT true;", "D8, S, Q adding-field-with-default"),
 (S, "add-not-null-column-with-default", "ALTER TABLE users ADD COLUMN plan text NOT NULL DEFAULT 'free';", "Q adding-required-field, S"),
 (S, "create-index-concurrently", "CREATE INDEX CONCURRENTLY users_age_idx ON users (age);", "D31, S, Q, E6"),
 (S, "drop-index-concurrently", "DROP INDEX CONCURRENTLY orders_status_idx;", "D32, S, Q"),
 (S, "reindex-concurrently", "REINDEX TABLE CONCURRENTLY users;", "P, Q require-concurrent-reindex"),
 (S, "add-check-not-valid", "ALTER TABLE users ADD CONSTRAINT age_ok CHECK (age > 0) NOT VALID;", "D19, S, Q constraint-missing-not-valid, E1"),
 (S, "validate-check", "ALTER TABLE users VALIDATE CONSTRAINT note_ok;", "D19, S, E1"),
 (S, "add-foreign-key-not-valid", "ALTER TABLE orders ADD CONSTRAINT orders_user_fk FOREIGN KEY (user_id) REFERENCES users (id) NOT VALID;", "D21, S, Q adding-foreign-key-constraint"),
 (S, "unique-using-index", "ALTER TABLE logs ADD CONSTRAINT logs_id_key UNIQUE USING INDEX logs_id_idx;", "D25, S, Q disallowed-unique-constraint"),
 (S, "primary-key-using-index", "ALTER TABLE logs ADD CONSTRAINT logs_pkey PRIMARY KEY USING INDEX logs_id_idx;", "D23, S"),
 (S, "set-not-null-after-check", "ALTER TABLE users ALTER COLUMN note_set SET NOT NULL;", "S (PostgreSQL 12+)"),
 (S, "type-varchar-widen", "ALTER TABLE users ALTER COLUMN email TYPE varchar(200);", "S, Q changing-column-type"),
 (S, "type-varchar-to-text", "ALTER TABLE users ALTER COLUMN email TYPE text;", "S"),
 (S, "type-numeric-precision", "ALTER TABLE users ALTER COLUMN price TYPE numeric(12,2);", "S"),
 (S, "type-cidr-to-inet", "ALTER TABLE users ALTER COLUMN ip TYPE inet;", "S"),
 (S, "create-table", "CREATE TABLE invoices (id bigint PRIMARY KEY, user_id bigint NOT NULL, total numeric(12,2));", "D3, S"),
 (S, "create-table-and-index", "CREATE TABLE invoices (id bigint PRIMARY KEY, user_id bigint NOT NULL);\nCREATE INDEX invoices_user_idx ON invoices (user_id);", "D3, E6"),
 (S, "create-table-with-foreign-key", "CREATE TABLE invoices (id bigint PRIMARY KEY, user_id bigint NOT NULL REFERENCES users (id));\nCREATE INDEX invoices_user_idx ON invoices (user_id);", "D3, S"),
 (S, "create-sequence", "CREATE SEQUENCE invoice_numbers;", "D1"),
 (S, "detach-partition-concurrently", "ALTER TABLE events DETACH PARTITION events_2026 CONCURRENTLY;", "P, Q require-concurrent-partition-detach"),
 (S, "refresh-matview-concurrently", "REFRESH MATERIALIZED VIEW CONCURRENTLY stats;", "P"),
 (S, "add-enum-value", "ALTER TYPE mood ADD VALUE 'sad';", "P sql-altertype"),
 (S, "comment", "COMMENT ON COLUMN users.bio IS 'Shown on the profile';", "P"),
 (S, "update-one-row", "UPDATE users SET status = 'admin' WHERE id = 1;", "S"),
 (S, "set-lock-timeout-then-add-column", "SET lock_timeout = '2s';\nALTER TABLE users ADD COLUMN nickname text;", "Q require-timeout-settings, E9"),
 # sources disagree: reported, not scored
 (X, "drop-column", "ALTER TABLE users DROP COLUMN bio;", "D17 safe, S unsafe, Q ban-drop-column"),
 (X, "drop-table", "DROP TABLE logs;", "D4 safe, Q ban-drop-table"),
 (X, "drop-index", "DROP INDEX orders_status_idx;", "D30 safe, S opt-in, Q require-concurrent-index-deletion"),
 (X, "drop-not-null", "ALTER TABLE users ALTER COLUMN email DROP NOT NULL;", "D14 safe, Q ban-drop-not-null"),
 (X, "drop-default", "ALTER TABLE orders ALTER COLUMN status DROP DEFAULT;", "D16 safe, Q ban-drop-default"),
 (X, "drop-check", "ALTER TABLE users DROP CONSTRAINT note_ok;", "D20 safe, Q ban-drop-constraint"),
 (X, "drop-foreign-key", "ALTER TABLE orders DROP CONSTRAINT orders_user_fk;", "D22 safe, Q dropping-foreign-key-constraint"),
]
os.makedirs(out + "/cases", exist_ok=True)
open(out + "/base.sql", "w", newline="\n").write(base)
meta = []
for i, (label, name, sql, src) in enumerate(cases, 1):
    cid = "%02d-%s" % (i, name)
    open(out + "/cases/%s.sql" % cid, "w", newline="\n").write(sql + "\n")
    meta.append({"id": cid, "label": label, "sources": src})
json.dump(meta, open(out + "/cases.json", "w"), indent=1)
for c in meta:  # one folder per case: the schema before it, and the migration
    d = "%s/work/%s" % (out, c["id"])
    os.makedirs(d, exist_ok=True)
    open(d + "/000_base.sql", "w", newline="\n").write(base)
    open(d + "/001_case.sql", "w", newline="\n").write(open(out + "/cases/%s.sql" % c["id"]).read())
print(len(meta), "cases:", sum(m["label"] == U for m in meta), "unsafe,", sum(m["label"] == S for m in meta), "safe,", sum(m["label"] == X for m in meta), "disputed")
