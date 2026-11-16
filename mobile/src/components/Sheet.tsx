import type { ReactNode } from 'react'
import { Modal, Pressable, StyleSheet, Text, View } from 'react-native'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Check, ChevronRight } from 'lucide-react-native'

import { radius, useTheme } from '@/lib/theme'

interface SheetProps {
  visible: boolean
  onClose: () => void
  title?: string
  children: ReactNode
}

// Sheet is the phone's one secondary surface: menus, pickers and the new-chat
// form all rise from the bottom the same way, so a dismissal is never a guess.
export function Sheet({ visible, onClose, title, children }: SheetProps) {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  return (
    <Modal visible={visible} transparent animationType="fade" onRequestClose={onClose}>
      <Pressable style={[styles.backdrop, { backgroundColor: c.overlay }]} onPress={onClose}>
        <Pressable
          style={[
            styles.sheet,
            {
              backgroundColor: c.canvas,
              paddingBottom: insets.bottom + 12,
            },
          ]}
          onPress={() => {}}
        >
          <View style={[styles.grabber, { backgroundColor: c.border }]} />
          {title ? <Text style={[styles.title, { color: c.text }]}>{title}</Text> : null}
          {children}
        </Pressable>
      </Pressable>
    </Modal>
  )
}

interface MenuRowProps {
  label: string
  detail?: string
  icon?: ReactNode
  danger?: boolean
  selected?: boolean
  onPress: () => void
}

export function MenuRow({ label, detail, icon, danger, selected, onPress }: MenuRowProps) {
  const { c } = useTheme()
  return (
    <Pressable
      onPress={onPress}
      style={({ pressed }) => [
        styles.row,
        { backgroundColor: pressed ? c.hover : 'transparent' },
      ]}
    >
      {icon ? <View style={styles.rowIcon}>{icon}</View> : null}
      <View style={styles.rowText}>
        <Text style={[styles.rowLabel, { color: danger ? c.danger : c.text }]}>{label}</Text>
        {detail ? <Text style={[styles.rowDetail, { color: c.muted }]}>{detail}</Text> : null}
      </View>
      {selected ? (
        <Check size={17} color={c.accent} strokeWidth={2.2} />
      ) : (
        <ChevronRight size={16} color={c.muted} strokeWidth={1.6} />
      )}
    </Pressable>
  )
}

export function SheetSection({ children }: { children: ReactNode }) {
  return <View style={styles.section}>{children}</View>
}

const styles = StyleSheet.create({
  backdrop: {
    flex: 1,
    justifyContent: 'flex-end',
  },
  sheet: {
    borderTopLeftRadius: 16,
    borderTopRightRadius: 16,
    maxHeight: '86%',
    paddingTop: 8,
  },
  grabber: {
    width: 36,
    height: 4,
    borderRadius: 2,
    alignSelf: 'center',
    marginBottom: 8,
  },
  title: {
    fontSize: 15,
    fontWeight: '600',
    paddingHorizontal: 16,
    paddingVertical: 10,
  },
  section: {
    paddingHorizontal: 8,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 12,
    minHeight: 48,
    paddingHorizontal: 10,
    paddingVertical: 10,
    borderRadius: radius,
  },
  rowIcon: {
    width: 22,
    alignItems: 'center',
  },
  rowText: {
    flex: 1,
    gap: 2,
  },
  rowLabel: {
    fontSize: 15,
  },
  rowDetail: {
    fontSize: 12,
  },
})
