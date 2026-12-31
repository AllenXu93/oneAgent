import assert from 'node:assert/strict'
import test from 'node:test'
import { refOf } from '../src/lib/api.ts'
import { busyMessage, rejectedMessage, waitingMessage } from '../src/lib/sendFailure.ts'
import { detailBlocks, mergeSummary, summaryTurns } from '../src/lib/summary.ts'
import { buildTurns, turnParts } from '../src/lib/turns.ts'
import { applyTranscript, needsWindowReload } from '../src/lib/transcript.ts'
import { component } from './component.mjs'

const { reconcileRecent } = component('lib/stream.ts', {
  'react-native': {}, './api': { refOf }, './transcript': { applyTranscript }, '../../../../shared/session-wire.ts': {},
})
const row = { machine: 'mac', engine: 'codex', native_id: 'one', status: 'completed', updated_at: '2026-12-01T00:00:00Z' }
const old = { ...row, native_id: 'two' }
const list = { sessions: [row, old], total: 2 }

test('a recent activity probe corrects a missed status-only push while keeping older conversations', () => {
  const page = newest => ({ sessions: [newest], total: 2 })
  assert.equal(reconcileRecent(list, page({ ...row })), list)
  const running = { ...row, status: 'in_progress' }
  const corrected = reconcileRecent(list, page(running))
  assert.deepEqual(corrected.sessions, [running, old])
  assert.equal(corrected.sessions[1], old)
  assert.deepEqual(reconcileRecent(corrected, page(row)), list)
  assert.equal(reconcileRecent(list, page({ ...row, native_id: 'new' })), undefined)
  assert.equal(reconcileRecent(list, { ...page(row), total: 1 }), undefined)
})

test('a missed transcript needs a reload, a matching push before verification avoids a reload', async () => {
  const prior = { session: refOf(row), events: [], next_cursor: 1, status: 'completed' }
  const probe = async () => ({ ...prior, status: 'in_progress', next_cursor: 2 })
  const pushed = applyTranscript(prior, { type: 'transcript', ...await probe(), events: [
    { type: 'user', turn_id: 't', text: 'continue', position: 2 },
  ] })
  assert.equal(await needsWindowReload('verify', true, prior, probe), true)
  assert.equal(await needsWindowReload('verify', true, pushed, probe), false)
  const [turn] = buildTurns(pushed.events, pushed.status)
  assert.equal(turn.running, true)
  assert.equal(turn.blocks[0].text, 'continue')
})

test('explicit writer rejection is actionable without exposing CLI flags, run ids or internal errors', () => {
  for (const text of [
    'session abc is already running; wait for it to finish or use send to add a task',
    'native session abc was written within 30s and may still run elsewhere; add --force to continue',
    'session: native session in use',
    '等待 Codex 释放写入权超时，消息未发送: engine: session is in use by another writer',
  ]) assert.equal(rejectedMessage(text), '消息未发送。' + busyMessage)
  assert.match(rejectedMessage('native session abc is already being controlled; close its terminal'), /其他终端/)
  assert.doesNotMatch(rejectedMessage('session is not running'), /占用/)
  assert.match(rejectedMessage('machine is offline'), /离线/)
})

test('writer waits stay distinct from failures across stream, summary and expanded detail', () => {
  const raw = 'engine: session is in use by another writer'
  const [live] = buildTurns([
    { type: 'notice', kind: 'writer_busy', text: 'worker waiting' },
    { type: 'error', error_kind: 'busy', text: 'untranslated' },
  ], 'incomplete')
  const history = mergeSummary(undefined, { next_cursor: 5, turns: [
    { key: 'id:x', order: 1, notices: ['writer_wait', 'error: ' + raw] },
  ] })
  const [folded] = summaryTurns(history, [], 5)
  const expanded = detailBlocks({ blocks: [{ kind: 'writer_wait' }, { kind: 'error', error: raw }] })
  for (const blocks of [live.blocks, folded.blocks, expanded]) {
    assert.equal(blocks[0].waitingForWriter, true)
    assert.equal(blocks[0].text, waitingMessage)
    assert.equal(blocks[1].writerConflict, true)
    assert.equal(blocks[1].text, busyMessage)
    assert.ok(turnParts({ blocks }).visible.has(blocks[1]))
  }
  assert.equal(detailBlocks({ blocks: [{ kind: 'error', error: 'tool failed' }] })[0].text, 'tool failed')
})
