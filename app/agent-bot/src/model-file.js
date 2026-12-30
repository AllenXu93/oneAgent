import { openAICompletionsApi } from '@earendil-works/pi-ai/api/openai-completions.lazy'
import { readFileSync } from 'node:fs'
import { kimiCodingProvider } from '@earendil-works/pi-ai/providers/kimi-coding'
import { check, UserError } from './gateway.js'
import { modelConfig } from './router.js'

export function configuredModel(fallback, file = new URL('../config.json', import.meta.url), http = fetch) {
  let cfg
  try { cfg = JSON.parse(readFileSync(file, 'utf8')) }
  catch (err) {
    if (err.code === 'ENOENT') return modelConfig(fallback)
    throw new UserError('无法读取 config.json，请检查文件权限和 JSON 格式')
  }
  check(typeof cfg?.key === 'string', 'config.json 中需要 key 字段')
  const apiKey = cfg.key.trim()
  if (!apiKey) return modelConfig(fallback)
  check(cfg.provider === 'kimi-coding', 'config.json 目前支持 kimi-coding')
  return chatModel(cfg, http, true)
}

export function chatModel(cfg, http = fetch, kimiOnly = false) {
  const apiKey = cfg.key.trim()
  const provider = kimiCodingProvider()
  const entry = provider.getModels().find(m => m.id === cfg.model)
  check(!kimiOnly || entry, '请检查 config.json 的 model，例如 k3 或 kimi-for-coding')
  let url
  try { url = new URL(cfg.url) } catch { throw new UserError('请检查 config.json 的 url') }
  check((url.protocol === 'https:' || (url.protocol === 'http:' &&
    ['localhost','127.0.0.1','[::1]'].includes(url.hostname))) &&
    !url.username && !url.password && !url.search && !url.hash, '模型地址需要 HTTPS 或本机回环地址')
  const native = kimiOnly || (entry && url.hostname === 'api.kimi.com')
  const model = { ...(native ? entry : {
    id:cfg.model, name:cfg.model, api:'openai-completions', provider:'assistant', reasoning:false, input:['text'],
    cost:{ input:0, output:0, cacheRead:0, cacheWrite:0 }, contextWindow:32768, maxTokens:4096, type:'chat'
  }), baseUrl: url.href.replace(/\/+$/, '') }
  const backend = native ? provider : openAICompletionsApi()
  const request = (input, init) => {
    check(new URL(input.url || input).origin === url.origin, '模型地址发生变化')
    return http(input, { ...init, redirect: 'error' })
  }
  return { model, streamFn: (_model, context, options) =>
    backend.streamSimple(model, context, { ...options, apiKey, fetch: request }) }
}
