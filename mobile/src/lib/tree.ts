import { refOf, type Session, type WorkspaceGroup } from './api'

// The phone's list mirrors the desktop tree: sessions nest under the workspace
// they belong to and then under the directories they ran in. A row is either a
// branch or a session, so one FlatList can render a tree with any depth and
// collapse a branch by leaving its children out.

export type MyMode = 'follow' | 'directory' | 'workspace'

export interface ListRow {
  key: string
  kind: 'dir' | 'session'
  depth: number
  name: string
  path?: string
  count?: number
  workspace?: boolean
  session?: Session
}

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

/** open reports whether a branch is expanded. New branches start open. */
export function open(expanded: Record<string, boolean>, key: string): boolean {
  return expanded[key] !== false
}

/** toggle flips one branch, leaving the rest of the map alone. */
export function toggle(expanded: Record<string, boolean>, key: string): Record<string, boolean> {
  return { ...expanded, [key]: !open(expanded, key) }
}

// directoryRows nests sessions as their paths do. Chains of single-child
// directories are compressed, so /Users/alexx/gowork/src is one row rather
// than five, as in the desktop sidebar.
export function directoryRows(
  sessions: Session[],
  expanded: Record<string, boolean>,
  depth = 0,
): ListRow[] {
  const rows: ListRow[] = []
  for (const root of directoryRoots(sessions)) {
    walkDirectory(root, expanded, depth, rows)
  }
  return rows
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
  depth: number,
  rows: ListRow[],
): void {
  const branch = compress(node)
  const key = `dir:${branch.path || branch.name}`
  rows.push({
    key,
    kind: 'dir',
    depth,
    name: branch.name || '/',
    path: branch.path,
    count: countDir(branch),
  })
  if (!open(expanded, key)) return
  for (const session of [...branch.sessions].sort(byUpdated)) {
    rows.push(sessionRow(session, depth + 1))
  }
  const children = [...branch.children.values()].sort((a, b) =>
    a.name.localeCompare(b.name, 'zh-CN'),
  )
  for (const child of children) {
    walkDirectory(child, expanded, depth + 1, rows)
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
): ListRow[] {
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
    rows.push({
      key,
      kind: 'dir',
      depth: 0,
      name: branch.name,
      count: branch.sessions.length,
      workspace: true,
    })
    if (!open(expanded, key)) continue
    for (const session of [...branch.sessions].sort(byUpdated)) {
      rows.push(sessionRow(session, 1))
    }
  }
  rows.push(...directoryRows(directories, expanded))
  return rows
}

// workspaceRows is the 工作空间 view. Every server workspace is a row, even an
// empty one: this is where the names the user chose live. A session outside
// every workspace is left out, as on the desktop.
export function workspaceRows(
  groups: WorkspaceGroup[],
  sessions: Session[],
  expanded: Record<string, boolean>,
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

  const rows: ListRow[] = []
  const branches = [...entries.entries()].sort((a, b) => {
    if (a[0] === '__none') return 1
    if (b[0] === '__none') return -1
    return a[1].name.localeCompare(b[1].name, 'zh-CN')
  })
  for (const [id, branch] of branches) {
    const key = `ws:${id}`
    rows.push({
      key,
      kind: 'dir',
      depth: 0,
      name: branch.name,
      count: branch.sessions.length,
      workspace: true,
    })
    if (!open(expanded, key)) continue
    for (const session of [...branch.sessions].sort(byUpdated)) {
      rows.push(sessionRow(session, 1))
    }
  }
  return rows
}
