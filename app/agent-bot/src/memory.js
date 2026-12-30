import { check } from './gateway.js'

// Explicit notes are independent of the last few chat turns and scoped to
// the authenticated owner's thread. A model response cannot update them.
export class Memory {
  constructor(engine) {
    this.e = engine
    engine.db.exec(`CREATE TABLE IF NOT EXISTS notes(
      id INTEGER PRIMARY KEY AUTOINCREMENT, thread TEXT NOT NULL, note TEXT NOT NULL,
      UNIQUE(thread,note))`)
  }
  list(thread) {
    return this.e.sql('SELECT id,note FROM notes WHERE thread=? ORDER BY id DESC').all(thread)
      .map(n => ({ id: 'M' + n.id, text: n.note }))
  }
  change(msg, cmd, value, sessions) {
    const e = this.e
    return e.tx(() => {
      if (cmd === '/forget') {
        check(/^M[1-9]\d*$/.test(value) && e.sql('DELETE FROM notes WHERE thread=? AND id=?')
          .run(msg.thread, value.slice(1)).changes, '当前对话没有这条记忆')
        sessions?.revise(msg.thread,true)
        return e.answer(msg, { forgotten: value })
      }
      check(value && value.length <= 500, '每条记忆限 1–500 字')
      const all = this.list(msg.thread)
      const existing = all.find(n => n.text === value)
      check(existing || all.length < 20, '最多保存 20 条记忆，请先 /forget M编号')
      const id = existing?.id ?? 'M' + e.sql('INSERT INTO notes(thread,note) VALUES(?,?)')
        .run(msg.thread, value).lastInsertRowid
      return e.answer(msg, { remembered: id })
    })
  }
}
