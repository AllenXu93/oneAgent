import { prepareAlerts } from './assistant-alerts.js'
import { operationReader } from './assistant-operations.js'
import { readingView, preview } from './assistant-reading.js'
import { label, prepareOverview } from './assistant-overview.js'
import { display } from './format.js'
import { randomUUID, createHash } from 'node:crypto'
import { createServer } from 'node:http'
import { connect } from 'node:net'
import { dirname, isAbsolute } from 'node:path'
import { lstatSync, mkdirSync, unlinkSync } from 'node:fs'
import { check, UserError } from './errors.js'

const valid = (id) => typeof id === 'string' && /^[a-zA-Z0-9_-]{8,100}$/.test(id)
const bounded = (value) => (value.length > 12000 ? value.slice(0, 12000) + '\n…（已截断）' : value)

function messageKind(id) {
  if (id.startsWith('agent/')) return 'agent'
  if (id.startsWith('watch:goal:')) return 'goal'
  if (id.startsWith('watch:')) return 'watch'
  if (id.startsWith('timer:')) return 'timer'
  return 'user'
}

function snapshotMessage(bot, { answer, ahead, ...item }, thread) {
  const base = { ...item, kind: messageKind(item.id) }
  if (answer === null) {
    const state = bot.pendingState(item.id, ahead)
    const reply = state.stage + (ahead ? '，前面还有 ' + ahead + ' 条' : '')
    return { ...base, ...state, reply }
  }
  // An unreadable legacy row must not break the whole page or expose internals.
  const failure = { ...base, pending: false, status: 'failed', reply: '无法读取这条回复，请核对消息记录。' }
  try {
    const result = JSON.parse(answer)
    if (result.error != null) {
      const error = result.error
      if (
        typeof error !== 'string' ||
        !error.trim() ||
        /[\r\n]|bearer\s|api[_-]?key|authorization:|token=/i.test(error)
      )
        return { ...failure, reply: '执行失败，请检查服务配置或网络。' }
      return { ...failure, reply: bounded(error) }
    }
    const reply = bounded(display(result, item.text))
    const reading = readingView(reply, item.text)
    const watch =
      base.kind === 'watch' &&
      typeof result.watchRef === 'string' &&
      /^[^\s/]+:[\w-]+:[^/:\s]+$/.test(result.watchRef)
    // Old watch messages retain the identified turn in the local event log.
    // Never take a navigation target from generated text.
    let turn
    if (watch) {
      const seq = Number(base.id.slice('watch:'.length))
      if (Number.isSafeInteger(seq)) {
        const row = bot.engine.sql('SELECT body FROM feed WHERE id=? AND thread=?').get(seq, thread)
        try {
          const event = JSON.parse(row?.body || '{}')
          if (event.ref === result.watchRef && typeof event.turn === 'string') turn = event.turn
        } catch {
          /* an unreadable old event cannot prevent rendering */
        }
      }
    }
    return {
      ...base,
      pending: false,
      status: 'completed',
      reply,
      ...(reading && { reading }),
      ...(base.kind === 'timer' && Array.isArray(result.sources) && { sources: result.sources.slice(0, 8) }),
      ...(watch && { sources: [{ ref: result.watchRef, ...(turn && { turn_id: turn }) }] }),
    }
  } catch {
    return failure
  }
}

