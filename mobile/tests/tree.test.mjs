import assert from 'node:assert/strict'
import test from 'node:test'

import {
  activityRows,
  boardRows,
  agentLabel,
  directoryRows,
  matchesSession,
  recentRows,
  sessionKey,
  toggle,
  withAncestors,
  workspaceFilters,
  filterWorkspaceFamilies,
  workspaceIndex,
  workspaceOf,
  workspaceRows,
} from '../src/lib/tree.ts'

function session(id, extra = {}) {
  return {
    machine: 'mac', engine: 'codex', native_id: id, address: `mac:codex:${id}`,
    cwd: '/worktree/execution', title: id, updated_at: '2026-11-19T10:00:00Z',
    status: 'completed', ...extra,
  }
}

test('workspace filters distinguish registered workspaces with the same display name', () => {
  const groups = [
    { id: 'team-1', name: 'Shared', members: [{ machine: 'mac', key: 'alpha' }] },
    { id: 'team-2', name: 'Shared', members: [{ machine: 'remote', key: 'alpha' }] },
  ]
  const first = session('one', { workspace_id: 'alpha', workspace: 'Old name' })
  const second = session('two', { machine: 'remote', workspace_id: 'alpha' })
  const ignored = session('ignored', { workspace_id: 'alpha', workspace_override: 'none' })
  const index = workspaceIndex(groups)
  assert.deepEqual(workspaceFilters([first, second, ignored], groups, 'all', index).map(choice => choice.key), ['team-1', 'team-2'])
  assert.deepEqual([first, second, ignored].filter(row => workspaceOf(row, index)?.key === 'team-2'), [second])
  assert.deepEqual(workspaceFilters([first, second], groups, 'mac', index).map(choice => choice.key), ['team-1'])
})

function expandedFamilies(sessions) {
  return Object.fromEntries(sessions.map((s) => [`session:${sessionKey(s)}`, true]))
}

test('activity follows the last update across statuses and folds history older than a month', () => {
  const now = Date.parse('2026-11-19T12:00:00Z')
  const rows = recentRows([
    session('completed'),
    session('asking', { status: 'incomplete', incomplete_reason: 'input_required', updated_at: '2026-10-01T10:00:00Z' }),
    session('active', { status: 'in_progress', project_id: 'deep-project', title: '/repo', updated_at: '2026-11-19T09:00:00Z' }),
  ], {}, now)
  assert.deepEqual(rows.map(row => row.session?.native_id ?? row.name), [
    '今天', 'completed', 'active', '更早的会话 · 1',
  ])
})

function sessionRows(rows) {
  return rows.filter((row) => row.session)
}

function ancestorsOf(rows, key) {
  const ancestors = []
  for (const row of rows) {
    while (ancestors.length && ancestors.at(-1).depth >= row.depth) ancestors.pop()
    if (row.key === key) return ancestors
    ancestors.push(row)
  }
  assert.fail(`Missing row ${key}`)
}

test('child agents follow their parent across projects and worktrees, folded initially', () => {
  const parent = session('parent', { project_id: 'main', project_name: '主项目', project_path: '/projects/main' })
  const child = session('child', {
    parent_thread_id: 'parent', agent_path: '/root/backend/', cwd: '/worktree/child',
    project_id: 'child-project', project_name: '子任务项目', project_path: '/projects/child',
  })
  const grandchild = session('grandchild', { parent_thread_id: 'child', agent_path: '/root/backend/tests' })
  const input = [grandchild, child, parent]
  const saved = JSON.stringify(input)
  const rows = directoryRows(input, {})
  const parentRow = sessionRows(rows)[0]
  assert.equal(parentRow.session, parent)
  assert.equal(parentRow.childCount, 2)
  assert.equal(parentRow.expanded, false)
  assert.equal(rows.find((row) => row.project).name, '主项目')
  assert.ok(!rows.some((row) => row.name === '子任务项目'))

  const first = toggle({}, parentRow.key, false)
  const unfolded = directoryRows(input, first)
  assert.deepEqual(sessionRows(unfolded).map((row) => row.session.native_id), ['parent', 'child'])
  const childRow = sessionRows(unfolded)[1]
  assert.equal(childRow.name, 'Agent · backend')
  assert.equal(childRow.session.cwd, '/worktree/child')
  assert.equal(childRow.expanded, false)
  assert.equal(ancestorsOf(unfolded, childRow.key).at(-1).session, parent)
  assert.deepEqual(sessionRows(directoryRows(input, { ...first, [childRow.key]: true }))
    .map((row) => row.session.native_id), ['parent', 'child', 'grandchild'])
  assert.equal(JSON.stringify(input), saved)
})

