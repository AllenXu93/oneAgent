import { useEffect, useMemo, useState } from 'react'
import {
  ActivityIndicator,
  Alert,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import { router } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { X } from 'lucide-react-native'

import { ApiError, api, errorMessage, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { shortPath } from '@/lib/format'
import { radius, useTheme } from '@/lib/theme'

export default function NewSessionScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut } = useAuth()

  const [sessions, setSessions] = useState<Session[]>([])
  const [machine, setMachine] = useState('')
  const [engine, setEngine] = useState('claude')
  const [cwd, setCwd] = useState('')
  const [prompt, setPrompt] = useState('')
  const [model, setModel] = useState('')
  const [effort, setEffort] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    let active = true
    void (async () => {
      try {
        const data = await api.list(gateway, token)
        if (!active) return
        setSessions(data.sessions)
        const first = data.sessions[0]
        if (first) {
          setMachine((current) => current || first.machine)
          setEngine((current) => current || first.engine)
        }
      } catch (caught) {
        if (!active) return
        setError(errorMessage(caught))
        if (caught instanceof ApiError && caught.status === 401) void signOut()
      }
    })()
    return () => {
      active = false
    }
  }, [gateway, token, signOut])

  const machines = useMemo(
    () => Array.from(new Set(sessions.map((session) => session.machine))).sort(),
    [sessions],
  )

  const engines = useMemo(() => {
    const pool = machine ? sessions.filter((session) => session.machine === machine) : sessions
    return Array.from(new Set(pool.map((session) => session.engine))).sort()
  }, [sessions, machine])

  const dirs = useMemo(() => {
    const pool = sessions.filter(
      (session) =>
        (!machine || session.machine === machine) &&
        (!engine || session.engine === engine) &&
        session.cwd,
    )
    const seen = new Set<string>()
    const result: string[] = []
    for (const session of pool) {
      if (seen.has(session.cwd)) continue
      seen.add(session.cwd)
      result.push(session.cwd)
      if (result.length >= 8) break
    }
    return result
  }, [sessions, machine, engine])

  function pickMachine(name: string) {
    setMachine(name)
    const next = sessions.find((session) => session.machine === name)?.engine
    if (next) setEngine(next)
  }

  async function create() {
    const m = machine.trim()
    const e = engine.trim()
    const dir = cwd.trim()
    const text = prompt.trim()
    if (!m || !e || !dir || !text) {
      setError('机器、引擎、工作目录和消息都要填写')
      return
    }
    setBusy(true)
    setError('')
    try {
      const { result } = await api.create(gateway, token, {
        machine: m,
        engine: e,
        cwd: dir,
        prompt: text,
        model: model.trim() || undefined,
        effort: effort.trim() || undefined,
      })
      if (result.engine && result.native_id) {
        router.replace({
          pathname: '/session',
          params: {
            machine: m,
            engine: result.engine,
            native_id: result.native_id,
            title: result.title ?? text.slice(0, 60),
          },
        })
        return
      }
      Alert.alert('已发送', '会话已在目标机器上启动，稍后会出现在列表里。', [
        { text: '好', onPress: () => router.back() },
      ])
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setError(errorMessage(caught))
    } finally {
      setBusy(false)
    }
  }

  return (
    <View style={{ flex: 1, backgroundColor: c.canvas }}>
      <View style={[styles.header, { paddingTop: insets.top }]}>
        <Pressable
          onPress={() => router.back()}
          hitSlop={8}
          style={styles.iconButton}
          accessibilityRole="button"
          accessibilityLabel="关闭"
        >
          <X size={21} color={c.text} strokeWidth={1.8} />
        </Pressable>
        <Text style={[styles.title, { color: c.text }]}>新建会话</Text>
        <View style={styles.iconButton} />
      </View>

      <KeyboardAvoidingView
        style={{ flex: 1 }}
        behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      >
        <ScrollView
          contentContainerStyle={{ padding: 16, paddingBottom: insets.bottom + 28, gap: 6 }}
          keyboardShouldPersistTaps="handled"
          keyboardDismissMode="interactive"
        >
          <Label text="机器" />
          <Input value={machine} onChangeText={setMachine} placeholder="macbook" c={c} />
          <Chips values={machines} active={machine} onPick={pickMachine} />

          <Label text="引擎" />
          <Input value={engine} onChangeText={setEngine} placeholder="claude" c={c} />
          <Chips values={engines} active={engine} onPick={setEngine} />

          <Label text="工作目录" />
          <Input
            value={cwd}
            onChangeText={setCwd}
            placeholder="/Users/you/code/project"
            c={c}
            autoCapitalize="none"
          />
          <Chips
            values={dirs}
            active={cwd}
            onPick={setCwd}
            format={(dir) => shortPath(dir)}
          />

          <Label text="消息" />
          <TextInput
            value={prompt}
            onChangeText={setPrompt}
            placeholder="让 agent 做什么…"
            placeholderTextColor={c.muted}
            multiline
            autoFocus
            textAlignVertical="top"
            style={[
              styles.prompt,
              { color: c.text, backgroundColor: c.sidebar, borderColor: c.border },
            ]}
          />

          <View style={{ flexDirection: 'row', gap: 10 }}>
            <View style={{ flex: 1 }}>
              <Label text="模型（可选）" />
              <Input value={model} onChangeText={setModel} placeholder="默认" c={c} autoCapitalize="none" />
            </View>
            <View style={{ flex: 1 }}>
              <Label text="Effort（可选）" />
              <Input value={effort} onChangeText={setEffort} placeholder="默认" c={c} autoCapitalize="none" />
            </View>
          </View>

          {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

          <Pressable
            onPress={() => void create()}
            disabled={busy || !prompt.trim()}
            style={({ pressed }) => [
              styles.primary,
              {
                backgroundColor: c.accent,
                opacity: pressed || busy || !prompt.trim() ? 0.6 : 1,
              },
            ]}
          >
            {busy ? (
              <ActivityIndicator size="small" color={c.accentText} />
            ) : (
              <Text style={[styles.primaryText, { color: c.accentText }]}>创建并发送</Text>
            )}
          </Pressable>

          <Text style={[styles.hint, { color: c.muted }]}>
            会话由目标机器上的 oneAgent daemon 启动，该机器需要开启 [remote] accept_commands。
          </Text>
        </ScrollView>
      </KeyboardAvoidingView>
    </View>
  )
}

