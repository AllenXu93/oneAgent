import { check } from '../../src/errors.js'
import { manageTool, once, previous } from '../../src/management-guard.js'
import { targets } from './progress.js'

// Only the model interprets conversation text. Local subscriptions cannot
// send work to a session. Scope and identity are checked by Observer.
export function watchTools(fleet, { thread, input, role, child, background }, capture) {
  if (!thread || !input || child || background || (role && role !== 'router')) return []
  const { engine, observer } = fleet
  const meta = { thread, input }
  async function manage({ action, id, refs, notify, body, includeSubagents }) {
    if (action === 'list') return { items: observer.watches(thread) }
    if (action === 'cancel') {
      check(typeof id === 'string' && id.length <= 32, '请先 list 查本对话的 W 编号。')
      return once(engine, meta, ['unwatch', id], () => {
        observer.stop(thread, id)
        return { cancelled: id }
      })
    }
    const finish = action === 'followup' || action === 'onfinish'
    check(action === 'add' || finish, '未知监听操作。')
    check(
      typeof refs === 'string' && refs.trim() && refs.length <= 10000,
      '缺少目标。请依据上下文选择完整 ref，必要时先用 sessions 查找。',
    )
    check(
      notify === undefined || (!finish && ['progress', 'results', 'completed'].includes(notify)),
      'notify 仅用于 add，请选 progress、results 或 completed。',
    )
    check(
      body === undefined || (finish && typeof body === 'string' && body.trim() && body.length <= 1000),
      'body 仅用于结束回查，请提供不超过 1000 字的只读问题。',
    )
    const list = targets(refs)
    const key = (r) => ['watch', r.ref + (r.turn ? '#' + r.turn : ''), finish ? 'followup' : 'add']
    const saved = list.map((r) => previous(engine, meta, JSON.stringify(key(r))))
    const missing = list.filter((_, i) => !saved[i])
    const fresh = missing.length
      ? await observer.track(thread, missing, {
          followup: finish ? body?.trim() || '核对本轮结果、证据和遗留问题。' : undefined,
          completedOnly: notify === 'completed',
          progress: notify === undefined ? undefined : notify === 'progress',
          includeSubagents: includeSubagents === 'true',
          verifyTurn: true,
          record: (result) => once(engine, meta, key(result), () => result),
        })
      : { watches: [] }
    const watches = saved.map((item) => item || fresh.watches.shift())
    const result = {
      watches,
      notice: finish
        ? '有 W 编号的目标在结束时回查一次。'
        : '按回执 notify 通知。completed 仅成功完成，results 含卡点和其他结束状态，progress 另报新进展。会话已结束时等待后续活动，不派单。',
    }
    capture(result)
    return result
  }
  const watch = manageTool(
    'watch_manage',
    '仅管理当前对话的监听。由你结合本条用户要求和上下文选择目标。list 查看。add 持续监听，notify=progress 也报新进展，results 只报卡点和结果，completed 仅在成功完成时通知。相同 refs 再 add 可切换模式。followup 在结束时回查一次，body 为只读问题。add、followup 必传 refs，用逗号分隔完整会话 ref，最多 12 个。仅明确限定当前轮时附 #真实轮次。cancel 传 W 编号 id。子会话默认跳过，用户明确要求包含分身才传 includeSubagents=true。',
    ['action', 'refs', 'notify', 'id', 'body', 'includeSubagents'],
    manage,
  )
  watch.parameters.properties.action.enum = ['list', 'add', 'followup', 'onfinish', 'cancel']
  watch.parameters.properties.notify.enum = ['progress', 'results', 'completed']
  return [watch]
}
