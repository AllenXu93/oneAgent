import { ScrollView } from 'react-native'
import { MenuRow, Sheet, SheetSection } from './Sheet'
import type { ModelInfo } from '@/lib/api'
import { effortLabel } from '@/lib/format'

export type ModelPicker = 'model' | 'effort' | null

export function ModelEffortSheets({ picker, models, efforts, model, effort, onModel, onEffort, onClose, allowDefault }: {
  picker: ModelPicker
  models: ModelInfo[]
  efforts: string[]
  model: string
  effort: string
  onModel: (value: string) => void
  onEffort: (value: string) => void
  onClose: () => void
  allowDefault?: boolean
}) {
  return (
    <>
      <Sheet visible={picker === 'model'} onClose={onClose} title="选择模型">
        <ScrollView style={{ maxHeight: 460 }} contentContainerStyle={{ paddingBottom: 4 }}>
          <SheetSection>
            {allowDefault && <MenuRow label="默认模型" selected={!model} onPress={() => onModel('')} />}
            {models.map(item => <MenuRow key={item.id} label={item.name || item.id}
              detail={item.name && item.name !== item.id ? item.id : undefined}
              selected={item.id === model} onPress={() => onModel(item.id)} />)}
            {!models.length && !allowDefault && <MenuRow label="没有可切换的模型" detail="目标机器还没有上报模型列表" onPress={onClose} />}
          </SheetSection>
        </ScrollView>
      </Sheet>
      <Sheet visible={picker === 'effort'} onClose={onClose} title="思考等级">
        <SheetSection>
          {allowDefault && <MenuRow label="默认" selected={!effort} onPress={() => onEffort('')} />}
          {efforts.map(level => <MenuRow key={level} label={effortLabel(level)} detail={level}
            selected={level === effort} onPress={() => onEffort(level)} />)}
        </SheetSection>
      </Sheet>
    </>
  )
}
