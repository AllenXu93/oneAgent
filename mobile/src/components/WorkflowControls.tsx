import { useCallback, useRef, useState, type ReactNode } from 'react'
import { Pressable, StyleSheet, Text, TextInput, View } from 'react-native'

import { errorMessage } from '@/lib/api'
import { useTheme } from '@/lib/theme'

export function useWorkflowJob() {
  const pending = useRef(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const run = useCallback(async (job: () => Promise<void>) => {
    if (pending.current) return
    pending.current = true
    setBusy(true)
    setError('')
    try {
      await job()
    } catch (caught) {
      setError(errorMessage(caught))
    } finally {
      pending.current = false
      setBusy(false)
    }
  }, [])
  return { busy, error, run }
}

export function WorkflowButton({ label, onPress, disabled, selected, danger }: {
  label: string
  onPress: () => void
  disabled?: boolean
  selected?: boolean
  danger?: boolean
}) {
  const { c } = useTheme()
  return <Pressable accessibilityRole="button" accessibilityState={{ disabled, selected }}
    disabled={disabled} onPress={onPress} style={({ pressed }) => [styles.button, {
      borderColor: c.border, opacity: disabled ? .5 : 1,
      backgroundColor: selected ? c.accent : pressed ? c.hover : c.surface,
    }]}><Text style={{ fontWeight: '600', color: danger ? c.danger : selected ? c.accentText : c.text }}>{label}</Text></Pressable>
}

export function WorkflowInput({ label, value, onChangeText, placeholder, multiline, editable = true }: {
  label: string
  value: string
  onChangeText: (value: string) => void
  placeholder?: string
  multiline?: boolean
  editable?: boolean
}) {
  const { c } = useTheme()
  return <View style={{ gap: 6 }}>
    <Text style={{ color: c.muted }}>{label}</Text>
    <TextInput accessibilityLabel={label} value={value} onChangeText={onChangeText}
      multiline={multiline} placeholder={placeholder} placeholderTextColor={c.muted} editable={editable}
      style={[styles.input, multiline && styles.multiline, { color: c.text, backgroundColor: c.surface, borderColor: c.border }]} />
  </View>
}

export function WorkflowCard({ children }: { children: ReactNode }) {
  const { c } = useTheme()
  return <View style={[styles.card, { backgroundColor: c.surface, borderColor: c.border }]}>{children}</View>
}

export const workflowLayout = StyleSheet.create({
  body: { padding: 16, gap: 12, paddingBottom: 40 },
  actions: { flexDirection: 'row', flexWrap: 'wrap', gap: 8 },
})

const styles = StyleSheet.create({
  button: { minHeight: 42, borderWidth: StyleSheet.hairlineWidth, borderRadius: 9, paddingHorizontal: 12, justifyContent: 'center' },
  input: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 9, padding: 10, minHeight: 42 },
  multiline: { minHeight: 85, textAlignVertical: 'top' },
  card: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 12, gap: 8, padding: 12 },
})
