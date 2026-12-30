import test from 'node:test'
import assert from 'node:assert/strict'
import { Progress } from '../skills/oneagent/progress.js'

const day = '2026-12-30'
const time = (seconds) => new Date(2026, 11, 30, 0, 0, seconds).toISOString()
const event = (seconds, text, turn_id = 'a', type = 'assistant') => ({
  type,
  text,
  turn_id,
  ts: time(seconds),
})
const request = (seconds, text, turn) => event(seconds, text, turn, 'user')
const ref = 'local:codex:demo'
function fixture(messages, cwd = '/project') {
  let reads = 0
  const progress = new Progress({
    machines: async () => [{ machine: 'local', online: true }],
    activityCatalogue: async ({ archived }) => ({
      sessions: archived ? [] : [{ ref, cwd, started_at: time(-120), updated_at: time(90000) }],
    }),
    transcript: async (key) => {
      assert.equal(key, ref)
      reads++
      return { ref, messages }
    },
  })
  return { progress, reads: () => reads }
}
async function row(messages, cwd) {
  const f = fixture(messages, cwd)
  const page = await f.progress.activity({ day }, { summary: true })
  assert.equal(f.reads(), 1)
  assert.equal(page.sessions.length, 1)
  return page.sessions[0]
}

test('middle delivery and its later reversal survive a long tail of updates in a single read', async () => {
  const delivery = '导出器已交付，回归 43 项通过，报告存入 /out/result.md，版本 v4。'
  const reversal = '复验发现丢行，已回退 v4。'
  const events = [
    request(1, '做导出器'),
    event(2, '…'),
    event(3, delivery),
    request(4, '请复验', 'b'),
    event(5, reversal, 'b'),
    request(6, '检查旧版本', 'c'),
    ...Array.from({ length: 20 }, (_, i) => event(i + 7, '检查中 ' + i, 'c')),
  ]
  const result = await row(events.reverse())
  assert.equal(result.firstRequestAt, day + ' 00:00:01')
  assert.equal(result.latestRequestAt, day + ' 00:00:06')
  assert.equal(result.messages.length, 6)
  assert.equal(result.messages.at(-1).text, '检查中 19')
  assert.equal(
    result.messages.some((m) => [delivery, reversal].includes(m.text)),
    false,
  )
  assert.deepEqual(result.highlights.slice(0, 2), [
    { ts: day + ' 00:00:03', role: 'assistant', text: delivery, turn: 'a' },
    { ts: day + ' 00:00:05', role: 'assistant', text: reversal, turn: 'b' },
  ])
  assert.ok(result.partial)
})

test('one turn can retain a failure and recovery before the latest progress notice', async () => {
  const result = await row([
    request(1, '部署'),
    event(2, '…'),
    event(3, '连接失败，缺少测试权限。'),
    event(4, '…'),
    event(5, '已重新授权，测试环境连接恢复。'),
    event(6, '…'),
    event(7, '…'),
  ])
  assert.deepEqual(
    result.highlights.map((m) => m.text),
    ['连接失败，缺少测试权限。', '已重新授权，测试环境连接恢复。'],
  )
  assert.equal(result.firstRequestAt, result.latestRequestAt)
})

test('only dated local-day events contribute, unknown requests never inherit catalogue timestamps', async () => {
  const result = await row([
    request(-1, '昨日请求'),
    event(-1, '昨日回复'),
    request(86400, '明日请求'),
    event(86400, '明日回复'),
    { ...request(1, '无时间请求'), ts: null },
    { ...event(2, '坏时间'), ts: '2026-02-30T01:01:01Z' },
    event(0, '跨日工作的结论', null),
    event(86399, '最新进度'),
  ])
  assert.equal(result.count, 2)
  assert.equal(result.firstRequestAt, null)
  assert.equal(result.latestRequestAt, null)
  assert.equal(result.missingTime, 2)
  assert.equal(result.missingTurn, 1)
  assert.ok(result.partial)
  assert.deepEqual(result.highlights, [
    { ts: day + ' 00:00:00', text: '跨日工作的结论', role: 'assistant', turn: null },
  ])
  assert.doesNotMatch(JSON.stringify(result), /昨日|明日|无时间|坏时间/)
})

