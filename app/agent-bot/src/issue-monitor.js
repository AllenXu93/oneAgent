import { setTimeout as delay } from 'node:timers/promises'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { readFile } from 'node:fs/promises'
import { check } from './errors.js'

// Desktop opt-in, bound to a single thread and account. Never allow the
// model to set host, executable, author, endpoint or arbitrary gh arguments.
export async function issues(thread, prev, repo = '', now = Date.now(), get = awaitReader) {
  check(!repo || /^[\w.-]+\/[\w.-]+$/.test(repo), '请使用 owner/repo')
  const read = await get(thread)
  const since = new Date((prev?.at ?? now) - 1800000).toISOString().slice(0, 19) + 'Z'
  const q = 'is:issue is:closed author:@me closed:>=' + since + (repo ? ' repo:' + repo : '')
  const seen = new Set(prev?.seen),
    recent = [],
    items = []
  for (let page = 1; page <= 10; page++) {
    const data = await read(q, page)
    check(
      !data.incomplete_results && Array.isArray(data.items) && data.total_count <= 1000,
      'Issue 查询不完整',
    )
    for (const item of data.items) {
      if (item.pull_request || item.state !== 'closed' || !item.closed_at) continue
      const key = item.id + '@' + item.closed_at
      recent.push(key)
      if (prev && !seen.has(key) && Date.parse(item.closed_at) >= prev.start) items.push(item)
      seen.add(key)
    }
    if (page * 100 >= data.total_count) break
  }
  const state = { at: now, start: prev?.start ?? now, seen: recent }
  if (!items.length) return { state }
  // No issue content is forwarded to a model, including private repositories.
  const lines = items.map((item) => {
    const path = new URL(item.html_url)
    check(
      path.origin === 'https://github.com' && /^\/[\w.-]+\/[\w.-]+\/issues\/\d+$/.test(path.pathname),
      'Issue 地址无效',
    )
    const title = item.title.replace(/[\r\n<>\[\]*\x60]/g, ' ').slice(0, 130)
    const reason =
      item.state_reason === 'completed'
        ? '标为完成，建议核对关联 PR、发布版本和验收结果。'
        : item.state_reason === 'not_planned'
          ? '关闭为不计划实施，建议查看维护者理由及替代方案。'
          : '已关闭，建议核对关闭原因及是否需继续跟进。'
    return (
      '- [' +
      path.pathname.slice(1).replace('/issues/', '#') +
      '](' +
      path.href +
      ') ' +
      title +
      ' · ' +
      reason
    )
  })
  return {
    state,
    answer: { reply: '**你创建的 Issue 有 ' + items.length + ' 项关闭**\n\n' + lines.join('\n') },
  }
}

async function awaitReader(thread) {
  const home = process.env.BOT_DAEMON_SOCKET && process.env.BOT_ISSUE_HOME || homedir()
  const grant = JSON.parse(await readFile(join(home, '.config/agent-bot/issue-watch.json'), 'utf8'))
  check(
    thread === grant.thread &&
      ['/usr/local/bin/gh', '/opt/homebrew/bin/gh', '/usr/bin/gh'].includes(grant.cli),
    '此对话未授权 GitHub 监听',
  )
  async function gh(args) {
    for (let attempt = 0; ; attempt++) {
      try {
        return await request(args)
      } catch (err) {
        if (attempt >= 2) throw err
        await delay((attempt + 1) * 800)
      }
    }
  }
  async function request(args) {
    const { stdout } = await promisify(execFile)(
      grant.cli,
      ['api', '--hostname', 'github.com', '--method', 'GET', ...args],
      {
        timeout: 20000,
        maxBuffer: 8 * 1024 * 1024,
        env: { HOME: home, PATH: '/usr/bin:/bin', GH_PROMPT_DISABLED: '1', GH_NO_UPDATE_NOTIFIER: '1' },
      },
    )
    return JSON.parse(stdout)
  }
  check((await gh(['user'])).login === grant.login, 'GitHub 账号已切换')
  return (q, page) => gh(['search/issues', '-f', 'q=' + q, '-f', 'per_page=100', '-f', 'page=' + page])
}
