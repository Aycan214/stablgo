package script

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// project writes files into a folder and runs the ones named 1_….
func runFiles(t *testing.T, files map[string]string) map[string]*Migration {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for name, text := range files {
		path := filepath.Join(root, "app", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(filepath.Base(name), "1_") {
			sources[path] = text
		}
	}
	out := map[string]*Migration{}
	for path, m := range Run(filepath.Join(root, "app"), sources) {
		out[filepath.Base(path)] = m
	}
	return out
}

// lines shows what a migration sends, one call per line.
func lines(m *Migration) string {
	var b strings.Builder
	for _, c := range m.Calls {
		if c.Problem != "" {
			b.WriteString("! " + c.Problem + "\n")
		} else {
			b.WriteString(strings.Join(strings.Fields(c.SQL), " ") + "\n")
		}
	}
	return b.String()
}

func runOne(t *testing.T, name, text string) *Migration {
	t.Helper()
	m := runFiles(t, map[string]string{"migrations/" + name: text})[name]
	if m == nil {
		t.Fatalf("%s was not run", name)
	}
	return m
}

func TestLibraries(t *testing.T) {
	for _, c := range []struct{ tool, name, source, want string }{
		{"typeorm", "1_a.ts", `
import { MigrationInterface, QueryRunner, Table, TableColumn, TableIndex } from 'typeorm'
export class A1 implements MigrationInterface {
  public async up(queryRunner: QueryRunner): Promise<void> {
    await queryRunner.query('ALTER TABLE "users" ADD "age" integer')
    await queryRunner.createTable(new Table({ name: 'posts', columns: [{ name: 'id', type: 'int', isPrimary: true, isGenerated: true }, { name: 'title', type: 'varchar', length: '80', isNullable: true }], foreignKeys: [{ columnNames: ['user_id'], referencedTableName: 'users', referencedColumnNames: ['id'], onDelete: 'CASCADE' }] }))
    await queryRunner.addColumn('users', new TableColumn({ name: 'ok', type: 'boolean', default: false }))
    await queryRunner.createIndex('users', new TableIndex({ name: 'users_age', columnNames: ['age'], isUnique: true }))
    await queryRunner.dropColumn('users', 'old')
  }
  public async down(queryRunner: QueryRunner): Promise<void> { await queryRunner.query('DROP TABLE posts') }
}`, `ALTER TABLE "users" ADD "age" integer
CREATE TABLE "posts" ("id" SERIAL NOT NULL, "title" varchar(80), CONSTRAINT "PK_posts_id" PRIMARY KEY ("id"), CONSTRAINT "FK_posts_user_id" FOREIGN KEY ("user_id") REFERENCES "users"("id") ON DELETE CASCADE)
ALTER TABLE "users" ADD "ok" boolean NOT NULL DEFAULT false
CREATE UNIQUE INDEX "users_age" ON "users" ("age")
ALTER TABLE "users" DROP COLUMN "old"
`},
		{"knex", "1_b.js", `
exports.up = async knex => {
  await knex.schema.createTable('posts', t => {
    t.increments()
    t.integer('user_id').notNullable().references('id').inTable('users').onDelete('CASCADE')
    t.string('title', 80).index()
    t.primary(['user_id'])
  })
  await knex.schema.alterTable('users', t => { t.string('name').notNullable().alter(); t.dropColumn('old') })
  await knex.raw('create index concurrently ?? on ?? (??)', ['i', 'users', 'name'])
  await knex('users').where({ id: 1 }).update({ name: 'x' })
}
exports.down = knex => knex.schema.dropTable('posts')
`, `create table "posts" ("id" serial, "user_id" integer not null, "title" varchar(80), constraint "posts_pkey" primary key ("user_id"))
alter table "posts" add constraint "posts_user_id_foreign" foreign key ("user_id") references "users" ("id") on delete CASCADE
create index "posts_title_index" on "posts" ("title")
alter table "users" alter column "name" drop default
alter table "users" alter column "name" drop not null
alter table "users" alter column "name" type varchar(255) using ("name"::varchar(255))
alter table "users" alter column "name" set not null
alter table "users" drop column "old"
create index concurrently "i" on "users" ("name")
UPDATE "users" SET "name" = $1 WHERE "id" = $1
`},
		{"kysely", "1_c.ts", `
import { Kysely, sql } from 'kysely'
export async function up(db: Kysely<any>): Promise<void> {
  await db.schema.createTable('posts').addColumn('id', 'serial', c => c.primaryKey()).addColumn('at', 'timestamptz', c => c.defaultTo(sql` + "`now()`" + `).notNull()).execute()
  await db.schema.createIndex('posts_at').on('posts').column('at').execute()
  await sql` + "`ALTER TABLE ${sql.table('posts')} ADD COLUMN x int`" + `.execute(db)
}
`, `create table "posts" ("id" serial primary key, "at" timestamptz default now() not null)
create index "posts_at" on "posts" ("at")
ALTER TABLE "posts" ADD COLUMN x int
`},
		{"sequelize", "1_d.js", `
module.exports = {
  up: async (queryInterface, Sequelize) => {
    await queryInterface.addColumn('users', 'age', { type: Sequelize.INTEGER, allowNull: false })
    await queryInterface.addIndex('users', ['age'], { concurrently: true, name: 'users_age' })
    await queryInterface.sequelize.query('UPDATE users SET age = 1')
  }
}
`, `ALTER TABLE "users" ADD COLUMN "age" INTEGER NOT NULL
CREATE INDEX CONCURRENTLY "users_age" ON "users" ("age")
UPDATE users SET age = 1
`},
		{"mikro-orm", "1_e.ts", `
import { Migration } from '@mikro-orm/migrations'
export class E extends Migration {
  override async up(): Promise<void> { this.addSql('alter table "users" add column "age" int;') }
}
`, `alter table "users" add column "age" int;
`},
		{"node-pg-migrate", "1_f.js", `
exports.up = pgm => {
  pgm.addColumns('users', { age: { type: 'integer', notNull: true, default: 0 } })
  pgm.createIndex('users', 'age', { method: 'btree' })
  pgm.sql('ALTER TABLE users DROP COLUMN old')
}
`, `ALTER TABLE "users" ADD "age" integer DEFAULT 0 NOT NULL
CREATE INDEX "users_age_index" ON "users" USING btree ("age")
ALTER TABLE users DROP COLUMN old
`},
	} {
		m := runOne(t, c.name, c.source)
		if m.Tool != c.tool {
			t.Errorf("%s: tool = %q", c.name, m.Tool)
		}
		if got := lines(m); got != c.want {
			t.Errorf("%s sends\n%s\nwant\n%s", c.tool, got, c.want)
		}
	}
}

func typeorm(body string) string {
	return "import { MigrationInterface, QueryRunner } from 'typeorm'\nexport class M implements MigrationInterface {\n  async up(q: QueryRunner) {\n" + body + "\n  }\n}\n"
}

func knex(body string) string {
	return "import { Knex } from 'knex'\nexport async function up(knex: Knex): Promise<void> {\n" + body + "\n}\n"
}

// Whatever the database answers, no SQL may stay unseen.
func TestEveryWay(t *testing.T) {
	for name, c := range map[string]struct{ source, want string }{
		"both answers": {knex(`
			if (await knex.schema.hasTable('a')) await knex.raw('DROP TABLE a')
			else await knex.raw('CREATE TABLE a (id int)')
			if (!(await knex.schema.hasColumn('b', 'c'))) await knex.raw('ALTER TABLE b ADD c int')`),
			"DROP TABLE a\nCREATE TABLE a (id int)\nALTER TABLE b ADD c int\n"},
		"rows decide": {typeorm(`
			const rows = await q.query('SELECT * FROM a')
			if (rows.length === 0) { await q.query('DROP TABLE a'); return }
			const bad = rows.find(r => r.x > 3)
			if (!bad) await q.query('ALTER TABLE a VALIDATE CONSTRAINT x')
			if (rows[0].kind === 'z') { await q.query('DELETE FROM a') } else if (rows[0].kind === 'y') { await q.query('DELETE FROM b') }`),
			"SELECT * FROM a\nDROP TABLE a\nALTER TABLE a VALIDATE CONSTRAINT x\nDELETE FROM a\nDELETE FROM b\n"},
		"after a way out": {typeorm(`
			const n = Number(process.env.N)
			if (n !== 7) { console.log('no'); return }
			await q.query('DROP TABLE a')`), "DROP TABLE a\n"},
		"a list without rows": {typeorm(`
			const losers = [], more = []
			for (const l of losers) await q.query('DELETE FROM a WHERE id = $1', [l])
			for (let i = 1; i < more.length; i++) await q.query('DELETE FROM b WHERE id = $1', [i])`),
			"DELETE FROM a WHERE id = $1\nDELETE FROM b WHERE id = $1\n"},
		"in batches": {typeorm(`
			let count = 1
			while (count > 0) { const r = await q.query('UPDATE a SET b = 1 WHERE id IN (SELECT id FROM a LIMIT 100)'); count = r[1] }
			while (true) { const r = await q.query('DELETE FROM c WHERE id < 9'); if (r.rowCount === 7) break }
			await q.query('DROP TABLE a')`),
			"UPDATE a SET b = 1 WHERE id IN (SELECT id FROM a LIMIT 100)\nUPDATE a SET b = 1 WHERE id IN (SELECT id FROM a LIMIT 100)\nDELETE FROM c WHERE id < 9\nDELETE FROM c WHERE id < 9\nDROP TABLE a\n"},
		"names from a loop": {knex("for (const t of ['a', 'b']) await knex.raw(`ALTER TABLE ${t} ADD x int`)"),
			"ALTER TABLE a ADD x int\nALTER TABLE b ADD x int\n"},
		"other databases": {knex(`
			if (knex.client.config.client === 'mysql') await knex.raw('ALTER TABLE a ENGINE = x')
			else await knex.raw('ALTER TABLE a SET LOGGED')`), "ALTER TABLE a SET LOGGED\n"},
		"in a catch": {typeorm(`
			try { await q.query('DROP TABLE a') } catch (e) { await q.query('DROP VIEW a') }`), "DROP TABLE a\nDROP VIEW a\n"},
		"only to undo": {knex("await add(knex)\n}\nconst add = async (k: Knex) => { await k.raw('DROP TABLE a') }\nconst undo = async (k: Knex) => { await k.raw('DROP TABLE b') }\nexport async function down(knex: Knex) {\n  await undo(knex)"), "DROP TABLE a\n"},
	} {
		if got := lines(runOne(t, "1_m.ts", c.source)); got != c.want {
			t.Errorf("%s: sends\n%s\nwant\n%s", name, got, c.want)
		}
	}
}

// What can't be followed has to be said.
func TestNothingIsLeftOutSilently(t *testing.T) {
	defer func(usual time.Duration) { timeLimit = usual }(timeLimit)
	timeLimit = 500 * time.Millisecond
	for name, c := range map[string]struct{ source, want string }{
		"unknown method":     {typeorm("await q.reticulate('a')"), "! stablgo doesn't know what this does: queryRunner.reticulate()\n"},
		"SQL without a call": {typeorm("`ALTER TABLE a ADD b int`"), "! stablgo found no SQL in this migration, although it does something\n"},
		"it always fails":    {typeorm("await q.query('DROP TABLE a'); throw new Error('stop')"), "DROP TABLE a\n! stablgo could not follow the code any further: stop\n"},
		"it never ends":      {typeorm("let i = 0; do { i = 1 - i } while (i < 5)"), "! stablgo could not follow the code any further: it does not come to an end\n"},
		"a broken file":      {typeorm("await q.query("), "! stablgo cannot read this file: "},
	} {
		if got := lines(runOne(t, "1_m.ts", c.source)); !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: sends\n%s\nwant\n%s", name, got, c.want)
		}
	}
}

