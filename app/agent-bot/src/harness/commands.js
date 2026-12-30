import { taskLine } from './tasks.js'
import { check } from '../errors.js'

export const guide = [
  '**并行任务**',
  '- `/subtask G1 子任务`，`/todo G1 内容`、`/todo session 内容`、`/todo D1 子项`、`/todo D1 done|open`。查看用 `/todo` 或 `/task G1`。',
  '- `/runs`、`/runinfo R1`、`/tell R1 补充`、`/cancel R1`、`/merge R1` 查看、补充、取消或采纳分身建议。',
  '- `/work 任务内容`，多行时每行独立执行。',
  '- `/tasks` 查看本对话，`/attention` 看需要你处理的任务，`/task G1` 查看执行记录。',
  '- `/follow G1 补充说明` 或 `@G1 补充说明`，`/done G1` 验收，`/cancel G1` 停止，`/retry G1` 重试。',
  '- `/aftertask G1,G2 汇总结果` 在两个前置任务验收后执行。',
  '- `/bind G1 build.end` 订阅事件，`/unbind G1 build.end` 解除。`/signal build.end 内容` 投递事件。',
  '- `/skills`、`/skill 名称 问题`、`/mcp` 查看或使用扩展。',
].join('\n')

export function taskCommand(board, msg, cmd, rest, canRun) {
  const thread = msg.thread
  const [id, ...words] = rest.split(/\s+/)
  const body = rest.slice(id.length).trim()
  if (cmd === '/todo') {
    const todos = rest ? board.todo(thread, id, body) : board.todos(thread)
    return { todos, reply: todoLines(todos).join('\n') || '当前会话暂无独立待办。' }
  }
  if (cmd === '/work' || cmd === '/aftertask' || cmd === '/subtask') {
    check(canRun, '请先配置模型')
    const after = cmd === '/aftertask'
    const goals =
      after || cmd === '/subtask'
        ? [body]
        : rest
            .split(/\r?\n/)
            .map((t) => t.trim())
            .filter(Boolean)
    const ids = board.create(thread, goals, after ? id.split(',') : [], cmd === '/subtask' ? id : undefined)
    return {
      reply:
        '已登记 ' +
        ids.length +
        ' 个任务，输入 `/tasks` 查看进度。\n\n' +
        ids.map((key, i) => '- **' + key + '** ' + goals[i].slice(0, 100)).join('\n'),
      ids,
    }
  }
  if (cmd === '/signal') {
    const r = board.trigger({ thread, source: 'chat', id: msg.id, topics: [id], data: body })
    return { reply: '事件送达 ' + r.tasks.length + ' 个任务。' }
  }
  if (cmd === '/attention') {
    const needs = board
      .list(thread)
      .filter((t) => ['blocked', 'uncertain', 'failed', 'review'].includes(t.state))
    return { reply: needs.map(taskLine).join('\n\n') || '本对话没有待回答、需核对、失败或待验收的任务。' }
  }
  if (cmd === '/tasks' && (rest === 'all' || !rest)) {
    const list = board.list(thread, rest === 'all')
    return { reply: list.map(taskLine).join('\n\n') || '本对话暂无跟进任务。', goals: list }
  }
  if (!/^G[1-9]\d*$/.test(id)) return
  if (cmd === '/task') {
    const g = board.detail(thread, id)
    return {
      reply: [
        taskLine(g),
        g.parent && '父任务 ' + g.parent,
        g.children.length && '子任务 ' + g.children.join('、'),
        ...todoLines(g.todos),
        g.dependencies.length && '前置任务 ' + g.dependencies.join('、'),
        g.topics.length && '事件 ' + g.topics.join('、'),
        ...g.runs
          .slice(0, 5)
          .map(
            (r) =>
              '**第 ' +
              r.generation +
              ' 轮 · ' +
              r.state +
              '**\n\n' +
              (r.summary || (r.state === 'running' ? '执行中' : '无报告')).slice(0, 1800),
          ),
      ]
        .filter(Boolean)
        .join('\n\n'),
    }
  }
  if (cmd === '/follow') {
    board.input(thread, id, body)
    return { goalId: id, reply: '补充内容已存入 ' + id + '，下一轮处理。' }
  }
  if (cmd === '/bind' || cmd === '/unbind') {
    board.subscribe(thread, id, body, cmd === '/unbind')
    return { reply: id + (cmd === '/bind' ? ' 已订阅 ' : ' 已取消订阅 ') + body }
  }
  if (['/retry', '/cancel', '/done'].includes(cmd)) {
    check(!words.length, '只需提供任务编号')
    board.resolve(thread, id, cmd.slice(1))
    return { reply: taskLine(board.detail(thread, id)) }
  }
}

function todoLines(rows) {
  return rows.map(
    (t) => '- ' + (t.done ? '[x] ' : '[ ] ') + t.id + (t.parent ? ' ← ' + t.parent : '') + ' ' + t.body,
  )
}
