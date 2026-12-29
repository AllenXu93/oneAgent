import { useMemo, useRef, useState } from 'react'
import { FlatList, Keyboard, Pressable, ScrollView, StyleSheet, Text, TextInput, useWindowDimensions, View } from 'react-native'
import { Check, Folder, FolderGit2, GitBranch, Monitor, PencilLine, Search, X } from 'lucide-react-native'

import type { MachineStatus } from '@/lib/api'
import { directoryName, filterDirectories, isAbsoluteDirectory, type DirectoryChoice, type DirectoryFilter } from '@/lib/directories'
import { relative } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { RemoteDirectories } from './RemoteDirectories'
import { MenuRow, Sheet } from './Sheet'

const scopes = [['all', '全部'], ['workspace', '工作空间'], ['recent', '最近使用']] as const

interface PickerProps {
  current: string
  onChoose: (value: string) => void
  onClose: () => void
}

export function MachinePicker({ current, machines, inventory, onChoose, onClose }: PickerProps & {
  machines: string[]
  inventory: MachineStatus[]
}) {
  const { c } = useTheme()
  const [name, setName] = useState('')
  const value = name.trim()
  return (
    <Sheet visible title="选择机器" onClose={onClose}>
      <ScrollView keyboardShouldPersistTaps="handled" contentContainerStyle={styles.body}>
        <TextInput value={name} onChangeText={setName} placeholder="搜索或输入机器名" accessibilityLabel="搜索或输入机器名"
          autoCapitalize="none" autoCorrect={false} placeholderTextColor={c.muted}
          style={[styles.field, { color: c.text, backgroundColor: c.hover }]} />
        {machines.filter(item => item.toLowerCase().includes(value.toLowerCase())).map(item => {
          const online = inventory.find(entry => entry.machine === item)?.online
          return <MenuRow key={item} label={item} selected={current === item} onPress={() => onChoose(item)}
            detail={online == null ? '状态未知' : online ? '在线' : '离线'}
            icon={<Monitor size={19} color={online ? c.success : c.muted} />} />
        })}
        {value && !machines.includes(value) ? <MenuRow label={'使用机器 ' + value} onPress={() => onChoose(value)} /> : null}
      </ScrollView>
    </Sheet>
  )
}

export function DirectoryPicker({ current, machine, choices, onChoose, onClose }: PickerProps & {
  machine: string
  choices: DirectoryChoice[]
}) {
  const { c } = useTheme()
  const { height } = useWindowDimensions()
  const [browsing, setBrowsing] = useState(false)
  const [scope, setScope] = useState<DirectoryFilter>('all')
  const list = useRef<FlatList<DirectoryChoice>>(null)
  const [query, setQuery] = useState('')
  const [manual, setManual] = useState<string | null>(null)
  function search(text: string) {
    setQuery(text)
    list.current?.scrollToOffset({ offset: 0, animated: false })
  }
  const rows = useMemo(() => filterDirectories(choices, scope, query), [choices, scope, query])
  const path = manual?.trim()
  const home = /^~([/\\]|$)/.test(path ?? '')
  const valid = !!path && isAbsoluteDirectory(path)
  const pasted = isAbsoluteDirectory(query.trim())
  return (
    <Sheet visible page={browsing ? 'remote' : manual !== null ? 'manual' : 'recent'} title={'工作目录 · ' + machine} onClose={onClose}>
      {browsing ? (
        <RemoteDirectories key={machine} machine={machine} onBack={() => setBrowsing(false)} onChoose={onChoose} />
      ) : manual !== null ? (
        <ScrollView contentContainerStyle={styles.body} keyboardShouldPersistTaps="handled">
          <Text style={[styles.hint, { color: c.muted }]}>填写目标机器上已有的完整目录路径。</Text>
          <TextInput autoFocus value={manual} onChangeText={setManual} autoCapitalize="none" autoCorrect={false}
            accessibilityLabel="工作目录路径" placeholder="/Users/you/code/project" placeholderTextColor={c.muted}
            style={[styles.field, { color: c.text, backgroundColor: c.hover }]} />
          {path && !valid ? <Text style={[styles.hint, { color: c.warning }]}>
            {home ? '请把 ~ 替换为完整的用户目录。' : '请输入绝对路径，例如 /home/me/project。'}
          </Text> : null}
          <MenuRow label="使用此目录" disabled={!valid} onPress={() => valid && onChoose(path)} />
          <MenuRow label="返回目录列表" onPress={() => setManual(null)} />
        </ScrollView>
      ) : (
        <View style={[styles.body, { flexShrink: 1 }]}>
          <View style={[styles.field, { backgroundColor: c.hover }]}>
            <Search size={17} color={c.muted} />
            <TextInput value={query} onChangeText={search} autoCapitalize="none" autoCorrect={false}
              placeholder="搜索工作空间、目录或粘贴路径" accessibilityLabel="搜索工作空间或目录"
              placeholderTextColor={c.muted} style={{ flex: 1, minHeight: 44, fontSize: 15, color: c.text }} />
            {query ? <Pressable onPress={() => search('')} accessibilityRole="button" accessibilityLabel="清空搜索"
              style={styles.clear}><X size={17} color={c.muted} /></Pressable> : null}
          </View>
          <MenuRow label="浏览远端目录" icon={<Monitor size={19} color={c.accent} />}
            onPress={() => { Keyboard.dismiss(); setBrowsing(true) }} />
          <View style={styles.scopes} accessibilityRole="tablist">
            {scopes.map(([id, label]) => (
              <Pressable key={id} accessibilityRole="tab" accessibilityState={{ selected: scope === id }}
                style={styles.scope} onPress={() => setScope(id)}>
                <Text style={[styles.scopeLabel, { color: scope === id ? c.accent : c.muted,
                  backgroundColor: scope === id ? c.tint : 'transparent' }]}>{label}</Text>
              </Pressable>
            ))}
          </View>
          <FlatList ref={list} key={scope} keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag"
            style={{ height: height * 0.43, flexShrink: 1 }} data={rows} keyExtractor={item => item.path}
            ListEmptyComponent={<Text style={[styles.hint, { color: c.muted, paddingVertical: 20 }]}>
              {query.trim() ? '没有匹配的目录' : '这台机器暂无可选目录'}，可手动输入路径。
            </Text>}
            renderItem={({ item }) => <DirectoryRow item={item} selected={current === item.path} onChoose={onChoose} />} />
          <View style={{ borderTopColor: c.border, borderTopWidth: StyleSheet.hairlineWidth }}>
            <MenuRow label={pasted ? '使用粘贴的路径' : current ? '编辑目录路径' : '手动输入路径'}
              detail={pasted ? directoryName(query.trim()) : undefined} icon={<PencilLine size={18} color={c.accent} />}
              onPress={() => pasted ? onChoose(query.trim()) : setManual(current)} />
          </View>
        </View>
      )}
    </Sheet>
  )
}

