import type { Session, WorkspaceGroup } from './api'

// Build native session families before grouping them. A child follows its
// parent even when its execution directory, project or workspace differs.
export type MyMode = 'recent' | 'workspace'

export interface ListRow {
  key: string
  kind: 'dir' | 'session' | 'more' | 'section'
  branch?: string
  depth: number
  name: string
  path?: string
  count: number
  workspace?: boolean
  project?: boolean
  session?: Session
  childCount?: number
  expanded: boolean
  forcedOpen: boolean
}

interface TreeNode {
  key: string
  kind: 'dir' | 'session'
  name: string
  path?: string
  workspace?: boolean
  project?: boolean
  session?: Session
  children: TreeNode[]
}

export interface WorkspaceIndex {
  byKey: Map<string, WorkspaceGroup>
  byMachine: Map<string, WorkspaceGroup>
}

export function workspaceIndex(groups: WorkspaceGroup[]): WorkspaceIndex {
  const byKey = new Map<string, WorkspaceGroup>()
  const byMachine = new Map<string, WorkspaceGroup>()
  for (const group of groups) {
    for (const member of group.members ?? []) {
      if (!member.key) continue
      if (member.machine) byMachine.set(JSON.stringify([member.machine, member.key]), group)
      else byKey.set(member.key, group)
    }
  }
  return { byKey, byMachine }
}

function cleanDir(value?: string): string {
  return (value ?? '').trim().replace(/\\/g, '/').replace(/\/+$/, '')
}

function underDir(cwd: string, dir: string): boolean {
  return cwd === dir || cwd.startsWith(dir + '/')
}

/**
 * resolveWorkspaces fills in the workspace of sessions collected before their
 * directory was registered. A session carries workspace_id only when the
 * machine knew the registration at collection time; the desktop has always
 * recovered the rest from cwd, so the phone groups the same sessions by
 * looking each cwd up under the registered member paths (deepest wins).
 */
export function resolveWorkspaces(sessions: Session[], groups: WorkspaceGroup[]): Session[] {
  if (!groups.length) return sessions
  let changed = false
  const resolved = sessions.map((session) => {
    if (session.workspace_override === 'none') return session
    if (session.workspace_id?.trim() || session.workspace?.trim()) return session
    const cwd = cleanDir(session.cwd)
    if (!cwd) return session
    let match: { group: WorkspaceGroup; key: string; depth: number } | undefined
    for (const group of groups) {
      for (const member of group.members ?? []) {
        if (!member.key || (member.machine && member.machine !== session.machine)) continue
        const dirs = member.paths?.length ? member.paths : member.path ? [member.path] : []
        for (const rawDir of dirs) {
          const dir = cleanDir(rawDir)
          if (!dir || !underDir(cwd, dir)) continue
          const depth = dir.split('/').length
          if (!match || depth > match.depth) match = { group, key: member.key, depth }
        }
      }
    }
    if (!match) return session
    changed = true
    return { ...session, workspace_id: match.key, workspace: match.group.name || session.workspace }
  })
  return changed ? resolved : sessions
}

/** Same public identity as the gateway; titles never identify a conversation. */
export function sessionKey(session: Session): string {
  return `${session.machine}:${session.engine}:${session.native_id}`
}

function nativeKey(machine: string, engine: string, id: string): string {
  return JSON.stringify([machine, engine, id])
}

function parentKeys(sessions: Session[]): Map<string, string> {
  const native = new Map(sessions.map((s) => [nativeKey(s.machine, s.engine, s.native_id), sessionKey(s)]))
  const parents = new Map<string, string>()
  for (const s of sessions) {
    if (!s.parent_thread_id) continue
    const parent = native.get(nativeKey(s.machine, s.engine, s.parent_thread_id))
    if (parent && parent !== sessionKey(s)) parents.set(sessionKey(s), parent)
  }
  // Missing parents stay roots. Break malformed cycles instead of dropping
  // their sessions or recursing forever. Ordinary fork metadata is unrelated.
  for (const s of sessions) {
    const seen = new Set<string>()
    for (let key = sessionKey(s); parents.has(key); key = parents.get(key)!) {
      if (seen.has(key)) {
        parents.delete(key)
        break
      }
      seen.add(key)
    }
  }
  return parents
}

