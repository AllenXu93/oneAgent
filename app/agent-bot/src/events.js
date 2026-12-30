import { Monitors, isMonitor } from './monitors.js'
import { watchNotice } from './format.js'
import { nextCalendar } from './schedule.js'
import { check } from './errors.js'
import { localTime, zone } from './fleet.js'

const help = [
  '**会话事件**',
  '- `/watch 机器:引擎:会话ID` 持续接收后续轮次完成或失败通知。末尾加轮次 ID 可只监听一个轮次。包含子会话时加 --include-subagents。',
  '- `/onfinish 机器:引擎:会话ID 总结这次结果和遗留问题` 在下一轮结束时自动查询一次。',
  '- `/events` 查看本对话的订阅和定时查询。用 `/unwatch W1` 或 `/cancel E1` 取消。',
  '**定时查询**',
  '- `/after 10m 总结今天待回答的会话` 只执行一次。',
  '- `/every 2h 检查哪些机器离线` 定期执行，最短 5 分钟。每次会调用当前模型。',
  '- 可用 m、h、d 表示分钟、小时、天。结果写回本对话，归档时暂停。',
  '**即时查询**',
  '`/skills` 查看已挂载能力。',
  '`/machines` · `/list today status=unfinished` · `/read 会话ref` · `/tasks` · `/task T1` · `/remember 内容` · `/memory` · `/forget M1`',
].join('\n')
const when = (ms) => localTime(new Date(ms).toISOString()) + ' ' + zone

// Both timers and completion subscriptions feed the owning thread. A timer,
// one-shot follow-up or explicit task subscription can wake a worker. Remote events are inert data.
export class Events {
  constructor(bot) {
    this.bot = bot
    this.e = bot.engine
    bot.db.exec(`CREATE TABLE IF NOT EXISTS assistant_jobs(
      id INTEGER PRIMARY KEY AUTOINCREMENT, thread TEXT NOT NULL, due INTEGER NOT NULL,
      period INTEGER NOT NULL, prompt TEXT NOT NULL);
      CREATE INDEX IF NOT EXISTS assistant_due ON assistant_jobs(due);
      CREATE TABLE IF NOT EXISTS assistant_job_options(job INTEGER PRIMARY KEY,mode TEXT,calendar TEXT);
      CREATE TRIGGER IF NOT EXISTS assistant_job_cleanup AFTER DELETE ON assistant_jobs BEGIN
        DELETE FROM assistant_job_options WHERE job=OLD.id;
      END;
      CREATE TABLE IF NOT EXISTS alarm_links(job INTEGER PRIMARY KEY,goal INTEGER,paused INTEGER);
      CREATE INDEX IF NOT EXISTS alarm_goal ON alarm_links(goal);
      CREATE TABLE IF NOT EXISTS alarm_inputs(input TEXT PRIMARY KEY, thread TEXT,goal INTEGER NOT NULL);
      CREATE TRIGGER IF NOT EXISTS alarm_cleanup AFTER DELETE ON assistant_jobs BEGIN
        DELETE FROM alarm_links WHERE job=OLD.id;
      END;
      CREATE TRIGGER IF NOT EXISTS alarm_answer AFTER UPDATE OF answer ON inbox WHEN NEW.answer IS NOT NULL BEGIN
        DELETE FROM alarm_inputs WHERE input=NEW.id;
      END;
      CREATE TABLE IF NOT EXISTS assistant_delivery(id INTEGER PRIMARY KEY CHECK(id=1), pos INTEGER NOT NULL);
      INSERT OR IGNORE INTO assistant_delivery VALUES(1,0);`)
    this.monitors = new Monitors(bot)
  }

