// Sequelize's QueryInterface for PostgreSQL.
class SequelizeSQL { constructor (sql) { this.sql = sql; this.val = sql } }
function sequelizeType (key, render) {
  const make = (...args) => Object.assign(Object.create(make), { args, sequelizeType: key })
  Object.assign(make, { args: [], sequelizeType: key, render })
  for (const flag of ['BINARY', 'UNSIGNED', 'ZEROFILL']) Object.defineProperty(make, flag, { get () { return flag === 'BINARY' ? Object.assign(Object.create(make), { binary: true }) : this } })
  return make
}
const sequelizeTypes = {}
{
  const size = (args, otherwise) => isObject(args[0]) ? args[0].length ?? otherwise : args[0] ?? otherwise
  const plain = { INTEGER: 'INTEGER', BIGINT: 'BIGINT', SMALLINT: 'SMALLINT', TINYINT: 'SMALLINT', MEDIUMINT: 'INTEGER', BOOLEAN: 'BOOLEAN', TIME: 'TIME', DATEONLY: 'DATE', HSTORE: 'HSTORE', JSON: 'JSON', JSONB: 'JSONB', BLOB: 'BYTEA', UUID: 'UUID', INET: 'INET', CIDR: 'CIDR', MACADDR: 'MACADDR', CITEXT: 'CITEXT', TSVECTOR: 'TSVECTOR', TEXT: 'TEXT', REAL: 'REAL', DOUBLE: 'DOUBLE PRECISION', FLOAT: 'FLOAT', GEOGRAPHY: 'GEOGRAPHY' }
  for (const [key, sql] of Object.entries(plain)) sequelizeTypes[key] = sequelizeType(key, () => sql)
  sequelizeTypes.STRING = sequelizeType('STRING', t => t.binary ? 'BYTEA' : `VARCHAR(${size(t.args, 255)})`)
  sequelizeTypes.CHAR = sequelizeType('CHAR', t => `CHAR(${size(t.args, 255)})`)
  sequelizeTypes.DATE = sequelizeType('DATE', t => `TIMESTAMP${size(t.args) !== undefined ? `(${size(t.args)})` : ''} WITH TIME ZONE`)
  sequelizeTypes.DECIMAL = sequelizeType('DECIMAL', t => { const [p, s] = isObject(t.args[0]) ? [t.args[0].precision, t.args[0].scale] : t.args; return p === undefined ? 'DECIMAL' : `DECIMAL(${[p, s].filter(x => x !== undefined).join(',')})` })
  sequelizeTypes.NUMERIC = sequelizeTypes.DECIMAL
  sequelizeTypes.ARRAY = sequelizeType('ARRAY', (t, name) => typeSQL(isObject(t.args[0]) && t.args[0].type ? t.args[0].type : t.args[0], name) + '[]')
  sequelizeTypes.ENUM = sequelizeType('ENUM', (t, name) => name)
  sequelizeTypes.RANGE = sequelizeType('RANGE', t => ({ INTEGER: 'int4range', BIGINT: 'int8range', DECIMAL: 'numrange', DATEONLY: 'daterange', DATE: 'tstzrange' })[t.args[0]?.sequelizeType ?? 'INTEGER'])
  sequelizeTypes.GEOMETRY = sequelizeType('GEOMETRY', t => t.args[0] ? `GEOMETRY(${t.args.join(',')})` : 'GEOMETRY')
  Object.assign(sequelizeTypes, { NOW: new SequelizeSQL('now()'), UUIDV4: new SequelizeSQL(''), UUIDV1: new SequelizeSQL('') })
}
const isSequelizeType = v => typeof v === 'function' && !isUnknown(v) && v.sequelizeType !== undefined || isObject(v) && v.sequelizeType !== undefined
const typeSQL = (type, enumName) => isSequelizeType(type) ? type.render(type, enumName) : String(type)
const sequelizeStatics = {
  literal: sql => new SequelizeSQL(String(sql)), fn: (name, ...args) => new SequelizeSQL(`${name}(${args.map(sequelizeValue).join(', ')})`), col: name => new SequelizeSQL(dotted(name)),
  cast: (value, type) => new SequelizeSQL(`CAST(${sequelizeValue(value)} AS ${type})`), json: () => new SequelizeSQL('$1'), where: () => new SequelizeSQL('$1')
}
const sequelizeValue = v => v instanceof SequelizeSQL ? v.sql : isUnknown(v) ? text(v) : Array.isArray(v) ? `ARRAY[${v.map(sequelizeValue).join(', ')}]` : literal(v)
const Sequelize = new Proxy(Object.assign(function () {}, { ...sequelizeTypes, ...sequelizeStatics, DataTypes: sequelizeTypes, Op: new Proxy({}, { get: (_, k) => 'Op.' + String(k) }) }), {
  get: (target, key) => key in target || typeof key === 'symbol' ? target[key] : unknown(key)
})

