// The gateway the phone talks to. It can be changed in Settings; this is only
// the first value shown on a fresh install.
export const DEFAULT_GATEWAY = ''

function ipv4(host: string) {
  const parts = host.split('.')
  return parts.length === 4 && parts.every(part => /^(?:0|[1-9]\d{0,2})$/.test(part) && Number(part) <= 255)
}

function ipv6(host: string) {
  const lastColon = host.lastIndexOf(':')
  const tail = host.slice(lastColon + 1)
  if (tail.includes('.')) {
    if (lastColon < 0 || !ipv4(tail)) return false
    host = host.slice(0, lastColon + 1) + '0:0'
  }
  const sides = host.split('::')
  if (sides.length > 2) return false
  const groups = sides.filter(Boolean).flatMap(side => side.split(':'))
  return groups.every(group => /^[0-9a-f]{1,4}$/i.test(group)) &&
    (sides.length === 2 ? groups.length < 8 : groups.length === 8)
}

// Parse the authority directly because React Native's URL implementation does
// not validate an absolute URL. Keep only a single origin and optional root slash.
export function normalizeGateway(value: string): string {
  const match = /^(?:https:\/\/)?(\[[0-9a-f:.]+\]|[a-z0-9.-]+)(?::(\d{1,5}))?\/?$/i.exec(value.trim())
  if (!match) return ''
  const [, authority, digits] = match
  const host = authority.toLowerCase()
  if (host.startsWith('[')) {
    if (!ipv6(host.slice(1, -1))) return ''
  } else {
    const name = host.replace(/\.$/, '')
    const labels = name.split('.')
    if (name.length > 253 || !labels.every(label => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(label))) return ''
    // Reject alternate numeric spellings that browsers and native clients may
    // interpret differently, including short, octal and hexadecimal IPv4.
    if (/^(?:\d+|0x[0-9a-f]*)$/.test(labels.at(-1)!) && !ipv4(host)) return ''
  }
  const port = digits ? Number(digits) : 443
  if (port < 1 || port > 65535) return ''
  // Preserve the spelling of already saved authorities, which own local data.
  return 'https://' + authority + (digits ? ':' + digits : '')
}