test('agent indentation follows the visible family independently of workspace depth', () => {
  const input = [
    session('root'),
    session('child', { parent_thread_id: 'root', title: '检查接口' }),
    session('leaf', { parent_thread_id: 'child', agent_path: '/root/check/tests' }),
  ]
  const expanded = expandedFamilies(input)
  const now = Date.parse('2026-11-19T12:00:00Z')
  for (const rows of [recentRows(input, expanded, now), workspaceRows([], input, expanded)]) {
    const family = sessionRows(rows)
    assert.deepEqual(family.map(row => row.agentDepth), [0, 1, 2])
    assert.equal(family[1].name, 'Agent · 检查接口')
    assert.equal(family[2].name, 'Agent · tests')
  }
  assert.equal(sessionRows(recentRows([input[1]], {}, now))[0].agentDepth, 0)
})

test('an ordinary fork, self reference and missing parent never disappear', () => {
  const rows = [session('main'), session('fork', { forked_from_id: 'main' }),
    session('orphan', { parent_thread_id: 'missing', agent_path: '/root/orphan' }),
    session('self', { parent_thread_id: 'self' })]
  const shown = sessionRows(directoryRows(rows, {}))
  assert.equal(shown.length, 4)
  assert.ok(shown.every((row) => row.childCount === 0))
  assert.equal(agentLabel(rows[2]), 'Agent · orphan')
  assert.equal(agentLabel(session('fallback', { parent_thread_id: 'missing', agent_path: '/' })), 'Agent · fallback')
})

test('cyclic ancestry remains finite, unique and accessible', () => {
  const input = [session('a', { parent_thread_id: 'b' }), session('b', { parent_thread_id: 'a' }),
    session('c', { parent_thread_id: 'a' })]
  const rows = directoryRows(input, expandedFamilies(input))
  assert.equal(sessionRows(rows).length, 3)
  assert.equal(new Set(rows.map((row) => row.key)).size, rows.length)
  const context = withAncestors([input[2]], input)
  assert.equal(context[0], input[2])
  assert.equal(new Set(context.map(sessionKey)).size, context.length)
  assert.ok(context.length <= input.length)
})

test('identical native IDs on other machines or engines cannot capture a child', () => {
  const parent = session('same')
  const child = session('child', { parent_thread_id: 'same' })
  const remote = session('same', { machine: 'linux' })
  const remoteChild = session('child', { machine: 'linux', parent_thread_id: 'same' })
  const otherEngine = session('child', { engine: 'claude', parent_thread_id: 'same' })
  const input = [parent, child, remote, remoteChild, otherEngine]
  const rows = directoryRows(input, expandedFamilies(input))
  for (const [c, p] of [[child, parent], [remoteChild, remote]]) {
    assert.equal(ancestorsOf(rows, `session:${sessionKey(c)}`).at(-1).session, p)
  }
  const otherAncestors = ancestorsOf(rows, `session:${sessionKey(otherEngine)}`)
  assert.ok(!otherAncestors.some((row) => row.session))
  assert.equal(sessionRows(rows).length, input.length)
})

