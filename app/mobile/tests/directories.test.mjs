import assert from 'node:assert/strict'
import test from 'node:test'
import { directoryChoices, directoryName, filterDirectories, isAbsoluteDirectory, validDirectoryPage } from '../src/lib/directories.ts'

const member = { machine: 'mac', key: 'a', name: 'proj', path: '/old', paths: ['/code/app', '/other/app'] }
const groups = [{ name: '客户端', id: 'a', members: [
  member, { machine: 'linux', key: 'b', path: '/server' }, { key: 'unknown', path: '/no-owner' },
] }]

test('directories belong to the chosen machine, including legacy machine-local catalog entries', () => {
  const catalog = [
    { name: 'Local', key: 'c', path: '/local' },
    { machine: 'linux', path: '/wrong' },
    { key: 'd', path: '/fallback', paths: [''] },
    { key: 'e', paths: ['/code/app'] },
  ]
  const sessions = [{ machine: 'linux', cwd: '/other' }, { machine: 'mac', cwd: '/archived', archived: true }]
  assert.deepEqual(directoryChoices('', sessions, groups, catalog), [])
  const choices = directoryChoices('mac', sessions, groups, catalog)
  assert.deepEqual(choices.map(row => row.path).sort(), ['/code/app', '/fallback', '/local', '/other/app'])
  assert.equal(choices.find(row => row.path === '/code/app').workspace, '客户端')
  assert.equal(directoryName('C:\\Users\\demo\\Work Space\\'), 'Work Space')
  assert.equal(directoryName('/'), '/')
})

test('recency spans engines with no eight-item cutoff, and distinct worktrees keep exact paths', () => {
  const sessions = Array.from({ length: 10 }, (_, i) => ({
    machine: 'mac', engine: 'claude', cwd: '/code/' + i, updated_at: '2026-03-10T10:00:0' + i + 'Z',
  }))
  sessions.push(
    { machine: 'mac', engine: 'codex', cwd: '/other/app', is_worktree: true, updated_at: '2026-03-10T10:00:10.270345Z' },
    { machine: 'mac', engine: 'agy', cwd: '/other/app', updated_at: '2026-02-01T00:00:00Z' },
  )
  const choices = directoryChoices('mac', sessions, groups)
  const recent = filterDirectories(choices, 'recent', '')
  assert.equal(recent.length, 11)
  assert.deepEqual(recent.slice(0, 2).map(row => row.path), ['/other/app', '/code/9'])
  assert.equal(recent[0].worktree, true)
  assert.equal(recent.at(-1).path, '/code/0')
  assert.deepEqual(filterDirectories(choices, 'workspace', ' 客户端   APP ').map(row => row.path), ['/other/app', '/code/app'])
  assert.deepEqual(filterDirectories(choices, 'all', '客户端 OTHER'), [recent[0]])
  assert.deepEqual(filterDirectories(choices, 'recent', '/code/app'), [])
})

test('a linked checkout can be found by its original project or merged workspace name', () => {
  const sessions = [
    { machine: 'mac', cwd: '/wt/issue 301', workspace_id: 'a', project_name: 'oneAgent', is_worktree: true },
    { machine: 'mac', cwd: '/wt/other', workspace_id: 'a', workspace_override: 'none' },
  ]
  const choices = directoryChoices('mac', sessions, groups)
  assert.deepEqual(filterDirectories(choices, 'workspace', 'ONEAGENT 客户端').map(row => row.path), ['/wt/issue 301'])
  assert.deepEqual(filterDirectories(choices, 'workspace', 'wt/other'), [])
})

test('manual paths must be absolute and stay on one line', () => {
  for (const path of ['/', '/repo a', 'C:\\work', '\\\\host\\share']) assert.ok(isAbsoluteDirectory(path))
  for (const path of ['', '~/app', 'relative', '/a\nb', '/a\0b']) assert.ok(!isAbsoluteDirectory(path))
})

test('remote pages reject traversal, inconsistent parents and repeated cursors', () => {
  const root = { path: '', parent: '', entries: ['/home/me'] }
  assert.ok(validDirectoryPage(root, '', ''))
  for (const name of ['/', '/home/../etc', '/.ssh', '/home//me', 'relative']) {
    assert.ok(!validDirectoryPage({ ...root, entries: [name] }, '', ''))
  }
  const page = { path: '/home/me', parent: '/home', entries: ['项目'], next: '项目' }
  assert.ok(validDirectoryPage(page, page.path, ''))
  for (const patch of [{ parent: '/elsewhere' }, { path: '/home' }, { next: 123 }, { next: 'other' }]) {
    assert.ok(!validDirectoryPage({ ...page, ...patch }, page.path, ''))
  }
  assert.ok(!validDirectoryPage(page, page.path, '项目'))
  for (const name of ['..', '.ssh', 'a/b', 'a\nb', 'a\0b', null]) {
    assert.ok(!validDirectoryPage({ ...page, entries: [name], next: undefined }, page.path, ''))
  }
})
