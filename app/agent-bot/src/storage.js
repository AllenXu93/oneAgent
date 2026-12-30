import { DatabaseSync } from 'node:sqlite'
import { existsSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { check, hash } from './gateway.js'

export function databasePath(dir, api, env) {
  const key = parts => join(dir, hash(JSON.stringify(parts)) + '.sqlite')
  const path = key([api.endpoint, env.BOT_OWNER || 'personal'])
  if (env.BOT_DB) return env.BOT_DB
  if (existsSync(path)) return path
  const legacy = key([api.endpoint, api.targets, env.BOT_OWNER])
  // Never copy a live database or leave two independently runnable copies.
  if (existsSync(legacy)) return legacy
  check(!readdirSync(dir).some(name => name.endsWith('.sqlite')),
    '已有其他数据库，请用 BOT_DB 指定原库路径或明确选择新库')
  return path
}

export function atomic(db, fn) {
  db.exec('BEGIN IMMEDIATE')
  try {
    const result = fn()
    db.exec('COMMIT')
    return result
  } catch (err) {
    db.exec('ROLLBACK')
    throw err
  }
}

export function openStore(path, endpoint, owner) {
  const db = new DatabaseSync(path)
  try {
    // One host per database. SQLite releases the file lock on process death.
    db.exec(`PRAGMA busy_timeout=250; PRAGMA locking_mode=EXCLUSIVE;
      PRAGMA journal_mode=DELETE; PRAGMA synchronous=FULL;
      BEGIN EXCLUSIVE; COMMIT;`)
    const version = db.prepare('PRAGMA user_version').get().user_version
    check(version <= 1, '数据库版本过新')
    if (!version) {
      const legacy = db.prepare("SELECT 1 FROM sqlite_master WHERE type='table' AND name='tasks'").get()
      if (legacy) db.prepare('VACUUM INTO ?').run(path + '.pre-p0-' + Date.now())
      atomic(db, () => migrate(db, endpoint, owner))
    }
    const meta = db.prepare('SELECT * FROM instance').get()
    check(meta.endpoint === endpoint && meta.owner === owner, '数据库与 Gateway 或 BOT_OWNER 不匹配')
    return db
  } catch (err) {
    db.close()
    throw err
  }
}

// v0 tasks are retained as individual attempts. Each P0 ticket has a single
// immutable step. Its stage is derived from the latest attempt and acceptance.
function migrate(db, endpoint, owner) {
  db.exec(`
    CREATE TABLE instance(endpoint TEXT, owner TEXT);
    CREATE TABLE IF NOT EXISTS inbox(id TEXT PRIMARY KEY, thread TEXT, text TEXT, answer TEXT);
    ALTER TABLE inbox ADD COLUMN reply_to TEXT;
    ALTER TABLE inbox ADD COLUMN ticket INTEGER;
    CREATE TABLE IF NOT EXISTS tasks(code TEXT PRIMARY KEY, thread TEXT, plan TEXT,
      expires INTEGER, request TEXT UNIQUE, state TEXT, receipt TEXT);
    ALTER TABLE tasks ADD COLUMN ticket INTEGER;
    ALTER TABLE tasks ADD COLUMN attempt INTEGER DEFAULT 1;
    ALTER TABLE tasks ADD COLUMN scope TEXT;
    ALTER TABLE tasks ADD COLUMN confirmation TEXT;
    ALTER TABLE tasks ADD COLUMN reason TEXT;
    CREATE UNIQUE INDEX attempt_no ON tasks(ticket,attempt);
    CREATE INDEX by_state ON tasks(state);
    CREATE TABLE tickets(id INTEGER PRIMARY KEY, thread TEXT, parent INTEGER, accepted INTEGER);
    CREATE INDEX by_thread ON tickets(thread,id);
    CREATE TABLE audit(id INTEGER PRIMARY KEY, request TEXT, at INTEGER, state TEXT, reason TEXT);
    CREATE INDEX by_request ON audit(request,id);
    CREATE TABLE IF NOT EXISTS feed(id INTEGER PRIMARY KEY, thread TEXT, body TEXT);
    ALTER TABLE feed ADD COLUMN event TEXT;
    CREATE UNIQUE INDEX delivery ON feed(thread,event);
    CREATE TABLE IF NOT EXISTS cursor(endpoint TEXT PRIMARY KEY, pos INTEGER);
    CREATE TABLE IF NOT EXISTS finished(ref TEXT, turn TEXT, status TEXT, PRIMARY KEY(ref,turn));
    ALTER TABLE finished ADD COLUMN seq INTEGER DEFAULT 0;
    CREATE TABLE watches(id INTEGER PRIMARY KEY, thread TEXT, ref TEXT, turn TEXT,
      start INTEGER, target TEXT, managed TEXT, active INTEGER DEFAULT 1);
    CREATE UNIQUE INDEX live_watch ON watches(thread,ref,turn) WHERE active=1;
    INSERT INTO tickets(id,thread) SELECT rowid,thread FROM tasks;
    UPDATE tasks SET ticket=rowid;
    UPDATE tasks SET state='revoked',reason='migration' WHERE state='pending';
    UPDATE inbox SET answer='{"error":"旧版本消息中断，请查看 /tasks"}' WHERE answer IS NULL;
    PRAGMA user_version=1;
  `)
  db.prepare('INSERT INTO instance VALUES(?,?)').run(endpoint, owner)
  for (const task of db.prepare('SELECT * FROM tasks').all()) {
    db.prepare('UPDATE tasks SET code=? WHERE request=?').run(hash(task.code), task.request)
    db.prepare('INSERT INTO audit(request,at,state,reason) VALUES(?,?,?,?)')
      .run(task.request, Date.now(), task.state, 'migration')
  }
}
