import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'

import { DEFAULT_GATEWAY, normalizeGateway } from './config'
import { deleteSecret, readSecret, writeSecret } from './storage'

const TOKEN_KEY = 'oneagent.token'
const GATEWAY_KEY = 'oneagent.gateway'

interface AuthValue {
  ready: boolean
  token: string
  gateway: string
  signedIn: boolean
  signIn(gateway: string, token: string): Promise<void>
  signOut(): Promise<void>
  saveGateway(gateway: string): Promise<void>
}

const AuthContext = createContext<AuthValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const [ready, setReady] = useState(false)
  const [token, setToken] = useState('')
  const [gateway, setGateway] = useState(DEFAULT_GATEWAY)

  useEffect(() => {
    let active = true
    void (async () => {
      const [savedToken, savedGateway] = await Promise.all([
        readSecret(TOKEN_KEY),
        readSecret(GATEWAY_KEY),
      ])
      if (!active) return
      if (savedGateway) setGateway(normalizeGateway(savedGateway))
      if (savedToken) setToken(savedToken)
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
    await Promise.all([writeSecret(TOKEN_KEY, secret), writeSecret(GATEWAY_KEY, origin)])
    setGateway(origin)
    setToken(secret)
  }, [])

  const signOut = useCallback(async () => {
    await deleteSecret(TOKEN_KEY)
    setToken('')
  }, [])

  const saveGateway = useCallback(async (nextGateway: string) => {
    const origin = normalizeGateway(nextGateway)
    if (!origin) throw new Error('请填写网关地址')
    await writeSecret(GATEWAY_KEY, origin)
    setGateway(origin)
  }, [])

  const value = useMemo<AuthValue>(
    () => ({
      ready,
      token,
      gateway,
      signedIn: token !== '',
      signIn,
      signOut,
      saveGateway,
    }),
    [ready, token, gateway, signIn, signOut, saveGateway],
  )

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthValue {
  const value = useContext(AuthContext)
  if (!value) throw new Error('useAuth must be used inside AuthProvider')
  return value
}
