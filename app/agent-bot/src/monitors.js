import { completions } from '../skills/oneagent/completion-monitor.js'
import { issues } from './issue-monitor.js'
import { check } from './errors.js'

export const isMonitor = (mode) => mode === 'completions' || mode === 'issues'
export class Monitors {
  running = new Map()
  // A provider or transport that ignores cancellation must not hold the
  // in-flight slot forever. Only run() owns the commit, never the scan.
  timeoutMs = 150000
  async boundedScan(...args) {
    let timer
    try {
      return await Promise.race([
        this.e.api?.inThread ? this.e.api.inThread(args[0], () => this.scan(...args)) : this.scan(...args),
        new Promise((_, reject) => {
          timer = setTimeout(() => reject(Error('监听超时')), this.timeoutMs)
        }),
      ])
    } finally {
      clearTimeout(timer)
    }
  }
  constructor(bot) {
    this.bot = bot
    this.e = bot.engine
    bot.db
      .exec(`CREATE TABLE IF NOT EXISTS alarm_monitors(job INTEGER PRIMARY KEY,filter TEXT,state TEXT,checked INTEGER,failed INTEGER);
      CREATE TRIGGER IF NOT EXISTS monitor_cleanup AFTER DELETE ON assistant_jobs BEGIN
       DELETE FROM alarm_monitors WHERE job=OLD.id; END;`)
  }
  async prepare(thread, a) {
    if (a.action !== 'add' || !isMonitor(a.mode)) return
    check(a.everyMinutes && !a.when && !a.afterMinutes && !a.weekdays, '监听需要周期分钟数')
    check(a.mode === 'completions' ? !a.repo : !a.workspace, '监听范围不匹配')
    check(
      a.includeSubagents == null ||
        (a.mode === 'completions' && ['true', 'false'].includes(a.includeSubagents)),
      '分身范围无效',
    )
    const filter = (a.workspace || a.repo || '').trim()
    let data
    try {
      data = await this.boundedScan(thread, a.mode, filter, undefined, a.includeSubagents === 'true')
    } catch {
      check(
        false,
        a.mode === 'issues'
          ? '当前对话未获本机 GitHub 只读授权或无法读取 Issue'
          : '无法建立会话基线，请核对目录和 Gateway',
      )
    }
    return { state: data.state, filter }
  }
  save(id, { state, filter }) {
    this.e
      .sql('INSERT INTO alarm_monitors VALUES (?,?,?,?,0)')
      .run(id.slice(1), filter, JSON.stringify(state), Date.now())
  }
  scan(thread, mode, filter, state, includeSubagents = state?.includeSubagents === true) {
    return mode === 'issues'
      ? issues(thread, state, filter)
      : completions(
          this.e.api,
          state,
          filter,
          this.bot.model,
          includeSubagents,
          this.bot.profiles?.context(thread),
        )
  }
  start(j, now) {
    if (!this.running.has(j.id)) {
      const work = this.run(j, now)
        .catch(() => console.warn('监听检查未提交，下次重试'))
        .finally(() => this.running.delete(j.id))
      this.running.set(j.id, work)
    }
    return this.running.get(j.id)
  }
  async run(j, now) {
    const { bot, e } = this
    const row = e.sql('SELECT * FROM alarm_monitors WHERE job=?').get(j.id)
    if (!row || !j.period) return
    let result
    const previous = JSON.parse(row.state)
    try {
      result = await this.boundedScan(j.thread, j.mode, row.filter, previous)
    } catch {
      // Keep the last good cursor. A single warning remains visible until recovery.
      result = null
    }
    if (bot.disabled || !bot.db.isOpen || !bot.board.enabled(j.thread)) return
    e.tx(() => {
      const next = now + j.period - ((now - j.due) % j.period)
      if (
        !e
          .sql(
            `UPDATE assistant_jobs SET due=? WHERE id=? AND thread=? AND due=? AND period=? AND NOT EXISTS
        (SELECT 1 FROM alarm_links WHERE job=assistant_jobs.id AND paused IS NOT NULL)`,
          )
          .run(next, j.id, j.thread, j.due, j.period).changes
      )
        return
      const health = previous.health || {}
      const state = {
        ...(result?.state || previous),
        health: {
          checks: (health.checks || 0) + 1,
          lastSuccess: result ? now : health.lastSuccess,
          consecutiveFailures: result ? 0 : (health.consecutiveFailures || 0) + 1,
          notices: (health.notices || 0) + Number(!!result?.answer),
        },
      }
      e.sql('UPDATE alarm_monitors SET state=?,checked=?,failed=? WHERE job=?').run(
        JSON.stringify(state),
        now,
        result ? 0 : 1,
        j.id,
      )
      const answer = result
        ? result.answer
        : !row.failed && { attention:true, reply: '本次检查失败。保留上次进度，下个周期自动重试。' }
      if (!answer) return
      const msg = {
        thread: j.thread,
        id: 'timer:' + j.id + ':' + j.due,
        text: '定时检查 E' + j.id + ' · ' + j.prompt,
      }
      e.sql('INSERT INTO inbox(id,thread,text,answer) VALUES(?,?,?,?)').run(
        msg.id,
        j.thread,
        msg.text,
        JSON.stringify(answer),
      )
      if (!bot.shared) e.emit(j.thread, msg.id, answer)
    })
  }
}
