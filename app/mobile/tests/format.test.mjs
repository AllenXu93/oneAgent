import assert from 'node:assert/strict'
import test from 'node:test'

import { inActivityWindow, isLive, listStatus, listStatusMatches, sessionLocation, sessionPrice, statusLabel, statusTone, windowCutoff } from '../src/lib/format.ts'

function at(daysAgo) {
  return new Date(Date.now() - daysAgo * 86_400_000).toISOString()
}

test('activity filters match the desktop states without a default cutoff', () => {
  const now = Date.now()
  assert.equal(windowCutoff('all', now), 0)
  assert.equal(listStatus({ status: 'in_progress', updated_at: at(0) }, now), '运行中')
  assert.equal(listStatus({ status: 'held', updated_at: at(0) }, now), '待处理')
  assert.equal(listStatus({ status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }, now), '待处理')
  assert.equal(listStatus({ status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(2) }, now), '已结束')
  assert.equal(listStatus({ status: 'failed', updated_at: at(3) }, now), undefined)
})

test('status selections retain answers, completed turns and old failures', () => {
  const now = Date.now()
  const waiting = { status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }
  assert.equal(listStatusMatches(waiting, '待回答', now), true)
  assert.equal(listStatusMatches(waiting, '仅活跃', now), true)
  assert.equal(listStatusMatches({ status: 'done' }, '已完成', now), true)
  assert.equal(listStatusMatches({ status: 'cancelled' }, '已完成', now), false)
  assert.equal(listStatusMatches({ status: 'error', updated_at: at(30) }, '失败', now), true)
})

test('status tone names one colour per outcome', () => {
  assert.equal(statusTone({ status: 'in_progress' }), 'run')
  assert.equal(statusTone({ status: 'held' }), 'wait')
  assert.equal(statusTone({ status: 'failed' }), 'fail')
  assert.equal(statusTone({ status: 'completed' }), 'ok')
  assert.equal(statusTone({ status: 'cancelled' }), 'idle')
})

test('a session waiting for an answer stays amber however old', () => {
  const session = { status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }
  assert.equal(statusTone(session), 'wait')
  assert.equal(statusLabel(session), '等回答')
})

test('an abandoned conversation quiets after a day', () => {
  const recent = { status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(0.5) }
  assert.equal(statusTone(recent), 'wait')
  assert.equal(statusLabel(recent), '已中断')

  const old = { status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(2) }
  assert.equal(statusTone(old), 'idle')
  assert.equal(statusLabel(old), '已中断')
})

test('nanosecond timestamps still tell a recent stop from an old one', () => {
  const nanos = (daysAgo) => at(daysAgo).replace('Z', '123456789Z')
  assert.equal(
    statusTone({ status: 'incomplete', incomplete_reason: 'timeout', updated_at: nanos(0.5) }),
    'wait',
  )
  assert.equal(
    statusTone({ status: 'incomplete', incomplete_reason: 'timeout', updated_at: nanos(2) }),
    'idle',
  )
})

test('session location uses compact project-relative paths or the last two directory components', () => {
  const project = { project_name: 'App', project_path: '/src/repo', workspace: 'Work' }
  assert.equal(sessionLocation({ ...project, cwd: '/src/repo/' }), 'App')
  assert.equal(sessionLocation({ ...project, cwd: '/src/repo/packages/mobile' }), 'App/packages/mobile')
  assert.equal(sessionLocation({ ...project, cwd: '/src/repo/packages/mobile/src' }), 'App/…/src')
  assert.equal(sessionLocation({ ...project, cwd: '/other/repo/tmp' }), 'App')
  assert.equal(sessionLocation({ cwd: '/src/team-a/api' }), 'team-a/api')
  assert.equal(sessionLocation({ cwd: 'C:\\src\\team-b\\api\\' }), 'team-b/api')
  assert.equal(sessionLocation({ project_path: '/work/repo', cwd: '/work/repo/web' }), 'repo/web')
  assert.equal(sessionLocation({ cwd: '/src/team-a/api', workspace: 'Old' }, 'team-a'), 'team-a/api')
  assert.equal(sessionLocation({ cwd: '/src/team-a/api', workspace_override: 'none' }, 'Old'), 'team-a/api')
  assert.equal(sessionLocation({ cwd: '/private/checkout', is_worktree: true, workspace: 'App' }), 'App')
  assert.equal(sessionLocation({ cwd: '/private/checkout', is_worktree: true }), '未归组')
  assert.equal(sessionLocation({ cwd: '/Users/alexx/demo', workspace_id: 'id' }, 'id'), '~/demo')
  assert.equal(sessionLocation({}), '')
})

test('all running statuses use the same indicator, summary and activity filters', () => {
  for (const status of ['in_progress', 'running', 'working', 'starting', 'active']) {
    assert.equal(statusTone({ status }), 'run')
    assert.equal(statusLabel({ status }), '运行中')
    assert.equal(listStatusMatches({ status }, '运行中', Date.now()), true)
    assert.equal(listStatusMatches({ status }, '仅活跃', Date.now()), true)
  }
})

test('the board, unread filter and conversation agree about live and pending sessions', () => {
  for (const status of ['running', 'active', 'starting', 'working', 'waiting']) {
    assert.equal(isLive({ status }), true, status)
  }
  assert.equal(listStatus({ status: 'waiting', updated_at: at(30) }, Date.now()), '待处理')
})

test('board time filters are strict even for pins, while the timeline can retain pins', () => {
  const cutoff = windowCutoff('1h', Date.now())
  const old = { updated_at: at(5), pin: { value: true } }
  assert.equal(inActivityWindow(old, cutoff, false), false)
  assert.equal(inActivityWindow(old, cutoff, true), true)
  assert.equal(inActivityWindow(old, 0, false), true)
  assert.equal(inActivityWindow({ updated_at: new Date(cutoff).toISOString() }, cutoff, false), true)
  assert.equal(inActivityWindow({ updated_at: 'unknown' }, cutoff, false), false)
})

test('month filters clamp to the last available day and session estimates distinguish partial from unknown', () => {
  assert.equal(windowCutoff('1m', +new Date(2024, 2, 31, 13)), +new Date(2024, 1, 29, 13))
  assert.equal(sessionPrice({ cost_usd: 0, unpriced: ['a'], models: [{ priced: false }] }), '未定价')
  assert.equal(sessionPrice({ cost_usd: 1, unpriced: ['b'] }), '≥ $1.00')
  assert.equal(sessionPrice({ cost_usd: 0 }), '$0')
})

test('live approvals need attention without disabling live controls', () => {
  const s = { status: 'in_progress', incomplete_reason: 'approval_required' }
  assert.equal(isLive(s), true)
  assert.equal(statusLabel(s), '待审批')
  assert.equal(statusTone(s), 'wait')
  assert.equal(listStatus(s, Date.now()), '待处理')
  assert.equal(listStatusMatches(s, '待审批', Date.now()), true)
  assert.equal(listStatusMatches(s, '待回答', Date.now()), false)
  assert.equal(statusLabel({ ...s, status: 'completed' }), '已完成')
})
