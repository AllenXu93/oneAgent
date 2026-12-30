import { readFileSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { anthropicProvider } from '@earendil-works/pi-ai/providers/anthropic'
import { check, UserError } from './gateway.js'

// Only use a local Messages proxy configured in user settings. Never import
// project settings, tools, executable hooks, login tokens or other env vars.
export function claudeCodeModel(settings = join(homedir(), '.claude', 'settings.json'), http = fetch) {
  let cfg, url
  try {
    cfg = JSON.parse(readFileSync(settings, 'utf8'))
    url = new URL(cfg.env.ANTHROPIC_BASE_URL)
  } catch {
    throw new UserError('请检查 ~/.claude/settings.json 的本机 ANTHROPIC_BASE_URL')
  }
  check(['http:', 'https:'].includes(url.protocol) && ['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname)
    && !url.username && !url.password && !url.search && !url.hash, 'claude-code 只支持本机代理')
  const env = cfg.env
  const token = env.ANTHROPIC_AUTH_TOKEN
  const key = token || env.ANTHROPIC_API_KEY
  check(typeof key === 'string' && /^[!-~]+$/.test(key) && !key.startsWith('sk-ant-oat'),
    '需要本机代理的认证令牌或 API Key')
  const spec = env.ANTHROPIC_MODEL || cfg.model || env.ANTHROPIC_DEFAULT_SONNET_MODEL
  check(typeof spec === 'string', 'Claude Code 未指定模型')
  // Claude Code's context suffix is client metadata, not part of the model ID.
  const id = spec.trim().replace(/(?:\[1m\])+$/i, '')
  check(id && !/\s/.test(id), '无效的 Claude Code 模型 ID')
  const model = {
    type: 'chat', api: 'anthropic-messages', provider: 'claude-code', id, name: id,
    baseUrl: url.href.replace(/\/$/, ''), input: ['text'], reasoning: false,
    contextWindow: 128000, maxTokens: 4096,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 }
  }
  const provider = anthropicProvider()
  const auth = token ? { headers: { Authorization: 'Bearer ' + token } } : { apiKey: key }
  const localFetch = (input, init) => {
    check(new URL(input.url || input).origin === url.origin, '代理目标发生变化')
    return http(input, { ...init, redirect: 'error' })
  }
  return { model, streamFn: (_model, context, options) =>
    provider.streamSimple(model, context, { ...options, ...auth, fetch: localFetch }) }
}