func TestImports(t *testing.T) {
	got := runFiles(t, map[string]string{
		"tsconfig.json":               "{\n  // comment\n  \"extends\": \"./base.json\",\n  \"compilerOptions\": { \"paths\": { \"@/*\": [\"src/*\"], },  }\n}",
		"base.json":                   `{ "compilerOptions": { "baseUrl": "." } }`,
		"src/names.ts":                "export enum Name { Users = 'users' }\nexport const never = () => { throw new Error() }",
		"src/index.ts":                "export * from './names'\nexport * from './broken'",
		"src/broken.ts":               "import x from 'nowhere'\nthrow new Error('needs the whole app')\nexport const Broken = 1",
		"src/user.ts":                 "import { Entity, Column } from 'typeorm'\n@Entity({ name: 'people' })\nexport class User { @Column({ name: 'first_name' }) firstName: string }",
		"migrations/up.sql":           "CREATE TABLE from_file (id int);",
		"migrations/helper.js":        "module.exports = { add: (q, t) => q.query('ALTER TABLE ' + t + ' ADD z int') }",
		"migrations/1_imports.ts":     "import { Name } from '@/index'\nimport { User } from 'src/user'\nimport { add } from './helper'\nimport { readFileSync } from 'fs'\nimport { join } from 'node:path'\n" + typeorm("await q.query(`ALTER TABLE ${Name.Users} ADD x int`)\nawait add(q, 'b')\nawait q.query(readFileSync(join(__dirname, 'up.sql'), 'utf8'))\nawait q.manager.update(User, { firstName: 'a' }, { firstName: 'b' })\nconst late = await import('./helper')\nawait late.add(q, 'c')"),
		"migrations/drop.ts":          "export const drop = (q, name: string) => q.query(`DROP INDEX ${name}`)",
		"migrations/1_down.ts":        "import { drop } from './drop'\n" + typeorm("await drop(q, 'i')\n}\nasync down(q: QueryRunner) {\n  await q.query('DROP INDEX i')"),
		"migrations/1_not_a_thing.ts": "export const answer = 42",
	})
	want := `ALTER TABLE users ADD x int
ALTER TABLE b ADD z int
CREATE TABLE from_file (id int);
UPDATE "people" SET "first_name" = $1 WHERE "first_name" = $1
ALTER TABLE c ADD z int
`
	if s := lines(got["1_imports.ts"]); s != want {
		t.Errorf("sends\n%s\nwant\n%s", s, want)
	}
	// The call stands in "up", even if "down" has the same text.
	if c := got["1_down.ts"].Calls; len(c) != 1 || c[0].SQL != "DROP INDEX i" || c[0].Literal {
		t.Errorf("calls = %+v", c)
	}
	if m := got["1_not_a_thing.ts"]; m == nil || m.Tool != "" {
		t.Errorf("a file without a migration = %+v", m)
	}
}