// One owner per store. Only server-created threads are addressable.
export function assistant(bot, settings) {
  check(bot.shared && !bot.control, '助理需要只读实例')
  const e = bot.engine
  bot.db.exec(`
    CREATE TABLE IF NOT EXISTS assistant_threads(
      id TEXT PRIMARY KEY, request TEXT UNIQUE, title TEXT, updated INTEGER, archived INTEGER DEFAULT 0);
    CREATE TABLE IF NOT EXISTS assistant_workspaces(
      thread TEXT PRIMARY KEY, cwd TEXT NOT NULL, all_sessions INTEGER NOT NULL, payload TEXT NOT NULL);
    CREATE INDEX IF NOT EXISTS inbox_thread ON inbox(thread);
    CREATE INDEX IF NOT EXISTS assistant_pending ON inbox(thread) WHERE answer IS NULL;
    CREATE INDEX IF NOT EXISTS assistant_live_runs ON agent_runs(thread,state) WHERE ended IS NULL;
    CREATE INDEX IF NOT EXISTS assistant_thread_due ON assistant_jobs(thread,due);
    CREATE TABLE IF NOT EXISTS assistant_times(id TEXT PRIMARY KEY, at INTEGER);
    CREATE TRIGGER IF NOT EXISTS assistant_time AFTER INSERT ON inbox BEGIN
      INSERT INTO assistant_times VALUES(NEW.id,CAST(unixepoch('subsec')*1000 AS INTEGER));
      UPDATE assistant_threads SET updated=CAST(unixepoch('subsec')*1000 AS INTEGER),
        title=CASE WHEN title='' THEN substr(trim(NEW.text),1,40) ELSE title END WHERE id=NEW.thread;
    END;
    CREATE TRIGGER IF NOT EXISTS assistant_reply AFTER UPDATE OF answer ON inbox BEGIN
      UPDATE assistant_threads SET updated=CAST(unixepoch('subsec')*1000 AS INTEGER) WHERE id=NEW.thread;
    END;`)
  const alerts = prepareAlerts(e)
  const setAvatar = (thread, avatar) => {
    check(Number.isInteger(avatar) && avatar >= 1 && avatar <= 36, '头像编号无效')
    e.sql('INSERT OR REPLACE INTO assistant_identity VALUES(?,?)').run(thread, avatar)
  }
  const profiles = bot.profiles
  if (profiles)
    for (const { id } of e.sql('SELECT id FROM assistant_threads').all()) {
      try {
        profiles.ensure(id)
      } catch {
        console.warn('一个助理的工作目录不可用，请检查权限。')
      }
    }
  const operations = operationReader(bot)
  const overview = prepareOverview(e)
  return ({ op, thread_id: thread, id, text, before, config, profile, avatar, after, scope, cwd = "", all_sessions = false, host_id }) => {
    if (scope && op === 'open') check(scope === alerts().scope, '提醒来自另一个助理服务')
    if (op === 'save') settings.save(config)
    const base = { name: settings.name, enabled: settings.enabled, threads: [], messages: [], thread_id: '' }
    if (host_id) {
      const cfg = settings.read()
      base.model = cfg.model
      base.model_ready = cfg.key_set
    }
    if (op === 'models') {
      check(host_id, '请在本机检查模型')
      return settings.models(config).then(models => ({ ...base, models }))
    }
    if (op === 'settings' || op === 'save') return { ...base, settings: settings.read() }
    if (!settings.enabled) return base
    if (op === 'notifications') return { ...base, alerts: alerts(after, scope) }
    if (op === 'create') {
      check(valid(id), '新建请求缺少标识')
      check(
        text == null || (typeof text === 'string' && text.trim().length <= 80 && !/[\r\n]/.test(text)),
        '助理名称最多 80 字',
      )
      thread = e.tx(() => {
        check(typeof cwd === 'string' && (!cwd || isAbsolute(cwd)) && typeof all_sessions === 'boolean', '无效的工作目录')
        const payload = createHash('sha256').update(JSON.stringify([cwd, all_sessions, text, avatar, profile?.body])).digest('hex')
        const existing = e.sql('SELECT a.id,w.payload FROM assistant_threads a LEFT JOIN assistant_workspaces w ON w.thread=a.id WHERE a.request=?').get(id)
        if (existing) {
          if (host_id) check(existing.payload === payload, '新建请求与原始内容不符')
          return existing.id
        }
        const idNew = randomUUID()
        setAvatar(idNew, avatar ?? 1 + Math.floor(Math.random() * 36))
        profiles?.ensure(idNew)
        if (profile?.body) {
          check(profiles && profile.file === 'agent.md', '角色文件无效')
          profiles.save(idNew, { ...profiles.read(idNew, 'agent.md'), body: profile.body })
        }
        e.sql('INSERT INTO assistant_threads(id,request,title,updated) VALUES(?,?,?,?)').run(
          idNew,
          id,
          text?.trim() || '新助理',
          Date.now(),
        )
        e.sql('INSERT INTO assistant_workspaces VALUES(?,?,?,?)').run(idNew, cwd, Number(all_sessions), payload)
        return idNew
      })
    }
    let messages = [],
      more = false
    if (op !== 'list') {
      const current = valid(thread) && e.sql('SELECT * FROM assistant_threads WHERE id=?').get(thread)
      check(current, '会话不存在，请刷新列表')
      switch (op) {
        case 'profile':
        case 'save_profile': {
          check(profiles && profile && typeof profile === 'object', '当前服务未启用助理目录')
          const versionedProfile = (value) => {
            if (!host_id || profile.file !== 'agent.md') return value
            const identity = e.sql('SELECT title,avatar FROM assistant_threads JOIN assistant_identity ON id=thread WHERE id=?').get(thread)
            return { ...value, version: createHash('sha256').update(JSON.stringify([value.version,identity])).digest('hex') }
          }
          if (op === 'save_profile') {
            const previous = profiles.read(thread, profile.file)
            if (host_id) check(versionedProfile(previous).version === profile.version, '助理已被更新，请重新打开后编辑。')
            check(!current.archived, '请先恢复助理')
            e.tx(() => {
              if (text !== undefined) {
                check(
                  profile.file === 'agent.md' &&
                    typeof text === 'string' &&
                    text.trim() &&
                    text.trim().length <= 80 &&
                    !/[\r\n]/.test(text),
                  '请输入 1–80 字的名称',
                )
                e.sql('UPDATE assistant_threads SET title=? WHERE id=?').run(text.trim(), thread)
              }
              if (avatar !== undefined) setAvatar(thread, avatar)
              profiles.save(thread, host_id ? { ...profile, version: previous.version } : profile)
            })
          }
          return { ...base, thread_id: thread, profile: versionedProfile(profiles.read(thread, profile.file)) }
        }
        case 'send':
          check(valid(id), '缺少消息标识')
          check(!current.archived, '请先恢复会话')
          Promise.resolve(bot.post({ thread, id, text })).catch(() =>
            console.error('助理消息写入异常，请重启恢复'),
          )
          break
        case 'archive':
        case 'restore':
          e.sql('UPDATE assistant_threads SET archived=? WHERE id=?').run(Number(op === 'archive'), thread)
          break
        case 'rename':
          check(typeof text === 'string' && text.trim() && text.length <= 80, '请输入 1–80 字的标题')
          e.sql('UPDATE assistant_threads SET title=? WHERE id=?').run(text.trim(), thread)
          break
        case 'create':
        case 'open':
          break
        default:
          throw new UserError('未知操作')
      }
      if (['open', 'send', 'create'].includes(op)) {
        base.overview = overview(thread)
        const items = bot.memory
          .list(thread)
          .map((n) => ({ id: n.id, label: label(n.text, '私人记忆', 96), state: 'saved' }))
        if (profiles) {
          try {
            const note = profiles.read(thread, 'memory.md').body.trim()
            if (note) items.unshift({ id: 'memory.md', label: label(note, '长期记忆', 96), state: 'saved' })
          } catch {
            items.unshift({ id: 'memory.md', label: '无法读取记忆文件', state: 'failed' })
          }
        }
        // A missing group becomes { count: 0, items: null } through the Go
        // gateway. Keep even empty previews iterable for installed clients.
        base.overview.runs ??= { count: 0, items: [] }
        base.overview.memories = { count: items.length, items: items.slice(0, 5) }
      }
      const rows = e
        .sql(
          `SELECT i.rowid AS seq,i.id,i.text,i.answer,coalesce(t.at,0) AS at,
        CASE WHEN i.answer IS NULL THEN (SELECT count(*) FROM inbox p
          WHERE p.thread=i.thread AND p.answer IS NULL AND p.rowid<i.rowid) END AS ahead
        FROM inbox i LEFT JOIN assistant_times t ON t.id=i.id
        WHERE i.thread=? AND i.rowid<? ORDER BY i.rowid DESC LIMIT 21`,
        )
        .all(
          thread,
          op === 'open' && Number.isSafeInteger(before) && before > 0 ? before : Number.MAX_SAFE_INTEGER,
        )
      more = rows.length > 20
      messages = rows
        .slice(0, 20)
        .reverse()
        .map((row) => {
          const message = snapshotMessage(bot, row, thread)
          return { ...message, ...operations(thread, row) }
        })
    }
    const threads = e
      .sql(
        `WITH live AS (
        SELECT thread, sum(state IN ('queued','running')) AS active_runs, sum(state='waiting') AS waiting_runs
        FROM agent_runs WHERE ended IS NULL GROUP BY thread
      )
      SELECT a.id,a.title,a.updated,a.archived,b.cwd,b.all_sessions, (SELECT avatar FROM assistant_identity WHERE thread=a.id) AS avatar,
        (SELECT substr(CASE WHEN json_valid(i.answer) THEN json_extract(i.answer,'$.reply') END,1,250)
          FROM inbox i WHERE i.thread=a.id ORDER BY i.rowid DESC LIMIT 1) AS preview,
        (SELECT count(*) FROM goals g WHERE g.thread=a.id AND g.state IN ('blocked','review','failed','uncertain')) AS attention,
        (SELECT count(*) FROM session_todos d WHERE d.thread=a.id AND d.done=0 AND NOT EXISTS(SELECT 1 FROM goals g WHERE g.id=d.goal AND g.state IN ('done','cancelled'))) AS todo_count,
        (SELECT count(*) FROM watches w WHERE w.thread=a.id AND w.active=1) AS watch_count,
        (SELECT min(j.due) FROM assistant_jobs j LEFT JOIN alarm_links l ON l.job=j.id WHERE j.thread=a.id AND l.paused IS NULL) AS next_alarm,
        coalesce(live.active_runs,0) AS active_runs, coalesce(live.waiting_runs,0) AS waiting_runs,
        EXISTS(SELECT 1 FROM inbox WHERE thread=a.id AND answer IS NULL) AS pending
      FROM assistant_threads a LEFT JOIN assistant_workspaces b ON b.thread=a.id LEFT JOIN live ON live.thread=a.id
      ORDER BY a.archived, a.updated DESC, a.rowid DESC`,
      )
      .all()
      .map(({cwd, all_sessions, ...t}) => ({ ...t, ...(host_id && {cwd:cwd || '', all_sessions:!!all_sessions}), preview: preview(t.preview), archived: !!t.archived, pending: !!t.pending }))
    return { ...base, threads, thread_id: op === 'list' ? '' : thread, messages, more }
  }
}

