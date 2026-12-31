import { isSubagent, observedStatus, completionWindow, nativeFinals } from './fleet.js'
import { preview } from './assistant-reading.js'
import { check } from './gateway.js'
import { parallel, targets } from '../skills/oneagent/progress.js'
import { managedRef } from './engine.js'

function watchMode(target) {
  if (target.completedOnly) return 'completed'
  if (target.progress) return 'progress'
  return target.followup && !target.keep ? 'followup' : 'results'
}
const terminal = new Set(['completed', 'failed', 'cancelled', 'incomplete'])
const activity = (row) => row.activity_at || row.updated_at || ''
const needsInput = (row) =>
  ['blocked', 'input_required'].includes(row.status) || row.incomplete_reason === 'input_required'
const parse = JSON.parse
const json = JSON.stringify

function clearReview(target) {
  delete target.followup
  delete target.keep
  delete target.after
  delete target.reviewSince
}

// Slow transports never run inside a SQLite transaction. The inbox, command
// ledger and observer share a single writer. Polls are coalesced by Bot.
export class Observer {
  constructor(engine) {
    this.e = engine
    this.api = engine.api
    engine.watchHealth = new Map()
    // Continuous watches seek past their last cursor on every poll.
    engine.db.exec('CREATE INDEX IF NOT EXISTS finished_cursor ON finished(ref,seq)')
  }
  cursor() {
    return this.e.sql('SELECT pos FROM cursor WHERE endpoint=?').get(this.api.endpoint)?.pos || 0
  }
  async baseline() {
    const { next } = await this.api.completions(0)
    check(Number.isSafeInteger(next) && next > 0, '无法建立监听基线')
    return next
  }
  async watch(msg, ref, turn = '', followup, includeSubagents = false) {
    const e = this.e
    check(typeof ref === 'string' && (!turn || /^[\w.@-]{1,256}$/.test(turn)), '请指定会话和可选轮次')
    // Take the baseline before discovery, as in track(). The local
    // fallback still needs the verified session and exact managed turn.
    const historySince = Date.now()
    const next = await this.baseline().catch(() => 0)
    const row = await this.api.session(ref)
    if (!next)
      check(
        turn && this.api.localMachine === row.machine && managedRef(row, row.managed_id),
        '完成流不可用。请检查通知存储，或指定本机托管会话的精确轮次。',
      )
    check(includeSubagents || !isSubagent(row), '子会话默认不监听。需要时请明确包含分身。')
    const target = {
      machine: row.machine,
      engine: row.engine,
      cwd: row.cwd,
      target: ref,
      followup,
      historySince,
    }
    return e.tx(() => {
      if (next && !this.cursor())
        e.sql('INSERT OR REPLACE INTO cursor VALUES(?,?)').run(this.api.endpoint, next)
      e.sql('INSERT OR IGNORE INTO watches(thread,ref,turn,start,target,managed) VALUES(?,?,?,?,?,?)').run(
        msg.thread,
        ref,
        turn,
        next,
        json(target),
        row.managed_id || null,
      )
      const watch = e
        .sql('SELECT * FROM watches WHERE thread=? AND ref=? AND turn=? AND active=1')
        .get(msg.thread, ref, turn)
      check(
        parse(watch.target).followup === followup,
        '已有不同类型的监听，请先用 /unwatch W' + watch.id + ' 取消',
      )
      this.deliver(watch)
      if (followup)
        return e.answer(msg, {
          reply: '已添加单次监听 W' + watch.id + '。该会话下一轮结束时自动查询，取消用 /unwatch W' + watch.id,
        })
      return e.answer(msg, { watch: 'W' + watch.id, ref, turn: turn || null })
    })
  }
  async track(
    thread,
    selection,
    { followup, progress, completedOnly, includeSubagents = false, verifyTurn = false, record } = {},
  ) {
    const rows = targets(selection)
    // Establish the completion baseline before resolving targets. A fast
    // completion during discovery can then be reconciled by deliver().
    const historySince = Date.now()
    const next = await this.baseline()
    const results = await parallel(rows, async ({ ref, turn }) => {
      let row
      try {
        row = await this.api.session(ref)
      } catch {
        return { ref, turn, error: '会话不可用' }
      }
      if ([row.machine, row.engine, row.native_id].join(':') !== ref)
        return { ref, turn, error: '会话身份不匹配' }
      if (!includeSubagents && isSubagent(row))
        return { ref, turn, error: '子会话默认不监听。需要时请明确包含分身。' }
      if (verifyTurn && turn && turn !== (row.turn_id || row.current_turn_id || row.turn))
        return {
          ref,
          turn,
          error: '无法核实目标轮次。请用 fleet_status 核对当前轮次，历史消息编号不能代替轮次。',
        }
      const target = {
        machine: row.machine,
        engine: row.engine,
        cwd: row.cwd,
        target: ref,
        historySince,
        alerts: !followup,
        followup,
      }
      return this.e.tx(() => {
        const e = this.e
        if (!this.cursor()) e.sql('INSERT OR REPLACE INTO cursor VALUES(?,?)').run(this.api.endpoint, next)
        e.sql('INSERT OR IGNORE INTO watches(thread,ref,turn,start,target,managed) VALUES(?,?,?,?,?,?)').run(
          thread,
          ref,
          turn || '',
          next,
          json(target),
          row.managed_id || null,
        )
        const w = e
          .sql('SELECT * FROM watches WHERE thread=? AND ref=? AND turn=? AND active=1')
          .get(thread, ref, turn || '')
        const current = parse(w.target)
        if (followup && !current.followup) {
          // Attach one review to an existing subscription without silently
          // replacing the user's ongoing watch.
          w.target = json({ ...current, followup, keep: true, after: next, reviewSince: historySince })
          e.sql('UPDATE watches SET target=? WHERE id=?').run(w.target, w.id)
        } else if (current.followup !== followup)
          return { ref, turn, error: '该目标已有不同的监听，请先确认要保留哪种。' }
        if (!followup) {
          current.alerts = true
          if (progress !== undefined || completedOnly) {
            current.completedOnly = !!completedOnly
            if (completedOnly || !progress) delete current.progress
            else current.progress ??= { since: Date.now(), activity: activity(row), checked: 0 }
            if (completedOnly) delete current.blocked
          }
          w.target = json(current)
          e.sql('UPDATE watches SET target=? WHERE id=?').run(w.target, w.id)
        }
        if (!followup) this.observe(w, { ...row, status: observedStatus(row) })
        this.deliver(w)
        const result = {
          watch: 'W' + w.id,
          ref,
          turn,
          notify: watchMode(parse(w.target)),
          progress: !!parse(w.target).progress,
          current: observedStatus(row),
        }
        return record ? record(result) : result
      })
    })
    return { watches: results, notice: '按 notify 模式通知。无轮次的监听覆盖后续所有轮次。' }
  }
  observe(w, row) {
    if ([row.machine, row.engine, row.native_id].join(':') !== w.ref) return
    const turn = row.turn_id || row.current_turn_id || ''
    if (w.turn && w.turn !== turn) return
    const need = needsInput(row)
    const target = parse(w.target)
    if (need) {
      if (target.completedOnly) return
      if (target.blocked && target.blocked === json([turn, row.incomplete_reason || 'input_required'])) return
      target.blocked = json([turn, row.incomplete_reason || 'input_required'])
      target.edge = (target.edge || 0) + 1
      const key = json(['blocked', w.ref, turn || null, target.edge])
      this.e.emit(w.thread, key, {
        watch: 'W' + w.id,
        ref: w.ref,
        turn: turn || null,
        state: 'input_required',
        workspace: target.cwd,
      })
    } else if (turn && terminal.has(row.status) && (w.turn || target.lastTurn === turn)) {
      // A current-turn snapshot can confirm an observed transition. It
      // cannot supply a completion-stream cursor or identify an older turn.
      if (!target.completedOnly || row.status === 'completed' || target.followup) {
        const sent = this.e.emit(w.thread, json(['turn', w.ref, turn]), {
          watch: 'W' + w.id,
          ref: w.ref,
          turn,
          state: row.status,
          followup: target.followup,
        })
        if (sent && target.keep) clearReview(target)
      }
      delete target.lastTurn
      if (w.turn) this.e.sql('UPDATE watches SET active=0 WHERE id=?').run(w.id)
    }
    if (!need) delete target.blocked
    if (turn && (!terminal.has(row.status) || need) && !w.turn) target.lastTurn = turn
    if (json(target) !== w.target) {
      w.target = json(target)
      this.e.sql('UPDATE watches SET target=? WHERE id=?').run(w.target, w.id)
    }
  }
  // An updated timestamp is a hint to check the tail, never a progress
  // report by itself. Only report new assistant messages, not user text,
  // hidden steps or historical replies reindexed during a sync.
  async progress(ref, row, watches) {
    if (
      !this.api.transcript ||
      row.status !== 'in_progress' ||
      needsInput(row) ||
      [row.machine, row.engine, row.native_id].join(':') !== ref
    )
      return
    const now = Date.now()
    const due = watches.filter((w) => {
      const p = parse(w.target).progress
      return p && now - p.checked >= 60000 && (!activity(row) || activity(row) !== p.activity)
    })
    if (!due.length) return
    let tail
    try {
      tail = await this.api.transcript(ref, { latest: true })
      if (tail.ref !== ref || !Array.isArray(tail.messages)) return
    } catch {
      return
    }
    this.e.tx(() => {
      for (const w of due) {
        const live = this.e.sql('SELECT target FROM watches WHERE id=? AND active=1').get(w.id)
        if (!live) continue
        const target = parse(live.target)
        const p = target.progress
        if (!p) continue
        p.checked = now
        p.activity = activity(row)
        const message = tail.messages.findLast(
          (m) =>
            m.type === 'assistant' &&
            (!w.turn || m.turn_id === w.turn) &&
            typeof m.text === 'string' &&
            m.text.trim() &&
            Date.parse(m.ts) > p.since &&
            Date.parse(m.ts) <= now,
        )
        if (message && !nativeFinals([message], p.since, now).length) {
          p.since = Date.parse(message.ts)
          const turn = message.turn_id || null
          this.e.emit(w.thread, json(['progress', w.ref, turn, p.since]), {
            watch: 'W' + w.id,
            ref,
            turn,
            state: 'progress',
            excerpt: preview(message.text),
          })
        }
        this.e.sql('UPDATE watches SET target=? WHERE id=?').run(json(target), w.id)
      }
    })
  }
  // Native clients may append to a managed conversation without producing
  // a managed completion event. Never infer completion from text or mtime.
  async nativeCompletion(ref, row, group) {
    if (!this.api.transcript || row.turn_id || row.current_turn_id) return
    const done = row.state === 'done' && row.status === 'completed'
    if (!done && row.engine !== 'codex') return
    const due = group.filter((w) => {
      const target = parse(w.target)
      return (
        !w.turn &&
        target.historySince &&
        activity(row) &&
        (target.checkedActivity !== activity(row) || target.checkedState !== row.state)
      )
    })
    if (!due.length) return
    const now = Date.now()
    const from = Math.min(
      ...due.map((w) => {
        const target = parse(w.target)
        return Math.max(target.historySince, (target.lastScan || 0) - 60000)
      }),
    )
    const tr = await completionWindow(this.api, ref, from)
    const finals = nativeFinals(tr.messages, from, now)
    const latest = tr.messages.findLast((m) => m.type === 'assistant' && m.text)
    if (
      done &&
      latest?.turn_id?.startsWith('history_') &&
      !finals.some((m) => m.turn_id === latest.turn_id) &&
      Date.parse(latest.ts) <= now
    )
      finals.push(latest)
    // A timestamp is a scan boundary, not an event ID. Re-scan the
    // overlap; the durable (thread, event) key deduplicates equal or late turns.
    finals.sort((a, b) => Date.parse(a.ts) - Date.parse(b.ts))
    this.e.tx(() => {
      for (const { id } of due) {
        const w = this.e.sql('SELECT * FROM watches WHERE id=? AND active=1').get(id)
        if (!w) continue
        const target = parse(w.target)
        for (const msg of finals) {
          const at = Date.parse(msg.ts)
          if (!(at > target.historySince)) continue
          const followup = at > (target.reviewSince ?? 0) ? target.followup : undefined
          const sent = this.e.emit(w.thread, json(['turn', w.ref, msg.turn_id]), {
            watch: 'W' + id,
            ref,
            turn: msg.turn_id,
            excerpt: preview(msg.text, 260),
            state: 'completed',
            followup,
          })
          if (!sent || !followup) continue
          if (!target.keep) {
            this.e.sql('UPDATE watches SET active=0 WHERE id=?').run(id)
            break
          }
          clearReview(target)
        }
        target.checkedActivity = activity(row)
        target.checkedState = row.state
        target.lastScan = now
        this.e.sql('UPDATE watches SET target=? WHERE id=?').run(json(target), id)
      }
    })
  }
  async alerts() {
    const watches = this.e
      .sql(
        "SELECT * FROM watches WHERE active=1 AND (json_extract(target,'$.alerts')=1 OR (turn='' AND json_extract(target,'$.historySince') IS NOT NULL))",
      )
      .all()
    const byRef = new Map()
    for (const w of watches) {
      const key = this.api.inThread ? JSON.stringify([w.thread, w.ref]) : w.ref
      if (!byRef.has(key)) byRef.set(key, [])
      byRef.get(key).push(w)
    }
    const failed = new Set()
    const observeGroup = async group => {
      const ref = group[0].ref
      let row
      try {
        row = await this.api.session(ref)
      } catch {
        for (const w of group) failed.add(w.id)
        return
      }
      row = { ...row, status: observedStatus(row) }
      this.e.tx(() => {
        for (const w of group) {
          const live = this.e.sql('SELECT * FROM watches WHERE id=? AND active=1').get(w.id)
          if (live) {
            const target = parse(live.target)
            if (!target.historySince) {
              target.historySince = Date.now()
              live.target = json(target)
              this.e.sql('UPDATE watches SET target=? WHERE id=?').run(live.target, w.id)
            }
            if (target.alerts) this.observe(live, row)
          }
        }
      })
      try {
        await this.nativeCompletion(ref, row, group)
      } catch {
        for (const w of group) failed.add(w.id)
      }
      await this.progress(ref, row, group)
    }
    await parallel([...byRef.values()], group => this.api.inThread
      ? this.api.inThread(group[0].thread, () => observeGroup(group)) : observeGroup(group))
    return failed
  }
  watches(thread) {
    return this.e
      .sql('SELECT id,ref,turn,target FROM watches WHERE thread=? AND active=1 ORDER BY id')
      .all(thread)
      .map((w) => ({
        watch: 'W' + w.id,
        ref: w.ref,
        turn: w.turn || null,
        notify: watchMode(parse(w.target)),
        progress: !!parse(w.target).progress,
        ...(parse(w.target).followup && { followup: parse(w.target).followup }),
      }))
  }
  stop(thread, id) {
    check(
      /^W[1-9]\d*$/.test(id) &&
        this.e
          .sql('UPDATE watches SET active=0 WHERE thread=? AND id=? AND active=1')
          .run(thread, id.slice(1)).changes,
      '当前对话没有该监听',
    )
  }
  unwatch(msg, id) {
    const e = this.e
    return e.tx(() => {
      this.stop(msg.thread, id)
      return e.answer(msg, { stopped: id })
    })
  }
  deliver(w) {
    const e = this.e
    const target = parse(w.target)
    if (!e.matches(target)) return
    const fallback = managedRef(target, w.managed)
    const rows = w.turn
      ? e.sql('SELECT * FROM finished WHERE ref IN (?,?) AND turn=? LIMIT 1').all(w.ref, fallback, w.turn)
      : e
          .sql('SELECT * FROM finished WHERE ref IN (?,?) AND seq>? ORDER BY seq')
          .all(w.ref, fallback, w.start)
    for (const r of rows) {
      const key = json(['turn', w.ref, r.turn])
      if (
        (target.completedOnly && r.status !== 'completed' && !target.followup) ||
        (fallback &&
          e
            .sql('SELECT 1 FROM feed WHERE thread=? AND event=?')
            .get(w.thread, json(['turn', fallback, r.turn])))
      ) {
        e.sql('UPDATE watches SET active=?, start=? WHERE id=?').run(w.turn ? 0 : 1, r.seq, w.id)
        continue
      }
      const followup = !target.keep || w.turn || r.seq > target.after ? target.followup : undefined
      const sent = e.emit(w.thread, key, {
        watch: 'W' + w.id,
        ref: w.ref,
        turn: r.turn,
        state: r.status,
        followup,
      })
      const stop = !!w.turn || (sent && !!followup && !target.keep)
      if (sent && followup && target.keep) clearReview(target)
      e.sql('UPDATE watches SET active=?, start=?, target=? WHERE id=?').run(
        stop ? 0 : 1,
        r.seq,
        json(target),
        w.id,
      )
      if (stop) break
    }
  }

