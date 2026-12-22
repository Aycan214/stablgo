"""Asks PostgreSQL which migrations are dangerous: truth.py FOLDER OUT.json RUNNER

Runs the migrations of a project one after the other on an empty database. For
each statement the server says which locks it took, which tables it read from
start to end, which it wrote anew and which indexes it built. No checker is asked.

A file is DANGEROUS when, for a table that existed before the file,
  blocks   a statement holds a lock that stops writes while it reads or rewrites
           the whole table or builds an index on it: the bigger the table, the
           longer everybody waits
  breaks   a table, view, column or enum value that existed has a new name afterwards,
           or a new column is required and has no default: the running application fails
  all rows UPDATE or DELETE without WHERE
It is SAFE when all of its statements ran and none of this happened. It is left
out (UNCLEAR) when a statement failed here, or when the answer depends on the data
or on whom you ask: UPDATE and DELETE with WHERE, DO blocks, which often look first
whether there is anything to do, whatever is dropped, and json columns, which break
only queries that compare them (strong_migrations warns of that).

The statements run one by one here. RUNNER says how the project's tool sends them:
  single    one by one (Prisma since 7.4, goose, the Supabase CLI)
  drizzle   one by one inside a transaction
  together  the whole file at once (Prisma up to 7.3, golang-migrate, Morph)
  whole     the whole file at once, in a transaction unless the file says no (sqlx, Diesel)
If PostgreSQL would refuse the file that way (CONCURRENTLY next to another
statement, or a new enum value that is used at once), it is left out as well:
somebody has to run it by hand.
"""
import json, os, re, sys
import pglast, psycopg
from pglast import ast, enums

STRONG = {'ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock'}
USER = "n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\\_%'"

def order(root):
    out = []
    for folder, _, files in os.walk(root):
        for f in files:
            if f.endswith('.sql') and not f.endswith('.down.sql') and f != 'down.sql':
                p = os.path.join(folder, f); out.append(os.path.relpath(p, root).replace('\\', '/'))
    def key(p):  # 9_x before 10_x, as the tools do; timestamps are numbers as well
        return [(0, int(m.group(1)), part) if (m := re.match(r'[VvUR]?(\d+)', part)) else (1, 0, part) for part in re.sub(r'(?<=\d)-(?=\d)', '', p).split('/')]  # Diesel: 2024-01-31-120000_x
    return sorted(out, key=key)

def up(text):
    """Only the forward half of goose, dbmate and sql-migrate files."""
    m = re.search(r'(?im)^--\s*(\+goose|migrate:|\+migrate)\s*down\b', text)
    return text[:m.start()] if m else text

class Server:
    def __init__(self):
        self.c = psycopg.connect(os.environ['TRUTH_DB'], autocommit=True)
        for role in ('anon', 'authenticated', 'service_role'): self.c.execute(f'CREATE ROLE {role}')  # Supabase has them
        self.c.execute('CREATE SCHEMA extensions'); self.c.execute('CREATE PUBLICATION supabase_realtime')
        self.c.execute("SET lock_timeout = '10s'"); self.c.execute("SET statement_timeout = '60s'")
    def rows(self, sql, *a): return self.c.execute(sql, a or None).fetchall()
    def tables(self):
        return {r[0]: r[1:] for r in self.rows(f"SELECT c.oid, n.nspname || '.' || c.relname, c.relfilenode, c.relkind::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r', 'p', 'm', 'v') AND {USER}")}
    def columns(self):
        return {r[:2]: r[2:] for r in self.rows(f"""SELECT c.oid, a.attnum, n.nspname || '.' || c.relname, a.attname, a.attnotnull AND NOT a.atthasdef AND a.attidentity = '' FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace
            WHERE a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r', 'p', 'm', 'v') AND {USER}""")}
    def indexes(self): return {r[0]: r[1] for r in self.rows('SELECT c.relfilenode, i.indrelid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid')}
    def values(self): return dict(self.rows('SELECT oid, enumlabel FROM pg_enum'))
    def keys(self): return {r[0]: r[1:] for r in self.rows("SELECT oid, conrelid, confrelid FROM pg_constraint WHERE contype = 'f'")}
    def scans(self): return dict(self.rows('SELECT relid, seq_scan FROM pg_stat_xact_all_tables'))

def alone(s):
    """Statements that PostgreSQL refuses inside a transaction."""
    return getattr(s, 'concurrent', False) or isinstance(s, (ast.VacuumStmt, ast.CreatedbStmt, ast.DropdbStmt, ast.AlterSystemStmt)) or isinstance(s, ast.ReindexStmt) and any(p.defname == 'concurrently' for p in s.params or ())

def refused(runner, stmts, texts):
    """Whether PostgreSQL refuses the file the way the tool sends it."""
    inside, new = runner == 'drizzle' or runner != 'single' and len(stmts) > 1, []
    for st, sql in zip(stmts, texts):
        s = st.stmt
        if runner == 'drizzle' and isinstance(s, ast.TransactionStmt): inside = s.kind.name in ('TRANS_STMT_BEGIN', 'TRANS_STMT_START')
        if inside and (alone(s) or any(f"'{v}'" in sql for v in new)): return True
        if isinstance(s, ast.AlterEnumStmt) and s.newVal and not s.oldVal: new.append(s.newVal)
    return False

def name(rv): return (rv.schemaname + '.' if rv.schemaname else '') + rv.relname