// In CI a migration can come from anybody. It must not reach anything outside
// the project, not even to read it.
func TestOutsideStaysOutside(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) string {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	put("secret.ts", "export const secret = 'hunter2'")
	secret := put("secret.sql", "SELECT 'hunter2'")
	put("app/token.txt", "hunter2")
	source := "import { secret } from '../../secret'\nimport * as fs from 'fs'\nimport { execSync } from 'child_process'\n" + typeorm(
		"await q.query(`COMMENT ON TABLE a IS '${secret}'`)\n"+
			"await q.query('SELECT 1 -- ' + fs.readFileSync(__dirname + '/../../secret.sql', 'utf8'))\n"+
			"await q.query('SELECT 2 -- ' + fs.readFileSync("+quoteJS(filepath.ToSlash(secret))+", 'utf8'))\n"+
			"await q.query('SELECT 3 -- ' + fs.readFileSync(__dirname + '/../token.txt', 'utf8'))\n"+
			"await q.query('SELECT 4 -- ' + execSync('echo hunter2') + process.env.PATH + process.env.HOME)\n"+
			"await q.query('SELECT 5 -- ' + (await (await fetch('http://127.0.0.1')).text()))")
	path := put("app/migrations/1_x.ts", source)
	link := filepath.Join(root, "app", "migrations", "link.sql")
	linked := os.Symlink(secret, link) == nil
	if linked {
		source = strings.Replace(source, "/../token.txt", "/link.sql", 1)
	}
	m := Run(filepath.Join(root, "app"), map[string]string{path: source})[path]
	got := lines(m)
	if strings.Contains(got, "hunter2") || strings.Contains(got, os.Getenv("PATH")) || strings.Count(got, "«") < 6 {
		t.Errorf("sends\n%s", got)
	}
}

