import { label as safeLabel } from './assistant-overview.js'
// Render only allowlisted facts about actual tool calls. Never return prompts,
// arbitrary tool arguments, error strings or raw tool responses to the UI.
const names = new Map(
  Object.entries({
    machines: '查询机器在线状态',
    sessions: '查找会话',
    read_session: '读取会话',
    search_messages: '检索并核对会话正文',
    fleet_activity: '按消息时间核对工作记录',
    fleet_status: '核对会话进展',
    fleet_watch: '添加会话监听',
    task_status: '检查跟进任务',
    session_history: '回看本次对话',
    agent_start: '启动分身',
    agent_send: '给分身发送消息',
    run_wait: '等待分身',
    run_status: '检查分身进度',
    run_cancel: '停止分身',
    read_skill: '查阅技能',
    skill_read: '查阅技能',
    propose: '准备派单预览',
  }),
)
const actions = new Map(
  Object.entries({
    add: '添加',
    create: '创建',
    list: '查看',
    cancel: '取消',
    remove: '移除',
    delete: '删除',
    update: '修改',
    run: '后台执行',
    follow: '继续',
    pause: '暂停',
    resume: '恢复',
    reschedule: '改期',
    edit: '修改',
    done: '完成',
    complete: '完成',
    open: '重新打开',
    reopen: '重新打开',
    once: '设置单次',
    every: '设置周期',
    start: '开始',
    stop: '停止',
    onfinish: '设置结束回查',
    followup: '设置结束回查',
  }),
)
const kinds = new Map([
  ['task_manage', '任务'],
  ['todo_manage', '待办'],
  ['watch_manage', '监听'],
  ['alarm_manage', '闹钟'],
])
const states = new Map(
  Object.entries({
    unfinished: '未完成',
    input_required: '待回答',
    failed: '失败',
    in_progress: '进行中',
    completed: '已结束',
    incomplete: '未完成',
    held: '收尾中',
  }),
)
function describe(name, args = {}, sources) {
  let label = names.get(name) || '调用扩展工具'
  if (name === 'read_session' && sources.get(args?.ref)?.title)
    label += ' · ' + sources.get(args.ref).title.slice(0, 32)
  if (name === 'read_session' && (args.tail === 'true' || args.tail === true))
    label += Number(args.offset) > 0 ? ' · 往前核对' : ' · 核对最新消息'
  if (kinds.has(name)) label = (actions.get(args?.action) || '管理') + kinds.get(name)
  if (name === 'sessions') {
    const scope = [
      args?.day === 'today' && (args.basis === 'started' ? '今天新建' : '今天更新'),
      states.get(args?.status),
      (args?.archived === 'true' || args?.archived === true) && '已归档',
    ].filter(Boolean)
    if (scope.length) label += ' · ' + scope.join(' / ')
  }
  return { label, status: 'running', detail: '' }
}
function parse(result) {
  try {
    return JSON.parse(result?.content?.[0]?.text)
  } catch {}
}
function finish(step, name, data, failed, sources) {
  if (failed || data?.error || data?.ok === false) {
    step.status = 'failed'
    step.detail =
      name === 'fleet_activity' && data?.code === 'invalid_offset' ? '没有可续查的下一页' : '未成功'
    return
  }
  step.status = 'completed'
  // Only accept references actually returned by the oneAgent adapter.
  const add = (r, priority) => {
    const ref = r?.ref
    if (!sources || typeof ref !== 'string' || ref.length > 512 || !/^[^\s/]+:[\w-]+:[^:/\s]+$/.test(ref))
      return
    const old = sources.get(ref)
    const title = typeof r.title === 'string' ? safeLabel(r.title, '', 90) : ''
    sources.set(ref, { ref, title: old?.title || title, priority: Math.max(priority, old?.priority || 0) })
  }
  if (name === 'read_session') add(data, 3)
  if (
    ['sessions', 'fleet_status', 'fleet_activity', 'search_messages'].includes(name) &&
    Array.isArray(data?.sessions)
  )
    for (const row of data.sessions.slice(0, 144)) add(row, name === 'fleet_status' ? 2 : 1)
  if (['fleet_watch', 'watch_manage'].includes(name) && Array.isArray(data?.watches))
    for (const row of data.watches.slice(0, 20)) if (row?.watch) add(row, 2)
  if (name === 'machines' && Array.isArray(data))
    step.detail = data.filter((m) => m?.online).length + ' / ' + data.length + ' 台在线'
  if (
    ['sessions', 'fleet_activity', 'fleet_status', 'search_messages'].includes(name) &&
    Array.isArray(data?.sessions)
  ) {
    step.detail = data.sessions.length + ' 个会话'
    if (data.narrowedFrom > 1) step.detail += ' · 仅今天更新'
    if (data.needsConfirmation) step.detail += ' · 待确认'
    if (
      name === 'fleet_activity' &&
      Number.isSafeInteger(data.scanned) &&
      Number.isSafeInteger(data.candidates)
    ) {
      step.detail += ' · 核对 ' + data.scanned + ' / ' + data.candidates + ' 个候选'
      if (data.priority)
        step.detail =
          '从 ' +
          data.coverage.matchedChats +
          ' 个会话精选 ' +
          data.sessions.length +
          ' 个 · 核对 ' +
          data.scanned +
          ' / ' +
          data.candidates +
          ' 个候选'
      if (data.coverage?.automationOnly > 0)
        step.detail += ' · 另计 ' + data.coverage.automationOnly + ' 个自动会话'
      if (data.next != null) step.detail += ' · 有下一页'
      if (data.gaps?.length) step.detail += ' · ' + data.gaps.length + ' 个缺少证据'
      if (data.partial) step.detail += ' · 节选'
    } else if (data.partial || data.next != null) step.detail += ' · 部分记录'
    if (data.sessions.some((row) => row?.error)) step.detail += ' · 有未读到的会话'
  }
  if (name === 'read_session' && Array.isArray(data?.messages))
    step.detail = data.messages.length + ' 条消息' + (data.partial ? ' · 节选' : '')
  if (name === 'task_status' && Array.isArray(data)) step.detail = data.length + ' 项任务'
  if (Array.isArray(data?.watches) && (name === 'fleet_watch' || name === 'watch_manage')) {
    const n = data.watches.filter((w) => w?.watch && !w?.error).length
    step.detail = n + ' / ' + data.watches.length + ' 项监听'
    if (data.watches.length && !n) step.status = 'failed'
  }
  const id = data?.id || data?.cancelled || data?.runId || data?.watch
  if (!step.detail && typeof id === 'string' && /^[RWEGD][1-9]\d{0,9}$/.test(id)) step.detail = id
}

