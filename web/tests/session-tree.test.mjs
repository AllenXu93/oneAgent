import test from 'node:test'
import assert from 'node:assert/strict'
import { buildSessionTree, sessionKey, sessionLabel, visibleSessionRows } from '../src/lib/session-tree.ts'

function session(id, overrides = {}) {
  return { machine: 'mac', engine: 'codex', native_id: id, address: `mac:codex:${id}`,
    cwd: '/work/tree', title: id, updated_at: '2026-11-19T10:00:00Z', status: 'completed', ...overrides }
}
function allNodes(roots) { return roots.flatMap((node) => [node, ...allNodes(node.children)]) }
function sessionNodes(tree) { return allNodes(tree.roots).filter((node) => node.session) }

test('explicit children nest, preserve action cwd, and fold by default', () => {
  const parent = session('parent', { project_id: 'p', project_name: '项目', project_path: '/projects/main' })
  const child = session('child', { parent_thread_id: 'parent', agent_path: '/root/backend/', cwd: '/execution/worktree' })
  const grandchild = session('grandchild', { parent_thread_id: 'child', agent_path: '/root/backend/tests' })
  const tree = buildSessionTree([child, parent, grandchild])
  const nodes = sessionNodes(tree)
  const root = nodes.find((node) => node.session === parent)
  assert.equal(root.children[0].session, child)
  assert.equal(root.children[0].children[0].session, grandchild)
  assert.equal(root.children[0].label, 'Agent · backend')
  assert.equal(root.children[0].session.cwd, '/execution/worktree')
  assert.equal(root.defaultOpen, false)
  assert.equal(tree.matchedCount, 3)
  assert.equal(visibleSessionRows(tree.roots).filter((row) => row.node.session).length, 1)
  const open = visibleSessionRows(tree.roots, { [sessionKey(parent)]: true })
  assert.deepEqual(open.filter((row) => row.node.session).map((row) => row.node.session.native_id), ['parent', 'child'])
  assert.ok(allNodes(tree.roots).filter((node) => !node.session).every((node) => node.defaultOpen))
})

test('ordinary forks and missing/self parents remain visible', () => {
  const rows = [session('parent'), session('fork', { forked_from_id: 'parent' }),
    session('orphan', { parent_thread_id: 'missing', agent_path: '/root/orphan' }),
    session('self', { parent_thread_id: 'self' })]
  const tree = buildSessionTree(rows)
  assert.equal(visibleSessionRows(tree.roots).filter((row) => row.node.session).length, 4)
  assert.equal(sessionNodes(tree).find((node) => node.session.native_id === 'parent').children.length, 0)
})

test('cycles cannot hide sessions or recurse forever', () => {
  const tree = buildSessionTree([session('a', { parent_thread_id: 'b' }), session('b', { parent_thread_id: 'a' }),
    session('c', { parent_thread_id: 'a' })])
  assert.equal(sessionNodes(tree).length, 3)
  const visible = visibleSessionRows(tree.roots, Object.fromEntries(sessionNodes(tree).map((node) => [node.key, true])))
  assert.equal(visible.filter((row) => row.node.session).length, 3)
  assert.equal(new Set(visible.map((row) => row.node.key)).size, visible.length)
})

test('native identities are isolated by machine and engine and delimiters are safe', () => {
  const p = session('same')
  const c = session('child', { parent_thread_id: 'same' })
  const elsewhere = session('child', { machine: 'linux', parent_thread_id: 'same' })
  const otherEngine = session('child', { engine: 'claude', parent_thread_id: 'same' })
  const tree = buildSessionTree([p, c, elsewhere, otherEngine])
  assert.equal(sessionNodes(tree).find((node) => node.session === p).children[0].session, c)
  assert.equal(visibleSessionRows(tree.roots).filter((row) => row.node.session).length, 3)
  assert.notEqual(sessionKey(session('a:b', { machine: 'c' })), sessionKey(session('b', { machine: 'c:codex:a' })))
  assert.equal(sessionLabel(session('id', { parent_thread_id: 'missing', agent_path: '/' })), 'Agent · id')
})

test('project IDs, machine and engine isolate identical labels and overlapping roots', () => {
  const project = { project_id: 'p', project_name: '同名项目', project_path: '/projects/root' }
  const rows = [session('one', project), session('two', { ...project, project_id: 'different' }),
    session('three', { ...project, machine: 'linux' }), session('four', { ...project, engine: 'claude' }),
    session('unassigned', { cwd: '/projects/root/subdir' })]
  const tree = buildSessionTree(rows)
  const projects = allNodes(tree.roots).filter((node) => node.kind === 'project')
  assert.equal(projects.length, 4)
  assert.equal(new Set(projects.map((node) => node.key)).size, 4)
  assert.ok(projects.every((node) => node.children.length === 1))
  assert.ok(projects.every((node) => node.path === '/projects/root'))
  assert.ok(!projects.some((node) => allNodes(node.children).some((child) => child.session?.native_id === 'unassigned')))
  assert.equal(sessionNodes(tree).length, 5)
})