/** Keep eligible ancestors as context after search/activity/unread filtering. */
export function withAncestors(selected: Session[], eligible: Session[]): Session[] {
  const parents = parentKeys(eligible)
  const byKey = new Map(eligible.map((s) => [sessionKey(s), s]))
  const out = [...new Map(selected.map((s) => [sessionKey(s), s])).values()]
  const seen = new Set(out.map(sessionKey))
  for (const s of selected) {
    for (let key = parents.get(sessionKey(s)); key && !seen.has(key); key = parents.get(key)) {
      seen.add(key)
      out.push(byKey.get(key)!)
    }
  }
  return out
}

export function matchesSession(session: Session, query: string): boolean {
  const needle = query.trim().toLowerCase()
  if (!needle) return true
  return [
    session.title, session.cwd, session.workspace, session.model, session.status,
    session.machine, session.engine, session.native_id, session.agent_path,
    session.project_id, session.project_name, session.project_path,
  ].some((field) => field?.toLowerCase().includes(needle))
}

function leaf(path?: string): string {
  return (path ?? '').replace(/\\/g, '/').split('/').filter(Boolean).pop() ?? ''
}

/** Display only: retain the native title and actual CWD on the session. */
export function agentLabel(session: Session): string {
  if (session.parent_thread_id) return `Agent · ${leaf(session.agent_path) || session.native_id}`
  return session.title?.trim() || leaf(session.cwd) || `${session.engine} · ${session.native_id.slice(0, 8)}`
}

function stamp(node: TreeNode): number {
  return Date.parse((node.session?.updated_at ?? '').replace(/(\.\d{3})\d+/, '$1')) || 0
}

function byUpdated(a: TreeNode, b: TreeNode): number {
  const left = a.session && sessionKey(a.session)
  const right = b.session && sessionKey(b.session)
  const pins = Number(!!b.session?.pin?.value) - Number(!!a.session?.pin?.value)
  return pins || stamp(b) - stamp(a) || (left && right ? (left < right ? -1 : left > right ? 1 : 0) : 0)
}

function sessionForest(sessions: Session[]): TreeNode[] {
  const unique = [...new Map(sessions.map((s) => [sessionKey(s), s])).values()]
  const parents = parentKeys(unique)
  const nodes = new Map(unique.map((session): [string, TreeNode] => [sessionKey(session), {
    key: `session:${sessionKey(session)}`, kind: 'session', name: agentLabel(session),
    path: session.cwd, session, children: [],
  }]))
  const roots: TreeNode[] = []
  for (const [key, node] of nodes) {
    const parent = parents.get(key)
    if (parent) nodes.get(parent)!.children.push(node)
    else roots.push(node)
  }
  for (const node of nodes.values()) node.children.sort(byUpdated)
  return roots.sort(byUpdated)
}

/** Activity is ordered by last update, with the same date groups as the desktop. */
export function recentRows(sessions: Session[], expanded: Record<string, boolean>, now: number, reveal?: ReadonlySet<string>, searching = false, showOlder = false): ListRow[] {
  const roots = sessionForest(sessions)
  if (searching) {
    return flatten(roots, expanded, 0, reveal)
  }
  const midnight = new Date(now)
  midnight.setHours(0, 0, 0, 0)
  const today = midnight.getTime()
  midnight.setDate(midnight.getDate() - 1)
  const yesterday = midnight.getTime()
  const buckets: [string, TreeNode[]][] = [
    ['置顶', []], ['今天', []], ['昨天', []], ['过去 7 天', []], ['过去 30 天', []], ['更早的会话', []],
  ]
  for (const root of roots) {
    const updated = stamp(root)
    const age = now - updated
    const bucket = updated >= today ? 0 : updated >= yesterday ? 1 : age <= 7 * 86_400_000 ? 2 : age <= 30 * 86_400_000 ? 3 : 4
    buckets[root.session?.pin?.value ? 0 : bucket + 1][1].push(root)
  }
  return buckets.flatMap(([name, nodes], index): ListRow[] => {
    if (!nodes.length) return []
    if (index === buckets.length - 1 && !showOlder && !reveal?.size) {
      return [{ key: 'more:older', kind: 'more', branch: 'timeline:older', depth: 0,
        name: `更早的会话 · ${nodes.length}`, count: nodes.length, expanded: false, forcedOpen: false }]
    }
    return [{ key: `section:${name}`, kind: 'section', depth: 0, name, count: nodes.length,
      expanded: true, forcedOpen: false }, ...flatten(nodes, expanded, 0, reveal)]
  })
}