// The active turn is ephemeral. Rebuild completed operations from the same
// committed Pi tool/result pairs used for recovery, including older chats.
export function operationReader(bot) {
  const live = new Map(),
    cache = new Map()
  // A sessions tool may issue a second real read. Keep one Pi tool/result
  // pair but expose both operations, including the time spent awaiting read.
  if (bot.fleet)
    bot.fleet.observeRead = ({ thread, input }, page, ref) => {
      const active = live.get(input)
      if (active?.thread !== thread || !active.steps.length) return
      finish(active.steps.at(-1), 'sessions', page, false, active.sources)
      active.steps.push(describe('read_session', { ref }, active.sources))
      active.reading = ref
    }
  bot.harness.observeTools = (thread, input) => {
    const steps = []
    const sources = new Map()
    const active = { thread, steps, sources }
    live.set(input, active)
    return (event) => {
      if (!event) {
        live.delete(input)
        return
      }
      if (event.type === 'tool_execution_start') steps.push(describe(event.toolName, event.args, sources))
      if (event.type === 'tool_execution_end' && steps.length) {
        const data = parse(event.result)
        if (active.reading) {
          finish(
            steps.at(-1),
            'read_session',
            data?.evidence,
            event.isError || data?.evidence?.ref !== active.reading,
            sources,
          )
          delete active.reading
        } else finish(steps.at(-1), event.toolName, data, event.isError, sources)
      }
    }
  }
  const saved = bot.engine.sql(
    "SELECT body FROM session_steps WHERE thread=? AND (actor='main' OR (actor=input AND input LIKE 'timer:%')) AND input=? ORDER BY seq DESC LIMIT 16",
  )
  return (thread, row) => {
    const active = live.get(row.id)
    if (active?.thread === thread && active.steps.length)
      return { operations: active.steps.slice(-16).map((s) => ({ ...s })) }
    const key = JSON.stringify([thread, row.id])
    if (cache.has(key)) return cache.get(key)
    const steps = []
    const sources = new Map()
    for (const { body } of saved.all(thread, row.id).reverse()) {
      try {
        const batch = JSON.parse(body)
        const calls =
          batch.find((m) => m.role === 'assistant')?.content?.filter((c) => c.type === 'toolCall') || []
        const results = batch.filter((m) => m.role === 'toolResult')
        calls.forEach((call, i) => {
          if (call.id !== results[i]?.toolCallId || call.name !== results[i]?.toolName) return
          const step = describe(call.name, call.arguments, sources)
          const data = parse(results[i])
          finish(step, call.name, data, results[i].isError, sources)
          steps.push(step)
          const read = data?.evidence
          if (
            call.name === 'sessions' &&
            step.status === 'completed' &&
            read?.ref &&
            data.sessions?.some((r) => r.ref === read.ref)
          ) {
            const detail = describe('read_session', read, sources)
            finish(detail, 'read_session', read, false, sources)
            steps.push(detail)
            if (Array.isArray(read.searches))
              for (const search of read.searches.slice(0, 2)) {
                steps.push({
                  label: '按关键词补查会话正文',
                  status: search.failed ? 'failed' : 'completed',
                  detail: search.failed ? '未能核对' : Math.min(8, Number(search.count) || 0) + ' 条匹配节选',
                })
              }
          }
        })
      } catch {
        /* Never make old chat history unreadable. */
      }
    }
    const items = steps.length ? { operations: steps.slice(-16) } : {}
    const rows = [...sources.values()].sort((a, b) => b.priority - a.priority)
    // Only link tool-returned identities. Replies commonly cite titles, not
    // technical refs. Keep homonyms selectable instead of guessing a machine.
    const answer = row.answer?.toLowerCase() || ''
    const cited = rows
      .filter((r) => row.answer?.includes(r.ref))
      .sort((a, b) => row.answer.indexOf(a.ref) - row.answer.indexOf(b.ref))
    const titled = rows.filter(
      (r) =>
        r.title && answer.includes(r.title.toLowerCase()) && !cited.some((other) => other.title === r.title),
    )
    const linked =
      cited.length || titled.length
        ? [...cited, ...titled]
        : rows.filter((r) => r.priority > 1 || rows.length <= 8)
    if (linked.length) items.sources = linked.slice(0, 8).map(({ ref, title }) => ({ ref, title }))
    if (row.answer !== null) {
      if (cache.size >= 160) cache.delete(cache.keys().next().value)
      cache.set(key, items)
    }
    return items
  }
}
