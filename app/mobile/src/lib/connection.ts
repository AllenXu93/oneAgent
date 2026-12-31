import { api } from './api'
import { normalizeGateway } from './config'
import { deleteSecret, readSecret, writeSecret } from './storage'

const TOKEN_KEY = 'oneagent.token'
const GATEWAY_KEY = 'oneagent.gateway'
const DELETION_PENDING = 'oneagent.logout.pending\n'
export type Connection = { gateway: string; token: string }

export function checkedConnection(address: string, credential: string): Connection {
  const gateway = normalizeGateway(address)
  if (!gateway) throw new Error('请输入 HTTPS 网关地址，可包含端口')
  const token = credential.trim()
  if (!token || /[\p{Cc}\p{Cs}]/u.test(token)) throw new Error('请输入有效的网关令牌')
  return { gateway, token }
}

// Validate a complete draft before touching the active session or its caches.
export async function verifyConnection(address: string, credential: string): Promise<Connection> {
  const checked = checkedConnection(address, credential)
  const page = await api.list(checked.gateway, checked.token, 1)
  if (!Array.isArray(page?.sessions) || !Number.isSafeInteger(page.total) || page.total < page.sessions.length ||
    !page.sessions.every(row => typeof row?.machine === 'string' && typeof row.engine === 'string' && typeof row.native_id === 'string')) {
    throw new Error('网关返回的会话列表格式无效，请核对网关地址')
  }
  return checked
}

export async function readConnection(): Promise<Connection & { deletionPending?: true }> {
  const [address, token] = await Promise.all([readSecret(GATEWAY_KEY), readSecret(TOKEN_KEY)])
  const gateway = address && address === address.trim() && /^https:\/\//i.test(address) && normalizeGateway(address)
    ? address.replace(/\/$/, '') : ''
  if (token === DELETION_PENDING) return { gateway, token: '', deletionPending: true }
  if (!gateway || !token || token !== token.trim() || /[\p{Cc}\p{Cs}]/u.test(token)) return { gateway, token: '' }
  return { gateway, token }
}

export async function saveConnection({ gateway, token }: Connection) {
  ({ gateway, token } = checkedConnection(gateway, token))
  // Never leave a valid credential paired with a different gateway between
  // writes. An interrupted switch can require login again on the next launch.
  if (await readSecret(GATEWAY_KEY) !== gateway) {
    await writeSecret(TOKEN_KEY, '')
    await writeSecret(GATEWAY_KEY, gateway)
  }
  await writeSecret(TOKEN_KEY, token)
}

export async function forgetToken() {
  try {
    await deleteSecret(TOKEN_KEY, true)
  } catch (error) {
    // If the store can still write, prevent an automatic login after restart.
    // Report the deletion failure so the user can finish clearing the entry.
    await writeSecret(TOKEN_KEY, DELETION_PENDING).catch(() => {})
    throw error
  }
}