/** Directories/workspaces open initially; child-agent disclosure does not. */
export function open(expanded: Record<string, boolean>, key: string, defaultOpen = true): boolean {
  return expanded[key] ?? defaultOpen
}

export function toggle(expanded: Record<string, boolean>, key: string, defaultOpen = true): Record<string, boolean> {
  return { ...expanded, [key]: !open(expanded, key, defaultOpen) }
}

function count(node: TreeNode): number {
  return (node.session ? 1 : 0) + node.children.reduce((sum, child) => sum + count(child), 0)
}

const visibleSessions = 5

function defaultOpen(nodes: TreeNode[]): Set<string> {
  const roots: { session: TreeNode; ancestors: string[] }[] = []
  const collect = (node: TreeNode, ancestors: string[]) => {
    if (node.session) {
      roots.push({ session: node, ancestors })
      return
    }
    for (const child of node.children) collect(child, [...ancestors, node.key])
  }
  nodes.forEach((node) => collect(node, []))
  roots.sort((a, b) => byUpdated(a.session, b.session))
  return new Set(roots.slice(0, visibleSessions).flatMap((root) => root.ancestors))
}

// Reveal a match through folded ancestors without writing the user's fold map.
// Removing the query restores their choices.
function flatten(nodes: TreeNode[], expanded: Record<string, boolean>, depth: number, reveal?: ReadonlySet<string>, showAll: Record<string, boolean> = {}): ListRow[] {
  const defaults = defaultOpen(nodes)
  const forced = new Set<string>()
  const mark = (node: TreeNode): boolean => {
    let descendant = false
    for (const child of node.children) descendant = mark(child) || descendant
    if (descendant) forced.add(node.key)
    return descendant || !!(node.session && reveal?.has(sessionKey(node.session)))
  }
  if (reveal?.size) nodes.forEach(mark)
  const rows: ListRow[] = []
  const walk = (node: TreeNode, at: number) => {
    const total = count(node)
    const expandedNow = forced.has(node.key) || open(expanded, node.key, defaults.has(node.key))
    rows.push({
      key: node.key, kind: node.kind, depth: at, name: node.name, path: node.path,
      count: total, workspace: node.workspace, project: node.project, session: node.session,
      childCount: node.session ? total - 1 : undefined, expanded: expandedNow,
      forcedOpen: forced.has(node.key),
    })
    if (!expandedNow) return
    if (node.session || showAll[node.key] || forced.has(node.key)) {
      node.children.forEach((child) => walk(child, at + 1))
      return
    }
    const sessions = node.children.filter((child) => child.kind === 'session')
    const hidden = sessions.length - visibleSessions
    sessions.slice(0, visibleSessions).forEach((child) => walk(child, at + 1))
    if (hidden > 0) {
      rows.push({
        key: `more:${node.key}`, kind: 'more', branch: node.key, depth: at + 1,
        name: `展开其余 ${hidden} 个`, count: hidden, expanded: false, forcedOpen: false,
      })
    }
    node.children.filter((child) => child.kind === 'dir').forEach((child) => walk(child, at + 1))
  }
  nodes.forEach((node) => walk(node, depth))
  return rows
}