test('native project identity overrides workspace aliases and keeps directory context', () => {
  const root = session('root', {
    project_id: 'p', project_name: '原生项目', project_path: '/projects/main',
    workspace: '旧别名', workspace_id: 'local-workspace',
  })
  const groups = [{ id: 'workspace', name: '服务端工作空间', members: [{ key: 'local-workspace' }] }]
  for (const rows of [directoryRows([root], {}), activityRows([root], groups, {})]) {
    const project = rows.find((row) => row.project)
    assert.equal(project.name, '原生项目')
    assert.equal(project.path, '/projects/main')
    assert.ok(ancestorsOf(rows, project.key).some((row) => row.path === '/projects'))
    assert.ok(!rows.some((row) => row.kind === 'dir' && row.path === root.cwd))
    assert.equal(sessionRows(rows)[0].session, root)
  }
  assert.ok(workspaceRows(groups, [root], {}).some((row) => row.workspace && row.name === '服务端工作空间'))
})

test('same-name projects retain separate identities and necessary shared path containers', () => {
  const project = { project_id: 'p', project_name: '同名项目', project_path: '/projects/root' }
  const input = [session('a', project), session('b', { ...project, project_id: 'other' }),
    session('c', { ...project, machine: 'linux' }), session('d', { ...project, engine: 'claude' }),
    session('unassigned', { cwd: '/projects/root' }),
    session('nested', { ...project, project_id: 'nested', project_path: '/projects/root/nested' })]
  const rows = directoryRows(input, {}, 0, new Set(input.map(sessionKey)))
  const projects = rows.filter((row) => row.project)
  assert.equal(projects.length, 5)
  assert.equal(new Set(projects.map((row) => row.key)).size, projects.length)
  const wrapper = rows.find((row) => row.kind === 'dir' && !row.project && row.path === '/projects/root')
  assert.ok(wrapper)
  assert.equal(sessionRows(rows).length, 6)
  assert.equal(ancestorsOf(rows, `session:${sessionKey(input[4])}`).at(-1).key, wrapper.key)
})

test('absolute, relative, filesystem-root, Windows and unknown paths stay distinct', () => {
  const input = [session('absolute', { cwd: '/relative/repo' }), session('relative', { cwd: 'relative/repo' }),
    session('root', { cwd: '/' }), session('windows', { cwd: 'C:\\work\\repo' }),
    session('missing', { cwd: '' }), session('literal-unknown', { cwd: 'unknown' }),
    session('current', { cwd: '.' })]
  const rows = directoryRows(input, {}, 0, new Set(input.map(sessionKey)))
  assert.equal(sessionRows(rows).length, input.length)
  assert.equal(new Set(rows.map((row) => row.key)).size, rows.length)
  for (const path of ['/relative/repo', 'relative/repo', '/', 'C:/work/repo', '', 'unknown', '.']) {
    assert.ok(rows.some((row) => row.kind === 'dir' && row.path === path), `Missing path ${path}`)
  }
  assert.ok(ancestorsOf(rows, `session:${sessionKey(input[0])}`).some((row) => row.path === '/'))
})

test('search, unread and active selections retain and temporarily reveal ancestors', () => {
  const parent = session('parent', { title: '旧主会话', project_id: 'p', project_name: '原生项目', project_path: '/projects/main' })
  const child = session('child', { parent_thread_id: 'parent', agent_path: '/root/backend' })
  const target = session('target', { parent_thread_id: 'child', agent_path: '/root/backend/needle', status: 'in_progress' })
  const eligible = [parent, child, target, session('unmatched')]
  assert.ok(matchesSession(target, 'needle'))
  assert.ok(matchesSession(parent, '原生项目'))
  assert.ok(matchesSession(parent, '/projects/main'))
  assert.ok(!matchesSession(parent, 'needle'))
  const selected = withAncestors([target], eligible)
  assert.deepEqual(new Set(selected.map((s) => s.native_id)), new Set(['target', 'child', 'parent']))
  const expanded = { [`session:${sessionKey(parent)}`]: false, [`session:${sessionKey(child)}`]: false }
  const saved = JSON.stringify(expanded)
  const reveal = new Set([sessionKey(target)])
  for (const rows of [directoryRows(selected, expanded, 0, reveal), activityRows(selected, [], expanded, reveal), workspaceRows([], selected, expanded, reveal)]) {
    assert.deepEqual(sessionRows(rows).map((row) => row.session.native_id), ['parent', 'child', 'target'])
    assert.ok(ancestorsOf(rows, `session:${sessionKey(target)}`).every((row) => row.forcedOpen))
    assert.equal(sessionRows(rows).at(-1).forcedOpen, false)
  }
  assert.equal(JSON.stringify(expanded), saved)
  assert.deepEqual(sessionRows(directoryRows(selected, expanded)).map((row) => row.session.native_id), ['parent'])
  assert.deepEqual(withAncestors([target], [target]).map((s) => s.native_id), ['target'])
})

