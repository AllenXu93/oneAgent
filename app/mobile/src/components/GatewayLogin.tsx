import { useEffect, useRef, useState, type ComponentRef } from 'react'
import {
  ActivityIndicator, AppState, KeyboardAvoidingView, Platform, Pressable,
  ScrollView, StyleSheet, Text, TextInput, View,
} from 'react-native'
import { router } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { ChevronDown, ChevronRight, Eye, EyeOff } from 'lucide-react-native'

import { LaunchMark } from './LaunchMark'
import { ApiError, errorMessage } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { normalizeGateway } from '@/lib/config'
import { verifyConnection } from '@/lib/connection'
import { useTheme } from '@/lib/theme'

export function GatewayLogin() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { changingConnection, deviceNotice, logoutError, signOut } = useAuth()
  const [showHelp, setShowHelp] = useState(false)

  return (
    <KeyboardAvoidingView
      style={{ flex: 1, backgroundColor: c.canvas }}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}
    >
      <ScrollView
        contentContainerStyle={[
          styles.loginContent,
          {
            paddingTop: insets.top + 24,
            paddingBottom: insets.bottom + 24,
            paddingLeft: insets.left + 24,
            paddingRight: insets.right + 24,
          },
        ]}
        keyboardShouldPersistTaps="handled"
        keyboardDismissMode="on-drag"
      >
        <View style={styles.loginForm}>
          <View style={styles.loginIntro}>
            <LaunchMark compact />
            <Text accessibilityRole="header" style={[styles.loginTitle, { color: c.text }]}>连接到 oneAgent</Text>
            <Text style={[styles.lead, { color: c.muted }]}>
              通过网关查看会话和发送消息。Agent 在你的机器上运行。
            </Text>
          </View>

          {deviceNotice ? (
            <Text accessibilityRole="alert" style={[styles.hintText, { color: c.warning }]}>{deviceNotice}</Text>
          ) : null}

          {logoutError ? (
            <View style={styles.field}>
              <Text accessibilityRole="alert" style={[styles.error, { color: c.danger }]}>{logoutError}</Text>
              <Pressable
                accessibilityRole="button"
                disabled={changingConnection}
                onPress={() => void signOut()}
                style={[styles.primary, { backgroundColor: c.accent }]}
              >
                <Text style={[styles.primaryText, { color: c.accentText }]}>重试退出登录</Text>
              </Pressable>
            </View>
          ) : <GatewayForm mode="login" onConnected={() => router.replace('/')} />}

          <View style={[styles.help, { borderColor: c.border }]}>
            <Pressable
              onPress={() => setShowHelp((shown) => !shown)}
              accessibilityRole="button"
              accessibilityState={{ expanded: showHelp }}
              style={({ pressed }) => [styles.helpButton, { opacity: pressed ? 0.65 : 1 }]}
            >
              <Text style={[styles.label, { color: c.text, flex: 1 }]}>连接帮助</Text>
              {showHelp ? <ChevronDown size={18} color={c.muted} /> : <ChevronRight size={18} color={c.muted} />}
            </Pressable>
            {showHelp ? <GatewayHelp /> : null}
          </View>
        </View>
      </ScrollView>
    </KeyboardAvoidingView>
  )
}

function GatewayHelp() {
  const { c } = useTheme()
  const hintStyle = [styles.hintText, { color: c.muted }]
  return (
    <View style={styles.helpContent}>
      <Text style={hintStyle}>在电脑上配置并运行 oneagent serve，填入手机可以访问的网关地址和端口。</Text>
      <Text style={hintStyle}>从网关配置 [gateway.tokens] 获取这台手机的 secret，或向管理员索取。发送消息需要 control 权限。</Text>
      {Platform.OS === 'ios' ? (
        <>
          <Text style={hintStyle}>
            网关使用自签证书时，先在「设置 → 通用 → VPN 与设备管理」安装网关 CA，再到「通用 → 关于本机 → 证书信任设置」启用完全信任。
          </Text>
          <Text style={hintStyle}>使用 iOS 模拟器时，可在 Mac 上导入网关 CA：</Text>
          <Text selectable style={hintStyle}>xcrun simctl keychain booted add-root-cert ~/.config/oneagent/gateway.pem</Text>
        </>
      ) : (
        <Text style={hintStyle}>
          {Platform.OS === 'android'
            ? '如果证书验证失败，请让网关管理员提供可供 Android 应用验证的 HTTPS 地址。'
            : '如果浏览器报告证书错误，请让网关管理员提供浏览器信任的 HTTPS 地址。'}
        </Text>
      )}
    </View>
  )
}

