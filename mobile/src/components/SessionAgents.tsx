import { useCallback, useRef, useState } from 'react'
import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { router, useFocusEffect } from 'expo-router'
import { ArrowUpLeft, GitBranch } from 'lucide-react-native'

import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { mainSession, parentRef } from '@/lib/agents'
import { ApiError, api, errorMessage, refOf, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { historyKey, readCache, type CachedConversation } from '@/lib/cache'
import { statusLabel, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'

function route(row: Session) {
  return {
    pathname: '/session' as const,
    params: { machine: row.machine, engine: row.engine, native_id: row.native_id, title: title(row) },
  }
}

export function SessionAgents({ session, scope }: { session: Session; scope: string }) {
  const { c } = useTheme()
  const { gateway, token, signOut } = useAuth()
  const [returning, setReturning] = useState(false)
  const [returnError, setReturnError] = useState('')
  const [open, setOpen] = useState(false)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState('')
  const [children, setChildren] = useState<Session[]>([])
  const isChild = !!parentRef(session)
  const navigation = useRef(0)
  useFocusEffect(useCallback(() => () => { navigation.current++ }, []))

  async function showMain() {
    if (!token || returning) return
    const request = ++navigation.current
    setReturning(true)
    setReturnError('')
    try {
      const main = await mainSession(session, async ref => {
        try {
          return await api.get(gateway, token, ref)
        } catch (caught) {
          if (!(caught instanceof ApiError) || caught.status !== 0) throw caught
          const cached = await readCache<CachedConversation>(scope, 'history', historyKey(refOf(ref), 'default'))
          if (cached?.row) return cached.row
          throw caught
        }
      })
      if (request !== navigation.current) return
      if (!main) {
        setReturnError('无法确认主会话')
        return
      }
      router.dismissTo(route(main))
    } catch (caught) {
      if (request !== navigation.current) return
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setReturnError(caught instanceof ApiError && caught.status === 404 ? '主会话尚未同步或已删除' : errorMessage(caught))
    } finally {
      setReturning(false)
    }
  }

  async function showAgents() {
    if (!token || loading) return
    setOpen(true)
    setLoading(true)
    setError('')
    try {
      setChildren(await api.agents(gateway, token, session))
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setError(errorMessage(caught))
    } finally {
      setLoading(false)
    }
  }

  return (
    <>
      <View style={styles.row}>
        {isChild ? (
          <>
            <Text style={[styles.text, { color: c.muted }]}>子 Agent{session.agent_path ? ` · ${session.agent_path}` : ''}</Text>
            <Pressable accessibilityRole="button" onPress={() => void showMain()} disabled={returning} style={styles.button}>
              <ArrowUpLeft size={14} color={c.accent} />
              <Text style={[styles.text, { color: c.accent }]}>{returning ? '正在打开主会话…' : '返回主会话'}</Text>
            </Pressable>
          </>
        ) : null}
        <Pressable accessibilityRole="button" onPress={() => void showAgents()} style={styles.button}>
          <GitBranch size={14} color={c.accent} />
          <Text style={[styles.text, { color: c.accent }]}>查看子 Agent</Text>
        </Pressable>
      </View>
      {returnError ? <Text style={[styles.error, { color: c.danger }]}>{returnError}</Text> : null}
      <Sheet visible={open} onClose={() => setOpen(false)} title="子 Agent">
        <ScrollView style={styles.list}>
          <SheetSection>
            {loading ? (
              <Text style={[styles.state, { color: c.muted }]}>正在加载…</Text>
            ) : error ? (
              <MenuRow label="加载失败，点击重试" detail={error} onPress={() => void showAgents()} />
            ) : children.length ? children.map(child => (
              <MenuRow
                key={refOf(child)}
                label={title(child)}
                detail={[child.agent_path, child.archived ? '已归档' : statusLabel(child)].filter(Boolean).join(' · ')}
                onPress={() => {
                  setOpen(false)
                  router.push(route(child))
                }}
              />
            )) : (
              <Text style={[styles.state, { color: c.muted }]}>暂无子 Agent</Text>
            )}
          </SheetSection>
        </ScrollView>
      </Sheet>
    </>
  )
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 10, paddingHorizontal: 16, marginTop: 3 },
  button: { flexDirection: 'row', alignItems: 'center', gap: 4, minHeight: 30 },
  text: { fontSize: 12 },
  error: { fontSize: 12, paddingHorizontal: 16 },
  list: { maxHeight: 420 },
  state: { fontSize: 13, padding: 14 },
})
