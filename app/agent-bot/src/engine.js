import { randomUUID, randomBytes } from 'node:crypto'
import { check, hash, Rejected } from './gateway.js'
import { atomic, openStore } from './storage.js'

const transitions = {
  pending: ['ready', 'expired', 'revoked'],
  ready: ['sending', 'expired', 'revoked'],
  sending: ['accepted', 'unknown', 'rejected'],
  unknown: ['accepted', 'rejected'],
  accepted: ['completed', 'failed', 'cancelled', 'incomplete']
}
const retryable = ['failed', 'rejected', 'expired', 'revoked', 'cancelled']
const json = JSON.stringify
const parse = JSON.parse
const name = row => 'T' + row.ticket

function describe(row) {
  const receipt = parse(row.receipt)
  const stage = row.accepted ? 'passed' : ({
    pending: 'approval', ready: 'ready', sending: 'active',
    accepted: receipt?.turn && (receipt.ref || receipt.managed) ? 'active' : 'blocked',
    completed: 'checking', revoked: 'planned', expired: 'planned'
  })[row.state] || 'blocked'
  return {
    ticket: name(row), parent: row.parent ? 'T' + row.parent : null,
    goalState: row.accepted ? 'completed' : row.attempt === 1 &&
      ['pending','revoked','expired'].includes(row.state) ? 'draft' : 'open',
    stage, attempt: row.attempt, state: row.state, request: row.request,
    target: parse(row.plan).target, receipt, reason: row.reason ||
      (stage === 'blocked' ? row.state === 'accepted' ? 'missing_identity' : row.state : null)
  }
}

export class Engine {
  constructor({ api, dbPath = ':memory:', owner = 'personal', control = false }) {
    this.api = api
    this.control = control
    this.db = openStore(dbPath, api.endpoint, owner)
    this.tx(() => {
      for (const row of this.rows('sending')) {
        this.move(row, 'unknown', 'interrupted')
        this.outcome(row)
      }
      this.expire()
    })
  }

  sql(statement) { return this.db.prepare(statement) }
  tx(fn) { return this.db.isTransaction ? fn() : atomic(this.db, fn) }
  rows(state) { return this.sql('SELECT * FROM tasks WHERE state=? ORDER BY rowid').all(state) }
  matches(plan) {
    // Dynamic targets carry the canonical ref or explicit machine:engine:/cwd.
    // Writes are always re-resolved via draft() and compared to the entire plan.
    if (plan.target?.includes(':') && plan.machine && plan.engine) return true
    return this.api.targets.some(t => t.name === plan.target && t.machine === plan.machine &&
      t.engine === plan.engine && t.cwd === plan.cwd)
  }

  // All mutations below run synchronously within the caller's transaction.
  answer(msg, body, ticket = null) {
    this.sql('UPDATE inbox SET answer=?,ticket=? WHERE id=? AND answer IS NULL')
      .run(json(body), ticket, msg.id)
    return body
  }
  emit(thread, event, body) {
    return this.sql('INSERT OR IGNORE INTO feed(thread,event,body) VALUES(?,?,?)').run(thread, event, json(body)).changes
  }
  audit(request, state, reason = null) {
    this.sql('INSERT INTO audit(request,at,state,reason) VALUES(?,?,?,?)').run(request, Date.now(), state, reason)
  }
  move(row, state, reason = null, receipt = parse(row.receipt)) {
    check(transitions[row.state]?.includes(state), '任务状态不允许该操作')
    const changed = this.sql(`UPDATE tasks SET state=?,reason=?,receipt=? WHERE request=? AND state=?`)
      .run(state, reason, json(receipt), row.request, row.state)
    check(changed.changes === 1, '任务状态已变化，请重新查看')
    Object.assign(row, { state, reason, receipt: json(receipt) })
    this.audit(row.request, state, reason)
  }
  expire() {
    for (const row of this.sql("SELECT * FROM tasks WHERE state='pending' AND expires<=?").all(Date.now()))
      this.move(row, 'expired')
  }
  get(thread, id) {
    check(/^T[1-9]\d*$/.test(id), '请指定任务号，如 T1')
    const row = this.sql(`SELECT a.*,t.parent,t.accepted FROM tasks a JOIN tickets t ON a.ticket=t.id
      WHERE t.thread=? AND t.id=? ORDER BY attempt DESC LIMIT 1`).get(thread, id.slice(1))
    check(row, '当前对话没有该任务')
    return row
  }
  tasks(thread) {
    return this.sql('SELECT id FROM tickets WHERE thread=? ORDER BY id DESC LIMIT 20').all(thread)
      .map(t => describe(this.get(thread, 'T' + t.id)))
  }
  detail(row) {
    const history = this.sql(`SELECT t.attempt,a.request,a.at,a.state,a.reason FROM audit a
      JOIN tasks t ON t.request=a.request WHERE t.ticket=? ORDER BY a.id`).all(row.ticket)
    return { ...describe(row), plan: parse(row.plan), history }
  }
  ref(row) {
    const ref = parse(row.receipt)?.ref
    check(ref, '尚未定位原生会话，请先查 /task ' + name(row))
    return ref
  }

