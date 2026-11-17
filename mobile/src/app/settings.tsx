import { useState, type ReactNode } from 'react'
import {
  ActivityIndicator,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import Constants from 'expo-constants'
import { router } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { ChevronRight, Eye, EyeOff, LogOut, X } from 'lucide-react-native'

import { Sheet } from '@/components/Sheet'
import { ApiError, api, errorMessage } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { normalizeGateway } from '@/lib/config'
import { useTheme } from '@/lib/theme'

type EditMode = 'gateway' | 'token' | null

export default function SettingsScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { signedIn, token, gateway, signIn, signOut, saveGateway } = useAuth()

  const [gatewayDraft, setGatewayDraft] = useState(gateway)
  const [tokenDraft, setTokenDraft] = useState('')
  const [showToken, setShowToken] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const [editing, setEditing] = useState<EditMode>(null)
  const [editGateway, setEditGateway] = useState(gateway)
  const [editToken, setEditToken] = useState('')
  const [editError, setEditError] = useState('')

  const version = Constants.expoConfig?.version ?? '0.1.0'

  async function connect() {
    const origin = normalizeGateway(gatewayDraft)
    const secret = tokenDraft.trim()
    if (!origin || !secret) {
      setError('请填写网关地址和令牌')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api.list(origin, secret, 1)
      await signIn(origin, secret)
      router.replace('/')
    } catch (caught) {
      setError(errorMessage(caught))
    } finally {
      setBusy(false)
    }
  }

  function openEdit(mode: EditMode) {
    setEditing(mode)
    setEditGateway(gateway)
    setEditToken('')
    setEditError('')
  }

  async function saveEdit() {
    setEditError('')
    try {
      if (editing === 'gateway') {
        await saveGateway(editGateway)
        setEditing(null)
        return
      }
      if (editing === 'token') {
        const secret = editToken.trim()
        if (!secret) {
          setEditError('请填写新令牌')
          return
        }
        await api.list(gateway, secret, 1)
        await signIn(gateway, secret)
        setEditing(null)
      }
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) {
        setEditError('令牌无效或没有访问权限')
      } else {
        setEditError(errorMessage(caught))
      }
    }
  }

  async function leave() {
    await signOut()
    setTokenDraft('')
    setError('')
  }

  return (
    <View style={{ flex: 1, backgroundColor: c.sidebar }}>
      <View
        style={{
          paddingTop: insets.top,
          backgroundColor: c.sidebar,
          flexDirection: 'row',
          alignItems: 'center',
          paddingHorizontal: 8,
          paddingBottom: 8,
        }}
      >
        {signedIn && router.canGoBack() ? (
          <Pressable
            onPress={() => router.back()}
            hitSlop={8}
            style={styles.iconButton}
            accessibilityRole="button"
            accessibilityLabel="关闭"
          >
            <X size={21} color={c.text} strokeWidth={1.8} />
          </Pressable>
        ) : (
          <View style={styles.iconButton} />
        )}
        <Text style={[styles.headerTitle, { color: c.text }]}>设置</Text>
        <View style={styles.iconButton} />
      </View>

      {signedIn ? (
        <SignedIn
          gateway={gateway}
          token={token}
          version={version}
          onEdit={openEdit}
          onLeave={() => void leave()}
        />
      ) : (
        <ScrollView
          contentContainerStyle={styles.loginContent}
          keyboardShouldPersistTaps="handled"
        >
          <View style={[styles.mark, { backgroundColor: c.accent }]}>
            <Text style={[styles.markText, { color: c.accentText }]}>1A</Text>
          </View>
          <Text style={[styles.loginTitle, { color: c.text }]}>oneAgent</Text>
          <Text style={[styles.lead, { color: c.muted }]}>
            手机只读取会话和发送消息，agent 仍然跑在你的机器上。
          </Text>

          <Text style={[styles.label, { color: c.muted }]}>网关</Text>
          <TextInput
            value={gatewayDraft}
            onChangeText={setGatewayDraft}
            placeholder="https://host:8443"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            keyboardType="url"
            style={[
              styles.input,
              { color: c.text, backgroundColor: c.canvas, borderColor: c.border },
            ]}
          />

          <Text style={[styles.label, { color: c.muted }]}>网关令牌</Text>
          <View
            style={[
              styles.inputRow,
              { backgroundColor: c.canvas, borderColor: c.border },
            ]}
          >
            <TextInput
              value={tokenDraft}
              onChangeText={setTokenDraft}
              placeholder="[gateway.tokens] 里的 secret"
              placeholderTextColor={c.muted}
              secureTextEntry={!showToken}
              autoCapitalize="none"
              autoCorrect={false}
              style={[styles.rowInput, { color: c.text }]}
            />
            <Pressable onPress={() => setShowToken((shown) => !shown)} hitSlop={8}>
              {showToken ? (
                <EyeOff size={17} color={c.muted} strokeWidth={1.7} />
              ) : (
                <Eye size={17} color={c.muted} strokeWidth={1.7} />
              )}
            </Pressable>
          </View>

          {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

          <Pressable
            onPress={() => void connect()}
            disabled={busy}
            style={({ pressed }) => [
              styles.primary,
              { backgroundColor: c.accent, opacity: pressed || busy ? 0.82 : 1 },
            ]}
          >
            {busy ? (
              <ActivityIndicator size="small" color={c.accentText} />
            ) : (
              <Text style={[styles.primaryText, { color: c.accentText }]}>连接</Text>
            )}
          </Pressable>

          <View style={[styles.hint, { backgroundColor: c.canvas, borderColor: c.border }]}>
            <Text style={[styles.hintText, { color: c.muted }]}>
              自签证书需要先信任：iPhone 在「设置 → 通用 → VPN 与设备管理」安装网关 CA 并完全信任；模拟器可执行
              xcrun simctl keychain booted add-root-cert ~/.config/oneagent/gateway.pem。
            </Text>
          </View>
        </ScrollView>
      )}

      <Sheet
        visible={editing !== null}
        onClose={() => setEditing(null)}
        title={editing === 'gateway' ? '更换网关' : '更换令牌'}
      >
        <View style={{ paddingHorizontal: 16, gap: 12 }}>
          {editing === 'gateway' ? (
            <TextInput
              value={editGateway}
              onChangeText={setEditGateway}
              placeholder="https://host:8443"
              placeholderTextColor={c.muted}
              autoCapitalize="none"
              autoCorrect={false}
              keyboardType="url"
              style={[
                styles.input,
                { color: c.text, backgroundColor: c.sidebar, borderColor: c.border },
              ]}
            />
          ) : (
            <TextInput
              value={editToken}
              onChangeText={setEditToken}
              placeholder="新令牌"
              placeholderTextColor={c.muted}
              autoCapitalize="none"
              autoCorrect={false}
              secureTextEntry
              style={[
                styles.input,
                { color: c.text, backgroundColor: c.sidebar, borderColor: c.border },
              ]}
            />
          )}
          {editError ? <Text style={[styles.error, { color: c.danger }]}>{editError}</Text> : null}
          <Pressable
            onPress={() => void saveEdit()}
            style={({ pressed }) => [
              styles.primary,
              { backgroundColor: c.accent, opacity: pressed ? 0.82 : 1 },
            ]}
          >
            <Text style={[styles.primaryText, { color: c.accentText }]}>保存</Text>
          </Pressable>
          <Text style={[styles.hintText, { color: c.muted }]}>
            {editing === 'token' ? '保存前会用新令牌读取一次会话，确认权限正确。' : ''}
          </Text>
        </View>
      </Sheet>
    </View>
  )
}

