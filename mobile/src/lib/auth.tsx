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

import { beginDeviceRevocation, clearCompletionPushes, hasPendingRevocation, notificationScope } from './completionDevice'
import { clearCache } from './cache'
import { DEFAULT_GATEWAY } from './config'
import { clearResultFiles } from './resultFiles'
import { checkedConnection, forgetToken, readConnection, saveConnection, type Connection } from './connection'
import { clearPending } from './pendingSend'

const pendingRevokeNotice = '有系统通知撤销尚未确认。可回到对应网关的通知设置重试。'
const deletionError = '无法确认已删除本机的网关令牌，请重试退出登录。'

interface AuthValue {
  ready: boolean
  token: string
  gateway: string
  signedIn: boolean
  changingConnection: boolean
  deviceNotice: string
  logoutError: string
  isCurrentConnection(): boolean
  refreshDeviceNotice(): Promise<void>
  signIn(gateway: string, token: string): Promise<void>
  signOut(): Promise<void>
}

const AuthContext = createContext<AuthValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false)
  const [connection, setConnection] = useState<Connection>({ gateway: DEFAULT_GATEWAY, token: '' })
  const current = useRef(connection)
  const { gateway, token } = connection
  const publish = useCallback((next: Connection) => {
    current.current = next
    setConnection(next)
  }, [])

  const [deviceNotice, setDeviceNotice] = useState('')
  const [logoutError, setLogoutError] = useState('')
  const [changingConnection, setChangingConnection] = useState(false)
  const switching = useRef(false)
  // Capture the connection object, not its address or token. A queued 401
  // must not affect a later login even if the user returned to the same pair.
  const isCurrentConnection = useCallback(() => current.current === connection && !switching.current, [connection])
  const refreshDeviceNotice = useCallback(async () => {
    const pending = await hasPendingRevocation()
    setDeviceNotice(pending ? pendingRevokeNotice : '')
  }, [])

  const revokeConnectionDevice = useCallback(async () => {
    if (!token) return
    // The old bearer is used only for revocation. A slow gateway does not
    // delay local credential removal, cache cleanup or activating a new pair.
    const revocation = beginDeviceRevocation(gateway, token)
    void revocation.done.then(
      () => refreshDeviceNotice().catch(() => {}),
      () => setDeviceNotice(pendingRevokeNotice),
    )
    await revocation.recorded.catch(() => setDeviceNotice(pendingRevokeNotice))
  }, [gateway, token, refreshDeviceNotice])

  const cleanUpConnection = useCallback(async () => {
    if (!token) return
    const scope = notificationScope(gateway, token)
    clearResultFiles(scope)
    const pushes = clearCompletionPushes()
    await clearPending(scope)
    await Promise.all([clearCache(scope), pushes])
  }, [gateway, token])

  const changeConnection = useCallback(async (update: () => Promise<void>) => {
    switching.current = true
    setChangingConnection(true)
    try {
      await update()
    } finally {
      switching.current = false
      setChangingConnection(false)
    }
  }, [])

  useEffect(() => {
    let active = true
    void (async () => {
      const [saved, pending] = await Promise.all([
        readConnection(),
        hasPendingRevocation().catch(() => false),
      ])
      if (!active) return
      publish({ gateway: saved.gateway || DEFAULT_GATEWAY, token: saved.token })
      if (saved.deletionPending) setLogoutError(deletionError)
      if (pending) setDeviceNotice(pendingRevokeNotice)
      setReady(true)
    })()
    return () => {
      active = false
    }
  }, [publish])

  const signIn = useCallback(async (nextGateway: string, nextToken: string) => {
    if (!isCurrentConnection() || logoutError) throw new Error('连接正在更改，请稍后重试')
    const next = checkedConnection(nextGateway, nextToken)
    if (gateway === next.gateway && token === next.token) return
    await changeConnection(async () => {
      await revokeConnectionDevice()
      await saveConnection(next)
      await cleanUpConnection()
      publish(next)
    })
  }, [changeConnection, cleanUpConnection, gateway, isCurrentConnection, logoutError, publish, revokeConnectionDevice, token])

  const signOut = useCallback(async () => {
    if (!isCurrentConnection() || (!token && !logoutError)) return
    await changeConnection(async () => {
      publish({ gateway, token: '' })
      setLogoutError('')
      await revokeConnectionDevice()
      await Promise.all([
        forgetToken().catch(() => setLogoutError(deletionError)),
        cleanUpConnection(),
      ])
    })
  }, [changeConnection, cleanUpConnection, gateway, isCurrentConnection, logoutError, publish, revokeConnectionDevice, token])

  const value = useMemo<AuthValue>(
    () => ({
      ready,
      token,
      gateway,
      signedIn: token !== '',
      changingConnection,
      deviceNotice,
      logoutError,
      isCurrentConnection,
      refreshDeviceNotice,
      signIn,
      signOut,
    }),
    [ready, token, gateway, changingConnection, deviceNotice, logoutError, isCurrentConnection, refreshDeviceNotice, signIn, signOut],
  )

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthValue {
  const value = useContext(AuthContext)
  if (!value) throw new Error('useAuth must be used inside AuthProvider')
  return value
}
