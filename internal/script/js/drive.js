// Finds the migration in a module and runs its "up".
function runMigration (path, tool) {
  const loaded = fileOf(path).all()
  folder = slash(path).replace(/\/[^/]*$/, '')
  const seen = new Set()
  const ups = []
  const settings = [loaded?.config, loaded?.default?.config]
  const look = value => {
    if (value === undefined || value === null || seen.has(value) || isUnknown(value)) return
    seen.add(value)
    if (typeof value === 'function') {
      if (typeof value.prototype?.up === 'function') {
        const m = new value(unknown('driver'), unknown('config'))
        ups.push(m instanceof Migration ? { m, tool: 'mikro-orm' } : { m, tool })
      }
    } else if (typeof value === 'object' && typeof value.up === 'function') ups.push({ m: value, tool })
  }
  look(loaded); look(loaded?.default)
  if (isObject(loaded)) for (const value of Object.values(loaded)) look(value)
  if (ups.length === 0) return host.found('')

  const has = key => /^(create|drop|add|change|rename|update|clear)[A-Z]/.test(key)
  const run = async ({ m, tool }) => {
    host.found(tool)
    if (settings.some(c => c?.transaction === false) || m.transaction === false || m.useTransaction === false || m.isTransactional?.() === false) state.transaction = false
    state.wrapped = state.open = state.transaction && tool !== 'sequelize'
    if (tool === 'typeorm') {
      currentRunner = typeormRunner()
      // Some projects hand the runner over inside a context of their own.
      const given = new Proxy(currentRunner, {
        get (target, key) {
          if (key === 'queryRunner') return target
          if (key in target || typeof key === 'symbol' || key === 'then' || has(key)) return target[key]
          if (key === 'context' || /^(get|load|is|has|find|on)/.test(key)) return unknown(key)
          return new Proxy(unknown(key), { apply (f, self, args) { if (self === given) cannotTell(`queryRunner.${key}()`); return Reflect.apply(f, self, args) } })
        }
      })
      return m.up(given)
    }
    if (tool === 'knex') { currentRunner = knexClient(); return m.up(currentRunner, Promise) }
    if (tool === 'kysely') { currentRunner = kyselyClient(); return m.up(currentRunner) }
    if (tool === 'sequelize') {
      currentRunner = sequelizeInterface()
      const both = new Proxy(currentRunner, { get: (target, key) => key === 'context' || key === 'queryInterface' ? target : key === 'Sequelize' ? Sequelize : target[key] })
      return m.up(both, Sequelize)
    }
    if (tool === 'node-pg-migrate') { currentRunner = pgMigrate(); return m.up.length > 1 ? new Promise(resolve => m.up(currentRunner, resolve)) : m.up(currentRunner) }
    if (tool === 'mikro-orm') {
      const result = await m.up()
      for (const q of m.getQueries()) emit(q.sql, q.at)
      return result
    }
  }
  const all = async () => { for (const up of ups) await run(up) }
  all().then(() => host.done(''), e => host.done(String(e?.message ?? e), String(e?.stack ?? '')))
}