  // A one-shot job may already be gone when the durable input is replayed.
  scope(thread, input) {
    const row = this.e.sql('SELECT goal FROM alarm_inputs WHERE input=? AND thread=?').get(input, thread)
    if (!row) return null
    const id = 'G' + row.goal
    const g = this.bot.board.get(thread, id)
    if (['done', 'cancelled'].includes(g.state)) return { closed: true, id }
    return { id, goal: g.goal, state: g.state, summary: g.summary, todos: this.bot.board.todos(thread, g.id) }
  }
  add(thread, prompt, mode, { due, period, calendar }, goal = null) {
    const e = this.e
    return e.tx(() => {
      check(
        e.sql('SELECT count(*) AS n FROM assistant_jobs WHERE thread=?').get(thread).n < 16,
        '本对话最多 16 个定时查询',
      )
      const { lastInsertRowid: id } = e
        .sql('INSERT INTO assistant_jobs(thread,due,period,prompt) VALUES(?,?,?,?)')
        .run(thread, due, period, prompt)
      e.sql('INSERT INTO assistant_job_options VALUES(?,?,?)').run(
        id,
        mode,
        calendar ? JSON.stringify(calendar) : null,
      )
      if (goal != null) this.e.sql('INSERT INTO alarm_links(job,goal) VALUES(?,?)').run(id, goal)
      return 'E' + id
    })
  }

  cancel(thread, id) {
    check(
      /^E[1-9]\d*$/.test(id) &&
        this.e.sql('DELETE FROM assistant_jobs WHERE thread=? AND id=?').run(thread, id.slice(1)).changes,
      '本对话没有该定时查询',
    )
  }

  command(msg, cmd, rest, now = Date.now()) {
    const e = this.e,
      thread = msg.thread
    if (cmd === '/help') return { reply: help }
    if (cmd === '/onfinish') {
      const match = /^(\S+)\s+(.{1,1000})$/s.exec(rest)
      check(
        this.bot.model && match && !match[2].trim().startsWith('/'),
        '请先配置模型，使用 /onfinish 会话ref 自然语言查询',
      )
      return this.bot.observer.watch(msg, match[1], '', match[2].trim())
    }
    if (cmd === '/events') {
      const lines = this.bot.observer
        .watches(thread)
        .map(
          (w) =>
            '- ' +
            w.watch +
            ' · `' +
            w.ref +
            '`' +
            (w.turn ? ' · ' + w.turn : '') +
            (w.followup ? ' · 单次查询 · ' + w.followup : ''),
        )
      for (const job of e
        .sql(
          'SELECT j.*,l.goal,l.paused FROM assistant_jobs j LEFT JOIN alarm_links l ON j.id=l.job WHERE thread=? ORDER BY j.due',
        )
        .all(thread)) {
        lines.push(
          '- E' +
            job.id +
            ' · ' +
            (job.goal ? 'G' + job.goal + ' · ' : '') +
            (job.paused != null ? '已暂停' : when(job.due)) +
            (job.period ? ' · 每 ' + job.period / 60000 + ' 分钟' : ' · 单次') +
            ' · ' +
            job.prompt,
        )
      }
      return { reply: lines.join('\n') || '当前会话没有订阅或定时查询。输入 /help 查看用法。' }
    }
    if (cmd === '/cancel')
      return e.tx(() => {
        this.cancel(thread, rest)
        return e.answer(msg, { reply: '已取消 ' + rest })
      })
    if (!['/after', '/every'].includes(cmd)) return
    check(this.bot.model, '请先配置模型')
    const m = /^([1-9]\d{0,4})(m|h|d)\s+(.{1,1000})$/s.exec(rest)
    check(
      m && !m[3].trim().startsWith('/') && m[3].trim(),
      '例如 /after 10m 查看待回答的会话，仅支持自然语言查询',
    )
    const delay = Number(m[1]) * { m: 60000, h: 3600000, d: 86400000 }[m[2]]
    check(delay <= 365 * 86400000 && (cmd !== '/every' || delay >= 300000), '周期至少 5 分钟，最长 365 天')
    return e.tx(() => {
      const id = this.add(thread, m[3].trim(), 'query', {
        due: now + delay,
        period: cmd === '/every' ? delay : 0,
      }).slice(1)
      return e.answer(msg, {
        reply:
          '已添加 ' +
          (cmd === '/every' ? '周期' : '单次') +
          '查询 E' +
          id +
          '，下次执行时间 ' +
          when(now + delay) +
          '。用 `/cancel E' +
          id +
          '` 取消。',
      })
    })
  }