test('deduplicate replayed events and equal excerpts; order by actual instants within one second', async () => {
  const earlier = { ...event(2, 'first'), ts: time(2).replace('.000', '.010'), id: 'earlier' }
  const later = { ...event(2, 'second'), ts: time(2).replace('.000', '.990') }
  const result = await row([
    request(0, 'ask'),
    event(1, '  second  '),
    later,
    earlier,
    earlier,
    event(3, 'tail'),
    event(4, 'tail'),
  ])
  assert.equal(result.count, 6)
  assert.deepEqual(
    result.highlights.map((m) => m.text),
    ['first', 'second'],
  )
  assert.equal(Object.hasOwn(result.messages[0], 'at'), false)
  assert.deepEqual((await row([request(0, 'ask'), event(1, 'answer')])).highlights, [])
})

test('cost stays bounded for very long sessions and no extra fields leak to turn status', async () => {
  const events = [
    request(1, '检查'),
    ...Array.from({ length: 1000 }, (_, i) => event(i + 2, String(i).padStart(3, '0') + '🌐'.repeat(200))),
  ]
  const result = await row(events)
  assert.equal(result.count, 1001)
  assert.equal(result.highlights.length, 3)
  assert.equal(new Set(result.highlights.map((m) => m.text)).size, 3)
  for (const m of result.highlights) {
    assert.ok(m.text.length <= 180 && m.text.isWellFormed())
    assert.deepEqual(Object.keys(m).sort(), ['role', 'text', 'ts', 'turn'])
  }
  const status = await fixture(events).progress.transcript(ref, null, 'a')
  for (const field of ['highlights', 'firstRequestAt', 'latestRequestAt']) assert.ok(!(field in status))
})

test('automatic-only sessions have no highlights; probe detection checks even unsampled requests', async () => {
  const probe = '/tmp/oneagent-codex-probe-test'
  for (const [kind, text] of [
    ['approval', 'The following is the Codex agent history whose request action you are assessing.'],
    ['memory', 'This is a private memory review of the most recent interaction'],
    ['probe', 'Answer OK.'],
  ]) {
    const result = await row([request(0, text), event(1, 'automatic answer'), event(2, 'OK')], probe)
    assert.equal(result.automation, kind)
    assert.deepEqual(result.highlights, [])
  }
  const mixed = await row(
    [
      request(0, 'Answer OK.'),
      request(1, '手动请求', 'b'),
      event(2, '手动结果', 'b'),
      request(3, 'Answer OK.', 'c'),
      ...Array.from({ length: 10 }, (_, i) => event(i + 4, 'OK', 'c')),
    ],
    probe,
  )
  assert.equal(mixed.automation, undefined)
  assert.ok(mixed.highlights.some((m) => m.text === '手动结果'))
})

test('last answer stays in the six-message sample after consecutive unanswered requests', async () => {
  for (const n of [4, 5, 12]) {
    const followups = Array.from({ length: n }, (_, i) => request(i + 4, 'follow up ' + i, 'u' + i))
    const result = await row(
      [
        request(0, 'first'),
        event(1, 'earlier delivery'),
        request(2, 'second', 'b'),
        event(3, 'latest answer', 'b'),
        ...followups,
      ].reverse(),
    )
    assert.deepEqual(
      result.messages.map((m) => m.text),
      ['first', 'latest answer', ...followups.slice(-4).map((m) => m.text)],
    )
    assert.equal(result.messages[1].cite, ref + '#b @ ' + day + ' 00:00:03')
    assert.equal(result.firstRequestAt, result.messages[0].ts)
    assert.equal(result.latestRequestAt, result.messages.at(-1).ts)
    assert.deepEqual(
      result.highlights.map((m) => m.text),
      ['earlier delivery'],
    )
  }
})
