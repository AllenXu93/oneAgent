// Show untrusted remote fields as literals, not active links or rendered HTML.
const literal = value => '`' + String(value ?? '—').replace(/\s+/g,' ').replaceAll('`','ˋ') + '`'
const labels = new Map(Object.entries({failed:'失败',in_progress:'运行中',completed:'已完成',incomplete:'未完成',held:'收尾中',cancelled:'已取消'}))
const label = value => labels.get(value) || literal(value)
const watchStates = new Map(Object.entries({
  progress: '有新进展',
  input_required: '需要你回答',
  completed: '本轮运行完成，成果待核对',
  failed: '本轮运行失败',
  cancelled: '本轮已取消',
  incomplete: '本轮未完成',
}))

export function watchNotice(event) {
  const text = '监听 ' + event.watch + ' · ' + (watchStates.get(event.state) || '状态更新')
  // Keep the excerpt inert, even if the observed agent printed Markdown.
  const reply = event.state==='completed'&&event.excerpt
    ? '最终答复节选\n\n    '+event.excerpt.replace(/[\r\n]/g,' ')
    : event.state === 'progress'
    ? (event.excerpt ? '最新回复节选\n\n    ' + event.excerpt.replace(/[\r\n]/g,' ') : '有新回复，请打开原会话查看。')
    : event.state === 'input_required'
      ? '会话正在等待你的回复，请打开原会话查看问题。'
      : '打开原会话查看本轮的具体结果。'
  return { text, reply }
}

export function display(r, question) {
  if (r.reply != null || r.error != null) return r.reply ?? r.error
  if (r.messageId && /^\/tell\s/.test(question.trim())) return '补充已送达分身，消息编号 ' + literal(r.messageId) + '。'
  if (r.watch && r.state && r.ref) {
    const notice = watchNotice(r)
    return notice.text + ' · ' + literal(r.ref) + '\n\n' + notice.reply
  }
  if (r.watch) return '已添加监听 ' + r.watch + '，用 `/unwatch ' + r.watch + '` 取消。'
  if (r.stopped) return '已取消监听 ' + r.stopped
  if (Array.isArray(r) && r.every(row=>row.runId))
    return r.map(row=>display(row,question)).join('\n\n') || '当前对话暂无分身。'
  if (r.runId) {
    const lines=['**'+r.runId+' · '+r.agentId+' · '+literal(r.state)+'** '+literal(r.goal)]
    if (r.stale) lines.push('输入或任务版本已变化，保留证据供核对。')
    const result=r.result||r
    if (result.summary) lines.push(literal(result.summary))
    if (result.evidence) lines.push('证据 '+literal(result.evidence))
    if (result.remaining) lines.push('遗留 '+literal(result.remaining))
    for(const body of result.todos||[])lines.push('待办建议 '+literal(body))
    if (result.memory) lines.push('记忆建议 '+literal(result.memory))
    for(const m of r.messages||[]) if(m.kind!=='result')
      lines.push('- '+m.seq+' → '+m.recipient+' · '+m.kind+' '+literal(m.body))
    return lines.join('\n')
  }
  if (Array.isArray(r.watches)) {
    const rows = r.watches.map(w=>'- '+(w.watch||w.error)+' · '+literal(w.ref+(w.turn?'#'+w.turn:''))+
      (w.followup ? ' · 单次跟进 '+literal(w.followup) : ''))
    return [r.notice,...rows].filter(Boolean).join('\n') || '本对话暂无监听。'
  }
  if (Array.isArray(r.machines)) {
    return ['**在线机器 ' + r.machines.filter(m=>m.online).length + ' / ' + r.machines.length + '**','',
      ...r.machines.map(m=>'- ' + literal(m.machine) + (m.online ? ' · 在线' : ' · 离线') + ' · 最近心跳 ' + literal(m.last_seen_local))
    ].join('\n')
  }
  if (Array.isArray(r.sessions) && r.notice) {
    const lines=[r.day ? '**'+r.day+' · '+r.timezone+' · 消息时间**' : '**会话状态**', r.notice]
    for(const row of r.sessions) {
      lines.push('- '+literal(row.ref)+' · '+literal(row.workspace)+' · '+literal(row.state||row.sessionState)+' · '+(row.online===true?'在线':row.online===false?'离线':'心跳未知'))
      if(row.error) lines.push('  '+row.error)
      for(const m of row.messages||[]) lines.push('  - '+literal(m.cite)+' '+m.role+' '+literal(m.text.slice(0,160)))
    }
    if(r.partial) lines.splice(1,0,'仅覆盖部分记录。'+(r.issues||[]).join('、'))
    if(r.next!=null) lines.splice(1,0,'下一页 '+literal('/activity '+r.day+' '+r.next))
    return lines.join('\n')
  }
  if (Array.isArray(r.sessions)) {
    const basis = r.dateField === 'started_at' || r.basis === 'started' ? '新建' : '更新'
    const counts = Object.entries(r.counts || {}).map(([k,v])=>label(k) + ' ' + v).join(' · ')
    const args = question.trim().split(/\s+/).filter(arg=>!arg.startsWith('offset='))
    const more = r.next == null ? '' : '下一页 ' + literal(args.join(' ') + ' offset=' + r.next)
    const lines = ['**' + (r.day ? r.day + ' ' + basis : '全部日期') + ' · ' + r.total + ' 个会话**',counts,more,'']
    for (const row of r.sessions) {
      const time = basis === '新建' ? row.started_at : row.updated_at
      lines.push('- **' + (row.reason === 'input_required' ? '待回答' : label(row.status)) + '** ' +
        literal(row.title || '未命名') + ' · ' + literal(time) + '  \n  ' + literal(row.ref))
    }
    return lines.join('\n')
  }
  if (Array.isArray(r.messages)) {
    const lines = ['**会话记录** ' + literal(r.ref) + (r.partial ? ' · 节选' : '')]
    for (const m of r.messages) {
      lines.push('', '**' + (m.role === 'user' ? '用户' : '助理') + '** · ' + literal(m.ts),'',
        '    ' + String(m.text).replace(/\r\n?|\n/g,'\n    '))
    }
    return lines.join('\n')
  }
  return JSON.stringify(r,null,2)
}