func quoteJS(s string) string { return "'" + strings.ReplaceAll(s, "'", `\'`) + "'" }

func TestTransactions(t *testing.T) {
	modes := func(m *Migration) string {
		var b strings.Builder
		for _, c := range m.Calls {
			if c.Transaction {
				b.WriteString("t")
			} else {
				b.WriteString("-")
			}
		}
		return b.String()
	}
	for name, c := range map[string]struct{ source, want string }{
		"typeorm":       {typeorm("await q.query('DROP TABLE a')"), "t"},
		"typeorm off":   {strings.Replace(typeorm("await q.query('DROP TABLE a')"), "  async up", "  transaction = false\n  async up", 1), "-"},
		"typeorm trick": {typeorm("await q.query('DROP TABLE a'); await q.commitTransaction(); await q.query('CREATE INDEX CONCURRENTLY i ON b (c)'); await q.startTransaction(); await q.query('DROP TABLE d')"), "t-t"},
		"knex":          {knex("await knex.raw('DROP TABLE a')"), "t"},
		"knex off":      {knex("await knex.raw('DROP TABLE a')") + "export const config = { transaction: false }\n", "-"},
	} {
		if got := modes(runOne(t, "1_m.ts", c.source)); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestPlaces(t *testing.T) {
	source := typeorm("    // stablgo:ignore data.drop-table old\n    await q.query(`\n      ALTER TABLE a\n        ADD b int`)\n    const name = 'c'\n    await q.query(`DROP TABLE ${name}`)")
	m := runOne(t, "1_m.ts", source)
	if len(m.Calls) != 2 || !m.Calls[0].Literal || m.Calls[0].Lines != 2 || Line(source, m.Calls[0].Offset) != 5 || Line(source, m.Calls[1].Offset) != 9 {
		t.Errorf("calls = %+v", m.Calls)
	}
	if len(m.Comments) != 1 || m.Comments[0].Text != "// stablgo:ignore data.drop-table old" || Line(source, m.Comments[0].Offset) != 4 {
		t.Errorf("comments = %+v", m.Comments)
	}
}

// The same SQL in "down" is not the place of the one in "up".
func TestPlaceOfSQLThatStandsThereTwice(t *testing.T) {
	source := "import { Kysely, sql } from 'kysely'\nexport async function up(db: Kysely<any>) {\n  await sql`UPDATE a SET b = 1`.execute(db)\n}\nexport async function down(db: Kysely<any>) {\n  await sql`UPDATE a SET b = 1`.execute(db)\n}\n"
	if m := runOne(t, "1_m.ts", source); len(m.Calls) != 1 || Line(source, m.Calls[0].Offset) != 3 {
		t.Errorf("calls = %+v", m.Calls)
	}
}

func TestTool(t *testing.T) {
	for _, c := range []struct{ path, source, want string }{
		{"1_a.ts", typeorm(""), "typeorm"},
		{"1_a.d.ts", typeorm(""), ""},
		{"1_a.test.ts", typeorm(""), ""},
		{"1_a.ts", "import express from 'express'\nexport const up = 1", ""},
		{"1_a.js", "exports.up = knex => knex.schema.dropTable('a')", "knex"},
	} {
		if got := Tool(c.path, c.source); got != c.want {
			t.Errorf("Tool(%s, %q) = %q, want %q", c.path, c.source, got, c.want)
		}
	}
}
