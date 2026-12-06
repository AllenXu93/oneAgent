import { Pressable, Text, View } from 'react-native'

import { useTheme } from '@/lib/theme'

interface SegmentedProps<T extends string> {
  value: T
  options: { value: T; label: string }[]
  onChange: (value: T) => void
}

export function Segmented<T extends string>({ value, options, onChange }: SegmentedProps<T>) {
  const { c } = useTheme()
  return (
    <View style={{ flexDirection: 'row', backgroundColor: c.sidebar, borderRadius: 8, padding: 2 }}>
      {options.map((option) => {
        const active = option.value === value
        return (
          <Pressable
            key={option.value}
            onPress={() => onChange(option.value)}
            // The visible control stays ~30pt; the hit area reaches a
            // comfortable 40pt without changing the layout.
            hitSlop={{ top: 6, bottom: 6, left: 2, right: 2 }}
            accessibilityRole="button"
            accessibilityState={{ selected: active }}
            style={{
              paddingHorizontal: 10,
              paddingVertical: 8,
              borderRadius: 7,
              backgroundColor: active ? c.canvas : 'transparent',
              borderWidth: active ? 1 : 0,
              borderColor: c.border,
            }}
          >
            <Text style={{ fontSize: 12, color: active ? c.text : c.muted }}>{option.label}</Text>
          </Pressable>
        )
      })}
    </View>
  )
}
