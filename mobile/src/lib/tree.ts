import { refOf, type Session, type WorkspaceGroup } from './api'

// The phone's list mirrors the desktop tree: sessions nest under the workspace
// they belong to and then under the directories they ran in. A row is a branch,
// a session, or the control that reveals the rest of a branch, so one FlatList
// can render a tree with any depth and collapse a branch by leaving its children out.

export type MyMode = 'follow' | 'directory' | 'workspace'

export interface ListRow {
  key: string
  kind: 'dir' | 'session' | 'more'
  depth: number
  name: string
  path?: string
  count?: number
  workspace?: boolean
  /** open is the branch's resolved state, including the default. */
  open?: boolean
  /** branch is the directory key a "more" row reveals the rest of. */
  branch?: string
  session?: Session
}

/** visibleSessions is how many conversations a branch lists before the rest
 * wait for an explicit expand, and how many of the newest conversations keep
 * their folders open. Opening every folder pushes the ones below off screen. */
export const visibleSessions = 5

/** WorkspaceIndex maps a machine workspace key to the server workspace. */
export interface WorkspaceIndex {
  byKey: Map<string, WorkspaceGroup>
}

export function workspaceIndex(groups: WorkspaceGroup[]): WorkspaceIndex {
  const byKey = new Map<string, WorkspaceGroup>()
  for (const group of groups) {
    for (const member of group.members ?? []) {
      if (member.key) byKey.set(member.key, group)
    }
  }
  return { byKey }
}

interface WorkspaceRef {
  key: string
  name: string
}

// workspaceOf names the server workspace a row belongs to. Only a row with a
// workspace ID is registered; a bare name is the machine's label, not a group,
// which is the same rule the desktop's activity view uses.
function workspaceOf(session: Session, index: WorkspaceIndex): WorkspaceRef | undefined {
  const id = session.workspace_id?.trim()
  if (!id) return undefined
  const group = index.byKey.get(id)
  if (group) return { key: group.id, name: group.name || session.workspace || id }
  return { key: id, name: session.workspace?.trim() || id }
}

function stamp(iso?: string): number {
  const at = iso ? Date.parse(iso) : NaN
  return Number.isFinite(at) ? at : 0
}

// byUpdated keeps the newest session first, the order every branch uses.
function byUpdated(a: Session, b: Session): number {
  return stamp(b.updated_at) - stamp(a.updated_at)
}

function sessionRow(session: Session, depth: number): ListRow {
  return {
    key: `session:${refOf(session)}`,
    kind: 'session',
    depth,
    name: session.title || session.native_id,
    session,
  }
}

/** branchOpen is a branch's state. A key the user has set wins; otherwise
 * fallback is the default, true only for a folder that holds a newest session. */
function branchOpen(expanded: Record<string, boolean>, key: string, fallback: boolean): boolean {
  if (Object.prototype.hasOwnProperty.call(expanded, key)) return expanded[key]
  return fallback
}

function newestRefs(sessions: Session[]): Set<string> {
  return new Set(
    [...sessions]
      .sort(byUpdated)
      .slice(0, visibleSessions)
      .map((session) => refOf(session)),
  )
}

function takeSessions(
  sessions: Session[],
  showAll: boolean,
): { shown: Session[]; hidden: number } {
  const ordered = [...sessions].sort(byUpdated)
  if (showAll || ordered.length <= visibleSessions) return { shown: ordered, hidden: 0 }
  return { shown: ordered.slice(0, visibleSessions), hidden: ordered.length - visibleSessions }
}

function moreRow(branch: string, hidden: number, depth: number): ListRow {
  return {
    key: `more:${branch}`,
    kind: 'more',
    depth,
    name: `展开其余 ${hidden} 个`,
    count: hidden,
    branch,
  }
}

// directoryRows nests sessions as their paths do. Chains of single-child
// directories are compressed, so /Users/alexx/gowork/src is one row rather
// than five, as in the desktop sidebar.
export function directoryRows(
  sessions: Session[],
  expanded: Record<string, boolean>,
  showAll: Record<string, boolean> = {},
): ListRow[] {
  return buildDirectoryRows(sessions, expanded, showAll, newestRefs(sessions))
}