// Only the address can be prefilled. Switching destinations always starts
// with a blank credential, even when editing a previously typed address.
export function GatewayForm({ mode, onConnected }: {
  mode: 'login' | 'gateway' | 'token'
  onConnected: () => void
}) {
  const { c } = useTheme()
  const { gateway, signIn, changingConnection } = useAuth()
  const [gatewayDraft, setGatewayDraft] = useState(gateway)
  const destination = normalizeGateway(gatewayDraft)
  const [tokenDraft, setTokenDraft] = useState('')
  const [showToken, setShowToken] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const disabled = !destination || !tokenDraft.trim() || busy || changingConnection
  const tokenInput = useRef<ComponentRef<typeof TextInput>>(null)
  const active = useRef(false)
  const submitting = useRef(false)

  useEffect(() => {
    active.current = true
    const subscription = AppState.addEventListener('change', state => {
      if (state !== 'active') setShowToken(false)
    })
    return () => {
      active.current = false
      subscription.remove()
    }
  }, [])

  async function connect() {
    if (submitting.current || disabled) return
    submitting.current = true
    setBusy(true)
    setShowToken(false)
    setError('')
    try {
      const checked = await verifyConnection(gatewayDraft, tokenDraft)
      // Closing the editor while the probe is in flight cancels the switch.
      if (!active.current) return
      await signIn(checked.gateway, checked.token)
      onConnected()
    } catch (caught) {
      if (caught instanceof ApiError && (caught.status === 401 || caught.status === 403)) {
        setError('令牌无效或没有会话读取权限')
      } else {
        setError(errorMessage(caught))
      }
    } finally {
      submitting.current = false
      setBusy(false)
    }
  }

  return (
    <View style={{ gap: 16 }}>
      {mode === 'token' ? (
        <Text style={[styles.hintText, { color: c.muted }]}>当前网关 {gateway}</Text>
      ) : (
        <View style={styles.field}>
          <Text style={[styles.label, { color: c.text }]}>网关地址</Text>
          <TextInput
            accessibilityLabel="网关地址"
            value={gatewayDraft}
            onChangeText={value => {
              setGatewayDraft(value)
              setTokenDraft('')
              setShowToken(false)
            }}
            placeholder="https://gateway.example.invalid:8443"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            editable={!busy && !changingConnection}
            keyboardType="url"
            returnKeyType="next"
            submitBehavior="submit"
            onSubmitEditing={() => tokenInput.current?.focus()}
            style={[styles.input, { color: c.text, backgroundColor: c.input, borderColor: c.muted }]}
          />
        </View>
      )}
      <View style={styles.field}>
        <Text style={[styles.label, { color: c.text }]}>网关令牌</Text>
        <View style={[styles.inputRow, { backgroundColor: c.input, borderColor: c.muted }]}>
          <TextInput
            ref={tokenInput}
            accessibilityLabel="网关令牌"
            value={tokenDraft}
            onChangeText={setTokenDraft}
            placeholder="输入或粘贴令牌"
            placeholderTextColor={c.muted}
            secureTextEntry={!showToken}
            autoCapitalize="none"
            autoCorrect={false}
            autoComplete="off"
            editable={!busy && !changingConnection}
            returnKeyType="go"
            onSubmitEditing={() => void connect()}
            style={[styles.rowInput, { color: c.text }]}
          />
          <Pressable
            disabled={busy}
            onPress={() => setShowToken((shown) => !shown)}
            accessibilityRole="button"
            accessibilityLabel={showToken ? '隐藏网关令牌' : '显示网关令牌'}
            style={({ pressed }) => [styles.iconButton, { opacity: pressed ? 0.65 : 1 }]}
          >
            {showToken ? <EyeOff size={19} color={c.muted} /> : <Eye size={19} color={c.muted} />}
          </Pressable>
        </View>
        <Text style={[styles.hintText, { color: c.muted }]}>
          {mode !== 'token' && destination ? `令牌将发送至 ${destination}，请核对地址。`
            : mode === 'login' ? '请输入自己的 HTTPS 网关地址和设备令牌。'
            : mode === 'gateway' ? '请输入目标网关的令牌。验证通过后才会切换连接。'
              : '验证通过后才会替换当前令牌。'}
        </Text>
      </View>

      {error ? <Text accessibilityRole="alert" style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

      <Pressable
        onPress={() => void connect()}
        disabled={disabled}
        accessibilityRole="button"
        accessibilityState={{ busy, disabled }}
        style={({ pressed }) => [
          styles.primary,
          { backgroundColor: c.accent, opacity: disabled ? 0.55 : pressed ? 0.82 : 1 },
        ]}
      >
        {busy ? <ActivityIndicator size="small" color={c.accentText} /> : null}
        <Text style={[styles.primaryText, { color: c.accentText }]}>{busy ? '正在连接…' : mode === 'login' ? '连接网关' : '验证并保存'}</Text>
      </Pressable>
    </View>
  )
}

const styles = StyleSheet.create({
  iconButton: {
    width: 48,
    height: 48,
    alignItems: 'center',
    justifyContent: 'center',
  },
  loginContent: {
    flexGrow: 1,
    justifyContent: 'center',
  },
  loginForm: {
    width: '100%',
    maxWidth: 420,
    alignSelf: 'center',
    gap: 16,
  },
  loginIntro: {
    gap: 8,
    marginBottom: 8,
  },
  loginTitle: {
    textAlign: 'center',
    fontSize: 25,
    fontWeight: '700',
  },
  lead: {
    textAlign: 'center',
    fontSize: 15,
    lineHeight: 22,
  },
  field: {
    gap: 6,
  },
  label: {
    fontSize: 14,
    fontWeight: '600',
  },
  input: {
    minHeight: 50,
    borderWidth: 1,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 11,
    fontSize: 16,
  },
  inputRow: {
    flexDirection: 'row',
    alignItems: 'center',
    borderWidth: 1,
    borderRadius: 10,
  },
  rowInput: {
    flex: 1,
    minHeight: 48,
    paddingHorizontal: 12,
    paddingVertical: 11,
    fontSize: 16,
  },
  primary: {
    minHeight: 48,
    borderRadius: 10,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    paddingHorizontal: 16,
    paddingVertical: 12,
    gap: 8,
  },
  primaryText: {
    fontSize: 16,
    fontWeight: '600',
    flexShrink: 1,
    textAlign: 'center',
  },
  error: {
    fontSize: 14,
    lineHeight: 20,
    marginTop: 4,
  },
  help: {
    borderTopWidth: StyleSheet.hairlineWidth,
  },
  helpButton: {
    minHeight: 48,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
    paddingVertical: 10,
  },
  helpContent: {
    gap: 8,
    paddingBottom: 8,
  },
  hintText: {
    fontSize: 13,
    lineHeight: 19,
  },
})