test('workspace view hides empty groups and preserves family context', () => {
  const groups = [{ id: 'known', name: '工作空间', members: [{ key: 'local' }] },
    { id: 'empty', name: '空工作空间', members: [] }]
  const parent = session('parent', { workspace_id: 'local', workspace: '旧名' })
  const child = session('child', { parent_thread_id: 'parent', workspace_id: 'different' })
  const rows = workspaceRows(groups, [child, parent, session('ordinary')], {})
  assert.equal(rows.find((row) => row.key === 'ws:known').name, '工作空间')
  assert.ok(!rows.some((row) => row.key === 'ws:empty'))
  assert.deepEqual(sessionRows(rows).map((row) => row.session.native_id), ['parent', 'ordinary'])
  assert.equal(rows.find((row) => row.key === 'ws:known').count, 2)
  assert.equal(rows.find((row) => row.key === 'ws:__none').name, '未归组')
  assert.equal(rows.find((row) => row.key === 'ws:__none').count, 1)
  assert.equal(activityRows([parent, child], groups, {}).find((row) => row.key === 'ws:known').count, 2)
  const orphan = session('orphan', { parent_thread_id: 'not-loaded' })
  assert.ok(sessionRows(workspaceRows(groups, [orphan], {})).some((row) => row.session === orphan))
  const unregisteredFamily = session('family')
  const unregisteredChild = session('family-child', { parent_thread_id: 'family' })
  assert.equal(sessionRows(workspaceRows(groups, [unregisteredFamily, unregisteredChild], {})).length, 1)
  assert.ok(workspaceRows([], [session('legacy', { workspace: '本机旧工作空间' })], {})
    .some((row) => row.workspace && row.name === '本机旧工作空间'))
})

test('a cwd under a registered member path joins its workspace in both views', () => {
  const groups = [
    { id: 'repo', name: '仓库', members: [
      { key: 'mac-repo', machine: 'mac', path: '/work/repo' },
      { key: 'mac-repo-sub', machine: 'mac', path: '/work/repo/packages/app' },
    ] },
    { id: 'other', name: '其他', members: [{ key: 'mac-other', machine: 'mac', path: '/work/other' }] },
    { id: 'linux', name: '远端仓库', members: [{ key: 'linux-repo', machine: 'linux', path: '/work/repo' }] },
  ]
  // Collected before the directory was registered: no workspace_id at all.
  const nested = session('nested', { cwd: '/work/repo/packages/app/src' })
  const plain = session('plain', { cwd: '/work/repo/README' })
  const elsewhere = session('elsewhere', { cwd: '/work/other' })
  const remote = session('remote', { machine: 'linux', cwd: '/work/repo' })
  const unrelated = session('unrelated', { cwd: '/tmp/scratch' })
  const sessions = [nested, plain, elsewhere, remote, unrelated]
  const saved = JSON.stringify(sessions)

  for (const rows of [workspaceRows(groups, sessions, {}), activityRows(sessions, groups, {})]) {
    const entry = (key) => rows.find((row) => row.key === key)
    assert.equal(entry('ws:repo').count, 2)
    assert.equal(entry('ws:other').count, 1)
    assert.equal(entry('ws:linux').count, 1)
  }
  // A member key resolves to its group, so two member paths of one workspace
  // stay one row; the machine field keeps another machine's same path apart.
  // The follow view still places an unrelated cwd in the directory tree, while
  // the workspace view keeps it reachable under 未归类.
  const rows = workspaceRows(groups, sessions, {})
  assert.ok(!rows.some((row) => row.key === 'ws:mac-repo-sub'))
  assert.equal(rows.find((row) => row.key === 'ws:__none').count, 1)
  assert.ok(activityRows(sessions, groups, {}).some((row) => row.path === '/tmp/scratch'))
  assert.equal(JSON.stringify(sessions), saved)
})