function nativeProjects(roots: TreeNode[]): { projects: TreeNode[]; unassigned: TreeNode[] } {
  const projects = new Map<string, TreeNode>()
  const unassigned: TreeNode[] = []
  for (const node of roots) {
    const s = node.session!
    if (!s.project_id) {
      unassigned.push(node)
      continue
    }
    const key = `project:${nativeKey(s.machine, s.engine, s.project_id)}`
    let project = projects.get(key)
    if (!project) {
      project = {
        key, kind: 'dir', project: true, path: s.project_path,
        name: s.project_name?.trim() || leaf(s.project_path) || s.project_id, children: [],
      }
      projects.set(key, project)
    }
    project.children.push(node)
  }
  return { projects: [...projects.values()].sort(byName), unassigned }
}

function byName(a: { name: string }, b: { name: string }): number {
  return a.name.localeCompare(b.name, 'zh-CN')
}

interface DirNode {
  name: string
  path: string
  children: Map<string, DirNode>
  sessions: TreeNode[]
  projects: TreeNode[]
}

function directory(name: string, path: string): DirNode {
  return { name, path, children: new Map(), sessions: [], projects: [] }
}

function pathParts(path: string): { anchor: string; parts: string[] } {
  const value = path.trim().replace(/\\/g, '/')
  const drive = value.match(/^([A-Za-z]:)\//)?.[1]
  const anchor = drive ? `${drive}/` : value.startsWith('/') ? '/' : ''
  const parts: string[] = []
  for (const part of value.slice(anchor.length).split('/')) {
    if (!part || part === '.') continue
    if (part === '..' && parts.length && parts[parts.length - 1] !== '..') parts.pop()
    else if (part !== '..' || !anchor) parts.push(part)
  }
  return { anchor, parts }
}

function directoryTree(sessions: TreeNode[], projects: TreeNode[]): TreeNode[] {
  const anchors = new Map<string, DirNode>()
  const locate = (path: string): DirNode => {
    if (!path.trim()) {
      let unknown = anchors.get('unknown')
      if (!unknown) {
        unknown = directory('未指定目录', '')
        anchors.set('unknown', unknown)
      }
      return unknown
    }
    const { anchor, parts } = pathParts(path)
    const existing = anchors.get(anchor)
    let node: DirNode = existing ?? directory('', anchor)
    if (!existing) anchors.set(anchor, node)
    for (const part of parts) {
      let child: DirNode | undefined = node.children.get(part)
      if (!child) {
        const next = node.path ? `${node.path.replace(/\/$/, '')}/${part}` : part
        child = directory(part, next)
        node.children.set(part, child)
      }
      node = child
    }
    return node
  }
  for (const node of sessions) locate(node.session?.cwd ?? '').sessions.push(node)
  const withoutPath: TreeNode[] = []
  for (const node of projects) {
    if (!node.path?.trim()) withoutPath.push(node)
    else locate(node.path).projects.push(node)
  }
  const roots: TreeNode[] = []
  for (const anchor of anchors.values()) {
    if (anchor.sessions.length || anchor.projects.length) roots.push(convertDirectory(anchor))
    else for (const child of anchor.children.values()) roots.push(convertDirectory(child))
  }
  return [...roots.sort(byName), ...withoutPath]
}

function convertDirectory(node: DirNode): TreeNode {
  let current = node
  let name = node.name
  while (!current.sessions.length && !current.projects.length && current.children.size === 1) {
    const child = [...current.children.values()][0]
    if (child.projects.length) break // retain the project's filesystem parent
    name = name ? `${name}/${child.name}` : child.name
    current = child
  }
  const directories = [...current.children.values()].sort(byName).map(convertDirectory)
  if (current.projects.length === 1 && current.sessions.length === 0) {
    const project = current.projects[0]
    return { ...project, children: [...project.children, ...directories] }
  }
  const path = current.path || (current.name ? '' : '.')
  return {
    key: `dir:${JSON.stringify(path)}`, kind: 'dir', name: name || path, path,
    children: [...current.sessions.sort(byUpdated), ...current.projects.sort(byName), ...directories],
  }
}

/** Directory view places native projects by project root, not worktree CWD. */
export function directoryRows(sessions: Session[], expanded: Record<string, boolean>, depth = 0, reveal?: ReadonlySet<string>, showAll: Record<string, boolean> = {}): ListRow[] {
  const { projects, unassigned } = nativeProjects(sessionForest(sessions))
  return flatten(directoryTree(unassigned, projects), expanded, depth, reveal, showAll)
}

function workspaceOf(session: Session, index: WorkspaceIndex): { key: string; name: string } | undefined {
  if (session.workspace_override === 'none') return undefined
  const id = session.workspace_id?.trim()
  const name = session.workspace?.trim()
  if (!id) return name ? { key: `name:${name}`, name } : undefined
  const group = index.byMachine.get(JSON.stringify([session.machine, id])) ?? index.byKey.get(id)
  return { key: group?.id ?? id, name: group?.name || name || id }
}

export function sessionWorkspaceName(session: Session, index: WorkspaceIndex): string {
  return workspaceOf(session, index)?.name ?? ''
}

function workspaceNode(id: string, name: string, children: TreeNode[] = []): TreeNode {
  return { key: `ws:${id}`, name, kind: 'dir', workspace: true, children }
}

/** Follow view retains the activity window and registered workspace headings. */
export function activityRows(sessions: Session[], groups: WorkspaceGroup[], expanded: Record<string, boolean>, reveal?: ReadonlySet<string>, showAll: Record<string, boolean> = {}): ListRow[] {
  const index = workspaceIndex(groups)
  const { projects, unassigned } = nativeProjects(sessionForest(resolveWorkspaces(sessions, groups)))
  const workspaces = new Map<string, TreeNode>()
  const directories: TreeNode[] = []
  for (const node of unassigned) {
    const workspace = workspaceOf(node.session!, index)
    if (!workspace) directories.push(node)
    else {
      if (!workspaces.has(workspace.key)) workspaces.set(workspace.key, workspaceNode(workspace.key, workspace.name))
      workspaces.get(workspace.key)!.children.push(node)
    }
  }
  return flatten([...workspaces.values()].sort(byName).concat(directoryTree(directories, projects)), expanded, 0, reveal, showAll)
}

/** The workspace view hides groups with no matching sessions. */
export function workspaceRows(groups: WorkspaceGroup[], sessions: Session[], expanded: Record<string, boolean>, reveal?: ReadonlySet<string>, showAll: Record<string, boolean> = {}): ListRow[] {
  const index = workspaceIndex(groups)
  const resolved = resolveWorkspaces(sessions, groups)
  const roots = sessionForest(resolved)
  const entries = new Map(groups.map((group) => [group.id, workspaceNode(group.id, group.name || group.id)]))
  const unassigned: TreeNode[] = []
  for (const node of roots) {
    const workspace = workspaceOf(node.session!, index)
    if (!workspace) {
      unassigned.push(node)
      continue
    }
    const { key, name } = workspace
    if (!entries.has(key)) entries.set(key, workspaceNode(key, name))
    entries.get(key)!.children.push(node)
  }
  const branches = [...entries.values()].filter(node => node.children.length > 0).sort(byName)
  for (const branch of branches) {
    const paths = (groups.find(group => branch.key === `ws:${group.id}`)?.members ?? [])
      .flatMap(member => (member.paths?.length ? member.paths : [member.path]).map(path => [member.machine, cleanDir(path)]))
    if (!paths.length) continue
    const direct: TreeNode[] = []
    const nested: TreeNode[] = []
    for (const node of branch.children) {
      const session = node.session!
      const atRoot = paths.some(([machine, path]) => (!machine || session.machine === machine) && path === cleanDir(session.cwd))
      if (atRoot || !session.cwd) direct.push(node)
      else nested.push(node)
    }
    branch.children = [...direct, ...directoryTree(nested, []).map(dir => scopeDirectory(dir, branch.key))]
  }
  if (unassigned.length) {
    const { projects, unassigned: directories } = nativeProjects(unassigned)
    branches.push(workspaceNode('__none', '未归组', directoryTree(directories, projects)))
  }
  return flatten(branches, expanded, 0, reveal, showAll)
}

function scopeDirectory(node: TreeNode, scope: string): TreeNode {
  return node.session ? node : { ...node, key: `${scope}:${node.key}`, children: node.children.map(child => scopeDirectory(child, scope)) }
}
