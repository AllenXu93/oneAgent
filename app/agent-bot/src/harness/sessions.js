import { check } from '../errors.js'

// The snapshot is a range of immutable, complete Pi steps. Compaction only
// advances the live window. A fork keeps reading its original range.
export class Sessions {
  constructor(board, maxChars = 48000) {
    check(Number.isSafeInteger(maxChars) && maxChars >= 1024, '上下文窗口过小')
    this.board = board
    this.sql = (q) => board.sql(q)
    this.maxChars = maxChars
    board.db.exec(`
      CREATE TABLE IF NOT EXISTS session_heads(thread TEXT PRIMARY KEY, floor INTEGER DEFAULT 0,
        epoch INTEGER DEFAULT 0, revision INTEGER DEFAULT 0);
      CREATE TABLE IF NOT EXISTS session_resets(thread TEXT PRIMARY KEY,through INTEGER);
      CREATE TABLE IF NOT EXISTS session_inputs(thread TEXT,input TEXT,revision INTEGER,
        PRIMARY KEY(thread,input));
      CREATE TABLE IF NOT EXISTS session_steps(seq INTEGER PRIMARY KEY,thread TEXT,actor TEXT,
        input TEXT,body TEXT,final TEXT);
      CREATE INDEX IF NOT EXISTS step_owner ON session_steps(thread,actor,seq);
      CREATE INDEX IF NOT EXISTS step_input ON session_steps(thread,actor,input);
      CREATE TABLE IF NOT EXISTS session_effects(thread TEXT,actor TEXT,input TEXT,tool TEXT,
        PRIMARY KEY(thread,actor,input));`)
  }
  head(thread) {
    this.sql('INSERT OR IGNORE INTO session_heads(thread) VALUES(?)').run(thread)
    return this.sql('SELECT * FROM session_heads WHERE thread=?').get(thread)
  }
  revise(thread, forget = false) {
    this.head(thread)
    this.sql('UPDATE session_heads SET revision=revision+1 WHERE thread=?').run(thread)
    if (forget) {
      const through = this.last(thread)
      this.compact(thread, through)
      this.sql('INSERT OR REPLACE INTO session_resets VALUES(?,?)').run(thread, through)
    }
  }
  recordInput(thread, input, revisionChange) {
    if (revisionChange) this.revise(thread)
    this.sql('INSERT INTO session_inputs VALUES(?,?,?)').run(thread, input, this.head(thread).revision)
  }
  revision(thread, input) {
    return (
      this.sql('SELECT revision FROM session_inputs WHERE thread=? AND input=?').get(thread, input)
        ?.revision ?? this.head(thread).revision
    )
  }
  last(thread) {
    return this.sql("SELECT coalesce(max(seq),0) n FROM session_steps WHERE thread=? AND actor='main'").get(
      thread,
    ).n
  }
  compact(thread, floor) {
    this.sql('UPDATE session_heads SET floor=?,epoch=epoch+1 WHERE thread=? AND floor<=?').run(
      floor,
      thread,
      floor,
    )
  }
  snapshot(thread) {
    let { floor, epoch } = this.head(thread)
    const through = this.last(thread)
    let size = 0,
      newest,
      complete
    for (const row of this.sql(
      "SELECT seq,length(body) n,input,final IS NOT NULL AS done FROM session_steps WHERE thread=? AND actor='main' AND seq>? ORDER BY seq DESC",
    ).iterate(thread, floor)) {
      if (newest?.input !== row.input) {
        newest = row
        complete = row.done
      }
      size += row.n
      if (size > this.maxChars) {
        floor = complete ? newest.seq : row.seq
        break
      }
    }
    if (floor > this.head(thread).floor) {
      this.compact(thread, floor)
      epoch++
    }
    return { thread, floor, epoch, through }
  }
  read(thread, actor = 'main', snapshot) {
    check(!snapshot || snapshot.thread === thread, '快照不属于本会话')
    const rows = this.sql(
      'SELECT body FROM session_steps WHERE thread=? AND actor=? AND seq>? AND seq<=? ORDER BY seq',
    ).all(thread, actor, snapshot?.floor ?? 0, snapshot?.through ?? Number.MAX_SAFE_INTEGER)
    return rows.flatMap((row) => JSON.parse(row.body))
  }
  // Project finished retrievals into pointers. Keep the immutable log for
  // explicit recall, interrupted operations and the fork's original snapshot.
  context(thread, snapshot, transient) {
    check(snapshot.thread === thread, '快照不属于本会话')
    const rows = this.sql(
      "SELECT input,body,final FROM session_steps WHERE thread=? AND actor='main' AND seq>? AND seq<=? ORDER BY seq",
    ).all(thread, snapshot.floor, snapshot.through)
    const groups = new Map()
    for (const row of rows) {
      if (!groups.has(row.input)) groups.set(row.input, [])
      groups.get(row.input).push(row)
    }
    return [...groups.values()].flatMap((group) => {
      const messages = group.flatMap((r) => JSON.parse(r.body))
      const final = JSON.parse(group.at(-1).final)
      const results = messages.filter((m) => m.role === 'toolResult' && transient.has(m.toolName))
      // Older versions stored scheduled turns under main. Keep them in
      // recall, but don't replay a timer as a fresh conversation request.
      if (final && group[0].input.startsWith('timer:')) return []
      if (!final?.reply || !results.length) return messages
      const user = messages.find((m) => m.role === 'user')
      const assistant = messages.findLast((m) => m.role === 'assistant')
      let currentUser
      try {
        currentUser = JSON.parse(
          typeof user.content === 'string' ? user.content : user.content[0].text,
        ).currentUser
      } catch {}
      if (!currentUser || !assistant) return []
      const refs = new Map()
      for (const result of results) {
        try {
          const page = JSON.parse(result.content[0].text)
          for (const row of [page, ...(page.sessions || []), ...(page.matches || [])]) {
            if (typeof row.ref === 'string' && row.ref.length <= 512)
              refs.set(row.ref, String(row.title || refs.get(row.ref) || '').slice(0, 80))
          }
        } catch {} // errors and non-JSON results have no verifiable references
      }
      const references = [...refs]
        .sort(([a], [b]) => Number(final.reply.includes(b)) - Number(final.reply.includes(a)))
        .slice(0, 8)
      return [
        { ...user, content: JSON.stringify({ currentUser }) },
        {
          ...assistant,
          stopReason: 'stop',
          content: [
            {
              type: 'text',
              text: JSON.stringify({ notice: '旧查询仅供指代。事实、状态和日期请重新查证。', references }),
            },
          ],
        },
      ]
    })
  }
  recall(thread, before) {
    const cursor = before ? Number(before) : Number.MAX_SAFE_INTEGER
    check(Number.isSafeInteger(cursor) && cursor > 0, '历史游标无效')
    const reset = this.sql('SELECT through FROM session_resets WHERE thread=?').get(thread)?.through || 0
    const entries = []
    const query = this.sql(
      "SELECT seq,body,final FROM session_steps WHERE thread=? AND actor='main' AND seq>? AND seq<? ORDER BY seq DESC LIMIT 21",
    )
    for (const { seq, body, final } of query.iterate(thread, reset, cursor)) {
      if (entries.length === 20) return { entries, before: entries.at(-1).seq }
      const messages = JSON.parse(body)
      const prompt = messages.find((m) => m.role === 'user')?.content
      let question
      if (prompt) {
        try {
          question = JSON.parse(typeof prompt === 'string' ? prompt : prompt[0].text).currentUser?.slice(
            0,
            300,
          )
        } catch {
          /* local summary instructions carry no user request */
        }
      }
      entries.push({
        seq,
        question,
        reply: JSON.parse(final)?.reply?.slice(0, 400),
        tools: messages.filter((m) => m.role === 'toolResult').map((m) => m.toolName),
      })
    }
    return { entries }
  }
  // Never retry an interrupted tool with no committed result, even if Pi
  // generated a different call ID on the next attempt.
  effect(thread, actor, input, name) {
    this.sql('INSERT OR REPLACE INTO session_effects VALUES(?,?,?,?)').run(thread, actor, input, name)
  }
  previous(thread, actor, input) {
    check(
      !this.sql('SELECT 1 FROM session_effects WHERE thread=? AND actor=? AND input=?').get(
        thread,
        actor,
        input,
      ),
      '工具执行中断，结果未知。请先核对，未自动重试。',
    )
    return this.sql(
      'SELECT seq,final FROM session_steps WHERE thread=? AND actor=? AND input=? ORDER BY seq DESC LIMIT 1',
    ).get(thread, actor, input)
  }
  commit(thread, actor, input, messages, final) {
    // Pi declares the tools-off summary with a transient empty system
    // message. Only the host of the next request may declare its tools.
    messages = messages.filter((m) => !(m.role === 'system' && !m.content))
    const message = messages.find((m) => m.role === 'assistant')
    const calls = message?.content.filter((c) => c.type === 'toolCall') || []
    const results = messages.filter((m) => m.role === 'toolResult')
    const start = messages.indexOf(message)
    check(
      message &&
        messages.slice(0, start).every((m) => m.role === 'user') &&
        messages.slice(start + 1).every((m) => m.role === 'toolResult') &&
        messages.filter((m) => m.role === 'assistant').length === 1 &&
        calls.length === results.length &&
        calls.every(
          (c, i) => c.id && c.name && c.id === results[i].toolCallId && c.name === results[i].toolName,
        ) &&
        new Set(calls.map((c) => c.id)).size === calls.length,
      '工具结果未配对',
    )
    const safe = messages.map((m) => {
      if (m.role === 'toolResult') return { ...m, details: {} }
      if (m.role !== 'assistant') return m
      return { ...m, content: m.content.filter((c) => ['toolCall', 'text'].includes(c.type)) }
    })
    this.board.tx(() => {
      this.sql('INSERT INTO session_steps(thread,actor,input,body,final) VALUES(?,?,?,?,?)').run(
        thread,
        actor,
        input,
        JSON.stringify(safe),
        final ? JSON.stringify(final) : null,
      )
      this.sql('DELETE FROM session_effects WHERE thread=? AND actor=? AND input=?').run(thread, actor, input)
    })
  }
}
