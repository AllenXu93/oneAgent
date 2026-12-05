import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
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
import { ChevronLeft } from 'lucide-react-native'

import { AddImages, DraftImages } from '@/components/DraftImages'
import { ApiError, api, errorMessage, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { notificationScope } from '@/lib/completionDevice'
import { shortPath } from '@/lib/format'
import { imageSend, uploadImages, type DraftImage, type ImageSend } from '@/lib/imageDrafts'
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
  const [images, setImages] = useState<DraftImage[]>([])
  const attempt = useRef<ImageSend | null>(null)
  const creating = useRef(false)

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

  function back() {
    if (router.canGoBack()) router.back()
    else router.replace('/')
  }

  async function create() {
    if (creating.current) return
    const m = machine.trim()
    const e = engine.trim()
    const dir = cwd.trim()
    const text = prompt.trim()
    if (!m || !e || !dir || (!text && !images.length)) {
      setError('请填写机器、引擎和工作目录，并输入消息或添加图片')
      return
    }
    creating.current = true
    setBusy(true)
    setError('')
    try {
      const settings = { model: model.trim() || undefined, effort: effort.trim() || undefined }
      const send = imageSend(attempt.current, [notificationScope(gateway, token), m, e, dir, text, settings], images)
      attempt.current = send
      const ids = await uploadImages(gateway, token, m, images, send)
      const { result } = await api.create(gateway, token, {
        machine: m,
        engine: e,
        cwd: dir,
        prompt: text,
        ...settings,
        request_id: send.id,
        ...(ids.length ? { attachment_ids: ids } : {}),
      })
      attempt.current = null
      if (result.engine && result.native_id) {
        router.replace({
          pathname: '/session',
          params: {
            machine: m,
            engine: result.engine,
            native_id: result.native_id,
            title: result.title ?? (text.slice(0, 60) || '图片会话'),
          },
        })
        return
      }
      Alert.alert('已发送', '会话已在目标机器上启动，稍后会出现在列表里。', [
        { text: '好', onPress: back },
      ])
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setError(errorMessage(caught))
    } finally {
      creating.current = false
      setBusy(false)
    }
  }

  const canSend = !busy && (!!prompt.trim() || images.length > 0)

  return (
    <View style={{ flex: 1, backgroundColor: c.canvas }}>
      <View
        style={[
          styles.header,
          { paddingTop: insets.top, borderBottomColor: c.border, backgroundColor: c.canvas },
        ]}
      >
        <Pressable
          onPress={back}
          hitSlop={8}
          accessibilityRole="button"
          accessibilityLabel="返回"
          style={({ pressed }) => [
            styles.iconButton,
            { backgroundColor: pressed ? c.hover : 'transparent' },
          ]}
        >
          <ChevronLeft size={23} color={c.text} strokeWidth={1.8} />
        </Pressable>
        <Text style={[styles.title, { color: c.text }]}>新建会话</Text>
        <View style={styles.iconButton} />
      </View>

      <KeyboardAvoidingView
        style={{ flex: 1 }}
        behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      >
        <ScrollView
          contentContainerStyle={{ padding: 16, paddingBottom: 20, gap: 18 }}
          keyboardShouldPersistTaps="handled"
          keyboardDismissMode="interactive"
        >
          <Section title="运行位置">
            <Field label="机器">
              <Input value={machine} onChangeText={setMachine} placeholder="macbook" c={c} />
              <Chips values={machines} active={machine} onPick={pickMachine} />
            </Field>

            <Field label="引擎">
              <Input value={engine} onChangeText={setEngine} placeholder="claude" c={c} />
              <Chips values={engines} active={engine} onPick={setEngine} />
            </Field>

            <Field label="工作目录">
              <Input
                value={cwd}
                onChangeText={setCwd}
                placeholder="/Users/you/code/project"
                c={c}
                autoCapitalize="none"
              />
              <Chips values={dirs} active={cwd} onPick={setCwd} format={(dir) => shortPath(dir)} />
            </Field>
          </Section>

          <Section title="消息">
            <TextInput
              value={prompt}
              onChangeText={setPrompt}
              placeholder="让 agent 做什么…"
              placeholderTextColor={c.muted}
              multiline
              textAlignVertical="top"
              style={[
                styles.prompt,
                { color: c.text, backgroundColor: c.input, borderColor: c.border },
              ]}
            />
            <View style={styles.images}>
              <AddImages
                images={images}
                disabled={busy}
                onChange={(added) => {
                  setError('')
                  setImages((previous) => [...previous, ...added])
                }}
                onError={setError}
              />
              <DraftImages
                images={images}
                onRemove={
                  busy
                    ? undefined
                    : (index) => setImages((current) => current.filter((_, i) => i !== index))
                }
              />
            </View>
          </Section>

          <Section title="可选设置">
            <View style={styles.row}>
              <View style={{ flex: 1 }}>
                <Field label="模型">
                  <Input value={model} onChangeText={setModel} placeholder="默认" c={c} autoCapitalize="none" />
                </Field>
              </View>
              <View style={{ flex: 1 }}>
                <Field label="Effort">
                  <Input value={effort} onChangeText={setEffort} placeholder="默认" c={c} autoCapitalize="none" />
                </Field>
              </View>
            </View>
          </Section>

          <Text style={[styles.hint, { color: c.muted }]}>
            会话由目标机器上的 oneAgent daemon 启动，该机器需要开启 [remote] accept_commands。
          </Text>
        </ScrollView>

        <View
          style={[
            styles.footer,
            {
              paddingBottom: insets.bottom + 12,
              backgroundColor: c.canvas,
              borderTopColor: c.border,
            },
          ]}
        >
          {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}
          <Pressable
            onPress={() => void create()}
            disabled={!canSend}
            style={({ pressed }) => [
              styles.primary,
              { backgroundColor: c.accent, opacity: pressed || !canSend ? 0.6 : 1 },
            ]}
          >
            {busy ? (
              <ActivityIndicator size="small" color={c.accentText} />
            ) : (
              <Text style={[styles.primaryText, { color: c.accentText }]}>创建并发送</Text>
            )}
          </Pressable>
        </View>
      </KeyboardAvoidingView>
    </View>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  const { c } = useTheme()
  return (
    <View style={styles.section}>
      <Text style={[styles.sectionTitle, { color: c.muted }]}>{title}</Text>
      <View style={[styles.card, { backgroundColor: c.sidebar, borderColor: c.border }]}>
        {children}
      </View>
    </View>
  )
}

function Field({ label, children }: { label: string; children: ReactNode }) {
  const { c } = useTheme()
  return (
    <View style={styles.field}>
      <Text style={[styles.label, { color: c.muted }]}>{label}</Text>
      {children}
    </View>
  )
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
      style={[styles.input, { color: c.text, backgroundColor: c.input, borderColor: c.border }]}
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
      contentContainerStyle={{ gap: 8 }}
      keyboardShouldPersistTaps="handled"
    >
      {values.map((value) => {
        const on = value === active
        return (
          <Pressable
            key={value}
            onPress={() => onPick(value)}
            style={{
              paddingHorizontal: 12,
              paddingVertical: 6,
              borderRadius: 999,
              borderWidth: StyleSheet.hairlineWidth,
              borderColor: on ? c.accent : c.border,
              backgroundColor: on ? c.accent : 'transparent',
              maxWidth: 230,
            }}
          >
            <Text
              numberOfLines={1}
              style={{ fontSize: 12, color: on ? c.accentText : c.muted }}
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
    borderBottomWidth: StyleSheet.hairlineWidth,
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
  section: {
    gap: 8,
  },
  sectionTitle: {
    fontSize: 12,
    fontWeight: '600',
    letterSpacing: 0.3,
    paddingHorizontal: 2,
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    padding: 14,
    gap: 14,
  },
  field: {
    gap: 6,
  },
  label: {
    fontSize: 12,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: 15,
  },
  prompt: {
    minHeight: 120,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    paddingHorizontal: 12,
    paddingVertical: 10,
    fontSize: 15,
    lineHeight: 21,
  },
  images: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  row: {
    flexDirection: 'row',
    gap: 10,
  },
  hint: {
    fontSize: 11,
    lineHeight: 17,
    textAlign: 'center',
    paddingHorizontal: 8,
  },
  footer: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 16,
    paddingTop: 10,
    gap: 8,
  },
  error: {
    fontSize: 12,
    lineHeight: 17,
  },
  primary: {
    minHeight: 48,
    borderRadius: radius,
    alignItems: 'center',
    justifyContent: 'center',
  },
  primaryText: {
    fontSize: 15,
    fontWeight: '600',
  },
})
