// TypeORM's QueryRunner for PostgreSQL.
class TableColumn {
  constructor (options) { Object.assign(this, options); this[isClass] = true }
  clone () { return new this.constructor(this) }
}
class TableIndex extends TableColumn {}
class TableForeignKey extends TableColumn {}
class TableUnique extends TableColumn {}
class TableCheck extends TableColumn {}
class TableExclusion extends TableColumn {}
class View extends TableColumn {}
class Table extends TableColumn {
  findColumnByName (name) { return list(this.columns).find(c => c.name === name) ?? (host.ask('column') ? unknown(name) : undefined) }
}

function typeormRunner () {
  const nameOf = table => dotted(typeof table === 'string' || isUnknown(table) ? table : table?.name ?? '«table»')
  const short = table => String(typeof table === 'string' ? table : table?.name).split('.').pop()
  const keyed = (kind, table, columns) => ident(`${kind}_${short(table)}_${list(columns).join('_')}`)

  function typeOf (column) {
    let type = String(column.type)
    if (column.length) type += `(${column.length})`
    else if (column.precision !== undefined && column.precision !== null && /^(numeric|decimal)$/.test(type)) type += `(${column.precision}${column.scale !== undefined ? `, ${column.scale}` : ''})`
    else if (column.precision !== undefined && column.precision !== null && /^time/.test(type)) type = type.replace(/^(time(?:stamp)?)/, `$1(${column.precision})`)
    return type + (column.isArray ? '[]' : '')
  }
  const isEnum = column => /^(simple-)?enum$/.test(column.type)
  const enumName = (table, column) => column.enumName ? dotted(column.enumName) : ident(`${short(table)}_${column.name}_enum`)
  function columnSQL (table, column) {
    let sql = ident(column.name)
    const serial = { smallint: 'SMALLSERIAL', int2: 'SMALLSERIAL', bigint: 'BIGSERIAL', int8: 'BIGSERIAL' }
    if (column.isGenerated && column.generationStrategy === 'identity') sql += ` ${typeOf(column)} GENERATED ${column.generatedIdentity ?? 'BY DEFAULT'} AS IDENTITY`
    else if (column.isGenerated && column.generationStrategy !== 'uuid' && column.type !== 'uuid') sql += ' ' + (serial[column.type] ?? 'SERIAL')
    else if (isEnum(column)) sql += ' ' + enumName(table, column) + (column.isArray ? '[]' : '')
    else sql += ' ' + typeOf(column)
    if (column.asExpression) sql += ` GENERATED ALWAYS AS (${column.asExpression}) STORED`
    if (column.collation) sql += ` COLLATE ${ident(column.collation)}`
    if (column.isNullable !== true) sql += ' NOT NULL'
    if (column.default !== undefined && column.default !== null) sql += ` DEFAULT ${column.default}`
    else if (column.isGenerated && (column.generationStrategy === 'uuid' || column.type === 'uuid')) sql += ' DEFAULT uuid_generate_v4()'
    return sql
  }
  const createEnum = (table, column) => { if (isEnum(column) && column.enum) emit(`CREATE TYPE ${enumName(table, column)} AS ENUM(${list(column.enum).map(text).join(', ')})`) }
  function foreignSQL (table, key) {
    let sql = `CONSTRAINT ${key.name ? ident(key.name) : keyed('FK', table, key.columnNames)} FOREIGN KEY (${idents(key.columnNames)}) REFERENCES ${dotted((key.referencedSchema ? key.referencedSchema + '.' : '') + key.referencedTableName)}(${idents(key.referencedColumnNames)})`
    if (key.onDelete) sql += ` ON DELETE ${key.onDelete}`
    if (key.onUpdate) sql += ` ON UPDATE ${key.onUpdate}`
    if (key.deferrable) sql += ` DEFERRABLE ${key.deferrable}`
    return sql
  }
  const uniqueSQL = (table, u) => `CONSTRAINT ${u.name ? ident(u.name) : keyed('UQ', table, u.columnNames)} UNIQUE (${idents(u.columnNames)})`
  const checkSQL = (table, c) => `CONSTRAINT ${c.name ? ident(c.name) : keyed('CHK', table, c.columnNames)} CHECK (${c.expression})`
  const createIndex = (table, i) => emit(`CREATE ${i.isUnique ? 'UNIQUE ' : ''}INDEX ${i.isConcurrent ? 'CONCURRENTLY ' : ''}${i.name ? ident(i.name) : keyed('IDX', table, i.columnNames)} ON ${nameOf(table)} ${i.isSpatial ? 'USING GiST ' : ''}(${idents(i.columnNames)})${i.where ? ` WHERE ${i.where}` : ''}`)
  const drop = (table, what) => emit(`ALTER TABLE ${nameOf(table)} DROP CONSTRAINT ${ident(typeof what === 'string' || isUnknown(what) ? what : what?.name ?? '«constraint»')}`)
  const alter = (table, sql) => emit(`ALTER TABLE ${nameOf(table)} ${sql}`)

  const each = f => async (table, many) => { for (const one of many) await f(table, one) }
  const runner = {
    [isRunner]: true,
    connection: open({ options: open({ type: 'postgres' }), driver: open({ options: open({ type: 'postgres' }), schema: 'public' }) }),
    isTransactionActive: true,
    data: {},
    query: async (sql) => { emit(sql); return unknown('row') },
    sql: async (strings, ...values) => { emit(strings.reduce((all, s, i) => all + '$' + i + s)); return unknown('row') },
    startTransaction: async () => { state.open = true },
    commitTransaction: async () => { state.open = false },
    rollbackTransaction: async () => {},
    release: async () => {},
    connect: async () => unknown('client'),
    hasTable: async () => host.ask('table'),
    hasColumn: async () => host.ask('column'),
    hasSchema: async () => host.ask('table'),
    getTable: async table => host.ask('table') ? open(Object.assign(new Table({ name: nameless(table) }), { columns: unknown('column'), indices: unknown('index'), foreignKeys: unknown('foreignKey'), uniques: unknown('unique'), checks: unknown('check'), primaryColumns: unknown('column') })) : undefined,
    getTables: async () => unknown('table'),
    getView: async () => unknown('view'),
    async createTable (table, ifNotExists, foreignKeys = true, indices = true) { // it looks for the table itself
      const columns = list(table.columns)
      for (const c of columns) createEnum(table, c)
      const parts = columns.map(c => columnSQL(table, c))
      const primary = columns.filter(c => c.isPrimary)
      if (primary.length) parts.push(`CONSTRAINT ${keyed('PK', table, primary.map(c => c.name))} PRIMARY KEY (${idents(primary.map(c => c.name))})`)
      for (const c of columns) if (c.isUnique) parts.push(uniqueSQL(table, { columnNames: [c.name] }))
      for (const u of list(table.uniques)) parts.push(uniqueSQL(table, u))
      for (const c of list(table.checks)) parts.push(checkSQL(table, c))
      if (foreignKeys) for (const k of list(table.foreignKeys)) parts.push(foreignSQL(table, k))
      emit(`CREATE TABLE ${nameOf(table)} (${parts.join(', ')})`)
      if (indices) for (const i of list(table.indices)) createIndex(table, i)
    },
    dropTable: async (table, ifExists) => emit(`DROP TABLE ${ifExists === true ? 'IF EXISTS ' : ''}${nameOf(table)}`),
    renameTable: async (table, name) => alter(table, `RENAME TO ${ident(name)}`),
    clearTable: async table => emit(`TRUNCATE TABLE ${nameOf(table)}`),
    async addColumn (table, column) {
      createEnum(table, column)
      alter(table, `ADD ${columnSQL(table, column)}`)
      if (column.isPrimary) alter(table, `ADD CONSTRAINT ${keyed('PK', table, column.name)} PRIMARY KEY (${ident(column.name)})`)
      if (column.isUnique) alter(table, `ADD ${uniqueSQL(table, { columnNames: [column.name] })}`)
    },
    renameColumn: async (table, from, to) => alter(table, `RENAME COLUMN ${ident(from?.name ?? from)} TO ${ident(to?.name ?? to)}`),
    async changeColumn (table, from, to) {
      if (!(from instanceof TableColumn) || isUnknown(to)) return cannotTell('changeColumn() with a column that only the database knows. TypeORM drops the column and adds an empty one if the type or the length differs')
      if (from.type !== to.type || from.length !== to.length || !!from.isArray !== !!to.isArray) {
        await runner.dropColumn(table, from)
        return runner.addColumn(table, to)
      }
      if (from.name !== to.name) await runner.renameColumn(table, from, to)
      if (from.precision !== to.precision || from.scale !== to.scale) alter(table, `ALTER COLUMN ${ident(to.name)} TYPE ${typeOf(to)}`)
      if (!!from.isNullable !== !!to.isNullable) alter(table, `ALTER COLUMN ${ident(to.name)} ${to.isNullable ? 'DROP' : 'SET'} NOT NULL`)
      if (from.default !== to.default) alter(table, `ALTER COLUMN ${ident(to.name)} ${to.default === undefined || to.default === null ? 'DROP DEFAULT' : `SET DEFAULT ${to.default}`}`)
      if (!!from.isUnique !== !!to.isUnique) alter(table, to.isUnique ? `ADD ${uniqueSQL(table, { columnNames: [to.name] })}` : `DROP CONSTRAINT ${keyed('UQ', table, to.name)}`)
    },
    changeColumns: async (table, changes) => { for (const c of changes) await runner.changeColumn(table, c.oldColumn, c.newColumn) },
    dropColumn: async (table, column, ifExists) => alter(table, `DROP COLUMN ${ifExists === true ? 'IF EXISTS ' : ''}${ident(typeof column === 'string' || isUnknown(column) ? column : column?.name)}`),
    createPrimaryKey: async (table, columns) => alter(table, `ADD CONSTRAINT ${keyed('PK', table, columns)} PRIMARY KEY (${idents(columns)})`),
    updatePrimaryKeys: async (table, columns) => { alter(table, `DROP CONSTRAINT ${keyed('PK', table, 'id')}`); alter(table, `ADD CONSTRAINT ${keyed('PK', table, columns.map(c => c.name))} PRIMARY KEY (${idents(columns.map(c => c.name))})`) },
    dropPrimaryKey: async table => alter(table, `DROP CONSTRAINT ${keyed('PK', table, 'id')}`),
    createUniqueConstraint: async (table, u) => alter(table, `ADD ${uniqueSQL(table, u)}`),
    createCheckConstraint: async (table, c) => alter(table, `ADD ${checkSQL(table, c)}`),
    createExclusionConstraint: async (table, x) => alter(table, `ADD CONSTRAINT ${ident(x.name)} EXCLUDE ${x.expression}`),
    createForeignKey: async (table, k) => alter(table, `ADD ${foreignSQL(table, k)}`),
    createIndex: async (table, i) => createIndex(table, i),
    dropIndex: async (table, i) => emit(`DROP INDEX ${i?.isConcurrent && !isUnknown(i) ? 'CONCURRENTLY ' : ''}${schemaOf(table)}${ident(typeof i === 'string' || isUnknown(i) ? i : i?.name ?? '«index»')}`),
    createSchema: async (name, ifNotExists) => emit(`CREATE SCHEMA ${ifNotExists ? 'IF NOT EXISTS ' : ''}${ident(name)}`),
    dropSchema: async (name, ifExists, cascade) => emit(`DROP SCHEMA ${ifExists ? 'IF EXISTS ' : ''}${ident(name)}${cascade ? ' CASCADE' : ''}`),
    createView: async v => emit(`CREATE ${v.materialized ? 'MATERIALIZED ' : ''}VIEW ${dotted(v.name)} AS ${typeof v.expression === 'string' ? v.expression : 'SELECT 1'}`),
    dropView: async v => emit(`DROP VIEW ${dotted(v?.name ?? v)}`)
  }
  const nameless = table => isUnknown(table) ? '«table»' : table
  const schemaOf = table => { const parts = String(typeof table === 'string' ? table : table?.name).split('.'); return parts.length > 1 ? ident(parts[0]) + '.' : '' }
  for (const name of ['UniqueConstraint', 'CheckConstraint', 'ExclusionConstraint', 'ForeignKey']) {
    runner['drop' + name] = async (table, what) => drop(table, what)
    runner['drop' + name + 's'] = each(runner['drop' + name])
    runner['create' + name + 's'] = each(runner['create' + name])
  }
  Object.assign(runner, { addColumns: each(runner.addColumn), dropColumns: each(runner.dropColumn), createIndices: each(runner.createIndex), dropIndices: each(runner.dropIndex) })

  // The entity manager works on classes of the app. Their decorators tell the
  // names of tables and columns.
  const builder = entity => {
    const q = { verb: '', table: tableOf(entity), values: {}, where: [], at: host.here() }
    const name = t => { if (typeof t === 'string' || t?.[names]) { q.table = tableOf(t); entity = t } }
    const chain = new Proxy({}, {
      get (_, key) {
        if (typeof key === 'symbol' || key === 'then') return undefined
        return (...args) => {
          if (key === 'update' || key === 'delete' || key === 'insert') { q.verb = key; q.at = host.here(); name(args[0]); if (isObject(args[0])) q.values = columnsOf(entity, args[0]) } else if (key === 'into' || key === 'from') name(args[0])
          else if (key === 'set' || key === 'values') q.values = columnsOf(entity, args[0])
          else if (/where/i.test(key)) q.where.push(typeof args[0] === 'string' ? args[0].replace(/:\.{0,3}\w+/g, '$1') : '$1')
          else if (key === 'execute') {
            if (q.verb === 'insert') emit(insertSQL(q.table, q.values), q.at)
            if (q.verb === 'update') emit(updateSQL(q.table, q.values, whereOf(q.where)), q.at)
            if (q.verb === 'delete') emit(`DELETE FROM ${q.table}${whereOf(q.where)}`, q.at)
            return unknown('result', true)
          } else if (/^(get|exec|stream)/.test(key)) return unknown('row', true)
          return chain
        }
      }
    })
    return chain
  }
  const tableOf = entity => typeof entity === 'string' ? dotted(entity) : entity?.[names]?.table ? dotted((entity[names].schema ? entity[names].schema + '.' : '') + entity[names].table) : '"«table»"'
  const columnsOf = (entity, row) => {
    const known = entity?.[names]?.columns
    if (Array.isArray(row)) return row.map(r => columnsOf(entity, r))
    return known && isObject(row) ? Object.fromEntries(Object.keys(row).map(k => [known[k] ?? k, row[k]])) : row
  }
  const repository = entity => new Proxy({}, {
    get (_, key) {
      if (typeof key === 'symbol' || key === 'then') return undefined
      if (key === 'query') return runner.query
      if (key === 'createQueryBuilder') return () => builder(entity)
      if (key === 'metadata') return unknown('metadata')
      return (...args) => {
        const t = tableOf(entity)
        const by = where => ` WHERE ${isObject(where) && Object.keys(where).length ? Object.keys(columnsOf(entity, where)).map((c, i) => `${ident(c)} = $${i + 1}`).join(' AND ') : '$1'}`
        if (key === 'insert' || key === 'save' || key === 'upsert') emit(insertSQL(t, columnsOf(entity, args[0])))
        else if (key === 'update') emit(updateSQL(t, columnsOf(entity, args[1]), by(args[0])))
        else if (key === 'delete' || key === 'remove' || key === 'softDelete') emit(`DELETE FROM ${t}${by(args[0])}`)
        else if (key === 'clear') emit(`TRUNCATE TABLE ${t}`)
        return key === 'create' ? args[0] : unknown('row', true)
      }
    }
  })
  runner.manager = new Proxy({ queryRunner: runner, connection: runner.connection, query: runner.query, createQueryBuilder: builder, getRepository: repository, transaction: (a, b) => inTransaction(() => (b ?? a)(runner.manager)) }, {
    get: (target, key) => key in target || typeof key === 'symbol' || key === 'then' ? target[key] : (entity, ...args) => repository(typeof entity === 'function' && isUnknown(entity) ? undefined : entity)[key](...args)
  })
  runner.connection.createQueryRunner = () => self
  runner.connection.manager = runner.manager
  runner.connection.query = runner.query
  runner.connection.getRepository = repository
  runner.connection.createEntityManager = () => runner.manager
  runner.dataSource = runner.connection
  for (const key of ['find', 'findOne', 'findBy', 'findOneBy', 'findAndCount', 'findOneOrFail', 'count', 'countBy', 'exists', 'create', 'save', 'insert', 'update', 'upsert', 'delete', 'remove', 'getRepository', 'createQueryBuilder', 'transaction']) runner[key] = (...args) => runner.manager[key](...args)
  const self = strict('queryRunner', runner)
  runner.queryRunner = self
  return self
}
// Entity("users"), Entity({ name: "users" }), Column({ name: "user_id" })
const naming = (a, b) => ({ [names]: { name: typeof a === 'string' ? a : a?.name ?? b?.name } })
const column = (a, b) => ({ [names]: { name: (typeof a === 'string' ? b : a)?.name } })
const described = { Entity: naming, JoinColumn: a => ({ [names]: { name: list(a)[0]?.name } }) }
for (const kind of ['Column', 'PrimaryColumn', 'PrimaryGeneratedColumn', 'CreateDateColumn', 'UpdateDateColumn', 'DeleteDateColumn', 'VersionColumn']) described[kind] = column
modules.typeorm = new Proxy({ __esModule: true, ...described, Table, TableColumn, TableIndex, TableForeignKey, TableUnique, TableCheck, TableExclusion, View }, { get: (target, key) => key in target || typeof key === 'symbol' ? target[key] : unknown(key) })
