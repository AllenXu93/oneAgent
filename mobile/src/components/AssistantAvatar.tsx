import { Pressable, View } from 'react-native'
import Svg, { Path } from 'react-native-svg'
import { Shuffle } from 'lucide-react-native'
import { useTheme } from '@/lib/theme'

const icons = [
  "M5 10Q5 7 9 7H23Q27 7 27 11V22Q27 25 23 25H9Q5 25 5 22Z M16 7V3M14 3H18 M2 14V19 M30 14V19 M11 14V17 M21 14V17 M14 21H18",
  "M4 19Q4 6 16 6Q28 6 28 19Q28 26 16 26Q4 26 4 19Z M10 7L7 3 M22 7L25 3 M10 15L12 17L10 19 M22 15L20 17L22 19",
  "M6 11L11 6H21L26 11V22L22 26H10L6 22Z M2 11V17L6 20 M30 11V17L26 20 M10 15H22 M12 20H20",
  "M6 13L4 4L13 9H19L28 4L26 13V21Q26 26 16 26Q6 26 6 21Z M10 16L12 14L14 16 M18 16L20 14L22 16 M14 20Q16 22 18 20",
  "M5 11Q16 2 27 11V21Q16 31 5 21Z M5 15H2V21H5 M27 15H30V21H27 M11 14V18 M21 14V18 M15 20H17",
  "M3 15Q3 8 10 8H22Q29 8 29 15V19Q29 25 22 25H10Q3 25 3 19Z M16 8V5L21 3 M9 17Q9 13 13 13H19Q23 13 23 17Q23 20 19 20H13Q9 20 9 17Z M16 15V18"
]
const colors = ["rgb(50,112,169)","rgb(22,137,124)","rgb(123,91,173)","rgb(187,92,51)","rgb(183,78,118)","rgb(74,91,119)"]

export function randomAvatar(previous = 0) {
  const n = 1 + Math.floor(Math.random() * 36)
  return n === previous ? n % 36 + 1 : n
}

export function AssistantAvatar({ avatar = 1, size = 36 }: { avatar?: number; size?: number }) {
  const n = (Math.max(1, avatar) - 1) % 36
  return <View style={{ width: size, height: size, alignItems: 'center', justifyContent: 'center',
    borderRadius: size * .34, backgroundColor: colors[Math.floor(n / 6)] }}>
    <Svg viewBox="0 0 32 32" width={size * .8} height={size * .8}>
      <Path d={icons[n % 6]} stroke="white" fill="none" strokeWidth={2.2} strokeLinecap="round" strokeLinejoin="round" />
    </Svg>
  </View>
}

export function AvatarPicker({ avatar, change }: { avatar: number; change: (n: number) => void }) {
  const { c } = useTheme()
  const shape = (avatar - 1) % 6
  const color = Math.floor((avatar - 1) / 6)
  return <View style={{ gap: 10 }}>
    <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 14 }}>
      <AssistantAvatar size={68} avatar={avatar} />
      <Pressable hitSlop={10} accessibilityRole="button" accessibilityLabel="随机头像" onPress={() => change(randomAvatar(avatar))}>
        <Shuffle color={c.accent} size={20} />
      </Pressable>
    </View>
    {['造型', '颜色'].map((label, row) => <View key={label} style={{ flexDirection: 'row', justifyContent: 'space-evenly' }}>
      {colors.map((value, i) => {
        const id = row ? i * 6 + shape + 1 : color * 6 + i + 1
        return <Pressable key={value} accessibilityRole="button" accessibilityLabel={label + (i+1)}
          accessibilityState={{ selected: id === avatar }} onPress={() => change(id)}
          style={{ borderRadius: 14, padding: 4, borderWidth: 2, borderColor: id === avatar ? c.accent : 'transparent' }}>
          {row ? <View style={{ backgroundColor: value, width: 28, height: 28, borderRadius: 14 }} /> : <AssistantAvatar avatar={id} size={28} />}
        </Pressable>
      })}
    </View>)}
  </View>
}