function buildDirectoryRows(
  sessions: Session[],
  expanded: Record<string, boolean>,
  showAll: Record<string, boolean>,
  newest: Set<string>,
): ListRow[] {
  const defaults = directoryOpenKeys(sessions, newest)
  const rows: ListRow[] = []
  for (const root of directoryRoots(sessions)) {
    walkDirectory(root, expanded, showAll, defaults, 0, rows)
  }
  return rows
}

// directoryOpenKeys is every directory that contains one of the newest
// sessions. The walk compresses paths the same way the rows do, so the keys
// match the rows the list renders.
function directoryOpenKeys(sessions: Session[], newest: Set<string>): Set<string> {
  const open = new Set<string>()
  const visit = (node: DirNode): boolean => {
    const branch = compress(node)
    let holds = branch.sessions.some((session) => newest.has(refOf(session)))
    for (const child of branch.children.values()) {
      if (visit(child)) holds = true
    }
    if (holds) open.add(dirKey(branch))
    return holds
  }
  for (const root of directoryRoots(sessions)) visit(root)
  return open
}

function dirKey(branch: DirNode): string {
  return `dir:${branch.path || branch.name}`
}

interface DirNode {
  name: string
  path: string
  children: Map<string, DirNode>
  sessions: Session[]
}

function directoryRoots(sessions: Session[]): DirNode[] {
  const root: DirNode = { name: '', path: '', children: new Map(), sessions: [] }
  for (const session of sessions) {
    const parts = splitPath(session.cwd)
    if (!parts.length) {
      const unknown = childDir(root, '/')
      unknown.sessions.push(session)
      continue
    }
    let node = root
    for (const part of parts) {
      node = childDir(node, part)
    }
    node.sessions.push(session)
  }
  return [...root.children.values()].sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
}

function childDir(parent: DirNode, name: string): DirNode {
  const found = parent.children.get(name)
  if (found) return found
  const created: DirNode = {
    name,
    path: joinPath(parent.path, name),
    children: new Map(),
    sessions: [],
  }
  parent.children.set(name, created)
  return created
}

function splitPath(path?: string): string[] {
  const clean = (path ?? '').trim().replace(/\\/g, '/').replace(/\/+$/, '')
  if (!clean) return []
  return clean.split('/').filter(Boolean)
}

function joinPath(parent: string, part: string): string {
  if (!parent) {
    if (part === '/') return '/'
    return /^[A-Za-z]:$/.test(part) ? `${part}/` : `/${part}`
  }
  return parent.endsWith('/') ? parent + part : `${parent}/${part}`
}

function walkDirectory(
  node: DirNode,
  expanded: Record<string, boolean>,
  showAll: Record<string, boolean>,
  defaults: ReadonlySet<string>,
  depth: number,
  rows: ListRow[],
): void {
  const branch = compress(node)
  const key = dirKey(branch)
  const isOpen = branchOpen(expanded, key, defaults.has(key))
  rows.push({
    key,
    kind: 'dir',
    depth,
    name: branch.name || '/',
    path: branch.path,
    count: countDir(branch),
    open: isOpen,
  })
  if (!isOpen) return
  const { shown, hidden } = takeSessions(branch.sessions, !!showAll[key])
  for (const session of shown) rows.push(sessionRow(session, depth + 1))
  if (hidden > 0) rows.push(moreRow(key, hidden, depth + 1))
  const children = [...branch.children.values()].sort((a, b) =>
    a.name.localeCompare(b.name, 'zh-CN'),
  )
  for (const child of children) {
    walkDirectory(child, expanded, showAll, defaults, depth + 1, rows)
  }
}

// compress folds a branch with one child and no sessions into one row.
function compress(node: DirNode): DirNode {
  let current = node
  let name = node.name
  while (current.sessions.length === 0 && current.children.size === 1) {
    const only = [...current.children.values()][0]
    name = name ? `${name}/${only.name}` : only.name
    current = only
  }
  return { name, path: current.path, children: current.children, sessions: current.sessions }
}

function countDir(node: DirNode): number {
  let count = node.sessions.length
  for (const child of node.children.values()) count += countDir(child)
  return count
}

