// The gateway the phone talks to. It can be changed in Settings; this is only
// the first value shown on a fresh install.
export const DEFAULT_GATEWAY = ''

// normalizeGateway accepts what a person types ("host:8443") and turns it into
// an origin fetch understands. The gateway is TLS-only, so https is the default.
export function normalizeGateway(value: string): string {
  let text = value.trim().replace(/\/+$/, '')
  if (!text) return ''
  if (!/^https?:\/\//i.test(text)) text = 'https://' + text
  return text
}
