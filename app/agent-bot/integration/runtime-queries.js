// Run with node integration/runtime-queries.js. No profile, file store or network.
// Replay actual scheduler SQL against the same history with and without the
// additive indexes. Timings are observations, not portable pass thresholds.
import assert from 'node:assert/strict'
import { Bot } from '../src/bot.js'

const bot = new Bot({ api: { endpoint: 'synthetic' }, dbPath: ':memory:' })
const { db, agents, board, engine, observer } = bot
const queries = new Map()
for (const owner of [board, engine]) {
  const sql = owner.sql.bind(owner)
  owner.sql = (statement) => {
    const stmt = sql(statement)
    for (const method of ['get', 'all', 'run']) {
      const execute = stmt[method].bind(stmt)
      stmt[method] = (...args) => {
        queries.set(statement, args)
        return execute(...args)
      }
    }
    return stmt
  }
}
agents.execute = async () => ({ reply: 'done' })
agents.start('t', 'test', 'once', { goal: 'synthetic' })
await board.drain()
agents.collect('t', 'test')
agents.ack('t', 'test')
bot.pump()
observer.deliver({
  thread: 't',
  ref: 'm:codex:id',
  start: 50000,
  target: JSON.stringify({ target: 'm:codex:id', machine: 'm', engine: 'codex' }),
})
db.exec(`
  CREATE TEMP TABLE ids AS WITH RECURSIVE n(i) AS (
    SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<50000
  ) SELECT i FROM n;
  INSERT INTO finished SELECT 'm:codex:id',cast(i AS TEXT),'completed',i FROM ids;
  INSERT INTO agent_mail(thread,run,recipient,kind,body,token,consumed)
    SELECT 't',i+1,'main','result','done','result',1 FROM ids;
  INSERT INTO goals(thread,goal,state,updated) SELECT 't','completed','done',i FROM ids;
`)
const cases = {
  finished_cursor: 'SELECT * FROM finished',
  agent_pending: 'SELECT DISTINCT thread FROM agent_mail',
  agent_claim: 'UPDATE agent_mail SET consumed',
  goals_ready: 'SELECT * FROM goals g WHERE state',
  agent_recipient: 'SELECT seq,kind,body,reply FROM agent_mail WHERE run=',
}
function measure(prefix) {
  const [sql, args] = [...queries].find(([statement]) => statement.startsWith(prefix))
  const plan = db
    .prepare('EXPLAIN QUERY PLAN ' + sql)
    .all(...args)
    .map((r) => r.detail)
    .join(' / ')
  const stmt = db.prepare(sql)
  const start = performance.now()
  for (let i = 0; i < 40; i++) stmt.all(...args)
  return { plan, ms: (performance.now() - start).toFixed(2) }
}
for (const [index, prefix] of Object.entries(cases)) {
  const after = measure(prefix)
  assert.ok(after.plan.includes(index), after.plan)
  db.exec('BEGIN; DROP INDEX ' + index)
  const before = measure(prefix)
  db.exec('ROLLBACK')
  console.log(index, before.ms, '->', after.ms, 'ms / 40', after.plan)
}
db.close()