test('empty and duplicate snapshots stay stable and metadata updates rebuild grouping', () => {
  assert.deepEqual(directoryRows([], {}), [])
  const parent = session('parent', { project_id: 'p', project_name: '旧项目', project_path: '/projects/old' })
  const child = session('child', { parent_thread_id: 'parent' })
  assert.equal(sessionRows(directoryRows([parent, parent, child], expandedFamilies([parent, child]))).length, 2)
  const updated = { ...parent, project_name: '新项目', project_path: '/projects/new' }
  const rows = directoryRows([updated, child], expandedFamilies([parent, child]))
  assert.ok(rows.some((row) => row.project && row.name === '新项目' && row.path === '/projects/new'))
  assert.ok(!rows.some((row) => row.path === '/projects/old'))
  assert.equal(ancestorsOf(rows, `session:${sessionKey(child)}`).at(-1).session, updated)
  assert.equal(parent.project_path, '/projects/old')
})


test('recent sessions cap directories while filtered child agents remain reachable', () => {
  const recent = Array.from({ length: 6 }, (_, i) => session(`recent-${i}`, {
    cwd: '/projects/recent', updated_at: `2026-11-19T10:0${5 - i}:00Z`,
  }))
  const older = session('older', { cwd: '/projects/older', updated_at: '2026-11-18T10:00:00Z' })
  const child = session('child', { parent_thread_id: 'recent-5', status: 'running' })
  const input = [...recent, older, child]
  const rows = directoryRows(input, {})
  assert.deepEqual(sessionRows(rows).map((row) => row.session), recent.slice(0, 5))
  assert.equal(rows.find((row) => row.path === older.cwd).expanded, false)
  const more = rows.find((row) => row.kind === 'more')
  assert.equal(more.count, 1)
  assert.equal(more.hiddenRunning, true)

  const all = directoryRows(input, {}, 0, undefined, { [more.branch]: true })
  assert.deepEqual(sessionRows(all).map((row) => row.session), recent)
  assert.equal(sessionRows(all).at(-1).expanded, false)

  const matches = withAncestors([child], input)
  const filtered = directoryRows(matches, { [more.branch]: false }, 0, new Set([sessionKey(child)]))
  assert.deepEqual(sessionRows(filtered).map((row) => row.session), [recent[5], child])
})

test('pins remain visible above recent conversations until explicitly removed', () => {
  const now = Date.parse('2026-11-19T12:00:00Z')
  const old = session('old', { updated_at: '2026-01-01T00:00:00Z', pin: { value: true, at: 1 } })
  const rows = () => recentRows([session('today'), old], {}, now).map(row => row.session?.native_id ?? row.name)
  assert.deepEqual(rows(), ['置顶', 'old', '今天', 'today'])
  old.pin = { value: false, at: 2 }
  assert.deepEqual(rows(), ['今天', 'today', '更早的会话 · 1'])
})

