import type { DirectoryPage, Session, WorkspaceGroup, WorkspaceMember } from './api'
import { workspaceIndex, workspaceOf } from './tree.ts'

export interface DirectoryChoice {
  path: string
  name: string
  workspace?: string
  project?: string
  recent?: number
  worktree: boolean
}

export function directoryName(path: string) {
  return path.split(/[\\/]/).filter(Boolean).at(-1) || path
}

export function isAbsoluteDirectory(path: string) {
  return /^(\/|[a-z]:[/\\]|\\\\)/i.test(path) && !/\p{Cc}/u.test(path)
}

// Root rows are absolute POSIX paths. Below a root the daemon returns only
// visible child names, never paths that could move outside the current folder.
export function validDirectoryPage(page: DirectoryPage, path: string, after: string) {
  if (page?.path !== path || !Array.isArray(page.entries) || page.entries.length > 64) return false
  if (page.parent !== '' && (!path || page.parent !== path.slice(0, path.lastIndexOf('/')))) return false
  if (page.next !== undefined && (!page.next || page.next === after || page.next !== page.entries.at(-1))) return false
  const visible = (name: string) => !!name && !name.startsWith('.') && !name.includes('/') && !/\p{Cc}/u.test(name)
  return new Set(page.entries).size === page.entries.length && page.entries.every(name =>
    typeof name === 'string' && name !== after && (path ? visible(name)
      : name.startsWith('/') && name.slice(1).split('/').every(visible)))
}

// A picker is always scoped to one machine. Keep exact paths, including
// linked worktrees, even when the display names and repository are identical.
export function directoryChoices(machine: string, sessions: Session[], groups: WorkspaceGroup[],
  registered: WorkspaceMember[] = []): DirectoryChoice[] {
  if (!machine) return []
  const choices = new Map<string, DirectoryChoice>()
  function add(path: string) {
    const existing = choices.get(path)
    if (existing) return existing
    const choice: DirectoryChoice = { path, name: directoryName(path), worktree: false }
    choices.set(path, choice)
    return choice
  }
  function addWorkspace(member: WorkspaceMember, group?: string) {
    const paths = member.paths?.filter(Boolean)
    for (const path of paths?.length ? paths : member.path ? [member.path] : []) {
      if (!path.trim()) continue
      const choice = add(path)
      choice.workspace ||= group || member.name || choice.name
    }
  }
  for (const group of groups) {
    for (const member of group.members ?? []) {
      if (member.machine === machine) addWorkspace(member, group.name)
    }
  }
  // Only the per-machine catalog can own entries without a machine field.
  for (const member of registered) {
    if (!member.machine || member.machine === machine) addWorkspace(member)
  }
  const index = workspaceIndex(groups)
  for (const session of sessions) {
    if (session.machine !== machine || !session.cwd?.trim() || session.archived) continue
    const choice = add(session.cwd)
    choice.worktree ||= !!session.is_worktree
    choice.project ||= session.project_name
    if (!choice.workspace) {
      const name = workspaceOf(session, index)?.name
      if (name && name !== session.workspace_id) choice.workspace = name
    }
    const at = timestamp(session.updated_at)
    if (at > (choice.recent ?? 0)) choice.recent = at
  }
  return [...choices.values()].sort((a, b) => (b.recent ?? 0) - (a.recent ?? 0) || a.name.localeCompare(b.name, 'zh-CN') || a.path.localeCompare(b.path))
}

function timestamp(value?: string) {
  return value ? Date.parse(value.replace(/(\.\d{3})\d+/, '$1')) || 0 : 0
}

export type DirectoryFilter = 'all' | 'workspace' | 'recent'

export function filterDirectories(choices: DirectoryChoice[], scope: DirectoryFilter, query: string) {
  const words = query.trim().toLowerCase().split(/\s+/)
  return choices.filter(item => {
    if (scope === 'workspace' && !item.workspace) return false
    if (scope === 'recent' && !item.recent) return false
    if (!words[0]) return true
    const haystack = [item.path, item.workspace, item.project].join(' ').toLowerCase()
    return words.every(word => haystack.includes(word))
  })
}
