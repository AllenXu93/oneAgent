import { useEffect, useState } from 'react'
import { ActivityIndicator, FlatList, Pressable, StyleSheet, Text, useWindowDimensions, View } from 'react-native'
import { ArrowLeft, ArrowUp, Folder, FolderOpen, RotateCw } from 'lucide-react-native'

import { api, ApiError, errorMessage, type DirectoryPage } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { directoryName, validDirectoryPage } from '@/lib/directories'
import { useTheme } from '@/lib/theme'
import { MenuRow } from './Sheet'

type Request = { path: string; from?: string; previous?: DirectoryPage }

export function RemoteDirectories({ machine, onBack, onChoose }: {
  machine: string
  onBack: () => void
  onChoose: (path: string) => void
}) {
  const { c } = useTheme()
  const { height } = useWindowDimensions()
  const { gateway, token, isCurrentConnection, signOut } = useAuth()
  const [request, setRequest] = useState<Request>({ path: '' })
  const [result, setResult] = useState<{ request: Request; page?: DirectoryPage; error?: string }>()
  const { path, previous } = request
  const pending = result?.request !== request
  const page = (!pending && result.page) || previous
  const error = !pending && result.error

  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    const after = previous?.next ?? ''
    void api.browseDirectories(gateway, token, machine, path, after, signal).then(data => {
      if (signal.aborted || !isCurrentConnection()) return
      if (!validDirectoryPage(data, path, after)) {
        throw new Error('目录数据无效，请检查网关和机器版本')
      }
      setResult({ request, page: previous ? { ...data, entries: [...previous.entries, ...data.entries] } : data })
    }).catch(caught => {
      if (signal.aborted || !isCurrentConnection()) return
      if (caught instanceof ApiError && caught.status === 401) { void signOut(); return }
      const message = caught instanceof ApiError && caught.status === 404 ? '请更新网关后再浏览目录'
        : caught instanceof ApiError && caught.status === 403 ? '浏览目录需要目标机器的控制权限'
        : errorMessage(caught)
      setResult({ request, error: message })
    })
    return () => controller.abort()
  }, [gateway, token, machine, request, path, previous, signOut, isCurrentConnection])

  const go = (next: string, from?: string) => setRequest({ path: next, from })
  return (
    <View style={styles.body}>
      <View style={styles.bar}>
        <Pressable accessibilityRole="button" accessibilityLabel="返回常用目录" onPress={onBack} style={styles.icon}>
          <ArrowLeft size={20} color={c.text} />
        </Pressable>
        <View style={{ flex: 1 }}>
          <Text style={{ fontSize: 16, fontWeight: '600', color: c.text }} numberOfLines={1}>
            {path ? directoryName(path) : '浏览远端目录'}
          </Text>
          {path ? <Text numberOfLines={2} ellipsizeMode="middle" style={{ fontSize: 13, color: c.muted }}>{path}</Text> : null}
        </View>
        {path ? (
          <Pressable accessibilityRole="button" accessibilityLabel="返回上级目录"
            onPress={() => go(page?.parent ?? request.from ?? '')} style={styles.icon}>
            <ArrowUp size={20} color={c.accent} />
          </Pressable>
        ) : null}
        <Pressable accessibilityRole="button" accessibilityLabel="刷新目录" disabled={pending}
          onPress={() => go(path, page?.parent ?? request.from)} style={styles.icon}>
          <RotateCw size={17} color={c.muted} />
        </Pressable>
      </View>
      <FlatList key={path} style={{ height: height * 0.53, flexShrink: 1 }} data={page?.entries ?? []}
        keyExtractor={item => item}
        renderItem={({ item }) => (
          <MenuRow label={path ? item : directoryName(item)} detail={path ? undefined : item}
            icon={<Folder size={20} color={c.accent} />} onPress={() => go(path ? path + '/' + item : item, path)} />
        )}
        ListEmptyComponent={!error && !pending ? (
          <Text style={[styles.note, { color: c.muted }]}>{path ? '没有可浏览的子目录' : '这台机器没有开放可浏览的目录'}</Text>
        ) : undefined}
        ListFooterComponent={pending ? (
          <ActivityIndicator color={c.accent} style={{ padding: 20 }} accessibilityLabel="正在读取目录" />
        ) : error ? (
          <View>
            <Text accessibilityLiveRegion="polite" style={[styles.note, { color: c.danger }]}>{error}</Text>
            <MenuRow label="重试" onPress={() => setRequest({ ...request })} />
            <MenuRow label="返回常用目录或手动输入" onPress={onBack} />
          </View>
        ) : page?.next ? (
          <MenuRow label="加载更多目录" onPress={() => setRequest({ path, previous: page })} />
        ) : undefined} />
      {path && page ? (
        <Pressable accessibilityRole="button" accessibilityLabel={'选择当前目录，' + path} onPress={() => onChoose(path)}
          style={({ pressed }) => [styles.choose, { backgroundColor: c.accent, opacity: pressed ? 0.8 : 1 }]}>
          <FolderOpen size={18} color={c.accentText} />
          <Text style={{ color: c.accentText, fontSize: 16, fontWeight: '600' }}>选择此目录</Text>
        </Pressable>
      ) : null}
    </View>
  )
}

const styles = StyleSheet.create({
  body: { paddingHorizontal: 14, flexShrink: 1, gap: 10 },
  bar: { flexDirection: 'row', alignItems: 'center', minHeight: 52 },
  icon: { width: 44, height: 44, alignItems: 'center', justifyContent: 'center' },
  note: { padding: 18, lineHeight: 21, textAlign: 'center' },
  choose: { minHeight: 48, borderRadius: 16, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 8 },
})
