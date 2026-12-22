// MikroORM and node-pg-migrate.
class Migration {
  constructor () { this.queries = []; this.ctx = unknown('transaction'); this.driver = unknown('driver'); this.config = unknown('config') }
  addSql (q) { this.queries.push({ sql: isObject(q) || typeof q === 'function' && !isUnknown(q) ? q.sql ?? q.toSQL?.()?.sql ?? q.toQuery?.() ?? String(q) : String(q), at: host.here() }) }
  async execute (sql) { emit(sql); return unknown('row') }
  getKnex () { return currentRunner ?? (currentRunner = knexClient()) }
  getEntityManager () { return unknown('em') }
  getDb () { return unknown('db') }
  reset () { this.queries = [] }
  getQueries () { return this.queries }
  setTransactionContext () {}
  isTransactional () { return true }
  down () {}
}
modules['@mikro-orm/migrations'] = { __esModule: true, Migration }

class PgLiteral { constructor (sql) { this.sql = sql; this.value = sql } toString () { return this.sql } }
function pgMigrate () {
  const nameOf = n => isObject(n) ? (n.schema ? ident(n.schema) + '.' : '') + ident(n.name) : isUnknown(n) ? ident(n) : ident(n)
  const short = n => String(isObject(n) ? n.name : n)
  const schemaOf = n => isObject(n) && n.schema ? ident(n.schema) + '.' : ''
  const value = v => v instanceof PgLiteral ? v.sql : v === null ? 'NULL' : Array.isArray(v) ? `ARRAY[${v.map(value).join(',')}]` : literal(v)
  const adapters = { int: 'integer', string: 'text', float: 'real', double: 'double precision', datetime: 'timestamp', bool: 'boolean' }
  const shorthands = { id: { type: 'serial', primaryKey: true } }
  const drop = kind => (name, o = {}) => emit(`DROP ${kind} ${o.ifExists ? 'IF EXISTS ' : ''}${nameOf(name)}${o.cascade ? ' CASCADE' : ''}`)
  const settings = c => {
    if (typeof c === 'string') c = { type: c }
    if (typeof c.type === 'string' && shorthands[c.type]) c = { ...settings(shorthands[c.type]), ...c, type: settings(shorthands[c.type]).type }
    return { ...c, type: adapters[c.type] ?? String(c.type) }
  }
  const reference = c => {
    const target = typeof c.references === 'string' && /^".*"|\(/.test(c.references) ? c.references : nameOf(c.references)
    return `REFERENCES ${target}${c.match ? ` MATCH ${c.match}` : ''}${c.onDelete ? ` ON DELETE ${c.onDelete}` : ''}${c.onUpdate ? ` ON UPDATE ${c.onUpdate}` : ''}`
  }
  function columnSQL (name, raw) {
    const c = settings(raw)
    let sql = `${ident(name)} ${c.type}`
    if (c.collation) sql += ` COLLATE ${c.collation}`
    if (c.default !== undefined) sql += ` DEFAULT ${value(c.default)}`
    if (c.primaryKey) sql += ' PRIMARY KEY'
    if (c.unique) sql += ' UNIQUE'
    if (c.notNull) sql += ' NOT NULL'
    if (c.check) sql += ` CHECK (${c.check})`
    if (c.references) sql += (c.referencesConstraintName ? ` CONSTRAINT ${ident(c.referencesConstraintName)}` : '') + ' ' + reference(c)
    if (c.deferrable) sql += ` DEFERRABLE INITIALLY ${c.deferred ? 'DEFERRED' : 'IMMEDIATE'}`
    if (c.expressionGenerated) sql += ` GENERATED ALWAYS AS (${c.expressionGenerated}) STORED`
    const identity = c.sequenceGenerated ?? c.identity
    if (identity) sql += ` GENERATED ${identity.precedence ?? 'ALWAYS'} AS IDENTITY`
    return sql
  }
  function constraintSQL (table, name, o) {
    if (typeof o === 'string') return [`${name ? `CONSTRAINT ${ident(name)} ` : ''}${o}`]
    const out = []
    const add = (suffix, sql) => out.push(`CONSTRAINT ${ident(name ?? `${short(table)}_${suffix}`)} ${sql}`)
    if (o.unique) for (const u of Array.isArray(o.unique?.[0]) ? o.unique : [o.unique]) add(`uniq_${list(u).join('_')}`, `UNIQUE (${idents(u)})`)
    if (o.primaryKey) add('pkey', `PRIMARY KEY (${idents(o.primaryKey)})`)
    for (const k of list(o.foreignKeys)) add(`fk_${list(k.columns).join('_')}`, `FOREIGN KEY (${idents(k.columns)}) ${reference(k)}`)
    for (const c of list(o.check)) add('chck', `CHECK (${c})`)
    if (o.exclude) add('excl', `EXCLUDE ${o.exclude}`)
    if (o.deferrable && out.length) out[out.length - 1] += ` DEFERRABLE INITIALLY ${o.deferred ? 'DEFERRED' : 'IMMEDIATE'}`
    return out
  }
  const alter = (table, parts, o) => emit(`ALTER TABLE ${o?.ifExists ? 'IF EXISTS ' : ''}${nameOf(table)} ${list(parts).join(', ')}`)
  const body = (o, definition) => `RETURNS ${o.returns ?? 'void'} AS $pg1$${definition}$pg1$ LANGUAGE ${o.language ?? 'plpgsql'}`
  const parameters = ps => list(ps).map(p => typeof p === 'string' ? p : `${p.mode ? p.mode + ' ' : ''}${p.name ? ident(p.name) + ' ' : ''}${p.type}${p.default !== undefined ? ` DEFAULT ${value(p.default)}` : ''}`).join(', ')
  const indexName = (table, columns, o) => o?.name ?? `${short(table)}_${list(columns).map(c => String(isObject(c) ? c.name : c).replace(/\W+/g, '_')).join('_')}${o?.unique ? '_unique' : ''}_index`

  const p = {
    [isRunner]: true,
    sql: (sql, args) => emit(args ? String(sql).replace(/\{(\w+)\}/g, (all, k) => k in args ? value(args[k]) : all) : sql),
    func: s => new PgLiteral(s),
    noTransaction: () => { state.transaction = state.wrapped = state.open = false },
    createTable (table, columns, o = {}) {
      const parts = Object.entries({ ...columns }).map(([n, c]) => columnSQL(n, c))
      const keys = Object.entries({ ...columns }).filter(([, c]) => settings(c).primaryKey)
      const several = keys.length > 1
      emit(`CREATE ${o.temporary ? 'TEMPORARY ' : ''}TABLE ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${nameOf(table)} (${[...(several ? parts.map(s => s.replace(' PRIMARY KEY', '')) : parts), ...(several ? [`CONSTRAINT ${ident(short(table) + '_pkey')} PRIMARY KEY (${idents(keys.map(k => k[0]))})`] : []), ...(o.constraints ? constraintSQL(table, null, o.constraints) : [])].join(', ')})${o.inherits ? ` INHERITS (${nameOf(o.inherits)})` : ''}`)
      if (o.comment) emit(`COMMENT ON TABLE ${nameOf(table)} IS ${text(o.comment)}`)
    },
    dropTable: drop('TABLE'),
    renameTable: (table, to) => alter(table, `RENAME TO ${nameOf(to)}`),
    addColumns: (table, columns, o = {}) => alter(table, Object.entries(columns).map(([n, c]) => `ADD ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${columnSQL(n, c)}`)),
    dropColumns: (table, columns, o = {}) => alter(table, (isObject(columns) && !Array.isArray(columns) ? Object.keys(columns) : list(columns)).map(c => `DROP ${o.ifExists ? 'IF EXISTS ' : ''}${ident(c)}${o.cascade ? ' CASCADE' : ''}`)),
    renameColumn: (table, from, to) => alter(table, `RENAME ${ident(from)} TO ${ident(to)}`),
    alterColumn (table, name, o) {
      const c = `ALTER ${ident(name)}`; const parts = []
      if (o.default === null) parts.push(`${c} DROP DEFAULT`)
      else if (o.default !== undefined) parts.push(`${c} SET DEFAULT ${value(o.default)}`)
      if (o.type) parts.push(`${c} SET DATA TYPE ${settings({ type: o.type }).type}${o.collation ? ` COLLATE ${o.collation}` : ''}${o.using ? ` USING ${o.using}` : ''}`)
      if (o.notNull) parts.push(`${c} SET NOT NULL`)
      else if (o.notNull === false || o.allowNull) parts.push(`${c} DROP NOT NULL`)
      if (parts.length) alter(table, parts)
    },
    addConstraint: (table, name, o) => alter(table, constraintSQL(table, name, o).map(s => `ADD ${s}`)),
    dropConstraint: (table, name, o = {}) => alter(table, `DROP CONSTRAINT ${o.ifExists ? 'IF EXISTS ' : ''}${ident(name)}${o.cascade ? ' CASCADE' : ''}`),
    renameConstraint: (table, from, to) => alter(table, `RENAME CONSTRAINT ${ident(from)} TO ${ident(to)}`),
    createIndex: (table, columns, o = {}) => emit(`CREATE ${o.unique ? 'UNIQUE ' : ''}INDEX ${o.concurrently ? 'CONCURRENTLY ' : ''}${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${ident(indexName(table, columns, o))} ON ${nameOf(table)}${o.method ? ` USING ${o.method}` : ''} (${list(columns).map(c => isObject(c) ? `${/^\w+$/.test(c.name) ? ident(c.name) : c.name}${c.opclass ? ` ${isObject(c.opclass) ? nameOf(c.opclass) : c.opclass}` : ''}${c.sort ? ` ${c.sort}` : ''}` : /^\w+$/.test(c) ? ident(c) : c).join(', ')})${o.include ? ` INCLUDE (${idents(o.include)})` : ''}${o.where ? ` WHERE ${o.where}` : ''}`),
    dropIndex: (table, columns, o = {}) => emit(`DROP INDEX ${o.concurrently ? 'CONCURRENTLY ' : ''}${o.ifExists ? 'IF EXISTS ' : ''}${schemaOf(table)}${ident(indexName(table, columns, o))}${o.cascade ? ' CASCADE' : ''}`),
    createType: (name, o) => emit(`CREATE TYPE ${nameOf(name)} AS ${Array.isArray(o) ? `ENUM (${o.map(text).join(', ')})` : isUnknown(o) ? `ENUM (${text(o)})` : `(${Object.entries(o).map(([n, c]) => `${ident(n)} ${settings(c).type}`).join(', ')})`}`),
    dropType: drop('TYPE'), renameType: (n, to) => emit(`ALTER TYPE ${nameOf(n)} RENAME TO ${nameOf(to)}`),
    addTypeValue: (name, v, o = {}) => emit(`ALTER TYPE ${nameOf(name)} ADD VALUE ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${value(v)}${o.before ? ` BEFORE ${value(o.before)}` : o.after ? ` AFTER ${value(o.after)}` : ''}`),
    renameTypeValue: (name, from, to) => emit(`ALTER TYPE ${nameOf(name)} RENAME VALUE ${value(from)} TO ${value(to)}`),
    createExtension: (names, o = {}) => { for (const n of list(names)) emit(`CREATE EXTENSION ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${ident(n)}${o.schema ? ` SCHEMA ${ident(o.schema)}` : ''}`) },
    dropExtension: (names, o = {}) => { for (const n of list(names)) emit(`DROP EXTENSION ${o.ifExists ? 'IF EXISTS ' : ''}${ident(n)}${o.cascade ? ' CASCADE' : ''}`) },
    createSchema: (name, o = {}) => emit(`CREATE SCHEMA ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${ident(name)}`), dropSchema: drop('SCHEMA'),
    createFunction: (name, ps, o, definition) => emit(`CREATE ${o.replace ? 'OR REPLACE ' : ''}FUNCTION ${nameOf(name)}(${parameters(ps)}) ${body(o, definition)}`),
    dropFunction: (name, ps, o = {}) => emit(`DROP FUNCTION ${o.ifExists ? 'IF EXISTS ' : ''}${nameOf(name)}(${parameters(ps)})${o.cascade ? ' CASCADE' : ''}`),
    createTrigger (table, name, o, definition) {
      if (definition) p.createFunction(o.function ?? name, [], { ...o, returns: 'trigger' }, definition)
      emit(`CREATE ${o.constraint ? 'CONSTRAINT ' : ''}TRIGGER ${ident(name)} ${o.when} ${list(o.operation).join(' OR ')} ON ${nameOf(table)} FOR EACH ${o.level ?? 'STATEMENT'}${o.condition ? ` WHEN (${o.condition})` : ''} EXECUTE PROCEDURE ${nameOf(o.function ?? name)}(${list(o.functionParams).map(value).join(', ')})`)
    },
    dropTrigger: (table, name, o = {}) => emit(`DROP TRIGGER ${o.ifExists ? 'IF EXISTS ' : ''}${ident(name)} ON ${nameOf(table)}${o.cascade ? ' CASCADE' : ''}`),
    createView: (name, o, definition) => emit(`CREATE ${o.replace ? 'OR REPLACE ' : ''}VIEW ${nameOf(name)} AS ${definition}`), dropView: drop('VIEW'),
    createMaterializedView: (name, o, definition) => emit(`CREATE MATERIALIZED VIEW ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${nameOf(name)} AS ${definition}`), dropMaterializedView: drop('MATERIALIZED VIEW'),
    refreshMaterializedView: (name, o = {}) => emit(`REFRESH MATERIALIZED VIEW ${o.concurrently ? 'CONCURRENTLY ' : ''}${nameOf(name)}`),
    createSequence: (name, o = {}) => emit(`CREATE SEQUENCE ${o.ifNotExists ? 'IF NOT EXISTS ' : ''}${nameOf(name)}`), dropSequence: drop('SEQUENCE'),
    createDomain: (name, type, o = {}) => emit(`CREATE DOMAIN ${nameOf(name)} AS ${settings({ type }).type}${o.notNull ? ' NOT NULL' : ''}${o.check ? ` CHECK (${o.check})` : ''}`), dropDomain: drop('DOMAIN'),
    db: { query: async q => { emit(isObject(q) ? q.text : q); return { rows: unknown('row'), rowCount: 1 } }, select: async q => { emit(isObject(q) ? q.text : q); return unknown('row') } }
  }
  Object.assign(p, { addColumn: p.addColumns, dropColumn: p.dropColumns, createConstraint: p.addConstraint, addIndex: p.createIndex, addType: p.createType, addExtension: p.createExtension })
  return strict('pgm', p)
}
modules['node-pg-migrate'] = { __esModule: true, PgLiteral, default: unknown('migrate'), MigrationBuilder: unknown('MigrationBuilder') }