function Label({ text }: { text: string }) {
  const { c } = useTheme()
  return <Text style={[styles.label, { color: c.muted }]}>{text}</Text>
}

function Input({
  value,
  onChangeText,
  placeholder,
  c,
  autoCapitalize,
}: {
  value: string
  onChangeText: (text: string) => void
  placeholder: string
  c: ReturnType<typeof useTheme>['c']
  autoCapitalize?: 'none' | 'sentences' | 'words' | 'characters'
}) {
  return (
    <TextInput
      value={value}
      onChangeText={onChangeText}
      placeholder={placeholder}
      placeholderTextColor={c.muted}
      autoCapitalize={autoCapitalize ?? 'none'}
      autoCorrect={false}
      style={[styles.input, { color: c.text, backgroundColor: c.sidebar, borderColor: c.border }]}
    />
  )
}

function Chips({
  values,
  active,
  onPick,
  format,
}: {
  values: string[]
  active: string
  onPick: (value: string) => void
  format?: (value: string) => string
}) {
  const { c } = useTheme()
  if (!values.length) return null
  return (
    <ScrollView
      horizontal
      showsHorizontalScrollIndicator={false}
      contentContainerStyle={{ gap: 8, paddingVertical: 4 }}
      keyboardShouldPersistTaps="handled"
    >
      {values.map((value) => {
        const on = value === active
        return (
          <Pressable
            key={value}
            onPress={() => onPick(value)}
            style={{
              paddingHorizontal: 10,
              paddingVertical: 5,
              borderRadius: 13,
              borderWidth: 1,
              borderColor: on ? c.accent : c.border,
              backgroundColor: on ? c.accent : 'transparent',
              maxWidth: 230,
            }}
          >
            <Text
              numberOfLines={1}
              style={{ fontSize: 11, color: on ? c.accentText : c.muted }}
            >
              {format ? format(value) : value}
            </Text>
          </Pressable>
        )
      })}
    </ScrollView>
  )
}

const styles = StyleSheet.create({
  header: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingHorizontal: 8,
    paddingBottom: 8,
  },
  iconButton: {
    width: 36,
    height: 36,
    alignItems: 'center',
    justifyContent: 'center',
  },
  title: {
    flex: 1,
    textAlign: 'center',
    fontSize: 16,
    fontWeight: '600',
  },
  label: {
    fontSize: 12,
    marginTop: 10,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: 14,
  },
  prompt: {
    minHeight: 104,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: 14,
    lineHeight: 20,
  },
  error: {
    fontSize: 12,
    lineHeight: 17,
    marginTop: 10,
  },
  primary: {
    minHeight: 46,
    borderRadius: radius,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 14,
  },
  primaryText: {
    fontSize: 15,
    fontWeight: '600',
  },
  hint: {
    fontSize: 11,
    lineHeight: 17,
    marginTop: 10,
    textAlign: 'center',
  },
})
