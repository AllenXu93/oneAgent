import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, readFileSync, existsSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { spawnSync } from 'node:child_process'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'

for (const mode of ['result', 'wait', 'effect', 'answer', 'question', 'received'])
  test('SIGKILL and two cold restarts: ' + mode, () => {
    const dbPath = join(mkdtempSync(join(tmpdir(), 'runtime-')), 'db')
    const launch = (m) =>
      spawnSync(
        process.execPath,
        [fileURLToPath(new URL('../integration/runtime-crash.js', import.meta.url)), dbPath, m],
        { timeout: 5000, encoding: 'utf8' },
      )
    const crash = launch(mode)
    assert.equal(crash.signal, 'SIGKILL', crash.stderr)
    for (let i = 0; i < 2; i++) {
      const boot = launch('boot')
      assert.equal(boot.status, 0, boot.stderr)
    }
    const db = new DatabaseSync(dbPath)
    const log = existsSync(dbPath + '.log') ? readFileSync(dbPath + '.log', 'utf8').trim() : ''
    assert.equal(db.prepare('SELECT count(*) n FROM inbox WHERE answer IS NULL').get().n, 0)
    assert.equal(db.prepare('SELECT count(*) n FROM agent_waits').get().n, 0)
    if (mode === 'result') {
      assert.equal(log, 'child\nnotice 1')
      assert.equal(db.prepare('SELECT count(*) n FROM feed').get().n, 1)
      assert.equal(db.prepare('SELECT state FROM agent_runs').get().state, 'completed')
      assert.ok(db.prepare('SELECT consumed FROM agent_mail').get().consumed)
    } else if (mode === 'received') {
      assert.equal(log, 'child\nhistory\nnotice 0')
      assert.equal(db.prepare('SELECT count(*) n FROM agent_delivery').get().n, 1)
      assert.ok(db.prepare('SELECT consumed FROM agent_mail').get().consumed)
      assert.equal(db.prepare('SELECT count(*) n FROM feed').get().n, 0)
    } else if (mode === 'question') {
      assert.equal(
        db.prepare("SELECT count(*) n FROM agent_mail WHERE recipient='main' AND consumed IS NOT NULL").get()
          .n,
        2,
      )
      assert.equal(db.prepare('SELECT state FROM agent_runs').get().state, 'completed')
      assert.equal(log.split('\n').filter((line) => line === 'child').length, 2)
    } else if (mode === 'wait') {
      assert.equal(log, 'child\nrestored ready')
      assert.equal(db.prepare('SELECT state FROM agent_runs').get().state, 'uncertain')
    } else {
      assert.equal(log, mode === 'effect' ? 'write' : '')
      assert.match(
        db.prepare('SELECT answer FROM inbox').get().answer,
        mode === 'effect' ? /未知/ : /finished/,
      )
    }
    db.close()
  })
