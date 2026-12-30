import { check, UserError } from '../errors.js'

const closed = ['done', 'cancelled']
const states = {
  queued: '排队中',
  running: '执行中',
  waiting: '等待跟进',
  blocked: '需要回答',
  review: '待验收',
  failed: '失败',
  uncertain: '中断待核对',
  dependent: '等待前置任务',
  done: '已验收',
  cancelled: '已取消',
}
const valid = (s) => typeof s === 'string' && /^[\w:@.-]{1,180}$/.test(s)
const idOf = (n) => 'G' + n
const trim = (s, n = 4000) =>
  String(s || '')
    .trim()
    .slice(0, n)

// Owned by a single process with an exclusive SQLite connection. All durable
// decisions and local outbox writes are synchronous. Workers run after commit.
export class TaskBoard {
  active = new Map()
  constructor({ db, worker, concurrency = 3, enabled = () => true, publish = () => {}, hooks }) {
    check(Number.isInteger(concurrency) && concurrency >= 1 && concurrency <= 16, '并发数限 1–16')
    Object.assign(this, { db, worker, concurrency, enabled, publish, hooks })
    db.exec(`CREATE TABLE IF NOT EXISTS goals(
      id INTEGER PRIMARY KEY, thread TEXT NOT NULL, goal TEXT NOT NULL, state TEXT NOT NULL,
      generation INTEGER DEFAULT 0, summary TEXT DEFAULT '', updated INTEGER NOT NULL);
      CREATE INDEX IF NOT EXISTS goals_thread ON goals(thread,state);
      CREATE INDEX IF NOT EXISTS goals_ready ON goals(updated,id) WHERE state='queued';
      CREATE TABLE IF NOT EXISTS goal_runs(goal INTEGER, generation INTEGER, state TEXT,
        started INTEGER, ended INTEGER, summary TEXT, through_seq INTEGER, PRIMARY KEY(goal,generation));
      CREATE TABLE IF NOT EXISTS goal_inputs(seq INTEGER PRIMARY KEY, goal INTEGER, kind TEXT, body TEXT, at INTEGER);
      CREATE INDEX IF NOT EXISTS goal_history ON goal_inputs(goal,seq);
      CREATE TABLE IF NOT EXISTS goal_requires(goal INTEGER, dependency INTEGER, PRIMARY KEY(goal,dependency));
      CREATE TABLE IF NOT EXISTS goal_topics(thread TEXT, topic TEXT, goal INTEGER, PRIMARY KEY(thread,topic,goal));
      CREATE TABLE IF NOT EXISTS goal_notices(goal INTEGER PRIMARY KEY, state TEXT, summary TEXT);
      CREATE TABLE IF NOT EXISTS goal_triggers(thread TEXT, source TEXT, token TEXT, PRIMARY KEY(thread,source,token));`)
    db.exec(`CREATE TABLE IF NOT EXISTS goal_links(child INTEGER PRIMARY KEY,parent INTEGER NOT NULL);
      CREATE TABLE IF NOT EXISTS session_todos(id INTEGER PRIMARY KEY,thread TEXT NOT NULL,goal INTEGER,
        parent INTEGER,body TEXT NOT NULL,done INTEGER DEFAULT 0);
      CREATE INDEX IF NOT EXISTS todo_thread ON session_todos(thread,goal);
      CREATE TABLE IF NOT EXISTS goal_versions(goal INTEGER PRIMARY KEY,version INTEGER DEFAULT 0);
      INSERT OR IGNORE INTO goal_versions(goal) SELECT id FROM goals;
      CREATE TRIGGER IF NOT EXISTS goal_init AFTER INSERT ON goals BEGIN
        INSERT INTO goal_versions(goal) VALUES(NEW.id); END;
      CREATE TRIGGER IF NOT EXISTS goal_revision AFTER UPDATE ON goals BEGIN
        UPDATE goal_versions SET version=version+1 WHERE goal=NEW.id; END;
      CREATE TRIGGER IF NOT EXISTS goal_input_revision AFTER INSERT ON goal_inputs BEGIN
        UPDATE goal_versions SET version=version+1 WHERE goal=NEW.goal; END;`)
  }
  version(thread, id) {
    return this.sql('SELECT version FROM goal_versions WHERE goal=?').get(this.get(thread, id).id).version
  }
  todos(thread, goal = null) {
    return this.sql(
      "SELECT 'D'||id id, 'G'||goal taskId, 'D'||parent parent, body, done FROM session_todos WHERE thread=? AND goal IS ? AND done IN (0,1) ORDER BY id",
    ).all(thread, goal)
  }
  todo(thread, target, body) {
    return this.tx(() => {
      const parent =
        /^D[1-9]\d*$/.test(target) &&
        this.sql('SELECT * FROM session_todos WHERE thread=? AND id=? AND done IN (0,1)').get(
          thread,
          target.slice(1),
        )
      const goal = parent ? parent.goal : target === 'session' ? null : this.get(thread, target).id
      if (goal) check(!closed.includes(this.get(thread, idOf(goal)).state), '任务已结束')
      if (parent && ['done', 'open'].includes(body)) {
        this.sql('UPDATE session_todos SET done=? WHERE id=?').run(Number(body === 'done'), parent.id)
      } else {
        check(
          body?.trim() && body.length <= 500 && this.todos(thread, goal).length < 100,
          '每项最多 500 字，每组最多 100 项',
        )
        this.sql('INSERT INTO session_todos(thread,goal,parent,body) VALUES(?,?,?,?)').run(
          thread,
          goal,
          parent?.id ?? null,
          body.trim(),
        )
      }
      if (goal) this.sql('UPDATE goal_versions SET version=version+1 WHERE goal=?').run(goal)
      return this.todos(thread, goal)
    })
  }
  changeTodo(thread, id, action, body, done) {
    return this.tx(() => {
      const row = this.sql('SELECT * FROM session_todos WHERE thread=? AND id=? AND done IN (0,1)').get(
        thread,
        id.slice(1),
      )
      check(row, '本对话没有这个待办')
      if (row.goal) check(!closed.includes(this.get(thread, idOf(row.goal)).state), '任务已结束')
      const remove = action === 'delete'
      if (remove)
        check(
          !this.sql('SELECT 1 FROM session_todos WHERE thread=? AND parent=? AND done IN (0,1)').get(
            thread,
            row.id,
          ),
          '该待办仍有子项，请先确认如何处理子项。',
        )
      // Keep a tombstone so the highest D number cannot be reused by SQLite.
      this.sql('UPDATE session_todos SET body=?,done=? WHERE thread=? AND id=?').run(
        remove ? '' : (body ?? row.body),
        remove ? 2 : done,
        thread,
        row.id,
      )
      if (row.goal) this.sql('UPDATE goal_versions SET version=version+1 WHERE goal=?').run(row.goal)
      return remove ? { id, deleted: true } : { id, body: body ?? row.body, done }
    })
  }
  sql(q) {
    return this.db.prepare(q)
  }
  tx(fn) {
    if (this.db.isTransaction) return fn()
    this.db.exec('BEGIN IMMEDIATE')
    try {
      const r = fn()
      this.db.exec('COMMIT')
      return r
    } catch (e) {
      this.db.exec('ROLLBACK')
      throw e
    }
  }
  get(thread, id) {
    const g =
      /^G[1-9]\d*$/.test(id) &&
      this.sql('SELECT * FROM goals WHERE thread=? AND id=?').get(thread, id.slice(1))
    check(g, '本对话没有该任务')
    return g
  }
  list(thread, all = false) {
    return this.sql(
      `SELECT * FROM goals WHERE thread=? ` +
        (all ? '' : "AND state NOT IN ('done','cancelled')") +
        " ORDER BY state IN ('blocked','uncertain','failed','review') DESC,updated DESC,id DESC LIMIT 100",
    )
      .all(thread)
      .map((g) => ({
        id: idOf(g.id),
        goal: g.goal.slice(0, 140),
        state: g.state,
        summary: g.summary.slice(0, 300),
        round: g.generation,
        progress: this.active.get(g.id)?.progress,
      }))
  }
  detail(thread, id) {
    const g = this.get(thread, id)
    return {
      ...g,
      id,
      version: this.version(thread, id),
      todos: this.todos(thread, g.id),
      parent: this.sql("SELECT 'G'||parent id FROM goal_links WHERE child=?").get(g.id)?.id,
      children: this.sql("SELECT 'G'||child id FROM goal_links WHERE parent=?")
        .all(g.id)
        .map((x) => x.id),
      topics: this.sql('SELECT topic FROM goal_topics WHERE goal=?')
        .all(g.id)
        .map((x) => x.topic),
      dependencies: this.parents(g.id).map((p) => idOf(p.id)),
      runs: this.sql('SELECT * FROM goal_runs WHERE goal=? ORDER BY generation DESC LIMIT 20').all(g.id),
    }
  }
  parents(id) {
    return this.sql('SELECT g.* FROM goals g JOIN goal_requires r ON g.id=r.dependency WHERE r.goal=?').all(
      id,
    )
  }
  create(thread, goals, after = [], parentId, tracking = false) {
    check(
      valid(thread) &&
        goals.length >= 1 &&
        goals.length <= 12 &&
        goals.every((s) => typeof s === 'string' && s.trim() && s.length <= 4000),
      '一次可创建 1–12 个任务，每个最多 4000 字符',
    )
    return this.tx(() => {
      const parent = parentId && this.get(thread, parentId)
      check(!parent || !closed.includes(parent.state), '父任务已结束')
      check(after.length <= 12, '前置任务最多 12 个')
      const parents = [...new Set(after)].map((id) => this.get(thread, id))
      check(
        parents.every((p) => p.state !== 'cancelled'),
        '前置任务已取消',
      )
      check(this.list(thread).length + goals.length <= 100, '本对话已有过多进行中任务')
      check(!tracking || !after.length, '仅执行任务可设置前置依赖')
      const state = tracking ? 'waiting' : parents.every((p) => p.state === 'done') ? 'queued' : 'dependent'
      return goals.map((goal) => {
        const id = this.sql('INSERT INTO goals(thread,goal,state,updated) VALUES(?,?,?,?)').run(
          thread,
          goal.trim(),
          state,
          Date.now(),
        ).lastInsertRowid
        if (parent) this.sql('INSERT INTO goal_links VALUES(?,?)').run(id, parent.id)
        for (const p of parents) this.sql('INSERT INTO goal_requires VALUES(?,?)').run(id, p.id)
        return idOf(id)
      })
    })
  }
  subscribe(thread, id, topic, remove = false) {
    check(valid(topic), '事件主题无效')
    const g = this.get(thread, id)
    check(!closed.includes(g.state), '任务已结束')
    if (remove)
      this.sql('DELETE FROM goal_topics WHERE thread=? AND topic=? AND goal=?').run(thread, topic, g.id)
    else this.sql('INSERT OR IGNORE INTO goal_topics VALUES(?,?,?)').run(thread, topic, g.id)
  }
  trigger({ thread, source, id, topics, data }) {
    check(
      valid(thread) &&
        valid(source) &&
        valid(id) &&
        Array.isArray(topics) &&
        topics.length &&
        topics.length <= 16 &&
        topics.every(valid),
      '需要事件来源、唯一 ID、对话及主题',
    )
    const body = JSON.stringify({ source, topics, data })
    check(body.length <= 4000, '事件内容过长')
    return this.tx(() => {
      if (!this.sql('INSERT OR IGNORE INTO goal_triggers VALUES(?,?,?)').run(thread, source, id).changes)
        return { duplicate: true, tasks: [] }
      const ids = new Set()
      for (const topic of topics) {
        for (const row of this.sql('SELECT goal FROM goal_topics WHERE thread=? AND topic=?').all(
          thread,
          topic,
        ))
          ids.add(row.goal)
      }
      for (const goal of ids) this.input(thread, idOf(goal), body, 'event')
      return { duplicate: false, tasks: [...ids].map(idOf) }
    })
  }
  input(thread, id, body, kind = 'human') {
    check(typeof body === 'string' && body.trim() && body.length <= 4000, '请输入 1–4000 字补充说明')
    this.tx(() => {
      const g = this.get(thread, id)
      check(!closed.includes(g.state), '任务已结束')
      this.sql('INSERT INTO goal_inputs(goal,kind,body,at) VALUES(?,?,?,?)').run(g.id, kind, body, Date.now())
      // External data cannot revive failures or answer a human decision.
      if (['running', 'dependent'].includes(g.state) || (kind === 'event' && g.state !== 'waiting')) return
      check(g.state !== 'uncertain' || kind === 'retry', '请核对上次执行结果，再决定重试或取消')
      const parents = this.parents(g.id)
      this.change(g, parents.some((p) => !closed.includes(p.state)) ? 'dependent' : 'queued', g.summary)
    })
  }
  change(g, state, summary, cause) {
    this.sql('UPDATE goals SET state=?, summary=?, updated=? WHERE id=?').run(
      state,
      summary,
      Date.now(),
      g.id,
    )
    if (closed.includes(state)) this.sql('DELETE FROM goal_topics WHERE goal=?').run(g.id)
    if (
      ['blocked', 'failed', 'review', 'uncertain', 'waiting'].includes(state) &&
      !(
        state === 'waiting' &&
        this.sql('SELECT 1 FROM goal_notices WHERE goal=? AND state=? AND summary=?').get(
          g.id,
          state,
          summary,
        )
      )
    ) {
      this.sql('INSERT OR REPLACE INTO goal_notices VALUES(?,?,?)').run(g.id, state, summary)
      this.publish({
        thread: g.thread,
        id: idOf(g.id),
        round: g.generation,
        cause,
        state,
        label: states[state],
        summary,
        goal: g.goal,
      })
    }
  }
  resolve(thread, id, action) {
    const g = this.get(thread, id)
    check(!closed.includes(g.state), '任务已结束')
    if (action === 'retry') {
      check(['failed', 'blocked', 'uncertain', 'waiting'].includes(g.state), '当前任务不可重试')
      return this.input(thread, id, '用户要求重新检查并继续，先确认既有工作。', 'retry')
    }
    const tracked = g.state === 'waiting' && g.generation === 0
    check(
      action === 'cancel' || (action === 'done' && (tracked || g.state === 'review')),
      '仅能完成记录中的任务或验收待验收的任务',
    )
    if (action === 'done') {
      check(!this.todos(thread, g.id).some((t) => !t.done), '仍有未完成的待办，请先处理。')
      check(
        !this.sql(
          "SELECT 1 FROM goal_links l JOIN goals g ON l.child=g.id WHERE l.parent=? AND g.state NOT IN ('done','cancelled')",
        ).get(g.id),
        '仍有进行中的子任务。',
      )
    }
    this.tx(() => {
      if (g.state === 'running')
        this.sql("UPDATE goal_runs SET state='cancelled',ended=? WHERE goal=? AND generation=?").run(
          Date.now(),
          g.id,
          g.generation,
        )
      this.change(g, action === 'done' ? 'done' : 'cancelled', g.summary)
      for (const child of this.sql(
        "SELECT g.* FROM goals g JOIN goal_requires r ON g.id=r.goal WHERE r.dependency=? AND g.state='dependent'",
      ).all(g.id)) {
        if (action === 'cancel') this.change(child, 'blocked', id + ' 已取消，请确认是否继续。', id)
        else if (this.parents(child.id).every((p) => closed.includes(p.state)))
          this.change(child, 'queued', '')
      }
    })
    this.agents?.closeTask(thread, id)
    if (action === 'cancel') this.active.get(g.id)?.controller.abort()
  }
  recover() {
    check(!this.active.size, '工作进程运行中')
    this.agents?.recover()
    this.tx(() => {
      for (const g of this.sql("SELECT * FROM goals WHERE state='running'").all()) {
        // A claimed input may never have reached Pi. On explicit retry
        // replay from the last committed cursor, never from the crashed claim.
        this.sql(
          `UPDATE goal_runs SET state='uncertain',ended=?,through_seq=COALESCE(
          (SELECT through_seq FROM goal_runs WHERE goal=? AND generation=?),0)
          WHERE goal=? AND generation=?`,
        ).run(Date.now(), g.id, g.generation - 1, g.id, g.generation)
        this.change(g, 'uncertain', '进程上次意外退出，执行结果未知。请先核实，再选择重试或取消。')
      }
    })
  }
  claim() {
    // A human follow-up to an existing goal gets the next free slot before a
    // new launch. Keep the configured concurrency a hard limit.
    const next = this.sql(
      `SELECT * FROM goals g WHERE state='queued'
      ORDER BY EXISTS(SELECT 1 FROM goal_inputs i WHERE i.goal=g.id AND i.kind='human'
        AND i.seq>COALESCE((SELECT through_seq FROM goal_runs WHERE goal=g.id AND generation=g.generation),0)) DESC,
        updated,id`,
    )
      .all()
      .find((g) => !this.active.has(g.id) && this.enabled(g.thread))
    if (!next) return
    return this.tx(() => {
      const g = next
      const cursor =
        this.sql('SELECT through_seq FROM goal_runs WHERE goal=? AND generation=?').get(g.id, g.generation)
          ?.through_seq || 0
      const inputs = this.sql(
        'SELECT seq,kind,body FROM goal_inputs WHERE goal=? AND seq>? ORDER BY seq LIMIT 20',
      ).all(g.id, cursor)
      const through = inputs.at(-1)?.seq || cursor
      const history = this.sql(
        "SELECT kind,body FROM goal_inputs WHERE goal=? AND seq<=? AND kind='human' ORDER BY seq DESC LIMIT 3",
      )
        .all(g.id, cursor)
        .reverse()
      const generation = ++g.generation
      this.sql("UPDATE goals SET state='running',generation=?,updated=? WHERE id=?").run(
        generation,
        Date.now(),
        g.id,
      )
      this.sql("INSERT INTO goal_runs VALUES(?,?,'running',?,NULL,NULL,?)").run(
        g.id,
        generation,
        Date.now(),
        through,
      )
      const parents = this.parents(g.id).map((p) => ({
        id: idOf(p.id),
        summary: p.summary.slice(0, 1600),
        state: p.state,
      }))
      return {
        g,
        through,
        context: {
          id: idOf(g.id),
          goal: g.goal,
          round: generation,
          previous: g.summary,
          todos: this.todos(g.thread, g.id),
          parents,
          history,
          inputs,
        },
      }
    })
  }
  finish({ g, through }, report) {
    return this.tx(() => {
      const current = this.get(g.thread, idOf(g.id))
      if (current.state !== 'running' || current.generation !== g.generation) return
      const summary = trim(report.summary, 8000)
      const pending = this.sql(
        "SELECT MAX(kind IN ('human','retry')) AS human FROM goal_inputs WHERE goal=? AND seq>?",
      ).get(g.id, through)
      const again = pending.human || (pending.human !== null && ['waiting', 'review'].includes(report.state))
      this.sql('UPDATE goal_runs SET state=?,summary=?,ended=? WHERE goal=? AND generation=?').run(
        report.state,
        summary,
        Date.now(),
        g.id,
        g.generation,
      )
      const state = again ? 'queued' : report.state
      this.change(g, state, summary)
      return state
    })
  }
  async execute(job, entry) {
    const { g, context } = job
    const meta = { thread: g.thread, task: context.id, round: g.generation, role: 'worker' }
    let result
    try {
      check((await this.hooks?.fire('beforeTask', meta)) !== false, 'Hook 拒绝任务')
      entry.controller.signal.throwIfAborted()
      result = await this.worker({
        ...context,
        thread: g.thread,
        signal: entry.controller.signal,
        progress: (info) => {
          entry.progress = trim(info, 180)
        },
      })
      check(
        ['waiting', 'blocked', 'review', 'failed'].includes(result?.state) && trim(result.summary),
        '执行器未提交有效报告',
      )
    } catch (err) {
      result = {
        state: 'failed',
        summary: err instanceof UserError ? err.message : '执行失败，核对执行结果后可重试。',
      }
    }
    const state = this.finish(job, result)
    await this.hooks?.fire('afterTask', { ...meta, state: state || 'cancelled' })
  }
  pump() {
    while (!this.paused && this.active.size + (this.agents?.active.size || 0) < this.concurrency) {
      if (this.agents?.launch()) continue
      const job = this.claim()
      if (!job) break
      const entry = { controller: new AbortController(), progress: '' }
      this.active.set(job.g.id, entry)
      entry.done = this.execute(job, entry)
        .catch(() => {
          this.paused = true
          console.error('任务提交失败，已暂停调度')
        })
        .finally(() => {
          this.active.delete(job.g.id)
          this.pump()
        })
    }
  }
  async drain() {
    this.pump()
    while (this.active.size || this.agents?.active.size)
      await Promise.all([...this.active.values(), ...(this.agents?.active.values() || [])].map((x) => x.done))
  }
}

export function taskLine(g) {
  return (
    '**' +
    g.id +
    ' · ' +
    states[g.state] +
    '** ' +
    g.goal.slice(0, 100) +
    (g.progress || g.summary ? '  \n' + (g.progress || g.summary).slice(0, 180) : '')
  )
}