// activityRows is the 关注 view: a registered workspace is a heading, and the
// sessions outside every workspace keep the directory tree. The caller has
// already limited the list to the activity window and followed rows.
export function activityRows(
  sessions: Session[],
  groups: WorkspaceGroup[],
  expanded: Record<string, boolean>,
  showAll: Record<string, boolean> = {},
): ListRow[] {
  const newest = newestRefs(sessions)
  const index = workspaceIndex(groups)
  const byWorkspace = new Map<string, { name: string; sessions: Session[] }>()
  const directories: Session[] = []
  for (const session of sessions) {
    const workspace = workspaceOf(session, index)
    if (!workspace) {
      directories.push(session)
      continue
    }
    const group = byWorkspace.get(workspace.key)
    if (group) {
      group.sessions.push(session)
    } else {
      byWorkspace.set(workspace.key, { name: workspace.name, sessions: [session] })
    }
  }

  const rows: ListRow[] = []
  const branches = [...byWorkspace.entries()].sort((a, b) =>
    a[1].name.localeCompare(b[1].name, 'zh-CN'),
  )
  for (const [id, branch] of branches) {
    const key = `ws:${id}`
    const holds = branch.sessions.some((session) => newest.has(refOf(session)))
    const isOpen = branchOpen(expanded, key, holds)
    rows.push({
      key,
      kind: 'dir',
      depth: 0,
      name: branch.name,
      count: branch.sessions.length,
      workspace: true,
      open: isOpen,
    })
    if (!isOpen) continue
    const { shown, hidden } = takeSessions(branch.sessions, !!showAll[key])
    for (const session of shown) rows.push(sessionRow(session, 1))
    if (hidden > 0) rows.push(moreRow(key, hidden, 1))
  }
  rows.push(...buildDirectoryRows(directories, expanded, showAll, newest))
  return rows
}

// workspaceRows is the 工作空间 view. Every server workspace is a row, even an
// empty one: this is where the names the user chose live. A session outside
// every workspace is left out, as on the desktop.
export function workspaceRows(
  groups: WorkspaceGroup[],
  sessions: Session[],
  expanded: Record<string, boolean>,
  showAll: Record<string, boolean> = {},
): ListRow[] {
  const index = workspaceIndex(groups)
  const entries = new Map<string, { name: string; sessions: Session[] }>()
  for (const group of groups) {
    entries.set(group.id, { name: group.name || group.id, sessions: [] })
  }
  // A gateway that cannot list workspaces, or a machine that has not uploaded
  // its registry yet, still needs its sessions visible. Group by the row's own
  // workspace key in that case and keep the unnamed ones under 未归类.
  const fallback = groups.length === 0
  const ungrouped: Session[] = []
  for (const session of sessions) {
    const id = session.workspace_id?.trim()
    const name = session.workspace?.trim()
    // A session whose workspace the gateway has not listed yet still gets a
    // branch: hiding it would make the view lie about what exists.
    if (!id && !fallback) continue
    if (!id && !name) {
      ungrouped.push(session)
      continue
    }
    const group = id ? index.byKey.get(id) : undefined
    const key = group?.id ?? id ?? `name:${name}`
    const label = group?.name || name || id || key
    const entry = entries.get(key)
    if (entry) {
      entry.sessions.push(session)
    } else {
      entries.set(key, { name: label, sessions: [session] })
    }
  }
  if (ungrouped.length) entries.set('__none', { name: '未归类', sessions: ungrouped })

  const listed: Session[] = []
  for (const entry of entries.values()) listed.push(...entry.sessions)
  const newest = newestRefs(listed)
  const rows: ListRow[] = []
  const branches = [...entries.entries()].sort((a, b) => {
    if (a[0] === '__none') return 1
    if (b[0] === '__none') return -1
    return a[1].name.localeCompare(b[1].name, 'zh-CN')
  })
  for (const [id, branch] of branches) {
    const key = `ws:${id}`
    const holds = branch.sessions.some((session) => newest.has(refOf(session)))
    const isOpen = branchOpen(expanded, key, holds)
    rows.push({
      key,
      kind: 'dir',
      depth: 0,
      name: branch.name,
      count: branch.sessions.length,
      workspace: true,
      open: isOpen,
    })
    if (!isOpen) continue
    const { shown, hidden } = takeSessions(branch.sessions, !!showAll[key])
    for (const session of shown) rows.push(sessionRow(session, 1))
    if (hidden > 0) rows.push(moreRow(key, hidden, 1))
  }
  return rows
}
