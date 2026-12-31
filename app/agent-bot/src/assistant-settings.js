import { readFileSync } from 'node:fs'
import { check, UserError } from './errors.js'
import { chatModel } from './model-file.js'

const defaults = { enabled:false, name:'助理', model:'k3', url:'https://api.kimi.com/coding/v1', key:'' }

function validModel(id) {
  return typeof id === 'string' && id.length > 0 && id.length <= 128 && !/[\s\p{Cc}]/u.test(id)
}

function connection(input, old) {
  check(input && typeof input.url === 'string' && typeof (input.api_key ?? '') === 'string', '请填写 API 根地址')
  let address
  try { address = new URL(input.url) } catch { throw new UserError('请输入模型服务的 HTTPS 根地址') }
  check(address.protocol === 'https:' && !address.username && !address.password && !address.search &&
    !address.hash && address.href.length <= 1024 && !/\/chat\/completions\/?$/.test(address.pathname),
    '请填写 HTTPS API 根地址，不含凭据、参数或 /chat/completions')
  const url = address.href.replace(/\/+$/, '')
  // Never forward a stored secret to a new destination, even on the same host.
  const key = input.api_key?.trim() || (url === old.url ? old.key : '')
  check(!old.key || key, '更换 URL 时请重新输入 API Key')
  check(key.length <= 4096 && !/\s/.test(key), 'API Key 格式无效')
  return { url, key }
}

async function discoverModels(http, {url, key}) {
  check(key, '请先填写 API Key')
  try {
    const res = await http(url + '/models', {
      headers: { Authorization: 'Bearer ' + key, Accept: 'application/json' },
      redirect: 'error', signal: AbortSignal.timeout(4500)
    })
    if (!res.ok) {
      await res.body?.cancel()
      const hint = [401,403].includes(res.status) ? '请核对 API Key 和权限' : '请核对 API 根地址，或手动填写模型'
      throw new UserError('检查模型失败（HTTP ' + res.status + '），' + hint)
    }
    // Bound the decoded response too, including compressed and chunked bodies.
    const chunks = []
    let size = 0
    for await (const value of res.body) {
      size += value.length
      if (size > 2 * 1024 * 1024) {
        throw new UserError('模型列表过大，请手动填写模型')
      }
      chunks.push(value)
    }
    const { data } = JSON.parse(Buffer.concat(chunks).toString())
    const models = new Set()
    if (Array.isArray(data)) {
      for (const entry of data) {
        if (validModel(entry?.id) && entry.id !== key) models.add(entry.id)
      }
    }
    check(models.size, '未找到可选模型，可手动填写模型')
    return [...models]
  } catch (err) {
    if (err instanceof UserError) throw err
    throw new UserError('无法获取模型列表，请检查地址和网络，或手动填写模型')
  }
}

function validate(input, old) {
  check(typeof input.enabled === 'boolean', '请选择是否启用')
  const name = input.name?.trim() || '助理'
  check(name.length <= 24 && !/[\r\n]/.test(name), '请使用 1–24 字的昵称')
  const model = input.model?.trim()
  check(validModel(model), '请填写模型名')
  const {url,key} = connection(input, old)
  return { enabled:input.enabled, name, url, model, key }
}

export function assistantSettings(bot, name, file = new URL('../config.json', import.meta.url), http = fetch) {
  const e = bot.engine
  bot.db.exec('CREATE TABLE IF NOT EXISTS assistant_settings(id INTEGER PRIMARY KEY, value TEXT)')
  const row = e.sql('SELECT value FROM assistant_settings WHERE id=1').get()
  let current = row ? JSON.parse(row.value) : { ...defaults, name:name || defaults.name }
  if (!row && file) {
    // Import the local Kimi profile only once. Never write back to config.json.
    try {
      const initial = JSON.parse(readFileSync(file,'utf8'))
      if (initial.provider === 'kimi-coding' && initial.key) {
        current = validate({ ...current, url:initial.url, model:initial.model, api_key:initial.key }, defaults)
      }
    } catch (err) {
      if (err.code !== 'ENOENT') console.warn('无法导入本地模型，请在助理设置中填写')
    }
  }
  const apply = (next, persist) => {
    const model = next.key && next.enabled ? chatModel(next) : null
    if (persist) e.sql('INSERT OR REPLACE INTO assistant_settings VALUES(1,?)').run(JSON.stringify(next))
    current = next
    bot.model = model
    bot.disabled = !next.enabled
  }
  apply(current,!row)
  return {
    get name() { return current.name },
    get enabled() { return current.enabled },
    read() {
      const { name, url, model, enabled, key } = current
      return { name, url, model, enabled, key_set:!!key }
    },
    models(input) {
      return discoverModels(http, connection(input, current))
    },
    save(input) {
      check(input, '缺少设置')
      apply(validate(input,current),true)
    }
  }
}