export async function serveAssistant(bot, path, owner, settings, prepared) {
  check(isAbsolute(path) && /^[a-zA-Z0-9_.-]{1,64}$/.test(owner), '请检查助理 socket 绝对路径和 BOT_OWNER')
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 })
  const privateFile = (file) => file.uid === process.getuid() && !(file.mode & 0o077)
  const dir = lstatSync(dirname(path))
  check(dir.isDirectory() && privateFile(dir), '请使用本用户专用目录 (0700)')
  const previous = lstatSync(path, { throwIfNoEntry: false })
  if (previous) {
    check(previous.isSocket() && privateFile(previous), '无效的助理 socket')
    const stale = await new Promise((resolve) => {
      const client = connect(path, () => {
        client.destroy()
        resolve(false)
      })
      client.on('error', (err) => resolve(err.code === 'ECONNREFUSED'))
    })
    check(stale, '助理 socket 已占用')
    unlinkSync(path)
  }
  const handle = prepared ?? assistant(bot, settings)
  const app = createServer(async (req, res) => {
    res.setHeader('Content-Type', 'application/json')
    try {
      if (req.method !== 'POST' || req.url !== '/assistant' || req.headers['x-assistant-owner'] !== owner)
        return res.writeHead(403).end('{}')
      let data = ''
      for await (const chunk of req.setEncoding('utf8')) {
        data += chunk
        check(data.length <= 65536, '请求太大')
      }
      res.end(JSON.stringify(await handle(JSON.parse(data))))
    } catch (err) {
      if (err instanceof UserError) res.writeHead(400).end(JSON.stringify({ error: err.message }))
      else res.writeHead(500).end('{}')
    }
  })
  await new Promise((resolve, reject) => app.once('error', reject).listen(path, resolve))
  return app
}