test('search retains and reveals ancestors even when manually folded', () => {
  const parent = session('p', { title: '主会话', project_id: 'project', project_name: '原生项目', project_path: '/project' })
  const child = session('c', { parent_thread_id: 'p', agent_path: '/root/backend', title: 'find needle', status: 'in_progress' })
  const grandchild = session('g', { parent_thread_id: 'c', agent_path: '/root/backend/test', title: 'unmatched' })
  const tree = buildSessionTree([parent, child, grandchild], 'needle')
  assert.equal(tree.matchedCount, 1)
  assert.equal(tree.activeCount, 1)
  assert.deepEqual(new Set(sessionNodes(tree).map((node) => node.session.native_id)), new Set(['p', 'c']))
  assert.ok(visibleSessionRows(tree.roots, { [sessionKey(parent)]: false }).some((row) => row.node.session === child))
  assert.equal(buildSessionTree([parent, child], '原生项目').matchedCount, 1)
  assert.equal(buildSessionTree([parent, child], 'backend').matchedCount, 1)
  assert.deepEqual(buildSessionTree([parent, child], 'no results').roots, [])
  const deep = buildSessionTree([parent, child, { ...grandchild, title: 'deep target' }], 'deep target')
  assert.deepEqual(visibleSessionRows(deep.roots, { [sessionKey(parent)]: false, [sessionKey(child)]: false })
    .filter((row) => row.node.session).map((row) => row.node.session.native_id), ['p', 'c', 'g'])
})

test('machine filters keep matching orphan sessions and active counts', () => {
  const tree = buildSessionTree([session('p'), session('c', { machine: 'linux', parent_thread_id: 'p', status: 'held' }),
    session('wait', { machine: 'linux', status: 'incomplete', incomplete_reason: 'input_required' }),
    session('stopped', { machine: 'linux', status: 'incomplete' })], '', 'linux')
  assert.equal(tree.matchedCount, 3)
  assert.equal(tree.activeCount, 2)
  assert.ok(sessionNodes(tree).every((node) => node.session.machine === 'linux'))
})

test('empty, missing paths and duplicate references have stable fallback', () => {
  assert.deepEqual(buildSessionTree([]), { roots: [], matchedCount: 0, activeCount: 0 })
  const unknown = session('unknown', { cwd: '', title: '' })
  const noPath = session('project', { project_id: 'native-project', project_name: '', project_path: '' })
  const tree = buildSessionTree([unknown, noPath, unknown])
  assert.equal(tree.matchedCount, 2)
  assert.equal(sessionNodes(tree).length, 2)
  assert.ok(allNodes(tree.roots).some((node) => node.kind === 'directory' && node.label === '未指定目录'))
  assert.ok(allNodes(tree.roots).some((node) => node.kind === 'project' && node.label === 'native-project'))
})

test('native projects occupy their root directory while keeping necessary containers', () => {
  const project = session('main', { project_id: 'main-project', project_name: '项目', project_path: '/projects/main' })
  const tree = buildSessionTree([project, session('notes', { cwd: '/notes' })])
  const nodes = allNodes(tree.roots)
  assert.ok(nodes.some((node) => node.kind === 'directory' && node.path === '/projects'))
  assert.ok(!nodes.some((node) => node.kind === 'directory' && node.path === '/projects/main'))
  const shared = buildSessionTree([project, session('unassigned', { cwd: '/projects/main' })])
  const container = allNodes(shared.roots).find((node) => node.kind === 'directory' && node.path === '/projects/main')
  assert.ok(container)
  assert.equal(container.children.length, 2)
  assert.equal(container.count, 2)
  const samePathProjects = buildSessionTree([project, session('other', { ...project, native_id: 'other', project_id: 'other-project' })])
  assert.equal(allNodes(samePathProjects.roots).find((node) => node.kind === 'directory' && node.path === '/projects/main').children.length, 2)
})

test('nested native projects retain filesystem ancestry and unique session membership', () => {
  const outer = session('outer', { project_id: 'outer', project_path: '/projects/P' })
  const inner = session('inner', { project_id: 'inner', project_path: '/projects/P/nested/Q' })
  const loose = session('loose', { cwd: '/projects/P/notes' })
  const tree = buildSessionTree([outer, inner, loose])
  const group = allNodes(tree.roots).find((node) => node.kind === 'project' && node.session === undefined && node.path === '/projects/P')
  assert.ok(group)
  assert.equal(group.count, 3)
  assert.ok(allNodes(group.children).some((node) => node.kind === 'project' && node.path === '/projects/P/nested/Q'))
  assert.ok(!allNodes(tree.roots).some((node) => node.kind === 'directory' && node.path === '/projects/P'))
  assert.equal(sessionNodes(tree).length, 3)
})

test('absolute, relative, filesystem and Windows drive roots retain their paths', () => {
  const rows = [session('absolute', { cwd: '/repo' }), session('relative', { cwd: 'repo' }),
    session('root', { cwd: '/' }), session('drive', { cwd: 'C:\\' }), session('windows', { cwd: 'C:\\Repo' })]
  const tree = buildSessionTree(rows)
  const directories = allNodes(tree.roots).filter((node) => node.kind === 'directory')
  for (const path of ['/', '/repo', 'repo', 'C:/', 'C:/Repo']) assert.ok(directories.some((node) => node.path === path), path)
  assert.equal(sessionNodes(tree).length, rows.length)
  assert.equal(new Set(directories.map((node) => node.key)).size, directories.length)
  const windowsOnly = buildSessionTree([session('windows', { cwd: 'C:\\Repo' })])
  assert.equal(windowsOnly.roots[0].label, 'C:/Repo')
  assert.equal(windowsOnly.roots[0].path, 'C:/Repo')
})
