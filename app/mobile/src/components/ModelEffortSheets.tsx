import { ScrollView, StyleSheet, Text, TextInput } from 'react-native'
import { Zap } from 'lucide-react-native'
import { MenuRow, Sheet, SheetSection } from './Sheet'
import type { ModelInfo } from '@/lib/api'
import type { SessionSpeed } from '@/lib/session-speed'
import { effortLabel } from '@/lib/format'
import { useTheme } from '@/lib/theme'

export type ModelPicker = 'model' | 'effort' | 'speed' | 'settings' | null

const titles = { model: '选择模型', effort: '思考等级', speed: '速度模式', settings: '生成设置' }

export function ModelEffortSheets({
  picker, models, efforts, model, effort, onModel, onEffort, onClose, allowDefault, fast, manual, speed,
}: {
  picker: ModelPicker
  models: ModelInfo[]
  efforts: string[]
  model: string
  effort: string
  onModel: (value: string) => void
  onEffort: (value: string) => void
  onClose: () => void
  allowDefault?: boolean
  manual?: { model: (value: string) => void; effort: (value: string) => void }
  fast?: { active: boolean; inherited: boolean; onToggle: () => void }
  speed?: { value: SessionSpeed | ''; onChange: (value: SessionSpeed | '') => void }
}) {
  const { c } = useTheme()
  const combined = picker === 'settings'
  const title = picker ? titles[picker] : undefined
  const custom = picker === 'model' && !models.length ? 'model' : picker === 'effort' && !efforts.length ? 'effort' : null
  const heading = [styles.heading, { color: c.muted }]
  return (
    <Sheet visible={picker !== null} onClose={onClose} title={title}>
      <ScrollView keyboardShouldPersistTaps="handled">
        {picker === 'speed' && speed ? (
          <SheetSection>
            <MenuRow label="跟随 Codex CLI" selected={speed.value === ''} onPress={() => speed.onChange('')} />
            <MenuRow label="标准速度" selected={speed.value === 'default'} onPress={() => speed.onChange('default')} />
            <MenuRow label="Fast" selected={speed.value === 'priority'} onPress={() => speed.onChange('priority')}
              icon={<Zap size={18} color={c.warning} />} />
          </SheetSection>
        ) : null}
        {combined && fast ? (
          <SheetSection>
            <MenuRow label="Fast 模式" toggle selected={fast.active} onPress={fast.onToggle}
              icon={<Zap size={18} color={fast.active ? c.warning : c.muted} />}
              detail={fast.inherited ? '当前跟随 Codex CLI' : fast.active ? '已启用加速' : '标准速度'} />
          </SheetSection>
        ) : null}
        {picker === 'model' || (combined && models.length > 0) ? (
          <SheetSection>
            {combined ? <Text accessibilityRole="header" style={heading}>模型</Text> : null}
            {allowDefault && <MenuRow label="默认模型" selected={!model} onPress={() => onModel('')} />}
            {models.map(item => <MenuRow key={item.id} label={item.name || item.id}
              detail={item.name && item.name !== item.id ? item.id : undefined}
              selected={item.id === model} onPress={() => onModel(item.id)} />)}
            {!models.length && !allowDefault && <MenuRow label="没有可切换的模型" detail="目标机器还没有上报模型列表" onPress={onClose} />}
          </SheetSection>
        ) : null}
        {picker === 'effort' || (combined && efforts.length > 0) ? (
          <SheetSection>
            {combined ? <Text accessibilityRole="header" style={heading}>思考等级</Text> : null}
            {allowDefault && <MenuRow label="默认" selected={!effort} onPress={() => onEffort('')} />}
            {efforts.map(level => <MenuRow key={level} label={effortLabel(level)} detail={level}
              selected={level === effort} onPress={() => onEffort(level)} />)}
          </SheetSection>
        ) : null}
        {custom && manual ? (
          <SheetSection>
            <TextInput accessibilityLabel={custom === 'model' ? '手动输入模型' : '手动输入思考等级'}
              value={custom === 'model' ? model : effort} onChangeText={manual[custom]}
              placeholder="手动输入" placeholderTextColor={c.muted} returnKeyType="done" onSubmitEditing={onClose}
              autoCapitalize="none" autoCorrect={false}
              style={{ minHeight: 48, fontSize: 16, paddingHorizontal: 10, color: c.text }} />
          </SheetSection>
        ) : null}
      </ScrollView>
    </Sheet>
  )
}

const styles = StyleSheet.create({
  heading: { fontSize: 13, fontWeight: '600', marginTop: 14, paddingHorizontal: 10, paddingBottom: 4 },
})
