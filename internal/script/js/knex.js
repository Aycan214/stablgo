// Knex's schema builder and query builder for PostgreSQL.
class KnexRaw {
  constructor (sql, bindings, at) { this.sql = bind(sql, bindings); this.at = at; this.done = false }
  toString () { return this.sql }
  toQuery () { return this.sql }
  toSQL () { return { sql: this.sql, toNative: () => ({ sql: this.sql }) } }
  wrap (a, b) { this.sql = a + this.sql + b; return this }
  as (name) { return new KnexRaw(`${this.sql} as ${ident(name)}`) }
  run () { if (!this.done) emit(this.sql, this.at); this.done = true; return unknown('result') }
  then (ok, fail) { return Promise.resolve().then(() => this.run()).then(ok, fail) }
  catch (f) { return this.then().catch(f) }
  finally (f) { return this.then().finally(f) }
}
for (const m of ['transacting', 'withSchema', 'timeout', 'connection', 'options', 'on', 'queryContext', 'debug']) KnexRaw.prototype[m] = function () { return this }
function bind (sql, bindings) {
  sql = String(sql)
  if (bindings === undefined || bindings === null || isUnknown(bindings)) return sql.replace(/\\\?/g, '?')
  const show = v => v instanceof KnexRaw ? v.sql : isUnknown(v) ? text(v) : Array.isArray(v) ? v.map(literal).join(', ') : literal(v)
  if (isObject(bindings) && !Array.isArray(bindings)) {
    return sql.replace(/(::?)?:(\w+)(:?)/g, (all, cast, name, id) => !cast && name in bindings ? (id ? dotted(bindings[name]) : show(bindings[name])) : all)
  }
  const values = list(bindings)
  let i = 0
  return sql.replace(/\\\?|\?\??/g, m => m === '\\?' ? '?' : i >= values.length ? m : m === '??' ? list(values[i++]).map(dotted).join(', ') : show(values[i++]))
}

function knexTypes (raw) {
  const time = kind => (options, precision) => {
    const plain = options === true || options?.useTz === false
    precision = options?.precision ?? precision
    return (plain ? kind : kind + 'tz') + (precision !== undefined ? `(${precision})` : '')
  }
  return {
    increments: () => 'serial', bigIncrements: () => 'bigserial', smallincrements: () => 'smallserial',
    integer: () => 'integer', int: () => 'integer', tinyint: () => 'smallint', smallint: () => 'smallint', mediumint: () => 'integer',
    bigInteger: () => 'bigint', bigint: () => 'bigint', text: () => 'text', string: (n = 255) => `varchar(${n})`, varchar: (n = 255) => `varchar(${n})`, char: (n = 255) => `char(${n})`,
    float: () => 'real', double: () => 'double precision', decimal: (p = 8, s = 2) => p === null ? 'decimal' : `decimal(${p}, ${s})`, numeric: (p = 8, s = 2) => `decimal(${p}, ${s})`,
    boolean: () => 'boolean', bool: () => 'boolean', date: () => 'date', time: (options) => 'time', timetz: () => 'timetz',
    datetime: time('timestamp'), timestamp: time('timestamp'), dateTime: time('timestamp'), timestamptz: () => 'timestamptz',
    binary: () => 'bytea', json: () => 'json', jsonb: () => 'jsonb', uuid: () => 'uuid', specificType: type => String(type),
    geometry: () => 'geometry', geography: () => 'geography', point: () => 'point'
  }
}
const knexDefault = value => value === null ? 'null' : value?.sql ?? (isUnknown(value) ? text(value) : typeof value === 'number' ? text(value) : typeof value === 'boolean' ? text(value) : literal(value))

