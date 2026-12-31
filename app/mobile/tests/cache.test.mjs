import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { stripTypeScriptTypes } from 'node:module'
import test from 'node:test'

const code = readFileSync(new URL('../src/lib/cache.ts', import.meta.url), 'utf8')
const schema = readFileSync(new URL('../src/lib/cacheDatabase.ts', import.meta.url), 'utf8')
  .match(/execAsync\(`([\s\S]+?)`\)/)[1]
const moduleURL = text => 'data:text/javascript;base64,' + Buffer.from(text).toString('base64')

function openCache(file, instance) {
  const database = moduleURL(`
    import { DatabaseSync } from 'node:sqlite'
    export async function openCacheDatabase() {
      const db = new DatabaseSync(${JSON.stringify(file)})
      db.exec(${JSON.stringify(schema)})
      const statements = {
        runAsync: async (sql, ...args) => db.prepare(sql).run(...args),
        getFirstAsync: async (sql, ...args) => db.prepare(sql).get(...args),
      }
      return { ...statements, withExclusiveTransactionAsync: async work => {
        db.exec('BEGIN IMMEDIATE')
        try {
          await work(statements)
          db.exec('COMMIT')
        } catch (error) {
          db.exec('ROLLBACK')
          throw error
        }
      }}
    }
  `)
  return import(moduleURL(stripTypeScriptTypes(code.replace("'./cacheDatabase'", JSON.stringify(database))) + '\n// ' + instance))
}

test('SQLite restores the latest formal window with its cursor and removes the former credential scope', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'oneagent-mobile-cache-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = join(dir, 'cache.sqlite')
  const first = await openCache(file, 'initial')
  const events = Array.from({ length: 230 }, (_, index) => ({
    type: 'assistant', text: String(index), ts: '2026-11-20T10:00:00Z',
  }))
  const session = 'mac:codex:session'
  const key = first.historyKey(session, 'full')
  first.activateCache('original')
  first.writeCache('original', 'sessions', { total: 1, sessions: [{ native_id: 'session' }] })
  const checkpoint = { cursor: 570, count: 230, first: 'id', digest: 'digest' }
  first.saveConversation('original', session, 'full', {
    transcript: { session, status: 'completed', next_cursor: 570, events, checkpoint },
  })
  first.saveConversation('original', session, 'chat', {
    transcript: { session, status: 'completed', next_cursor: 570, events: events.slice(0, 25), checkpoint },
  })
  await first.readCache('original', 'history', key)

  const resumed = await openCache(file, 'restart')
  const window = await resumed.readCache('original', 'history', key)
  assert.equal(window.transcript.events.length, 200)
  assert.equal(window.transcript.events[0].text, '30')
  assert.equal(window.transcript.next_cursor, 570)
  assert.equal(window.transcript.checkpoint, undefined)
  const chat = await resumed.readCache('original', 'history', first.historyKey(session, 'chat'))
  assert.deepEqual(chat.transcript.checkpoint, checkpoint)
  assert.equal((await resumed.readCache('original', 'sessions')).total, 1)
  assert.equal(await resumed.readCache('new-token', 'history', key), undefined)

  await resumed.clearCache('original')
  resumed.writeCache('original', 'sessions', { total: 2, sessions: [] })
  assert.equal(await first.readCache('original', 'sessions'), undefined)
  assert.equal(await first.readCache('original', 'history', key), undefined)
})

test('revoking a session deletes only that session result summaries and patch pages', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'oneagent-mobile-results-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const db = await openCache(join(dir, 'cache.sqlite'), 'results')
  db.activateCache('scope')
  const session = 'mac:codex:session'
  const summaryKey = JSON.stringify(session) + ':["turn"]'
  const patchKey = JSON.stringify(session) + ':["turn","v1","file",0]'
  const otherKey = JSON.stringify(session + '-other') + ':["turn"]'
  db.writeCache('scope', 'result', { version: 'v1' }, summaryKey, 10)
  db.writeCache('scope', 'review', { patch: '+new' }, patchKey, 10)
  db.writeCache('scope', 'result', { version: 'v2' }, otherKey, 10)
  assert.deepEqual(await db.readCache('scope', 'review', patchKey), { patch: '+new' })
  db.deleteResultCache('scope', session)
  assert.equal(await db.readCache('scope', 'result', summaryKey), undefined)
  assert.equal(await db.readCache('scope', 'review', patchKey), undefined)
  assert.deepEqual(await db.readCache('scope', 'result', otherKey), { version: 'v2' })
})