function sequelizeInterface () {
  const nameOf = t => isObject(t) ? (t.schema ? ident(t.schema) + '.' : '') + ident(t.tableName ?? t.name ?? '«table»') : dotted(t)
  const short = t => String(isObject(t) ? t.tableName : t).split('.').pop()
  const schemaOf = t => isObject(t) && t.schema ? ident(t.schema) + '.' : ''
  const normal = a => isSequelizeType(a) || typeof a === 'string' || isUnknown(a) ? { type: a } : a ?? {}
  const baseOf = type => type?.sequelizeType === 'ARRAY' ? baseOf(type.args[0]?.type ?? type.args[0]) : type
  const enumOf = (table, name) => `${schemaOf(table) || '"public".'}${ident(`enum_${short(table)}_${name}`)}`
  function createEnum (table, name, a) {
    const base = baseOf(a.type)
    if (base?.sequelizeType !== 'ENUM') return
    const values = a.values ?? (Array.isArray(base.args[0]) ? base.args[0] : base.args[0]?.values ?? base.args)
    emit(`CREATE TYPE ${enumOf(table, name)} AS ENUM(${isUnknown(values) ? text(values) : list(values).map(text).join(', ')})`)
  }
  function references (a) {
    if (!a.references) return ''
    const r = typeof a.references === 'string' ? { model: a.references } : a.references
    let sql = ` REFERENCES ${nameOf(r.model ?? r.table ?? r.tableName)} (${ident(r.key ?? r.field ?? 'id')})`
    if (a.onDelete) sql += ` ON DELETE ${String(a.onDelete).toUpperCase()}`
    if (a.onUpdate) sql += ` ON UPDATE ${String(a.onUpdate).toUpperCase()}`
    if (r.deferrable) sql += ' DEFERRABLE INITIALLY DEFERRED'
    return sql
  }
  const hasDefault = a => a.defaultValue !== undefined && a.defaultValue !== null && a.defaultValue !== sequelizeTypes.UUIDV4 && a.defaultValue !== sequelizeTypes.UUIDV1 && a.defaultValue?.sequelizeType === undefined
  function columnSQL (table, name, a, primary) {
    let type = typeSQL(a.type, enumOf(table, name))
    let tail = ''
    if (a.allowNull === false) tail += ' NOT NULL'
    if (a.autoIncrementIdentity) tail += ' GENERATED BY DEFAULT AS IDENTITY'
    else if (a.autoIncrement) type = type === 'BIGINT' ? 'BIGSERIAL' : type === 'SMALLINT' ? 'SMALLSERIAL' : 'SERIAL'
    if (a.defaultValue === null) tail += ' DEFAULT NULL'
    else if (hasDefault(a)) tail += ` DEFAULT ${Array.isArray(a.defaultValue) ? text(`{${a.defaultValue.join(',')}}`) : sequelizeValue(a.defaultValue)}`
    if (a.unique === true) tail += ' UNIQUE'
    if (a.primaryKey && primary) tail += ' PRIMARY KEY'
    return `${ident(name)} ${type}${tail}${references(a)}`
  }
  const where = conditions => {
    if (conditions === undefined || conditions === null) return ''
    if (conditions instanceof SequelizeSQL) return ` WHERE ${conditions.sql}`
    if (isUnknown(conditions) || !isObject(conditions)) return ' WHERE $1'
    const keys = Object.keys(conditions)
    return keys.length ? ' WHERE ' + keys.map((k, i) => /^Op\./.test(k) ? '$1' : `${ident(k)} ${isObject(conditions[k]) || Array.isArray(conditions[k]) ? `= ANY ($${i + 1})` : conditions[k] === null ? 'IS NULL' : `= ${sequelizeValue(conditions[k])}`}`).join(' AND ') : ''
  }
  const alter = (table, sql) => emit(`ALTER TABLE ${nameOf(table)} ${sql}`)
  const fieldsOf = fields => list(fields).map(f => f instanceof SequelizeSQL ? f.sql : isObject(f) ? `${ident(f.name ?? f.attribute)}${f.operator ? ' ' + f.operator : ''}${f.order ? ' ' + f.order : ''}` : ident(f)).join(', ')
  const plainFields = fields => list(fields).map(f => f instanceof SequelizeSQL ? 'expr' : isObject(f) ? f.name ?? f.attribute : f)
  const snake = s => String(s).replace(/([a-z0-9])([A-Z])/g, '$1_$2').replace(/[.\s-]+/g, '_').toLowerCase()
  const indexName = (table, fields, options) => options?.name ?? options?.indexName ?? snake(`${short(table)}_${plainFields(fields).join('_')}${options?.unique ? '_unique' : ''}`)
  const bindSQL = (sql, options) => {
    if (options?.replacements && !isUnknown(options.replacements)) {
      const r = options.replacements
      if (Array.isArray(r)) { let i = 0; return sql.replace(/\?/g, () => sequelizeValue(r[i++])) }
      return sql.replace(/(::?)?:(\w+)/g, (all, cast, name) => !cast && name in r ? (Array.isArray(r[name]) ? r[name].map(sequelizeValue).join(', ') : sequelizeValue(r[name])) : all)
    }
    return sql
  }

  const sequelize = strict('sequelize', {
    query: async (q, options) => { emit(bindSQL(String(isObject(q) ? q.query : q), options)); return [unknown('row'), unknown('metadata')] },
    transaction: async (a, b) => {
      const run = typeof a === 'function' ? a : b
      if (run) return inTransaction(() => run(transaction()))
      emit('BEGIN')
      return transaction()
    },
    literal: sequelizeStatics.literal, fn: sequelizeStatics.fn, col: sequelizeStatics.col, cast: sequelizeStatics.cast,
    escape: sequelizeValue, getDialect: () => 'postgres', dialect: { name: 'postgres' }, options: { dialect: 'postgres', schema: 'public' }, config: unknown('config'),
    Sequelize, constructor: Sequelize, QueryTypes: Sequelize.QueryTypes, models: unknown('models'), model: unknown('model'), define: () => unknown('model'), authenticate: async () => {}, close: async () => {}
  })
  const transaction = () => { let open = true; const end = sql => async () => { if (open && sql) emit(sql); open = false }; return { commit: end('COMMIT'), rollback: end(''), afterCommit () {}, LOCK: {}, [isRunner]: false } }

  const q = {
    [isRunner]: true, sequelize,
    async createTable (table, columns, options) {
      const all = Object.entries(columns).map(([n, a]) => [n, normal(a)])
      for (const [n, a] of all) createEnum(table, n, a)
      const primary = all.filter(([, a]) => a.primaryKey)
      const parts = all.map(([n, a]) => columnSQL(table, n, a, false))
      for (const [n, u] of Object.entries(options?.uniqueKeys ?? {})) parts.push(`${isNaN(n) ? `CONSTRAINT ${ident(n)} ` : ''}UNIQUE (${idents(u.fields)})`)
      if (primary.length) parts.push(`PRIMARY KEY (${idents(primary.map(([n]) => n))})`)
      emit(`CREATE TABLE IF NOT EXISTS ${nameOf(options?.schema && typeof table === 'string' ? { tableName: table, schema: options.schema } : table)} (${parts.join(', ')})`)
    },
    dropTable: async (table, options) => emit(`DROP TABLE IF EXISTS ${nameOf(table)}${options?.cascade ? ' CASCADE' : ''}`),
    renameTable: async (from, to) => alter(from, `RENAME TO ${ident(short(to))}`),
    async addColumn (table, name, a, options) {
      a = normal(a)
      createEnum(table, name, a)
      alter(table, `ADD COLUMN ${options?.ifNotExists ? 'IF NOT EXISTS ' : ''}${columnSQL(table, name, a, true)}`)
    },
    removeColumn: async (table, name, options) => alter(table, `DROP COLUMN ${options?.ifExists ? 'IF EXISTS ' : ''}${ident(name)}`),
    renameColumn: async (table, from, to) => alter(table, `RENAME COLUMN ${ident(from)} TO ${ident(to)}`),
    async changeColumn (table, name, a) {
      a = normal(a)
      const c = `ALTER COLUMN ${ident(name)}`
      const type = typeSQL(a.type, enumOf(table, name))
      const parts = []
      if (a.allowNull === false) parts.push(`${c} SET NOT NULL`)
      else if (!a.references) parts.push(`${c} DROP NOT NULL`)
      if (a.type?.sequelizeType !== 'ENUM' && hasDefault(a)) parts.push(`${c} SET DEFAULT ${sequelizeValue(a.defaultValue)}`)
      else if (!a.references) parts.push(`${c} DROP DEFAULT`)
      if (a.type?.sequelizeType === 'ENUM') createEnum(table, name, a)
      if (a.unique === true) parts.push(`ADD UNIQUE (${ident(name)})`)
      if (a.references) parts.push(`ADD FOREIGN KEY (${ident(name)})${references(a)}`)
      else if (a.type !== undefined) parts.push(`${c} TYPE ${type}${a.type?.sequelizeType === 'ENUM' ? ` USING (${ident(name)}::${type})` : ''}`)
      if (a.type?.sequelizeType === 'ENUM' && hasDefault(a)) parts.push(`${c} SET DEFAULT ${sequelizeValue(a.defaultValue)}`)
      for (const p of parts) alter(table, p)
    },
    async addIndex (table, fields, options) {
      if (!Array.isArray(fields) && isObject(fields)) { options = fields; fields = options.fields }
      options = { ...options }
      const unique = options.unique || /unique/i.test(options.type ?? '')
      const using = options.using ?? options.method
      emit(`CREATE ${unique ? 'UNIQUE ' : ''}INDEX ${options.concurrently ? 'CONCURRENTLY ' : ''}${ident(indexName(table, fields, { ...options, unique }))} ON ${nameOf(table)}${using ? ` USING ${using}` : ''} (${fieldsOf(fields)})${where(options.where)}`)
    },
    removeIndex: async (table, what, options) => emit(`DROP INDEX ${options?.concurrently ? 'CONCURRENTLY ' : ''}IF EXISTS ${schemaOf(table)}${ident(typeof what === 'string' || isUnknown(what) ? what : indexName(table, what, options))}`),
    async addConstraint (table, a, b) {
      const o = Array.isArray(a) ? { fields: a, ...b } : { ...(b ?? a) }
      const type = String(o.type).toLowerCase()
      const kind = { unique: 'uk', check: 'ck', 'primary key': 'pk', 'foreign key': 'fk' }[type]
      const target = o.references?.table ?? o.references?.model
      const name = o.name ?? snake(`${short(table)}_${plainFields(o.fields).join('_')}${type === 'foreign key' ? '_' + short(target) : ''}_${kind}`)
      const body = {
        unique: () => `UNIQUE (${fieldsOf(o.fields)})`, 'primary key': () => `PRIMARY KEY (${fieldsOf(o.fields)})`, check: () => `CHECK (${where(o.where).replace(/^ WHERE /, '') || '$1'})`,
        'foreign key': () => `FOREIGN KEY (${fieldsOf(o.fields)})${references({ references: { model: target, key: o.references?.field ?? list(o.references?.fields)[0] }, onDelete: o.onDelete, onUpdate: o.onUpdate })}`
      }[type]
      if (!body) return cannotTell(`addConstraint() of the type ${o.type}`)
      alter(table, `ADD CONSTRAINT ${ident(name)} ${body()}${o.deferrable ? ' DEFERRABLE INITIALLY DEFERRED' : ''}`)
    },
    removeConstraint: async (table, name) => alter(table, `DROP CONSTRAINT ${ident(name)}`),
    bulkInsert: async (table, rows) => { emit(insertSQL(nameOf(table), rows)); return unknown('row') },
    bulkUpdate: async (table, values, w) => { emit(updateSQL(nameOf(table), values, where(w))); return unknown('row') },
    bulkDelete: async (table, w, options) => emit(options?.truncate ? `TRUNCATE ${nameOf(table)}` : `DELETE FROM ${nameOf(table)}${where(w)}`),
    createSchema: async name => emit(`CREATE SCHEMA IF NOT EXISTS ${ident(name)}`),
    dropSchema: async name => emit(`DROP SCHEMA IF EXISTS ${ident(name)} CASCADE`),
    dropEnum: async name => emit(`DROP TYPE IF EXISTS ${ident(name)}`),
    describeTable: async () => new Proxy({}, { get: (_, key) => typeof key === 'symbol' || key === 'then' ? undefined : host.ask('column') ? unknown(key) : undefined, has: () => host.ask('column') }),
    tableExists: async () => host.ask('table'),
    showAllTables: async () => unknown('table'), showIndex: async () => unknown('index'), showConstraint: async () => unknown('constraint'), getForeignKeyReferencesForTable: async () => unknown('key'), getForeignKeysForTables: async () => unknown('key'),
    select: async () => unknown('row'), rawSelect: async () => unknown('row'),
    quoteIdentifier: ident, quoteTable: nameOf, quoteIdentifiers: dotted
  }
  q.queryGenerator = q.QueryGenerator = strict('queryGenerator', { selectQuery: () => 'SELECT 1', quoteTable: nameOf, quoteIdentifier: ident, escape: sequelizeValue })
  const self = strict('queryInterface', q)
  sequelize.getQueryInterface = () => self
  return self
}
Object.assign(modules, { sequelize: Object.assign(Object.create(Sequelize), { __esModule: true, default: Sequelize, Sequelize, DataTypes: sequelizeTypes }), '@sequelize/core': { __esModule: true, default: Sequelize, Sequelize, DataTypes: sequelizeTypes } })