function SignedIn({
  gateway,
  token,
  version,
  onEdit,
  onLeave,
}: {
  gateway: string
  token: string
  version: string
  onEdit: (mode: EditMode) => void
  onLeave: () => void
}) {
  const { c } = useTheme()
  return (
    <ScrollView contentContainerStyle={{ padding: 16, gap: 18, paddingBottom: 40 }}>
      <View
        style={[
          styles.card,
          { backgroundColor: c.canvas, borderColor: c.border, padding: 14 },
        ]}
      >
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
          <View
            style={{
              width: 8,
              height: 8,
              borderRadius: 4,
              backgroundColor: c.success,
            }}
          />
          <Text style={{ color: c.text, fontSize: 15, fontWeight: '600' }}>已连接</Text>
        </View>
        <Text style={{ color: c.muted, fontSize: 12, marginTop: 6 }} numberOfLines={1}>
          {gateway}
        </Text>
      </View>

      <Section title="连接">
        <Row label="网关地址" value={gateway} onPress={() => onEdit('gateway')} />
        <Row label="令牌" value={`•••••••• ${token.slice(-4)}`} onPress={() => onEdit('token')} />
      </Section>

      <Section title="关于">
        <Row label="版本" value={version} />
        <Row label="主题" value="跟随系统" />
        <Row label="通知" value="未开启" />
      </Section>

      <Pressable
        onPress={onLeave}
        style={({ pressed }) => [
          styles.card,
          {
            backgroundColor: c.canvas,
            borderColor: c.border,
            flexDirection: 'row',
            alignItems: 'center',
            justifyContent: 'center',
            gap: 8,
            paddingVertical: 13,
            opacity: pressed ? 0.7 : 1,
          },
        ]}
      >
        <LogOut size={16} color={c.danger} strokeWidth={1.8} />
        <Text style={{ color: c.danger, fontSize: 14 }}>退出登录</Text>
      </Pressable>

      <Text style={[styles.hintText, { color: c.muted, textAlign: 'center' }]}>
        令牌保存在系统钥匙串，不写入普通存储。
      </Text>
    </ScrollView>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  const { c } = useTheme()
  return (
    <View style={{ gap: 6 }}>
      <Text style={[styles.sectionTitle, { color: c.muted }]}>{title}</Text>
      <View style={[styles.card, { backgroundColor: c.canvas, borderColor: c.border }]}>
        {children}
      </View>
    </View>
  )
}

function Row({ label, value, onPress }: { label: string; value: string; onPress?: () => void }) {
  const { c } = useTheme()
  const body = (
    <View
      style={[
        styles.row,
        { borderBottomColor: c.border },
      ]}
    >
      <Text style={{ color: c.text, fontSize: 14 }}>{label}</Text>
      <Text
        style={{ color: c.muted, fontSize: 12, flexShrink: 1, textAlign: 'right' }}
        numberOfLines={1}
      >
        {value}
      </Text>
      {onPress ? <ChevronRight size={15} color={c.muted} strokeWidth={1.7} /> : null}
    </View>
  )
  if (!onPress) return body
  return (
    <Pressable onPress={onPress} style={({ pressed }) => ({ opacity: pressed ? 0.65 : 1 })}>
      {body}
    </Pressable>
  )
}

const styles = StyleSheet.create({
  headerTitle: {
    flex: 1,
    textAlign: 'center',
    fontSize: 16,
    fontWeight: '600',
  },
  iconButton: {
    width: 36,
    height: 36,
    alignItems: 'center',
    justifyContent: 'center',
  },
  loginContent: {
    flexGrow: 1,
    justifyContent: 'center',
    paddingHorizontal: 24,
    paddingVertical: 24,
    gap: 8,
  },
  mark: {
    width: 56,
    height: 56,
    borderRadius: 14,
    alignItems: 'center',
    justifyContent: 'center',
    alignSelf: 'center',
  },
  markText: {
    fontSize: 21,
    fontWeight: '700',
    letterSpacing: -0.5,
  },
  loginTitle: {
    fontSize: 24,
    fontWeight: '700',
    textAlign: 'center',
    marginTop: 6,
  },
  lead: {
    fontSize: 13,
    lineHeight: 20,
    textAlign: 'center',
    marginBottom: 14,
    paddingHorizontal: 8,
  },
  label: {
    fontSize: 12,
    marginTop: 6,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 11,
    fontSize: 14,
  },
  inputRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
  },
  rowInput: {
    flex: 1,
    paddingVertical: 11,
    fontSize: 14,
  },
  primary: {
    minHeight: 44,
    borderRadius: 10,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 8,
  },
  primaryText: {
    fontSize: 15,
    fontWeight: '600',
  },
  error: {
    fontSize: 12,
    lineHeight: 17,
    marginTop: 4,
  },
  hint: {
    marginTop: 12,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    padding: 12,
  },
  hintText: {
    fontSize: 11,
    lineHeight: 17,
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    overflow: 'hidden',
  },
  sectionTitle: {
    fontSize: 12,
    paddingLeft: 4,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 46,
    paddingHorizontal: 12,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
})