test('pinning a child agent reveals its branch above the timeline and through folded workspaces', () => {
  const now = Date.parse('2026-11-19T12:00:00Z')
  const updated_at = '2026-01-01T00:00:00Z'
  const parent = session('parent', { updated_at })
  const middle = session('middle', { updated_at, parent_thread_id: 'parent' })
  const pin = session('pin', { updated_at, parent_thread_id: 'middle', pin: { value: true, at: 1 } })
  const recent = Array.from({ length: 6 }, (_, index) => session(`recent-${index}`))
  const input = [...recent, parent, middle, pin]
  const groups = [{ id: 'known', name: '工作空间', members: [{ key: 'execution', machine: 'mac', path: parent.cwd }] }]
  const expanded = {
    'ws:known': false,
    [`session:${sessionKey(parent)}`]: false,
    [`session:${sessionKey(middle)}`]: false,
  }
  const recentRowsForInput = () => recentRows(input, expanded, now)
  const workspaceRowsForInput = () => workspaceRows(groups, input, expanded)
  assert.deepEqual(recentRowsForInput().slice(0, 4).map(row => row.session?.native_id ?? row.name), ['置顶', 'parent', 'middle', 'pin'])
  for (const rows of [recentRowsForInput(), workspaceRowsForInput()]) {
    const ancestors = ancestorsOf(rows, `session:${sessionKey(pin)}`)
    assert.ok(ancestors.every(row => row.forcedOpen))
    assert.deepEqual(sessionRows(ancestors).map(row => row.session.native_id), ['parent', 'middle'])
    assert.equal(sessionRows(rows).filter(row => row.session.native_id === 'pin').length, 1)
  }
  assert.equal(workspaceRowsForInput().find(row => row.kind === 'more')?.count, 1)
  pin.pin = { value: false, at: 2 }
  assert.equal(recentRowsForInput().at(-1).kind, 'more')
  assert.deepEqual(sessionRows(workspaceRowsForInput()), [])
  assert.deepEqual(Object.values(expanded), [false, false, false])
})

test('workspace is a single timeline across linked checkouts, main and ordinary subdirectories', () => {
  const groups = [{ id: 'repo', name: 'repo', members: [{ key: 'local', machine: 'mac', path: '/repo' }] }]
  const wt = session('linked', { cwd: '/outside/feature', workspace_id: 'local', is_worktree: true, updated_at: '2026-11-20T01:00:00Z' })
  const main = session('main', { cwd: '/repo', updated_at: '2026-11-18T01:00:00Z', pin: { value: true } })
  const sub = session('sub', { cwd: '/repo/src' })
  const loose = session('loose', { cwd: '/outside/other', is_worktree: true, workspace_override: 'none' })
  const rows = workspaceRows(groups, [main, sub, loose, wt], {})
  assert.deepEqual(rows.map(row => row.name), ['repo', 'linked', 'sub', 'main', '未归组', 'loose'])
  assert.ok(sessionRows(rows).every(row => row.depth === 1))
  assert.equal(sessionRows(rows)[0].session.cwd, wt.cwd)
  assert.ok(matchesSession(wt, 'outside/feature'))
  assert.equal(agentLabel({ ...wt, title: wt.cwd }), '未命名会话')
  assert.equal(agentLabel({ ...wt, title: '' }), '未命名会话')
  const many = Array.from({ length: 6 }, (_, i) => session('main-' + i, { cwd: '/repo' }))
  const limited = workspaceRows(groups, [...many, wt], {})
  assert.equal(limited[1].name, 'linked')
  assert.equal(limited.at(-1).count, 2)
  assert.equal(sessionRows(workspaceRows(groups, [...many, wt], {}, undefined, { 'ws:repo': true })).length, 7)
})

test('running state reaches folded ancestors and clears after the nested agent stops', () => {
  const now = Date.parse('2026-11-19T12:00:00Z')
  const parent = session('parent', { workspace: 'App' })
  const child = session('child', { parent_thread_id: 'parent' })
  const leaf = session('leaf', { parent_thread_id: 'child', status: 'in_progress' })
  const all = [parent, child, leaf]
  const folded = recentRows(all, {}, now).filter(row => row.session)
  assert.equal(folded.length, 1)
  assert.equal(folded[0].hiddenRunning, true)
  const partial = sessionRows(recentRows(all, expandedFamilies([parent]), now))
  assert.deepEqual(partial.map(row => row.hiddenRunning), [false, true])
  const expanded = sessionRows(recentRows(all, expandedFamilies(all), now))
  assert.deepEqual(expanded.map(row => row.hiddenRunning), [false, false, false])
  const older = recentRows(all, {}, now + 40 * 86400000)
  assert.equal(older[0].hiddenRunning, true)
  const branch = workspaceRows([], all, { 'ws:name:App': false }).find(row => row.name === 'App')
  assert.equal(branch.hiddenRunning, true)
  assert.equal(branch.expanded, false)
  const done = recentRows([parent, child, { ...leaf, status: 'completed' }], {}, now)
  assert.equal(done.find(row => row.session).hiddenRunning, false)
})