function DirectoryRow({ item, selected, onChoose }: {
  item: DirectoryChoice
  selected: boolean
  onChoose: PickerProps['onChoose']
}) {
  const { c } = useTheme()
  const Icon = item.worktree ? GitBranch : item.workspace ? FolderGit2 : Folder
  const group = item.workspace || (item.worktree && item.project)
  const title = [item.name, group !== item.name && group, item.worktree && 'Worktree'].filter(Boolean).join(' · ')
  return (
    <Pressable accessibilityRole="button" accessibilityState={{ selected }} onPress={() => onChoose(item.path)}
      style={({ pressed }) => [styles.directory, { backgroundColor: pressed ? c.pressed : selected ? c.tint : 'transparent' }]}>
      <Icon size={20} color={item.workspace || selected ? c.accent : c.muted} />
      <View style={{ flex: 1, gap: 4 }}>
        <View style={styles.title}>
          <Text style={{ flex: 1, fontSize: 15, fontWeight: '600', color: c.text }}>{title}</Text>
          {item.recent ? <Text style={{ fontSize: 12, color: c.muted }}>{relative(new Date(item.recent).toISOString())}</Text> : null}
          {selected ? <Check size={16} color={c.accent} /> : null}
        </View>
        <Text style={{ fontSize: 13, lineHeight: 18, color: c.muted }}>{item.path}</Text>
      </View>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  directory: { flexDirection: 'row', alignItems: 'center', gap: 12, padding: 11, borderRadius: 14 },
  title: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  body: { paddingHorizontal: 14, paddingTop: 6, gap: 5 },
  field: { flexDirection: 'row', alignItems: 'center', gap: 8, minHeight: 44, fontSize: 15, paddingHorizontal: 12, borderRadius: 14 },
  clear: { minHeight: 44, width: 44, marginRight: -12, alignItems: 'center', justifyContent: 'center' },
  scopes: { flexDirection: 'row', gap: 4 },
  scope: { minHeight: 44, justifyContent: 'center', flexShrink: 1 },
  scopeLabel: { paddingHorizontal: 14, paddingVertical: 8, borderRadius: 18, fontSize: 14, fontWeight: '600' },
  hint: { fontSize: 14, lineHeight: 21, padding: 8 },
})