// tableCalls runs the callback of createTable or alterTable and returns the
// statements in the order in which Knex sends them.
function tableCalls (table, name, how, run, raw, like) {
  const t = dotted(table)
  const bare = table.split('.').pop()
  const schema = table.includes('.') ? dotted(table.split('.')[0]) + '.' : ''
  const types = knexTypes(raw)
  const added = []; const altered = []; const rest = []; const first = []
  let comment; let inherits = ''; let key
  const later = (sql, at) => rest.push({ sql, at: at ?? host.here() })
  const keyName = (kind, columns, given) => ident(given ?? `${bare}_${list(columns).join('_')}_${kind}`.toLowerCase().replace(/[.-]/g, '_'))
  const named = (given, key) => typeof given === 'string' ? given : given?.[key] ?? given?.constraintName ?? given?.indexName

  function index (columns, given, options) {
    if (isObject(given) && !given.sql) { options = given; given = options.indexName }
    const type = typeof options === 'string' ? options : options?.storageEngineIndexType ?? (/^(unique|fulltext)$/i.test(options?.indexType) ? undefined : options?.indexType)
    const where = options?.predicate ? ` where ${predicateOf(options.predicate)}` : ''
    later(`create ${/^unique$/i.test(options?.indexType) ? 'unique ' : ''}index ${keyName('index', columns, given)} on ${t}${type ? ` using ${type}` : ''} (${list(columns).map(c => c?.sql ?? ident(c)).join(', ')})${where}`)
  }
  function unique (columns, given) {
    const options = isObject(given) ? given : {}
    const key = keyName('unique', columns, named(given, 'indexName'))
    if (options.predicate || options.useConstraint === false) return later(`create unique index ${key} on ${t} (${idents(columns)})${options.predicate ? ` where ${predicateOf(options.predicate)}` : ''}`)
    later(`alter table ${t} add constraint ${key} unique${options.nullsNotDistinct ? ' nulls not distinct' : ''} (${idents(columns)})${options.deferrable && options.deferrable !== 'not deferrable' ? ` deferrable initially ${options.deferrable}` : ''}`)
  }
  function primary (columns, given) {
    const constraint = `constraint ${ident(named(given, 'constraintName') ?? bare + '_pkey')} primary key (${idents(columns)})${given?.deferrable ? ` deferrable initially ${given.deferrable}` : ''}`
    if (how !== 'alter') key ??= constraint
    else later(`alter table ${t} add ${constraint}`)
  }
  function foreign (columns, given) {
    const key = { at: host.here(), columns: list(columns), name: typeof given === 'string' ? given : undefined, to: [], table: undefined, tail: '' }
    const entry = { at: key.at, get sql () { return key.table === undefined ? '' : `alter table ${t} add constraint ${keyName('foreign', key.columns, key.name)} foreign key (${idents(key.columns)}) references ${dotted(key.table)} (${idents(key.to)})${key.tail}` } }
    rest.push(entry)
    const chain = {
      references (to) { if (typeof to === 'string' && to.includes('.')) { const p = to.split('.'); key.to = [p.pop()]; key.table = p.join('.') } else key.to = list(to); return chain },
      inTable (to) { key.table = String(to); return chain },
      onDelete (rule) { if (rule) key.tail += ` on delete ${rule}`; return chain },
      onUpdate (rule) { if (rule) key.tail += ` on update ${rule}`; return chain },
      deferrable (kind) { key.tail += kind === 'not deferrable' ? ' not deferrable' : ` deferrable initially ${kind}`; return chain },
      withKeyName (n) { key.name = n; return chain }
    }
    chain.on = chain.inTable
    return chain
  }

  function column (name, type, args) {
    const c = { name, type, at: host.here(), nullable: undefined, value: undefined, tail: '', alter: false, options: {} }
    let key
    const modifiers = {
      notNullable () { c.nullable = false; return chain },
      nullable (yes) { c.nullable = yes !== false; return chain },
      defaultTo (value) { c.value = value; return chain },
      unsigned: () => chain, first: () => chain, after: () => chain, charset: () => chain,
      collate (x) { c.tail += ` collate ${ident(x)}`; return chain },
      comment (x) { later(`comment on column ${t}.${ident(name)} is ${x === null ? 'NULL' : text(x)}`); return chain },
      primary (options) { primary(name, options); return chain },
      unique (options) { unique(name, options); return chain },
      index (n, options) { index(name, n, options); return chain },
      references (to) { key = foreign(name).references(to); return chain },
      alter (options = {}) { c.alter = true; c.options = options; return chain },
      checkPositive (n) { return check(`${ident(name)} > 0`, n) },
      checkNegative (n) { return check(`${ident(name)} < 0`, n) },
      checkIn (values, n) { return check(`${ident(name)} in (${list(values).map(text).join(',')})`, n) },
      checkNotIn (values, n) { return check(`${ident(name)} not in (${list(values).map(text).join(',')})`, n) },
      checkBetween (values, n) { return check(list(Array.isArray(values[0]) ? values : [values]).map(v => `${ident(name)} between ${literal(v[0])} and ${literal(v[1])}`).join(' or '), n) },
      checkLength (operator, length, n) { return check(`length(${ident(name)}) ${operator} ${length}`, n) },
      checkRegex (pattern, n) { return check(`${ident(name)} ~ ${text(pattern)}`, n) }
    }
    const check = (expression, n) => { c.tail += `${n ? ` constraint ${ident(n)}` : ''} check (${expression})`; return chain }
    for (const m of ['inTable', 'onDelete', 'onUpdate', 'deferrable', 'withKeyName', 'on']) modifiers[m] = (...a) => { if (key) key[m](...a); return chain }
    modifiers.notNull = modifiers.notNullable; modifiers.default = modifiers.defaultTo
    const chain = strict('column', modifiers, true)
    if (type === 'enum') {
      const [values, options = {}] = args
      if (options.useNative) {
        c.sql = options.schemaName ? `${ident(options.schemaName)}.${ident(options.enumName)}` : ident(options.enumName)
        if (!options.existingType) first.push({ sql: `create type ${c.sql} as enum (${list(values).map(text).join(', ')})`, at: c.at })
      } else c.sql = `text check (${ident(name)} in (${isUnknown(values) ? text(values) : list(values).map(text).join(', ')}))`
    } else c.sql = types[type](...args)
    if (/^(big|small)?increments$/i.test(type) && args[0]?.primaryKey !== false) c.sql += ' primary key'
    if (args[0]?.primaryKey) c.sql += ' primary key'
    added.push(c)
    return chain
  }

  const builder = {
    index, unique, primary, foreign,
    comment: x => { comment = x },
    inherits: x => { inherits = ` inherits (${dotted(x)})` },
    engine: () => {}, charset: () => {}, collate: () => {}, queryContext: () => {},
    dropColumn: (...names) => later(`alter table ${t} ${names.flat().map(c => `drop column ${ident(c)}`).join(', ')}`),
    dropTimestamps: camel => builder.dropColumn(camel === true || camel?.useCamelCase ? ['createdAt', 'updatedAt'] : ['created_at', 'updated_at']),
    renameColumn: (from, to) => later(`alter table ${t} rename ${ident(from)} to ${ident(to)}`),
    setNullable: c => later(`alter table ${t} alter column ${ident(c)} drop not null`),
    dropNullable: c => later(`alter table ${t} alter column ${ident(c)} set not null`),
    dropPrimary: n => later(`alter table ${t} drop constraint ${ident(n ?? bare + '_pkey')}`),
    dropUnique: (columns, n) => later(`alter table ${t} drop constraint ${keyName('unique', columns, n)}`),
    dropForeign: (columns, n) => later(`alter table ${t} drop constraint ${keyName('foreign', columns, n)}`),
    dropIndex: (columns, n) => later(`drop index ${schema}${keyName('index', columns, n)}`),
    dropChecks: (...names) => later(`alter table ${t} ${names.flat().map(n => `drop constraint ${ident(n)}`).join(', ')}`),
    check: (expression, bindings, n) => later(`alter table ${t} add${n ? ` constraint ${ident(n)}` : ''} check (${bind(expression?.sql ?? expression, bindings)})`),
    timestamps (useTimestamps, defaultToNow, camel) {
      const o = isObject(useTimestamps) ? useTimestamps : { useTimestamps, defaultToNow, useCamelCase: camel }
      for (const n of o.useCamelCase ? ['createdAt', 'updatedAt'] : ['created_at', 'updated_at']) {
        const c = column(n, 'timestamp', [{ useTz: true }])
        if (o.defaultToNow) c.notNullable().defaultTo(raw('CURRENT_TIMESTAMP'))
      }
    },
    enum: (n, ...args) => column(n, 'enum', args)
  }
  builder.dropColumns = builder.dropColumn; builder.enu = builder.enum
  for (const what of ['Primary', 'Unique', 'Foreign']) {
    builder[`drop${what}IfExists`] = (...args) => { builder[`drop${what}`](...args); const last = rest[rest.length - 1]; last.sql = last.sql.replace('drop constraint', 'drop constraint if exists') }
  }
  for (const type of Object.keys(types)) builder[type] = (n = 'id', ...args) => column(type.endsWith('ncrements') && isObject(n) ? 'id' : n, type, type.endsWith('ncrements') && isObject(n) ? [n] : args)
  const target = strict('table', builder, true)
  run?.call(target, target)

  const at = host.here()
  if (key) for (const c of added) c.sql = c.sql.replace(/ primary key$/, '')
  const define = c => `${ident(c.name)} ${c.sql}${c.nullable === undefined ? '' : c.nullable ? ' null' : ' not null'}${c.value === undefined ? '' : ` default ${knexDefault(c.value)}`}${c.tail}`
  const out = [...first]
  const news = added.filter(c => !c.alter)
  if (how !== 'alter') {
    out.push({ sql: `create table ${how === 'createIfNot' ? 'if not exists ' : ''}${t} (${[...(like ? [`like ${dotted(like)} including all`] : []), ...news.map(define), ...(key ? [key] : [])].join(', ')})${inherits}`, at })
  } else if (news.length) out.push({ sql: `alter table ${t} ${news.map(c => `add column ${define(c)}`).join(', ')}`, at: news[0].at })
  for (const c of added) {
    if (!c.alter) continue
    const change = sql => out.push({ sql: `alter table ${t} alter column ${ident(c.name)} ${sql}`, at: c.at })
    if (c.options.alterNullable !== false) { change('drop default'); change('drop not null') } else change('drop default')
    if (c.options.alterType !== false) change(`type ${c.sql} using (${ident(c.name)}${c.type === 'enum' ? '::text' : ''}::${c.sql.replace(/ check \(.*$/, '')})`)
    if (c.value !== undefined) change(`set default ${knexDefault(c.value)}`)
    if (c.nullable === false && c.options.alterNullable !== false) change('set not null')
  }
  out.push(...rest.filter(r => r.sql))
  if (comment !== undefined) out.push({ sql: `comment on table ${t} is ${text(comment)}`, at })
  return out
}
function predicateOf (predicate) {
  if (typeof predicate === 'string') return predicate
  if (predicate?.conditions) return predicate.conditions.join(' and ')
  return predicate?.sql ?? '$1'
}

