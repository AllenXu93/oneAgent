import assert from 'node:assert/strict'
import test from 'node:test'
import { composerDraft, saveComposerDraft } from '../src/lib/composerDrafts.ts'
import { selectNewEngine, cancelTarget, incompatibleSetting } from '../src/lib/sessionControls.ts'

test('in-memory draft expires and cannot cross a conversation or a login', () => {
  let current = true
  const first = () => current
  const draft = { text: 'test', images: [{ uri: 'fake:image' }] }
  saveComposerDraft(first, 'one', draft, 0)
  assert.deepEqual(composerDraft(first, 'one', 1000), draft)
  assert.equal(composerDraft(first, 'two', 1000).text, '')
  assert.equal(composerDraft(() => true, 'one', 1000).text, '')
  assert.equal(composerDraft(first, 'one', 20 * 60_000).images.length, 0)
  saveComposerDraft(first, 'one', draft)
  saveComposerDraft(first, 'one')
  assert.equal(composerDraft(first, 'one').text, '')
  current = false
  saveComposerDraft(first, 'one', draft)
  current = true
  assert.equal(composerDraft(first, 'one').text, '')
})

test('cancel requires a live session and a concrete worker turn', () => {
  const id = 'turn_66d091a90d5e43cb0dd20913'
  assert.equal(cancelTarget(true, id), id)
  assert.equal(cancelTarget(false, id), undefined)
  for (const placeholder of ['c1', 'history_' + id, '', undefined]) assert.equal(cancelTarget(true, placeholder), undefined)
})

test('validate inherited and selected effort against available model capabilities', () => {
  assert.equal(incompatibleSetting('high', ['low']), true)
  assert.equal(incompatibleSetting('low', ['low']), false)
  assert.equal(incompatibleSetting('high', []), false)
  assert.equal(incompatibleSetting('', ['low']), false)
})

test('a late machine catalog can replace a suggestion, never an explicit Agent choice', () => {
  const catalog = [{ cli: 'codex', installed: true }, { cli: 'claude', installed: false }]
  assert.equal(selectNewEngine('claude', undefined, catalog), 'codex')
  assert.equal(selectNewEngine('claude', 'claude', catalog), 'claude')
  assert.equal(selectNewEngine('claude', '', catalog), '')
  assert.equal(selectNewEngine('agy', undefined, undefined), 'agy')
})

test('withdrawing twice restores each message and preserves the text and images already being edited', async () => {
  const { restoreComposer, queuedKey, queuedDrafts, alternateDrafts } = await import('../src/lib/composerDrafts.ts')
  const { reconcileQueue } = await import('../src/lib/echoes.ts')
  const login = () => true
  const editing = { text: 'next', images: [{ uri: 'mock:next' }] }
  const first = { text: '', images: [{ uri: 'mock:photo' }] }
  const second = { text: 'second', images: [] }
  saveComposerDraft(login, 's', editing)
  queuedDrafts.write(login, queuedKey('s', 't'), first)
  const queue = connection => reconcileQueue({ session: 's', items: [] }, 's',
    [{ turn_id: 't', text: 'image placeholder', has_images: true }], [],
    id => queuedDrafts.read(connection, queuedKey('s', id))).items[0]
  assert.equal(queue(login).text, '')
  assert.deepEqual(queue(login).images, first.images)
  assert.equal(queue(() => true).missingImages, true)
  let others = restoreComposer(login, 's', first, [])
  assert.deepEqual(composerDraft(login, 's'), first)
  others = restoreComposer(login, 's', second, others)
  assert.deepEqual(composerDraft(login, 's'), second)
  assert.deepEqual(others, [editing, first])
  assert.deepEqual(alternateDrafts.read(login, 's'), others)
  assert.equal(alternateDrafts.read(() => true, 's'), undefined)
  others = restoreComposer(login, 's', others[0], others, true)
  assert.deepEqual(composerDraft(login, 's'), editing)
  assert.deepEqual(others, [first, second])
})
