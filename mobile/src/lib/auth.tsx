import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react'

import { clearCompletionPushes, hasPendingRevocation, notificationScope, revokeDevice } from './completionDevice'
import { clearCache } from './cache'
import { DEFAULT_GATEWAY, normalizeGateway } from './config'
import { clearResultFiles } from './resultFiles'
import { deleteSecret, readSecret, writeSecret } from './storage'

const TOKEN_KEY = 'oneagent.token'
const GATEWAY_KEY = 'oneagent.gateway'
const pendingRevokeNotice = '原连接的后台通知撤销尚未确认。恢复原连接后可在设置中关闭后台通知。'

interface AuthValue {
  ready: boolean
  token: string
  gateway: string
  signedIn: boolean
  changingConnection: boolean
  deviceNotice: string
  refreshDeviceNotice(): Promise<void>
  signIn(gateway: string, token: string): Promise<void>
  signOut(): Promise<void>
  saveGateway(gateway: string): Promise<void>
}

const AuthContext = createContext<AuthValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false)
  const [token, setToken] = useState('')
  const [gateway, setGateway] = useState(DEFAULT_GATEWAY)

  const [deviceNotice, setDeviceNotice] = useState('')
  const [changingConnection, setChangingConnection] = useState(false)
  const switching = useRef(false)
  const refreshDeviceNotice = useCallback(async () => {
    const pending = await hasPendingRevocation()
    setDeviceNotice(pending ? pendingRevokeNotice : '')
  }, [])

  const disconnectDevice = useCallback(async () => {
    if (!token) return
    try {
      await revokeDevice(gateway, token)
      await refreshDeviceNotice()
    } catch {
      // Local logout must still discard the bearer when offline.
      setDeviceNotice(pendingRevokeNotice)
    }
  }, [gateway, token, refreshDeviceNotice])

  const changeConnection = useCallback(async (update: () => Promise<void>) => {
    if (switching.current) return
    switching.current = true
    setChangingConnection(true)
    try {
      await clearCompletionPushes()
      if (token) {
        const scope = notificationScope(gateway, token)
        clearResultFiles(scope)
        await clearCache(scope)
      }
      await disconnectDevice()
      await update()
    } finally {
      // Another OS notification can arrive during the revoke request.
      await clearCompletionPushes()
      switching.current = false
      setChangingConnection(false)
    }
  }, [disconnectDevice, gateway, token])

  useEffect(() => {
    let active = true
    void (async () => {
      const [savedToken, savedGateway, pending] = await Promise.all([
        readSecret(TOKEN_KEY),
        readSecret(GATEWAY_KEY),
        hasPendingRevocation().catch(() => false),
      ])
      if (!active) return
      if (savedGateway) setGateway(normalizeGateway(savedGateway))
      if (savedToken) setToken(savedToken)
      if (pending) setDeviceNotice(pendingRevokeNotice)
      setReady(true)
    })()
    return () => {
      active = false
    }
  }, [])

  const signIn = useCallback(async (nextGateway: string, nextToken: string) => {
    const origin = normalizeGateway(nextGateway)
    const secret = nextToken.trim()
    if (!origin) throw new Error('请填写网关地址')
    if (!secret) throw new Error('请填写网关令牌')
    if (gateway === origin && token === secret) return
    await changeConnection(async () => {
      await Promise.all([writeSecret(TOKEN_KEY, secret), writeSecret(GATEWAY_KEY, origin)])
      setGateway(origin)
      setToken(secret)
    })
  }, [changeConnection, gateway, token])

  const signOut = useCallback(async () => {
    await changeConnection(async () => {
      await deleteSecret(TOKEN_KEY)
      setToken('')
    })
  }, [changeConnection])

  const saveGateway = useCallback(async (nextGateway: string) => {
    const origin = normalizeGateway(nextGateway)
    if (!origin) throw new Error('请填写网关地址')
    if (origin === gateway) return
    await changeConnection(async () => {
      await writeSecret(GATEWAY_KEY, origin)
      setGateway(origin)
    })
  }, [changeConnection, gateway])

  const value = useMemo<AuthValue>(
    () => ({
      ready,
      token,
      gateway,
      signedIn: token !== '',
      changingConnection,
      deviceNotice,
      refreshDeviceNotice,
      signIn,
      signOut,
      saveGateway,
    }),
    [ready, token, gateway, changingConnection, deviceNotice, refreshDeviceNotice, signIn, signOut, saveGateway],
  )

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthValue {
  const value = useContext(AuthContext)
  if (!value) throw new Error('useAuth must be used inside AuthProvider')
  return value
}