function knexClient () {
  const raw = (sql, bindings) => new KnexRaw(sql?.sql ?? sql, bindings, host.here())

  function schemaBuilder () {
    const queue = []; let schema = ''; let done = false; let answer
    const full = name => schema && !String(name).includes('.') ? `${schema}.${name}` : String(name)
    const push = sql => { queue.push({ sql, at: host.here() }); return chain }
    const view = kind => (name, run) => {
      const v = { as: 'select 1' }
      const b = strict('view', { columns: () => b, as (q) { v.as = q?.toQuery?.() ?? q?.sql ?? v.as }, checkOption: () => b, localCheckOption: () => b, cascadedCheckOption: () => b })
      run?.(b)
      return push(`${kind} ${dotted(full(name))} as ${v.as}`)
    }
    const calls = {
      raw (sql, bindings) { return push(bind(sql?.sql ?? sql, bindings)) },
      withSchema (name) { schema = name; return chain },
      createTable (name, run) { queue.push(...tableCalls(full(name), name, 'create', run, raw)); return chain },
      createTableIfNotExists (name, run) { queue.push(...tableCalls(full(name), name, 'createIfNot', run, raw)); return chain },
      createTableLike (name, like, run) { queue.push(...tableCalls(full(name), name, 'create', run, raw, like)); return chain },
      alterTable (name, run) { queue.push(...tableCalls(full(name), name, 'alter', run, raw)); return chain },
      dropTable: name => push(`drop table ${dotted(full(name))}`),
      dropTableIfExists: name => push(`drop table if exists ${dotted(full(name))}`),
      renameTable: (from, to) => push(`alter table ${dotted(full(from))} rename to ${ident(to)}`),
      hasTable () { answer = host.ask('table'); return chain },
      hasColumn () { answer = host.ask('column'); return chain },
      createSchema: name => push(`create schema ${ident(name)}`),
      createSchemaIfNotExists: name => push(`create schema if not exists ${ident(name)}`),
      dropSchema: (name, cascade) => push(`drop schema ${ident(name)}${cascade ? ' cascade' : ''}`),
      dropSchemaIfExists: (name, cascade) => push(`drop schema if exists ${ident(name)}${cascade ? ' cascade' : ''}`),
      createExtension: name => push(`create extension ${ident(name)}`),
      createExtensionIfNotExists: name => push(`create extension if not exists ${ident(name)}`),
      dropExtension: name => push(`drop extension ${ident(name)}`),
      dropExtensionIfExists: name => push(`drop extension if exists ${ident(name)}`),
      createView: view('create view'), createViewOrReplace: view('create or replace view'), createMaterializedView: view('create materialized view'),
      refreshMaterializedView: (name, concurrently) => push(`refresh materialized view ${concurrently ? 'concurrently ' : ''}${dotted(full(name))}`),
      dropView: name => push(`drop view ${dotted(full(name))}`), dropViewIfExists: name => push(`drop view if exists ${dotted(full(name))}`),
      dropMaterializedView: name => push(`drop materialized view ${dotted(full(name))}`), dropMaterializedViewIfExists: name => push(`drop materialized view if exists ${dotted(full(name))}`),
      renameView: (from, to) => push(`alter view ${dotted(full(from))} rename to ${ident(to)}`),
      transacting: () => chain, queryContext: () => chain, on: () => chain, timeout: () => chain, connection: () => chain, options: () => chain, debug: () => chain,
      toString: () => queue.map(q => q.sql).join(';\n'),
      toQuery: () => queue.map(q => q.sql).join(';\n'),
      toSQL: () => queue.map(q => ({ sql: q.sql })),
      then (ok, fail) {
        return Promise.resolve().then(() => {
          if (!done) for (const q of queue) emit(q.sql, q.at)
          done = true
          return answer ?? unknown('result')
        }).then(ok, fail)
      },
      catch: f => calls.then().catch(f),
      finally: f => calls.then().finally(f)
    }
    calls.table = calls.alterTable
    const chain = strict('knex.schema', calls, true)
    return chain
  }

  function queryBuilder (table) {
    const q = { table, verb: 'select', values: undefined, where: [], tail: '', at: host.here(), done: false }
    const name = () => typeof q.table === 'string' || isUnknown(q.table) ? String(q.table).split(/ as /i).map((p, i) => i ? ' as ' + ident(p.trim()) : dotted(p.trim())).join('') : isObject(q.table) && !q.table.sql ? dotted(Object.values(q.table)[0]) : q.table?.sql ?? '"«table»"'
    const sql = () => {
      if (q.verb === 'insert') return insertSQL(name(), q.values) + q.tail
      if (q.verb === 'update') return updateSQL(name(), q.values, whereOf(q.where))
      if (q.verb === 'delete') return `DELETE FROM ${name()}${whereOf(q.where)}`
      if (q.verb === 'truncate') return `TRUNCATE ${name()} RESTART IDENTITY`
      return `SELECT * FROM ${name()}${whereOf(q.where)}`
    }
    const condition = (key, args) => {
      const [a, b, c] = args
      if (typeof a === 'function' && !isUnknown(a)) { const inner = queryBuilder(q.table); a.call(inner, inner); q.where.push(inner.conditions.length ? `(${inner.conditions.join(' AND ')})` : '$1'); return }
      if (/raw$/i.test(key)) q.where.push(`(${bind(a?.sql ?? a, b)})`)
      else if (a instanceof KnexRaw) q.where.push(`(${a.sql})`)
      else if (/null$/i.test(key)) q.where.push(`${dotted(a)} IS ${/not/i.test(key) ? 'NOT ' : ''}NULL`)
      else if (/in$/i.test(key)) q.where.push(`${dotted(list(a)[0])} ${/not/i.test(key) ? '<> ALL' : '= ANY'} ($1)`)
      else if (isObject(a)) for (const k of Object.keys(a)) q.where.push(`${dotted(k)} = $1`)
      else if (typeof a === 'string') q.where.push(`${dotted(a)} ${args.length > 2 && /^[<>=!~*]+$|^(not )?i?like$/i.test(b) ? b : '='} $1`)
      else q.where.push('$1')
    }
    const chain = new Proxy({}, {
      get (_, key) {
        if (key === 'then') {
          return (ok, fail) => Promise.resolve().then(() => {
            if (q.verb === 'select') host.again()
            else if (!q.done) emit(sql(), q.at)
            q.done = true
            return unknown(typeof q.table === 'string' ? q.table : 'row')
          }).then(ok, fail)
        }
        if (key === 'catch' || key === 'finally') return f => Promise.resolve(chain)[key](f)
        if (key === 'conditions') return q.where
        if (key === 'sql') return `(${sql()})`
        if (typeof key === 'symbol') return undefined
        return (...args) => {
          const verb = { insert: 'insert', update: 'update', del: 'delete', delete: 'delete', truncate: 'truncate', increment: 'update', decrement: 'update' }[key]
          if (verb) {
            q.verb = verb; q.at = host.here(); q.values = args[0]
            if (verb === 'update' && typeof args[0] === 'string') q.values = { [args[0]]: args[1] }
          } else if (key === 'from' || key === 'into' || key === 'table') q.table = args[0]
          else if (/where|^and|^or/i.test(key)) condition(key, args)
          else if (key === 'onConflict') q.tail = ` ON CONFLICT${args[0] ? ` (${idents(args[0])})` : ''} DO NOTHING`
          else if (key === 'toString' || key === 'toQuery') return sql()
          else if (key === 'toSQL') return { sql: sql(), toNative: () => ({ sql: sql() }) }
          else if (key === 'modify') args[0]?.(chain, ...args.slice(1))
          else if (key === 'stream' || key === 'pipe') return unknown('row', true)
          return chain
        }
      }
    })
    return chain
  }

  const client = Object.assign(table => queryBuilder(table), {
    raw,
    ref: name => new KnexRaw(dotted(name)),
    fn: { now: p => raw(p === undefined ? 'CURRENT_TIMESTAMP' : `CURRENT_TIMESTAMP(${p})`), uuid: () => raw('(gen_random_uuid())'), uuidToBin: x => x, binToUuid: x => x },
    client: open({ config: open({ client: 'pg' }), driverName: 'pg', dialect: 'postgresql', constructor: { name: 'Client_PG' }, acquireConnection: async () => unknown('connection'), releaseConnection: async () => {} }),
    context: undefined,
    isTransaction: true,
    userParams: {},
    table: queryBuilder, from: queryBuilder, into: queryBuilder,
    queryBuilder: () => queryBuilder(),
    batchInsert: (table, rows) => queryBuilder(table).insert(rows),
    transaction: async run => run ? inTransaction(() => run(self)) : self,
    transactionProvider: () => async () => self,
    commit: async () => {}, rollback: async () => {}, destroy: async () => {},
    on: () => self, savepoint: async run => run(self)
  })
  for (const m of ['select', 'insert', 'with', 'withRecursive', 'where', 'column', 'columns', 'count', 'max', 'min', 'first', 'distinct', 'withSchema', 'del', 'update', 'union', 'withMaterialized', 'withNotMaterialized', 'whereNot', 'whereNull', 'whereNotNull', 'whereIn', 'whereNotIn', 'whereRaw', 'whereExists', 'whereNotExists', 'whereBetween', 'whereNotBetween', 'whereLike', 'whereILike', 'andWhere', 'orWhere', 'join', 'innerJoin', 'leftJoin', 'orderBy', 'groupBy', 'limit', 'as']) client[m] = (...args) => queryBuilder()[m](...args)
  const self = new Proxy(client, {
    get: (target, key) => key === 'schema' ? schemaBuilder() : key === isRunner ? true : key === 'then' || key in target || typeof key === 'symbol' ? target[key] : unknown(key)
  })
  return self
}
const knexFactory = () => knexClient()
modules.knex = Object.assign(knexFactory, { knex: knexFactory, default: knexFactory, Knex: unknown('Knex'), __esModule: true })
