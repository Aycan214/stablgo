// What a migration sees instead of its database and its packages. Nothing here
// reaches a file, the network or a process: every statement is only written
// down. host is given by Go: emit, here, ask, sqlFile, found, done.
'use strict'

const ident = name => '"' + String(name).replace(/"/g, '""') + '"'
const dotted = name => String(name).split('.').map(part => ident(part.replace(/^"|"$/g, ''))).join('.')
const list = value => value === undefined || value === null ? [] : Array.isArray(value) ? value : [value]
const idents = names => list(names).map(ident).join(', ')
const text = value => "'" + String(value).replace(/'/g, "''") + "'"
const isObject = value => typeof value === 'object' && value !== null

function literal (value) {
  if (value === null || value === undefined) return 'NULL'
  if (typeof value === 'number' || typeof value === 'bigint' || typeof value === 'boolean') return String(value)
  if (value instanceof Date) return text(value.toISOString())
  if (isObject(value)) return text(JSON.stringify(value))
  return text(value)
}

// A value that only exists when the migration runs, such as a row it reads. It
// has every property and every method, counts as one row, and shows up in SQL
// as «name», so the report can tell what it doesn't know.
const eachRow = new Set(['map', 'forEach', 'flatMap', 'reduce', 'sort'])
const questions = new Set(['some', 'every', 'includes', 'startsWith', 'endsWith', 'test', 'has'])
const truth = new Set(['exists', 'length', 'rowCount', 'size'])
const isUnknown = value => typeof value === 'function' && value[unknownMark] === true
const unknownMark = Symbol('unknown')

function unknown (name, awaited) {
  name = String(name)
  let some
  const proxy = new Proxy(function () {}, {
    get (target, key) {
      switch (key) {
        case unknownMark: return true
        case Symbol.toPrimitive: return hint => hint === 'number' ? 1 : `«${name}»`
        case 'toString': case 'valueOf': case 'toISOString': return () => `«${name}»`
        case 'toJSON': return () => `«${name}»`
        case Symbol.iterator: return function * () { yield unknown(name) }
        case Symbol.hasInstance: return () => false
        case 'prototype': return target.prototype
        case 'then': return awaited ? (ok, fail) => Promise.resolve(unknown(name)).then(ok, fail) : undefined
        case 'catch': case 'finally': return () => unknown(name, true)
        case 'find': case 'filter': case 'at': case 'findLast':
          return f => { if (typeof f === 'function' && !isUnknown(f)) f(unknown(name)); return unknown(name) }
        case 'join': return () => `«${name}»`
      }
      if (typeof key === 'symbol') return undefined
      if (questions.has(key)) return f => { if (typeof f === 'function' && !isUnknown(f)) f(unknown(name)); return host.ask('guess') }
      if (eachRow.has(key)) return (...args) => [unknown(name)][key](...args)
      if (truth.has(key)) {
        some ??= rows() // the same answer every time, or loops over it make no sense
        return key === 'exists' ? some : some ? 1 : 0
      }
      if (/prefix$/i.test(key)) return ''
      return unknown(/^\d+$/.test(key) ? name : key)
    },
    has: () => true,
    getPrototypeOf: () => unknownParent(name),
    apply (target, self, args) {
      if (/^(is|has|can|should)[A-Z_]/.test(name)) return host.ask('guess')
      if (changes.test(name)) cannotTell(name + '()')
      for (const a of args) if (typeof a === 'string' && looksLikeSQL.test(a) && !/log|info|warn|debug|error/i.test(name)) emit(a)
      // A helper that takes a function, such as a retry, a transaction or a
      // validation. Only the first two get the database.
      const given = args.find(a => a?.[isRunner] === true)
      // What a decorator of an entity points to is not part of the migration.
      if (loading > 0) return unknown(name, true)
      let last
      for (const f of args) {
        if (typeof f !== 'function' || isUnknown(f) || f[isRunner] || typeof f.prototype?.constructor === 'function' && /^class\b/.test(Function.prototype.toString.call(f))) continue
        const runner = given ?? (f.constructor.name === 'AsyncFunction' ? currentRunner : undefined)
        if (runner) last = f(runner, unknown(name))
        else try { f(unknown(name), unknown(name)) } catch {}
      }
      return typeof last?.then === 'function' ? last : unknown(name, true)
    },
    construct: () => unknown(name)
  })
  return proxy
}
const changes = /^(create|drop|add|alter|change|rename|remove)(Table|Column|Ind|Foreign|Primary|Unique|Constraint|Check|Enum|Type|View|Trigger|NotNull|Null)/
const looksLikeSQL = /^\s*((alter|create|drop)\s+((or\s+replace|unique|temp|temporary|unlogged|materialized|constraint|event|foreign|text\s+search|access|recursive)\s+)*(table|index|view|type|schema|function|procedure|trigger|sequence|extension|policy|role|user|database|domain|publication|subscription|rule|aggregate|server|statistics|operator|collation|cast|language|configuration|dictionary|method|owned)|update|insert\s+into|delete\s+from|truncate|do\s+\$|comment\s+on|set\s+\w+\s*(=|to\s)|reindex|vacuum|refresh\s|with\s+\w+\s+as)\s/i
// What is not in the object is unknown.
const open = object => new Proxy(object, { get: (target, key) => key in target || typeof key === 'symbol' || key === 'then' ? target[key] : unknown(key) })
const unknownParent = name => new Proxy({}, { get: (_, key) => typeof key === 'symbol' ? undefined : unknown(key) })
// A loop that works in batches ends when no rows are left.
let asked = 0
const rows = () => host.ask('rows') && ++asked < 200
const isRunner = Symbol('runner')
const isClass = Symbol('class')
let currentRunner

const parseJSON = JSON.parse
JSON.parse = (value, revive) => {
  if (isUnknown(value) || String(value).includes('«')) return unknown('json')
  return parseJSON(value, revive)
}

// Statements. at is a place in the migration, from host.here().
function emit (sql, at) {
  sql = String(sql)
  if (sql.trim()) host.emit(sql, at ?? host.here(), '', state.open)
}
const cannotTell = (why, at) => host.emit('', at ?? host.here(), why, state.open)

// open: the tool holds a transaction open now.
const state = { transaction: true, wrapped: true, open: true, depth: 0 }
async function inTransaction (run) {
  // Inside the tool's own transaction this is only a savepoint.
  const own = !state.wrapped && state.depth === 0
  if (own) emit('BEGIN')
  state.depth++
  try {
    return await run()
  } finally {
    state.depth--
    if (own) emit('COMMIT')
  }
}

// An object whose known methods are given. Any other method is recorded as one
// that stablgo can't translate, instead of being left out. With chain, methods
// return the object itself if they have nothing else to say.
function strict (what, known, chain) {
  const proxy = new Proxy(known, {
    get (target, key, self) {
      if (key in target || typeof key === 'symbol' || key === 'then' || key === 'toJSON') {
        const value = target[key]
        if (typeof value !== 'function' || typeof key === 'symbol' || isUnknown(value) || /^[A-Z]|^(then|constructor|manager)$/.test(key)) return value
        return function (...args) {
          host.here()
          const result = value.apply(target, args)
          return chain && result === undefined ? proxy : result
        }
      }
      return (...args) => {
        cannotTell(`${what}.${key}()`)
        for (const f of args) if (typeof f === 'function' && !isUnknown(f)) f(self)
        return chain ? proxy : unknown(key, true)
      }
    }
  })
  return proxy
}

// Data statements that a query builder writes. Only the table, the columns and
// whether there is a condition matter; values become parameters.
const params = n => Array.from({ length: n }, (_, i) => '$' + (i + 1)).join(', ')
function insertSQL (table, rows) {
  const first = isUnknown(rows) ? {} : list(rows)[0] ?? {}
  const columns = isUnknown(first) ? [] : Object.keys(first)
  return columns.length ? `INSERT INTO ${table} (${idents(columns)}) VALUES (${params(columns.length)})` : `INSERT INTO ${table} SELECT $1`
}
function updateSQL (table, values, where) {
  const columns = isUnknown(values) || !isObject(values) ? [] : Object.keys(values)
  const set = columns.map((c, i) => `${ident(c)} = ${values[c]?.sql ?? '$' + (i + 1)}`).join(', ') || '"«column»" = $1'
  return `UPDATE ${table} SET ${set}${where}`
}
const whereOf = conditions => conditions.length ? ' WHERE ' + conditions.join(' AND ') : ''

// Packages and what Node has.
let folder // of the migration, once it has been read
const modules = {}
const slash = p => String(p).replace(/\\/g, '/')
function normalize (p) {
  const out = []
  for (const part of slash(p).split('/')) {
    if (part === '..' && out.length && out[out.length - 1] !== '..') out.pop()
    else if (part !== '.' && (part !== '' || out.length === 0)) out.push(part)
  }
  return out.join('/')
}
const absolute = p => /^(\/|[A-Za-z]:)/.test(p)
modules.path = {
  sep: '/',
  join: (...parts) => normalize(parts.join('/')),
  resolve: (...parts) => normalize(parts.reduce((all, p) => absolute(slash(p)) ? p : all + '/' + p, folder)),
  dirname: p => slash(p).replace(/\/[^/]*$/, ''),
  basename: (p, ext) => { const b = slash(p).split('/').pop(); return ext && b.endsWith(ext) ? b.slice(0, -ext.length) : b },
  extname: p => /\.[^./]*$/.exec(slash(p))?.[0] ?? '',
  relative: (a, b) => b,
  isAbsolute: p => absolute(slash(p))
}
function readSQL (name) {
  const content = String(name).includes('«') ? undefined : host.sqlFile(String(name))
  return content === undefined ? unknown(String(name).split(/[\\/]/).pop()) : content
}
const bufferOf = value => isUnknown(value) ? value : Object.assign(Object.create({ toString: () => value, trim: () => value.trim() }), { length: value.length })
modules.fs = {
  readFileSync: (name, options) => options ? readSQL(name) : bufferOf(readSQL(name)),
  existsSync: () => true,
  readFile: (name, options, done) => { done = done ?? options; done(null, typeof options === 'function' ? bufferOf(readSQL(name)) : readSQL(name)) },
  promises: { readFile: async (name, options) => options ? readSQL(name) : bufferOf(readSQL(name)) }
}
modules['fs/promises'] = modules.fs.promises
modules.url = { fileURLToPath: u => String(u).replace(/^file:\/\/(\/(?=[A-Za-z]:))?/, '') }
modules.util = { promisify: f => f === modules.fs.readFile ? modules.fs.promises.readFile : async (...args) => new Promise((resolve, reject) => f(...args, (e, v) => e ? reject(e) : resolve(v))), inspect: String, format: (...a) => a.join(' ') }
for (const m of Object.values(modules)) Object.assign(m, { default: m, __esModule: true })

function packageOf (name) {
  name = name.replace(/^node:/, '')
  if (modules[name]) return modules[name]
  if (name.startsWith('typeorm/')) return modules.typeorm
  if (/mikro-orm\b.*migrations/.test(name)) return modules['@mikro-orm/migrations']
  return unknown(name)
}

// The files of the project. One is run when something in it is needed.
const loaded = {}
let loading = 0
function requireFrom (from) {
  return name => {
    const path = host.resolve(from, name)
    return path ? fileOf(path).proxy : packageOf(name)
  }
}
function fileOf (path) {
  if (loaded[path]) return loaded[path]
  const file = loaded[path] = { path, info: undefined, exports: undefined }
  const info = () => { if (file.info === undefined) file.info = host.load(path) ?? null; return file.info }
  const all = () => {
    if (file.exports !== undefined) return file.exports.exports
    if (!info()) return (file.exports = { exports: unknown(path.split(/[\\/]/).pop()) }).exports
    const module = file.exports = { exports: {} }
    if (file.info.data !== '') module.exports = parseJSON(file.info.data)
    else {
      const run = host.run(path)
      loading++
      try {
        run.call(module.exports, module.exports, requireFrom(path), module, file.info.file, file.info.folder, async name => toES(requireFrom(path)(String(name))))
      } catch (e) {
        // Parts of an app may need more than there is here.
        if (folder === undefined) throw e
        file.failed = true
      } finally { loading-- }
    }
    return module.exports
  }
  const own = name => {
    const value = all()?.[name]
    return value === undefined && file.failed ? unknown(name) : value
  }
  file.get = name => {
    if (typeof name === 'symbol') return all()?.[name]
    if (name === '__esModule') return info() ? !!file.info.es || !!all()?.__esModule : true
    if (!info() || !file.info.es) return own(name)
    // The name may come from a file that this one only passes on.
    const owner = host.owner(path, name)
    return owner === path ? own(name) : owner ? fileOf(owner).get(name) : name === 'then' ? undefined : unknown(name)
  }
  file.all = all
  file.proxy = new Proxy(function () {}, {
    get: (_, name) => file.get(name),
    has: (_, name) => name in Object(all()),
    ownKeys: () => [...new Set(['prototype', ...Reflect.ownKeys(Object(all()))])],
    getOwnPropertyDescriptor: (target, name) => name === 'prototype' ? Reflect.getOwnPropertyDescriptor(target, name) : name in Object(all()) ? { value: file.get(name), enumerable: true, configurable: true } : undefined,
    apply: (_, self, args) => all().apply(self, args),
    construct: (_, args) => Reflect.construct(all(), args)
  })
  return file
}
// What esbuild calls to turn a module into an ES module, and for export *.
function toES (mod) {
  if (mod?.__esModule) return mod
  return new Proxy({}, { get: (_, name) => name === 'default' ? mod : mod?.[name], has: () => true })
}
const passOn = target => target
// Every condition of the migration goes through this one. It keeps its value,
// unless this run has to go the other way.
const __branch = (id, value, loop) => {
  const yes = !!value
  const way = host.branch(id, yes, loop)
  return way === yes ? value : way
}
// The same for what a loop goes through: a list that is empty without the rows
// of the database.
const __each = (id, values) => {
  const some = !Array.isArray(values) || values.length > 0
  return host.branch(id, some, true) && !some ? [unknown('row')] : values
}
// Decorators describe classes to a framework. Without it they change nothing,
// but those of TypeORM tell the names of tables and columns.
const names = Symbol('names')
function decorate (decorators, target, key, kind) {
  for (const d of decorators) {
    if (!d?.[names]) continue
    const of = kind ? target.constructor : target
    if (!Object.hasOwn(of, names)) of[names] = { columns: { ...of[names]?.columns } }
    if (kind) of[names].columns[key] = d[names].name ?? of[names].columns[key] ?? key
    else of[names].table = d[names].name ?? snake(of.name)
  }
  return kind ? undefined : target
}
const snake = name => name.replace(/([A-Z])([A-Z])([a-z])/g, '$1_$2$3').replace(/([a-z0-9])([A-Z])/g, '$1_$2').toLowerCase()

const quiet = () => {}
var console = new Proxy({}, { get: () => quiet })
var process = { env: new Proxy({}, { get: (_, key) => typeof key === 'symbol' ? undefined : unknown(key), has: () => true }), cwd: () => folder, argv: [], nextTick: f => { Promise.resolve().then(f) }, on: quiet, stdout: { write: quiet }, exit: quiet, platform: 'linux', version: 'v24.0.0', versions: { node: '24.0.0' }, hrtime: () => [0, 0], memoryUsage: () => ({}) }
var setTimeout = (f, _, ...args) => { Promise.resolve().then(() => f(...args)); return 0 }
var setImmediate = setTimeout
var setInterval = () => 0
var clearTimeout = quiet
var clearInterval = quiet
var globalThis = this
for (const name of ['Buffer', 'fetch', 'crypto', 'URL', 'URLSearchParams', 'TextEncoder', 'TextDecoder', 'AbortController', 'performance', 'structuredClone', 'Intl']) if (!(name in this)) this[name] = unknown(name)
var global = this