  preview(msg, plan, { retry, parent } = {}) {
    if (!this.control) return { plan, notice: '当前只读，未执行' }
    return this.tx(() => {
      if (retry) {
        const current = this.get(msg.thread, name(retry))
        check(current.request === retry.request && retryable.includes(current.state) &&
          current.plan === json(plan), '只能重试已明确失败、取消或失效的原计划')
      }
      const ticket = retry?.ticket ?? this.sql('INSERT INTO tickets(thread,parent) VALUES(?,?)')
        .run(msg.thread, parent?.ticket ?? null).lastInsertRowid
      const code = randomBytes(16).toString('hex')
      const expires = Date.now() + 300000
      const request = randomUUID()
      const attempt = (retry?.attempt || 0) + 1
      this.sql(`INSERT INTO tasks(code,thread,plan,expires,request,state,ticket,attempt,scope)
        VALUES(?,?,?,?,?,'pending',?,?,?)`)
        .run(hash(code), msg.thread, json(plan), expires, request, ticket, attempt, this.api.scope)
      this.audit(request, 'pending')
      return this.answer(msg, { ticket: 'T' + ticket, attempt, plan, expires, confirm: '/confirm ' + code,
        notice: '未执行。请核对指令、工作目录、并行会话和 Worker 权限。' }, ticket)
    })
  }

  decide(msg, row, action) {
    return this.tx(() => {
      if (action === '/revoke') {
        check(row.state === 'pending', '只能撤销未确认的预览')
        this.move(row, 'revoked', 'user')
      } else {
        check(row.state === 'completed' && !row.accepted, '只能验收已完成且尚未验收的轮次')
        row.accepted = Date.now()
        this.sql('UPDATE tickets SET accepted=? WHERE id=?').run(row.accepted, row.ticket)
        this.audit(row.request, 'passed', 'human')
      }
      return this.answer(msg, describe(row), row.ticket)
    })
  }
  async refresh(row) {
    const p = parse(row.plan)
    check(this.control && row.scope === this.api.scope && this.matches(p), '权限或配置已变化，请重新预览')
    const fresh = await this.api.draft(p.kind, p.ref || p.target, p.text)
    check(json(fresh) === row.plan, '目标已变化，请重新预览')
  }
  conflict(row) {
    const p = parse(row.plan)
    for (const other of this.sql("SELECT * FROM tasks WHERE state IN ('sending','unknown','accepted')").all()) {
      const q = parse(other.plan)
      if (p.machine !== q.machine || p.cwd !== q.cwd) continue
      if (other.state === 'accepted' && p.kind === 'send' && parse(other.receipt)?.ref === p.ref) continue
      return true
    }
    return false
  }
  async confirm(msg, code, linked) {
    const row = this.sql("SELECT * FROM tasks WHERE thread=? AND code=? AND state='pending'")
      .get(msg.thread, hash(code))
    check(row && row.expires > Date.now() && (!linked || linked.ticket === row.ticket), '确认码不匹配、已使用或已过期')
    await this.refresh(row)
    this.tx(() => {
      check(!this.conflict(row), '工作目录有在途或待核对任务，请先核对再确认')
      check(row.expires > Date.now(), '确认已过期')
      this.move(row, 'ready')
      row.confirmation = msg.id
      this.sql('UPDATE tasks SET confirmation=? WHERE request=?').run(msg.id, row.request)
    })
    return this.execute(row)
  }

  outcome(row) {
    const body = { ticket: name(row), attempt: row.attempt, state: row.state, request: row.request,
      receipt: parse(row.receipt) }
    if (row.state === 'unknown') body.notice = '回执待核对，勿重复派单。请查看 /task ' + name(row)
    if (row.reason) body.reason = row.reason
    if (row.state === 'accepted' && (!body.receipt.turn || !(body.receipt.ref || body.receipt.managed)))
      body.notice = '回执缺少精确轮次或会话，无法自动结算，请核对 oneAgent。'
    if (row.confirmation) this.answer({ id: row.confirmation }, body, row.ticket)
    if (row.state !== 'accepted') this.emit(row.thread, row.request + '/' + row.state, body)
    return body
  }

  async execute(row) {
    let denied = false
    try { await this.refresh(row) } catch { denied = true }
    const stop = this.tx(() => {
      if (!denied) denied = this.conflict(row)
      if (denied || row.expires <= Date.now()) {
        this.move(row, denied ? 'revoked' : 'expired', denied ? 'revalidation_failed' : 'expired')
        return this.outcome(row)
      }
      this.move(row, 'sending')
    })
    if (stop) return stop
    let state, receipt = null, reason = null
    try {
      receipt = await this.api.dispatch(parse(row.plan), row.request)
      state = 'accepted'
    } catch (e) {
      state = e instanceof Rejected ? 'rejected' : 'unknown'
      reason = state === 'unknown' ? 'no_receipt' : e.message
    }
    return this.tx(() => {
      this.move(row, state, reason, receipt)
      const answer = this.outcome(row)
      if (state === 'accepted') this.settle(row)
      return answer
    })
  }

  settle(row) {
    const r = parse(row.receipt)
    if (!r?.turn) return
    const p = parse(row.plan)
    const fallback = managedRef(p, r.managed)
    const done = this.sql('SELECT status FROM finished WHERE turn=? AND ref IN (?,?) ORDER BY seq LIMIT 1')
      .get(r.turn, r.ref, fallback)
    if (!done) return
    this.move(row, done.status)
    const event = json(['turn', r.ref || fallback, r.turn])
    this.emit(row.thread, event, { request: row.request, state: done.status, receipt: r })
  }
}

export function managedRef(plan, id) {
  return /^[a-f0-9]{24}$/.test(id) ? plan.machine + ':' + plan.engine + ':~oneagent-' + id : null
}
