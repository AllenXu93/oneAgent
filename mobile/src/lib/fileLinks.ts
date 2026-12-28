// A file link in an agent reply names a path, optionally followed by a line.
// The desktop accepts the same forms; keeping the parser here lets both the
// markdown renderer and the preview agree on what is a file.
export interface FileTarget {
  path: string
  line: number
}

const fileLine = /(?::(\d+)(?::\d+)?|#L(\d+)(?:C\d+)?)$/

function splitFileLine(dest: string): { path: string; line: number } {
  const match = fileLine.exec(dest)
  if (!match) return { path: dest, line: 0 }
  return {
    path: dest.slice(0, match.index),
    line: Number(match[1] ?? match[2]) || 0,
  }
}

// cleanPath normalizes "." and ".." without needing a filesystem. The source
// machine still verifies the result against the session directory.
function cleanPath(path: string): string {
  const absolute = path.startsWith('/')
  const parts: string[] = []
  for (const part of path.split('/')) {
    if (!part || part === '.') continue
    if (part === '..') {
      if (parts.length && parts[parts.length - 1] !== '..') parts.pop()
      else if (!absolute) parts.push('..')
      continue
    }
    parts.push(part)
  }
  return (absolute ? '/' : '') + parts.join('/')
}

/**
 * fileTargetAtLine accepts local paths and file/sandbox links. Absolute paths
 * are allowed as long as the session machine confirms they stay inside its
 * working directory.
 */
export function fileTargetAtLine(dest: string, cwd: string): FileTarget | null {
  const text = dest.trim()
  if (!text || text.startsWith('#')) return null
  const parsed = splitFileLine(text)
  let path = parsed.path
  let line = parsed.line

  const scheme = /^([a-z][a-z0-9+.-]*):(.*)$/i.exec(path)
  if (scheme) {
    const name = scheme[1].toLowerCase()
    if (name !== 'file' && name !== 'sandbox') return null
    path = scheme[2]
    if (name === 'file' && path.startsWith('//')) {
      const rest = path.slice(2)
      const slash = rest.indexOf('/')
      const host = slash >= 0 ? rest.slice(0, slash) : rest
      if (host && host !== 'localhost') return null
      path = slash >= 0 ? rest.slice(slash) : ''
    }
  }

  const nested = splitFileLine(path)
  path = nested.path
  if (!line) line = nested.line
  if (!path || path.startsWith('~/')) return null
  if (!path.startsWith('/')) {
    if (!cwd) return null
    path = `${cwd.replace(/\/+$/, '')}/${path}`
  }
  return { path: cleanPath(path), line }
}

// Only called after resolving file links within an authorized session.
export function externalWebLink(href: string): string | null {
  if (!/^https?:\/\/[^/]/i.test(href) || /[\\\p{Cc}]/u.test(href)) return null
  try {
    const url = new URL(href)
    return url.hostname && !url.username && !url.password ? url.href : null
  } catch {
    return null
  }
}