  async receipts() {
    const e = this.e
    for (const row of e.rows('unknown')) {
      const plan = parse(row.plan)
      if (!e.matches(plan) || row.scope !== this.api.scope) continue
      let got
      try {
        got = await this.api.receipt(plan, row.request)
      } catch {
        continue
      }
      if (got.state === 'unknown') continue
      e.tx(() => {
        e.move(row, got.state, 'receipt_lookup', got.receipt || null)
        if (got.state === 'accepted') e.settle(row)
        if (row.state === 'accepted' || row.state === 'rejected') {
          e.emit(row.thread, row.request + '/reconciled', {
            ticket: 'T' + row.ticket,
            request: row.request,
            state: row.state,
            receipt: parse(row.receipt),
          })
        }
      })
    }
  }

  async bind() {
    const e = this.e
    const lists = new Map()
    for (const row of e.rows('accepted')) {
      const p = parse(row.plan)
      const r = parse(row.receipt)
      if (!e.matches(p) || !r?.turn) continue
      if (!r.ref && r.managed) {
        if (!lists.has(p.target)) {
          try {
            lists.set(p.target, await this.api.list(p))
          } catch {
            lists.set(p.target, [])
          }
        }
        const refs = lists.get(p.target).filter((x) => x.managed === r.managed && x.ref)
        if (refs.length === 1) r.ref = refs[0].ref
      }
      let local
      try {
        local = await this.api.snapshot(p, r)
      } catch {
        /* old CLI or unavailable local state */
      }
      if (local?.native_id) {
        const ref = p.machine + ':' + p.engine + ':' + local.native_id
        if (r.ref && r.ref !== ref) local = null
        else r.ref = ref
      }
      e.tx(() => {
        if (json(r) !== row.receipt) {
          row.receipt = json(r)
          e.sql('UPDATE tasks SET receipt=? WHERE request=?').run(row.receipt, row.request)
        }
        if (terminal.has(local?.status)) {
          const ref = r.ref || managedRef(p, r.managed)
          if (ref) this.record(ref, r.turn, local.status, 0)
        }
        e.settle(row)
      })
    }
  }
  record(ref, turn, status, seq) {
    this.e
      .sql(
        `INSERT INTO finished(ref,turn,status,seq) VALUES(?,?,?,?)
      ON CONFLICT(ref,turn) DO UPDATE SET seq=excluded.seq WHERE finished.seq=0`,
      )
      .run(ref, turn, status, seq)
  }
  async localWatches() {
    if (!this.api.localMachine) return
    const e = this.e
    for (const w of e.sql("SELECT * FROM watches WHERE active=1 AND turn<>''").all()) {
      const p = parse(w.target)
      if (!e.matches(p)) continue
      let local
      try {
        local = await this.api.snapshot(p, w)
      } catch {
        continue
      }
      if (
        !terminal.has(local?.status) ||
        (local.native_id && w.ref !== p.machine + ':' + p.engine + ':' + local.native_id)
      )
        continue
      e.tx(() => {
        if (!e.sql('SELECT 1 FROM watches WHERE active=1 AND id=?').get(w.id)) return
        this.record(w.ref, w.turn, local.status, 0)
        this.deliver(w)
      })
    }
  }
  async pages() {
    const e = this.e
    for (let page = 0; page < 10; page++) {
      const after = this.cursor()
      const data = await this.api.completions(after)
      const items = data.items || []
      const next = data.next
      check(
        Array.isArray(items) && Number.isSafeInteger(next) && next >= after && next > 0,
        '无效的完成事件游标',
      )
      e.tx(() => {
        for (const item of items) {
          if (!terminal.has(item.status) || !item.turn_id || !item.session) continue
          const seq = item.id ?? next
          check(Number.isSafeInteger(seq) && seq <= next, '无效的完成事件 ID')
          this.record(item.session, item.turn_id, item.status, seq)
        }
        for (const row of e.rows('accepted')) {
          if (e.matches(parse(row.plan))) e.settle(row)
        }
        for (const w of e.sql('SELECT * FROM watches WHERE active=1').all()) this.deliver(w)
        e.sql(
          `INSERT INTO cursor VALUES(?,?) ON CONFLICT(endpoint)
          DO UPDATE SET pos=max(pos,excluded.pos)`,
        ).run(this.api.endpoint, next)
      })
      if ((!data.has_more && items.length < 100) || next === after) break
    }
  }
  async poll() {
    this.e.tx(() => this.e.expire())
    await this.receipts()
    await this.bind()
    await this.localWatches()
    const ids = this.e.sql('SELECT id FROM watches WHERE active=1').all()
    const failed = await this.alerts()
    let ok = false
    try {
      await this.pages()
      ok = true
    } finally {
      // Only claim health for subscriptions present before this poll.
      const checked = Date.now()
      this.e.watchHealth = new Map(ids.map(({ id }) => [id, { checked, failed: !ok || failed.has(id) }]))
    }
  }
}