test('board keeps families together and reveals questions without changing explicit folds', () => {
  const rows = [
    session('done'), session('parent'),
    session('child', { parent_thread_id: 'parent', status: 'in_progress' }),
    session('question', { parent_thread_id: 'child', status: 'incomplete', incomplete_reason: 'input_required' }),
    session('fail', { status: 'failed' }), session('running', { status: 'active' }),
  ]
  const now = Date.parse('2026-11-19T12:00:00Z')
  const board = boardRows(rows, {}, now)
  assert.deepEqual(board.map(row => row.session?.native_id ?? row.name),
    ['待回答', 'parent', 'child', 'question', '运行中', 'running', '失败', 'fail', '其他会话', 'done'])
  const parent = board[1]
  assert.equal(parent.expanded, true)
  assert.equal(parent.forcedOpen, false)
  assert.equal(parent.session.status, 'completed')
  const closed = boardRows(rows, { [parent.key]: false }, now)[1]
  assert.equal(closed.hiddenWaiting, true)
  assert.equal(closed.hiddenRunning, true)
  assert.equal(recentRows(rows, {}, now).find(row => row.key === parent.key).hiddenWaiting, true)
})

test('board ranks only matched descendants and orders by family activity', () => {
  const parent = session('parent', { status: 'waiting' })
  const child = session('child', { status: 'error', parent_thread_id: 'parent', updated_at: '2026-11-19T13:00:00Z' })
  const other = session('second', { status: 'failed' })
  const reveal = new Set([child, other].map(sessionKey))
  const board = boardRows([parent, child, other], {}, 0, reveal)
  assert.deepEqual(board.map(row => row.session?.native_id ?? row.name), ['失败', 'parent', 'child', 'second'])
  assert.equal(board[1].forcedOpen, true)
})

test('older and folded workspace rows announce questions even outside the first five', () => {
  const now = Date.parse('2026-12-29T12:00:00Z')
  const sessions = Array.from({length: 6}, (_, i) => session(String(i), {
    workspace_id: 'p', workspace: 'project', status: i === 5 ? 'waiting' : 'done',
  }))
  assert.equal(recentRows(sessions, {}, now)[0].hiddenWaiting, true)
  const rows = workspaceRows([], sessions, {})
  assert.equal(rows.find(row => row.kind === 'more')?.hiddenWaiting, true)
  assert.equal(workspaceRows([], sessions, { [rows[0].key]: false })[0].hiddenWaiting, true)
})

test('workspace filters keep remote checkouts and unanswered descendants in the parent workspace', () => {
  const root = session('root', { cwd: '/repo/src' })
  const child = session('worker', { parent_thread_id: 'root', workspace: 'Tools', status: 'waiting' })
  const peer = session('root', { machine: 'other', workspace: 'Tools' })
  const groups = [{ id: 'app', name: 'App', members: [{ key: 'local', machine: 'mac', path: '/repo' }] }]
  const rows = [child, root, peer]
  assert.deepEqual(workspaceFilters(rows, groups, 'mac', workspaceIndex(groups)).map(w => w.key), ['app'])
  const selected = filterWorkspaceFamilies(rows, groups, ['app'])
  assert.deepEqual(boardRows(selected, {}, Date.now()).map(row => row.session?.native_id ?? row.name),
    ['待回答', 'root', 'worker'])
  assert.deepEqual(filterWorkspaceFamilies(rows, groups, ['name:Tools']), [peer])
  assert.deepEqual(filterWorkspaceFamilies([child], groups, ['app'], rows), [child])
})

test('a child with only its checkout as a title does not expose the worktree path', () => {
  const child = session('child', { title: '/worktree/execution', is_worktree: true, parent_thread_id: 'root' })
  assert.doesNotMatch(agentLabel(child), /worktree/)
})
