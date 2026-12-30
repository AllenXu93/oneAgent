import { readFileSync, readdirSync, lstatSync, realpathSync } from 'node:fs'
import { isAbsolute, join, resolve } from 'node:path'
import { execFile } from 'node:child_process'
import { parse } from 'yaml'
import { check } from '../errors.js'

export function loadHarnessConfig(file) {
  if (!file) return {}
  let body
  try {
    body = readFileSync(file, 'utf8')
  } catch (error) {
    if (error.code === 'ENOENT' && !process.env.BOT_HARNESS_CONFIG) return {}
    throw new Error('无法读取 harness 配置')
  }
  try {
    const cfg = JSON.parse(body)
    check(cfg && typeof cfg === 'object' && !Array.isArray(cfg), '配置无效')
    return cfg
  } catch {
    throw new Error('harness 配置需要 JSON 对象')
  }
}

export function tool(name, description, fields, action, required = fields) {
  const properties = Object.fromEntries(fields.map((key) => [key, { type: 'string' }]))
  return {
    name,
    label: name,
    description,
    parameters: { type: 'object', properties, required, additionalProperties: false },
    async execute(_id, args, signal) {
      try {
        const data = await action(args, signal, _id)
        return { content: [{ type: 'text', text: JSON.stringify(data) }], details: {} }
      } catch {
        throw new Error('工具失败，请检查目标、参数和权限')
      }
    },
  }
}

// Only metadata enters the tool catalogue. Never load executable files from a skill.
export class Skills {
  entries = new Map()
  constructor(roots = []) {
    for (const root of roots) {
      check(isAbsolute(root), '技能目录需要绝对路径')
      for (const entry of readdirSync(root, { withFileTypes: true })) {
        if (!entry.isDirectory() || entry.name.startsWith('.')) continue
        const path = join(realpathSync(root), entry.name, 'SKILL.md')
        const stat = lstatSync(path, { throwIfNoEntry: false })
        if (!stat) continue
        check(stat.isFile() && stat.size <= 65536 && realpathSync(path) === resolve(path), '技能文件无效')
        const match = /^---\r?\n([\s\S]*?)\r?\n---(?:\r?\n|$)([\s\S]*)$/.exec(readFileSync(path, 'utf8'))
        check(match, '技能缺少元数据')
        const meta = parse(match[1], { maxAliasCount: 0 })
        const { name, description } = meta || {}
        check(
          typeof name === 'string' &&
            /^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(name) &&
            name.length <= 64 &&
            typeof description === 'string' &&
            description.trim() &&
            match[2].trim() &&
            !this.entries.has(name),
          '技能名称重复或内容无效',
        )
        this.entries.set(name, {
          name,
          description: description.slice(0, 400),
          body: match[2].trim(),
          human: meta['user-invocable'] !== false,
          auto: meta['disable-model-invocation'] !== true,
        })
      }
    }
  }
  list(user = false) {
    return [...this.entries.values()].sort((a,b)=>a.name.localeCompare(b.name))
      .filter((s) => (user ? s.human : s.auto))
      .map(({ name, description }) => ({ name, description }))
  }
  read(name, user = false) {
    const entry = this.entries.get(name)
    check(entry && (user ? entry.human : entry.auto), '技能不存在或不可调用')
    return entry.body
  }
  tools() {
    const list = this.list()
    return list.length
      ? [
          tool('skill', '按名称读取技能说明。可用技能 ' + JSON.stringify(list), ['name'], (a) =>
            this.read(a.name),
          ),
        ]
      : []
  }
}

const points = ['beforeTurn', 'afterTurn', 'beforeTool', 'afterTool', 'beforeTask', 'afterTask']
function command(rule, event) {
  return new Promise((resolve, reject) => {
    const child = execFile(
      rule.command,
      rule.args || [],
      {
        shell: false,
        env: { PATH: '/usr/bin:/bin' },
        timeout: 3000,
        killSignal: 'SIGKILL',
        maxBuffer: 8192,
      },
      (error, stdout) => {
        if (error) return reject(new Error('hook failed'))
        try {
          resolve(stdout.trim() ? JSON.parse(stdout) : {})
        } catch {
          reject(new Error('invalid hook output'))
        }
      },
    )
    child.stdin.on('error', () => {})
    child.stdin.end(JSON.stringify(event))
  })
}

export class Hooks {
  constructor(rules = []) {
    check(Array.isArray(rules), 'hooks 需要数组')
    for (const r of rules) {
      check(
        points.includes(r.event) &&
          (r.deny === true ||
            typeof r.run === 'function' ||
            (typeof r.command === 'string' && isAbsolute(r.command))) &&
          (!r.args || (Array.isArray(r.args) && r.args.every((a) => typeof a === 'string'))),
        '无效 Hook 配置',
      )
    }
    this.rules = rules
  }
  async fire(event, meta) {
    for (const rule of this.rules) {
      if (
        rule.event !== event ||
        (rule.tool && rule.tool !== meta.tool) ||
        (rule.role && rule.role !== meta.role)
      )
        continue
      try {
        const input = { event, ...meta }
        const result = rule.deny ? { deny: true } : await (rule.run ? rule.run(input) : command(rule, input))
        if (result?.deny && event.startsWith('before')) return false
      } catch {
        if (event.startsWith('before')) return false
        console.warn('Hook 执行失败', event)
      }
    }
    return true
  }
}