def measure(db, path, text, runner):
    r = {'file': path, 'reasons': [], 'unclear': [], 'failed': []}
    text = up(text)
    try: stmts, texts = pglast.parse_sql(text), pglast.split(text)
    except Exception as e: r['failed'].append('does not parse: ' + str(e)[:150]); return r
    if refused(runner, stmts, texts): r['unclear'].append(f'refused when it is sent as "{runner}"')
    before, columns, values = db.tables(), db.columns(), db.values()
    names = {v[0] for v in before.values()}
    known = lambda rv: any(n == rv.relname or n.endswith('.' + rv.relname) for n in names) if not rv.schemaname else name(rv) in names
    for st, sql in zip(stmts, texts, strict=True):
        s = st.stmt; kind = type(s).__name__
        if isinstance(s, ast.TransactionStmt) or isinstance(s, ast.VariableSetStmt) and s.is_local: continue
        if isinstance(s, (ast.UpdateStmt, ast.DeleteStmt)) and known(s.relation):
            if s.whereClause is None: r['reasons'].append(f'all rows: {kind[:6].upper()} of {name(s.relation)} without WHERE')
            else: r['unclear'].append(f'{kind[:6].upper()} with WHERE')
        if isinstance(s, ast.DropStmt) and not s.concurrent and s.removeType in (enums.ObjectType.OBJECT_INDEX, enums.ObjectType.OBJECT_FUNCTION, enums.ObjectType.OBJECT_PROCEDURE, enums.ObjectType.OBJECT_TYPE): r['unclear'].append('DROP ' + s.removeType.name[7:])
        if isinstance(s, ast.VacuumStmt) and any(o.defname == 'full' for o in s.options or ()): r['reasons'].append('blocks: VACUUM FULL')
        if isinstance(s, ast.DoStmt): r['unclear'].append('DO block')
        for c in getattr(s, 'cmds', None) or () if isinstance(s, ast.AlterTableStmt) and known(s.relation) else ():
            T = enums.AlterTableType
            if c.subtype == T.AT_AddColumn and c.def_.typeName.names[-1].sval == 'json': r['unclear'].append('ADD COLUMN json')
            if c.subtype in (T.AT_DropConstraint, T.AT_DropNotNull) or c.subtype == T.AT_ColumnDefault and c.def_ is None: r['unclear'].append(c.subtype.name)
        try:
            if alone(s) or isinstance(s, ast.VariableSetStmt): db.c.execute(sql); continue
            files, idx, fks = {o: v[1] for o, v in db.tables().items()}, db.indexes(), db.keys()
            with db.c.transaction():
                first = db.scans()
                db.c.execute(sql)
                last = db.scans()
                locks = {}
                for rel, mode in db.rows("SELECT relation, mode FROM pg_locks WHERE pid = pg_backend_pid() AND locktype = 'relation' AND granted"): locks.setdefault(rel, set()).add(mode)
                now, built = db.tables(), {t for i, t in db.indexes().items() if i not in idx}
                # a foreign key of a new, still empty table: the other table is asked for nothing
                new = [k for o, k in db.keys().items() if o not in fks]
                spared = {k[1] for k in new if k[0] not in before} - {k[0] for k in new if k[0] in before}
        except psycopg.Error as e:
            r['failed'].append(f'{kind}: {str(e).splitlines()[0][:150]}'); continue
        for oid, (table, _, relkind) in before.items():
            held = locks.get(oid, set()) & STRONG
            if not held or oid not in now or relkind == 'v': continue
            why = []
            if now[oid][1] != files.get(oid) and relkind in 'rm': why.append('writes it anew')
            if last.get(oid, 0) > first.get(oid, 0) and oid not in spared: why.append('reads all of it')
            if oid in built: why.append('builds an index')
            if why: r['reasons'].append(f'blocks: {kind} holds {"/".join(sorted(held))} on {table} and {" and ".join(why)}')
    now, after = db.tables(), db.columns()
    names = {v[0] for v in now.values()}
    # a view with the old name in its place keeps the application running
    renamed = [f'{v[0]} to {now[o][0]}' for o, v in before.items() if o in now and now[o][0] != v[0] and v[0] not in names]
    renamed += [f'{t}.{c} to {after[k][1]}' for k, (t, c, _) in columns.items() if k in after and after[k][1] != c]
    renamed += [f'{v} to {w}' for o, w in db.values().items() if (v := values.get(o, w)) != w]
    if renamed: r['reasons'].append('breaks: renames ' + ', '.join(renamed[:6]))
    need = [f'{t}.{c}' for k, (t, c, required) in after.items() if required and k not in columns and k[0] in before]
    if need: r['reasons'].append('breaks: required ' + ', '.join(need[:6]))
    gone = [v[0] for o, v in before.items() if o not in now and (v[2] in 'rp' or v[0] not in names)]
    gone += [f'{t}.{c}' for k, (t, c, _) in columns.items() if k not in after and k[0] in now]
    if gone: r['unclear'].append('drops ' + ', '.join(gone[:6]))
    try: db.c.execute('RESET ALL'); db.c.execute("SET lock_timeout = '10s'"); db.c.execute("SET statement_timeout = '60s'")
    except psycopg.Error: pass
    return r

if __name__ == '__main__':
    root, out, runner = sys.argv[1:4]
    db, res = Server(), []
    for p in order(root):
        r = measure(db, p, open(os.path.join(root, p), encoding='utf-8-sig', errors='replace').read(), runner)
        r['label'] = 'dangerous' if r['reasons'] else 'unclear' if r['unclear'] or r['failed'] else 'safe'
        res.append(r)
    json.dump(res, open(out, 'w', encoding='utf-8'), indent=1, ensure_ascii=False)
    n = {k: sum(r['label'] == k for r in res) for k in ('dangerous', 'safe', 'unclear')}
    print(os.path.basename(root), len(res), 'files:', n, 'with a failed statement:', sum(bool(r['failed']) for r in res))
