import { claudeCodeModel } from './claude-code.js'
import { Harness } from './harness/index.js'
import { oneAgentAdapter } from './oneagent-adapter.js'
import { createModels } from '@earendil-works/pi-ai'
import { deepseekProvider } from '@earendil-works/pi-ai/providers/deepseek'
import { openaiProvider } from '@earendil-works/pi-ai/providers/openai'
import { check } from './errors.js'

export function modelConfig(spec) {
  if (!spec) return null
  if (spec === 'claude-code') return claudeCodeModel()
  const [provider, id] = spec.split('/')
  const models = createModels()
  models.setProvider(deepseekProvider())
  models.setProvider(openaiProvider())
  const model = models.getModel(provider, id)
  check(model, '未识别的 BOT_MODEL，请检查 Pi 版本和模型名称')
  return { model, streamFn: models.streamSimple.bind(models) }
}

// Compatibility entry for the direct SDK and existing embedders.
export function route(config,api,text,history,shared=false,progress) {
  check(config, '自然语言模式未启用，请设置 BOT_MODEL 或用 /help 查看命令')
  return new Harness({ model:()=>config, adapters:[oneAgentAdapter(api,shared)] }).turn({text,history,progress})
}
