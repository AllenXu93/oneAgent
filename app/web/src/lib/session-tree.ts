import type { Session } from './api'

export interface SessionNode {
  key: string
  kind: 'directory' | 'project' | 'session'
  label: string
  path: string
  machine: string
  engine: string
  session?: Session
  children: SessionNode[]
  count: number
  defaultOpen: boolean
  forceOpen: boolean
  matched: boolean
}

export interface SessionTree {
  roots: SessionNode[]
  matchedCount: number
  activeCount: number
}

export interface SessionRow {
  node: SessionNode
  depth: number
  expanded: boolean
}

// Tuple keys keep delimiters in native IDs and machine names unambiguous.
export function sessionKey(session: Session): string {
  return 'session:' + JSON.stringify([
    session.machine,
    session.engine,
    session.native_id || session.managed_id || session.address,
  ])
}

function nativeKey(machine: string, engine: string, id: string): string {
  return JSON.stringify([machine, engine, id])
}

export function sessionLabel(session: Session): string {
  if (session.parent_thread_id?.trim()) {
    const leaf = session.agent_path?.trim().replace(/\/+$/, '').split('/').at(-1)
    return `Agent · ${leaf && leaf !== '.' ? leaf : session.native_id}`
  }
  return session.title?.trim() || `${session.engine} · ${session.native_id.slice(0, 8)}`
}

// Only explicit agent ancestry creates edges. Ordinary forks have no parent field.
function parentKeys(sessions: Session[]): Map<string, string> {
  const native = new Map<string, string>()
  for (const session of sessions) {
    if (session.native_id) native.set(nativeKey(session.machine, session.engine, session.native_id), sessionKey(session))
  }
  const parents = new Map<string, string>()
  for (const session of sessions) {
    if (!session.parent_thread_id) continue
    const key = sessionKey(session)
    const parent = native.get(nativeKey(session.machine, session.engine, session.parent_thread_id))
    if (parent && parent !== key) parents.set(key, parent)
  }
  // Drop cyclic edges, leaving every malformed session independently visible.
  for (const start of parents.keys()) {
    const path: string[] = []
    const positions = new Map<string, number>()
    let key: string | undefined = start
    while (key && parents.has(key)) {
      const cycle = positions.get(key)
      if (cycle !== undefined) {
        for (const cyclic of path.slice(cycle)) parents.delete(cyclic)
        break
      }
      positions.set(key, path.length)
      path.push(key)
      key = parents.get(key)
    }
  }
  return parents
}

function matches(session: Session, query: string): boolean {
  return [session.title, sessionLabel(session), session.cwd, session.engine, session.machine,
    session.native_id, session.agent_path, session.project_id, session.project_name, session.project_path]
    .join(' ').toLocaleLowerCase().includes(query)
}

function group(kind: 'directory' | 'project', key: string, label: string, path: string, machine: string, engine = ''): SessionNode {
  return { key, kind, label, path, machine, engine, children: [], count: 0, defaultOpen: true, forceOpen: false, matched: false }
}

function normalizedPath(path: string): string {
  const value = path.replaceAll('\\', '/').replace(/\/+/g, '/')
  return value.length > 1 && !/^[A-Za-z]:\/$/.test(value) ? value.replace(/\/+$/, '') : value
}

function compareNodes(a: SessionNode, b: SessionNode): number {
  if (a.kind === 'session' && b.kind === 'session') {
    return (b.session!.updated_at ?? '').localeCompare(a.session!.updated_at ?? '') || a.key.localeCompare(b.key)
  }
  if (a.kind === 'session') return 1
  if (b.kind === 'session') return -1
  return a.label.localeCompare(b.label, 'zh-CN') || a.key.localeCompare(b.key)
}