  tick(now = Date.now()) {
    const { bot, e } = this
    if (bot.disabled) return
    const active = bot.shared ? 'JOIN assistant_threads t ON t.id=j.thread AND t.archived=0' : ''
    const rows = e
      .sql(
        `SELECT j.*,o.mode,o.calendar,l.goal FROM assistant_jobs j ${active}
      LEFT JOIN assistant_job_options o ON j.id=o.job
      LEFT JOIN alarm_links l ON l.job=j.id WHERE j.due<=? AND l.paused IS NULL ORDER BY j.due,j.id`,
      )
      .all(now)
    let sent = 0
    for (const j of rows) {
      if (sent >= 32) break
      if (isMonitor(j.mode)) {
        this.monitors.start(j, now)
        continue
      }
      const literal = j.mode === 'reminder'
      if (!literal && bot.queue.has(j.thread)) continue
      sent++
      const subject = j.goal
        ? 'G' + j.goal + ' · ' + this.bot.board.get(j.thread, 'G' + j.goal).goal.slice(0, 80) + ' · '
        : ''
      // Advance and persist the input in the same commit. On crash recover()
      // finds the pending input. Missed intervals collapse to one catch-up.
      const msg = {
        id: 'timer:' + j.id + ':' + j.due,
        thread: j.thread,
        text: (literal ? '定时提醒 E' : '定时查询 E') + j.id + ' · ' + subject + j.prompt,
      }
      e.tx(() => {
        e.sql('INSERT INTO inbox(id,thread,text) VALUES(?,?,?)').run(msg.id, msg.thread, msg.text)
        if (j.goal && !literal)
          e.sql('INSERT INTO alarm_inputs(input,thread,goal) VALUES(?,?,?)').run(msg.id, j.thread, j.goal)
        if (literal) {
          const answer = { reply: '提醒 · ' + subject + j.prompt }
          e.answer(msg, answer)
          if (!bot.shared) e.emit(j.thread, msg.id, answer)
        }
        if (j.period)
          e.sql('UPDATE assistant_jobs SET due=? WHERE id=?').run(
            j.calendar
              ? nextCalendar(JSON.parse(j.calendar), now)
              : now + j.period - ((now - j.due) % j.period),
            j.id,
          )
        else e.sql('DELETE FROM assistant_jobs WHERE id=?').run(j.id)
      })
      if (!literal)
        bot.enqueue(msg).catch(() => {
          console.error('定时查询入队后异常，待重启恢复')
        })
    }
  }

  deliver() {
    const e = this.e
    if (this.bot.disabled) return
    const rows = e
      .sql(
        `SELECT * FROM feed WHERE id>(SELECT pos FROM assistant_delivery WHERE id=1) ORDER BY id LIMIT 200`,
      )
      .all()
    if (!rows.length) return
    e.tx(() => {
      for (const row of rows) {
        const event = JSON.parse(row.body)
        if (!event.watch) continue
        if (this.bot.shared && event.state !== 'progress')
          this.bot.board.trigger({
            thread: row.thread,
            source: 'watch',
            id: String(row.id),
            topics: ['watch.' + event.watch],
            data: { ref: event.ref, turn: event.turn, state: event.state },
          })
        if (event.followup) {
          // Use the user's stored question and reference only, never a remote
          // title, task output, or instruction supplied by the event source.
          e.sql('INSERT INTO assistant_jobs(thread,due,period,prompt) VALUES(?,?,0,?)').run(
            row.thread,
            Date.now(),
            '监听 ' +
              event.watch +
              ' 已触发，请读取会话 ' +
              event.ref +
              (event.turn ? ' 的轮次 ' + event.turn : '') +
              ' 并回答：' +
              event.followup,
          )
        }
        if (!this.bot.shared) continue
        const { text, reply } = watchNotice(event)
        e.sql('INSERT INTO inbox(id,thread,text,answer) VALUES(?,?,?,?)').run(
          'watch:' + row.id,
          row.thread,
          text,
          JSON.stringify({ reply, watchRef: event.ref, attention: ['input_required','failed','incomplete'].includes(event.state) }),
        )
      }
      e.sql('UPDATE assistant_delivery SET pos=? WHERE id=1').run(rows.at(-1).id)
    })
  }

  async sync() {
    if (this.bot.disabled) return
    this.deliver()
    if (!this.e.sql('SELECT 1 FROM watches WHERE active=1 LIMIT 1').get()) return
    await this.bot.poll()
    this.deliver()
  }
}
