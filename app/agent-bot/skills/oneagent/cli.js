import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { isAbsolute } from 'node:path'
import { check } from '../../src/errors.js'
import { readOptions, readResult } from '../../src/session-read.js'
import { localTime, zone } from '../../src/fleet.js'

// A model never supplies an executable, free-form argv, config path, or shell.
// Only a bundled/trusted fleet binary can be installed as this read capability.
export function cliSkill(binary, run = promisify(execFile), scope) {
  check(isAbsolute(binary), 'oneAgent CLI 需要绝对路径')
  async function query(args, literal) {
    const { stdout } = await run(binary, ['fleet', ...args, '--json', ...(literal ? ['--', literal] : [])], {
      shell: false,
      timeout: args[0] === 'search' ? 55000 : 15000,
      maxBuffer: 4 * 1024 * 1024,
      env: {
        ...(scope && { ONEAGENT_FLEET_SCOPE: scope }),
        HOME: process.env.HOME,
        PATH: '/usr/bin:/bin',
        ...(process.env.TZ && { TZ: process.env.TZ }),
      },
    })
    return JSON.parse(stdout)
  }
  return {
    async searchMessages({ query: term, project, related, offset, role, day, scope: selection }) {
      check(term?.trim() && term.length <= 220 && !term.includes('\0'), '需要简短的正文关键词')
      const args = ['search']
      for (const [key, value] of Object.entries({ project, related, offset, role, day, scope: selection }))
        if (value) args.push('--' + key + '=' + value)
      const page = await query(args, term.trim())
      return { ...page, timezone: zone }
    },
    async machines() {
      return ((await query(['machines'])) || []).map((m) => ({
        machine: m.machine,
        online: m.online,
        last_seen_local: localTime(m.last_seen),
        timezone: zone,
      }))
    },
    async activityCatalogue(options, fallback) {
      try {
        const page = await this.sessions({ ...options, basis: 'overlap', limit: 500 }, true)
        check(page.candidate_only === true, 'CLI 未确认时间范围')
        return page
      } catch (err) {
        if (fallback && err.stderr?.includes('expect started or updated, positive limit'))
          return fallback(options)
        throw err
      }
    },
    async sessions(options = {}, internal = false) {
      const args = ['sessions']
      const opts = {
        ...options,
        machine: options.machine || (options.target !== '*' && options.target) || undefined,
      }
      for (const k of [
        'machine',
        'engine',
        'day',
        'basis',
        'query',
        'status',
        'offset',
        'cwd',
        'scope',
        'workspace',
      ]) {
        if (opts[k] != null && opts[k] !== '') args.push('--' + k + '=' + String(opts[k]))
      }
      if (opts.archived === true || opts.archived === 'true') args.push('--archived')
      const brief = opts.brief === true || opts.brief === 'true'
      if (brief) args.push('--brief')
      const limit = Number(opts.limit ?? (brief ? 5 : 30))
      check(
        Number.isInteger(limit) && limit >= 1 && limit <= (brief ? 12 : internal ? 500 : 50),
        '每页最多 50 条',
      )
      const page = await query([...args, '--limit=' + limit])
      return {
        ...page,
        timezone: zone,
        dateField: page.candidate_only ? 'interval' : page.basis + '_at',
        archived: args.includes('--archived'),
        sessions: page.sessions.map((row) => ({
          ...row,
          title: row.title?.slice(0, 120),
          cwd: row.cwd?.slice(0, 1024),
          cwdTruncated: row.cwd?.length > 1024,
        })),
      }
    },
    async read(ref, options) {
      check(typeof ref === 'string' && /^[^-\s/][^/\s]*:[\w-]+:[^/:\s]+$/.test(ref), '请使用列表中的完整 ref')
      const opts = readOptions(options)
      const flags = Object.entries(opts).map(([name, value]) => '--' + name + '=' + value)
      let data
      try {
        data = await query(['read', ref, ...flags])
      } catch (error) {
        if (
          flags.length &&
          /(?:unknown flag:|flag provided but not defined:|unrecognized option)\s*['"]?--?(?:query|offset|turn|limit|chars|day|role|tail)\b/i.test(
            error.stderr || '',
          )
        )
          throw new LegacyRead()
        throw error
      }
      check(data.ref === ref && Array.isArray(data.messages), 'CLI 会话引用不一致')
      if (
        (opts.tail && data.tail !== true) ||
        (opts.day && !data.day) ||
        (opts.role && data.role !== opts.role) ||
        (flags.length && !('next' in data))
      )
        throw new LegacyRead()
      return readResult({ ...data, timezone: zone }, opts)
    },
  }
}

class LegacyRead extends Error {}

// Only an unsupported read option can fall back to the same scoped Gateway.
// Never reinterpret an auth failure or a mismatched identity as an old CLI.
export async function readSession(api, ref, options) {
  try {
    if (!api.skill) return await api.read(ref, options)
    return await api.skill.read(ref, { chars: 1200, ...readOptions(options) })
  } catch (error) {
    if (!(error instanceof LegacyRead) || !api.skill || !api.read) throw error
    return api.read(ref, options)
  }
}