// Build before filtering so a matching child retains its eligible ancestors. Group
// ownership never substitutes for the original Session.cwd used by chat actions.
export function buildSessionTree(input: Session[], query = '', machine = ''): SessionTree {
  const eligible = [...new Map(input.filter((session) => !machine || session.machine === machine)
    .map((session) => [sessionKey(session), session])).values()]
  const parents = parentKeys(eligible)
  const needle = query.trim().toLocaleLowerCase()
  const selected = eligible.filter((session) => !needle || matches(session, needle))
  const matched = new Set(selected.map(sessionKey))
  const retained = new Set(matched)
  for (const session of selected) {
    let parent = parents.get(sessionKey(session))
    while (parent && !retained.has(parent)) {
      retained.add(parent)
      parent = parents.get(parent)
    }
  }
  const nodes = new Map<string, SessionNode>()
  for (const session of eligible) {
    const key = sessionKey(session)
    if (!retained.has(key)) continue
    nodes.set(key, { key, kind: 'session', label: sessionLabel(session), path: session.cwd,
      machine: session.machine, engine: session.engine, session, children: [], count: 1,
      defaultOpen: false, forceOpen: false, matched: matched.has(key) })
  }
  const tops: SessionNode[] = []
  for (const [key, node] of nodes) {
    const parent = nodes.get(parents.get(key) ?? '')
    if (parent) parent.children.push(node)
    else tops.push(node)
  }

  const roots: SessionNode[] = []
  const directories = new Map<string, SessionNode>()
  const projects = new Map<string, SessionNode>()
  function locate(path: string, machine: string): SessionNode {
    const clean = normalizedPath(path)
    const key = 'directory:' + JSON.stringify([machine, clean])
    const existing = directories.get(key)
    if (existing) return existing
    const slash = clean.lastIndexOf('/')
    const driveRoot = /^[A-Za-z]:\/$/.test(clean)
    const parentPath = clean === '/' || driveRoot ? null
      : slash === 2 && /^[A-Za-z]:\//.test(clean) ? clean.slice(0, 3)
      : slash > 0 ? clean.slice(0, slash) : slash === 0 ? '/' : null
    const label = clean === '/' || driveRoot ? clean : clean.slice(slash + 1) || '未指定目录'
    const node = group('directory', key, label, clean, machine)
    directories.set(key, node)
    if (parentPath !== null) locate(parentPath, machine).children.push(node)
    else roots.push(node)
    return node
  }
  for (const node of tops) {
    const session = node.session!
    if (!session.project_id?.trim()) {
      locate(session.cwd ?? '', session.machine).children.push(node)
      continue
    }
    const key = 'project:' + nativeKey(session.machine, session.engine, session.project_id)
    let project = projects.get(key)
    if (!project) {
      const path = session.project_path?.trim() ?? ''
      project = group('project', key, session.project_name?.trim() || normalizedPath(path).split('/').at(-1) || session.project_id,
        path, session.machine, session.engine)
      projects.set(key, project)
      if (path) locate(path, session.machine).children.push(project)
      else roots.push(project)
    }
    project.children.push(node)
  }
  function finish(node: SessionNode): SessionNode {
    node.children = node.children.map(finish).sort(compareNodes)
    // A single native project is the group for its root directory. Keep a
    // container when other projects or unassigned sessions share that path.
    if (node.kind === 'directory') {
      const projects = node.children.filter((child) => child.kind === 'project')
      if (projects.length === 1 && normalizedPath(projects[0].path) === node.path &&
        !node.children.some((child) => child.kind === 'session')) {
        const project = projects[0]
        project.children = [...project.children, ...node.children.filter((child) => child !== project)].sort(compareNodes)
        node = project
      }
    }
    // Compress only directory chains; project identities and agent sessions stay
    // separate even when labels or roots overlap.
    if (node.kind === 'directory' && node.children.length === 1 && node.children[0].kind === 'directory') {
      const child = node.children[0]
      child.label = node.label + (node.label.endsWith('/') ? '' : '/') + child.label
      return child
    }
    node.count = (node.session ? 1 : 0) + node.children.reduce((sum, child) => sum + child.count, 0)
    if (needle) node.forceOpen = node.children.some((child) => child.matched || child.forceOpen)
    return node
  }
  const finished = roots.map(finish).sort(compareNodes)
  return { roots: finished, matchedCount: selected.length, activeCount: selected.filter((session) =>
    session.status === 'in_progress' || session.status === 'held' ||
    (session.status === 'incomplete' && session.incomplete_reason === 'input_required')).length }
}

export function visibleSessionRows(roots: SessionNode[], expanded: Readonly<Record<string, boolean>> = {}): SessionRow[] {
  const rows: SessionRow[] = []
  function append(nodes: SessionNode[], depth: number) {
    for (const node of nodes) {
      const open = node.forceOpen || (expanded[node.key] ?? node.defaultOpen)
      rows.push({ node, depth, expanded: node.children.length > 0 && open })
      if (open) append(node.children, depth + 1)
    }
  }
  append(roots, 0)
  return rows
}
