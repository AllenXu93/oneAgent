import assert from 'node:assert/strict'
import test from 'node:test'
import { assistantExcerpt, assistantNotice, assistantRunStatus, assistantStage, assistantTips, assistantItemDetail, assistantItemStatus } from '../src/lib/assistantPresentation.ts'

test('assistant previews omit empty groups, bound details and use device-local alarm times', () => {
  assert.deepEqual(assistantTips(undefined), [])
  const items = Array.from({ length: 8 }, (_, i) => ({ id: 'G' + i, state: 'review' }))
  const alarm = { id: 'E1', due: new Date(2026, 0, 3, 8, 9).getTime(), state: 'recurring' }
  const groups = assistantTips({ alarms: { count: 1, items: [alarm] }, todos: { count: 0, items: [] }, tasks: { count: 8, items } })
  assert.deepEqual(groups.map(g => g.label), ['任务 8', '闹钟 1'])
  assert.equal(groups[0].items.length, 5)
  assert.equal(assistantItemStatus(items[0]), '待验收')
  assert.equal(assistantItemStatus(alarm), '重复  01-03 08:09')
})

test('assistant progress and run counts support older snapshots', () => {
  assert.equal(assistantRunStatus({ active_runs: 2, waiting_runs: 1 }), '分身处理中 2 · 等你回答 1')
  assert.equal(assistantRunStatus({ pending: true }), '')
  assert.equal(assistantStage({ status: 'queued', ahead: 3, reply: '已接收' }), '排队中 · 前面还有 3 条')
  assert.equal(assistantStage({ stage: '正在核实', reply: '旧阶段' }), '正在核实')
  assert.equal(assistantStage({ reply: '排队中' }), '排队中')
  assert.equal(assistantStage({}), '正在回复…')
})

test('system events never present the worker wake prompt as a user message', () => {
  for (const item of [{ kind: 'agent', id: 'opaque' }, { id: 'agent/5' }])
    assert.equal(assistantNotice({ ...item, text: 'internal' }), '分身回报')
  for (const id of ['watch:1', 'watch:goal:G1', 'timer:1'])
    assert.equal(assistantNotice({ id, text: '事件' }), '事件')
  assert.equal(assistantNotice({ kind: 'user', id: 'client-id', text: 'watch:1' }), '')
})

test('monitor details show last check and keep paused schedules quiet', () => {
  const item = { due: 1234567890000, checked: 1234567590000, detail: '每 5 分钟', failed: true, state: 'recurring' }
  assert.match(assistantItemDetail(item), /每 5 分钟 .*检查失败/)
  assert.match(assistantItemStatus(item), /^待重试/)
  assert.equal(assistantItemStatus({ ...item, state: 'paused' }), '已暂停')
})

test('only active runs enter the session overview', () => {
  const run = { id: 'R3', label: '核查进展', state: 'waiting' }
  const groups = assistantTips({ runs: { count: 1, items: [run] } })
  assert.equal(groups[0].label, '分身 1')
  assert.equal(assistantItemStatus(run), '等待跟进')
  assert.deepEqual(assistantTips({ runs: { count: 0, items: [] } }), [])
})

test('assistant toolbox exposes all groups and watch receipts stay inert', () => {
  const tabs = assistantTips({ memories: {count: 1, items: [{id: 'M1', label: '发布偏好'}]} }, true)
  assert.equal(tabs.length, 6)
  assert.equal(tabs.find(t => t.key === 'memories').items[0].label, '发布偏好')
  const reply = '最新回复节选\n\n    [报告](file:///file)'
  assert.equal(assistantExcerpt({id:'watch:3',reply}), '[报告](file:///file)')
  assert.equal(assistantExcerpt({id:'normal',reply}), '')
})

test('the iOS toolbox handles empty groups returned as null arrays by older gateways', () => {
  const tips = assistantTips({
    runs: { count: 0, items: null },
    memories: { count: 0, items: null },
    alarms: { count: 1, items: [{ id: 'E1', label: '完成汇报' }] },
  }, true)
  assert.equal(tips.length, 6)
  assert.deepEqual(tips.find(t => t.key === 'runs').items, [])
  assert.deepEqual(tips.find(t => t.key === 'memories').items, [])
  assert.equal(tips.find(t => t.key === 'alarms').items[0].id, 'E1')
})

test('assistant back gesture requires a single rightward edge drag and a distance or fling threshold', async () => {
  const { startsBackSwipe, finishesBackSwipe } = await import('../src/lib/assistantPresentation.ts')
  assert.equal(startsBackSwipe(10, 18, 3, 1), true)
  assert.equal(startsBackSwipe(80, 18, 3, 1), false)
  assert.equal(startsBackSwipe(10, 18, 21, 1), false)
  assert.equal(startsBackSwipe(10, 18, 3, 2), false)
  assert.equal(finishesBackSwipe(50, 4, 0.2, 390), false)
  assert.equal(finishesBackSwipe(50, 4, 0.9, 390), true)
  assert.equal(finishesBackSwipe(125, 4, 0, 390), true)
  assert.equal(finishesBackSwipe(125, 160, 0, 390), false)
})
