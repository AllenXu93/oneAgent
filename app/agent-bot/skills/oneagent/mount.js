import { brief, prioritize } from './priorities.js'
import { watchTools } from './watch-tools.js'
import { guide } from '../../src/oneagent-guide.js'
import { tool } from '../../src/harness/extensions.js'
import { check } from '../../src/errors.js'
import { Progress, targets, dailyExcerpt, finalEvidence } from './progress.js'

const full = (r) => r.ref + (r.turn ? '#' + r.turn : '')
function named(text, list) {
  return list.every((r) => {
    const name = full(r)
    const at = text.indexOf(name)
    const part = /[a-zA-Z0-9_@#.:/-]/
    return at >= 0 && !part.test(text[at - 1] || '') && !part.test(text[at + name.length] || '')
  })
}

export class FleetSkill {
  constructor(api, observer, engine, review) {
    this.review = review
    this.progress = new Progress(api)
    this.observer = observer
    this.engine = engine
    engine.db.exec(
      'CREATE TABLE IF NOT EXISTS fleet_selection(thread TEXT PRIMARY KEY,refs TEXT,workspace TEXT)',
    )
  }
  guide() {
    return guide
  }
  async sessions(opts) {
    try {
      return await this.progress.reader.sessions(opts)
    } catch (err) {
      if (!opts.status || !this.progress.api.skill || !/unknown flag: --status/.test(err.stderr || ''))
        throw err
      return this.progress.api.sessions(opts)
    }
  }
  selection(thread) {
    return this.engine.sql('SELECT * FROM fleet_selection WHERE thread=?').get(thread)
  }
  choose(thread, refs) {
    const list = targets(refs)
    this.engine
      .sql(
        'INSERT INTO fleet_selection(thread,refs) VALUES(?,?) ON CONFLICT(thread) DO UPDATE SET refs=excluded.refs',
      )
      .run(thread, JSON.stringify(list))
    return list
  }
  async command(thread, cmd, rest, progress) {
    if (cmd === '/workspace') {
      check(!rest || rest.startsWith('/') || rest === 'clear', '请提供完整绝对路径或 clear')
      if (rest)
        this.engine
          .sql(
            'INSERT INTO fleet_selection(thread,workspace) VALUES(?,?) ON CONFLICT(thread) DO UPDATE SET workspace=excluded.workspace',
          )
          .run(thread, rest === 'clear' ? null : rest)
      return { reply: this.selection(thread)?.workspace || '尚未指定 workspace，请用 /workspace 绝对路径。' }
    }
    if (cmd === '/activity') {
      const [day, offset] = rest.split(/\s+/)
      return this.progress.activity(
        { day, workspace: this.selection(thread)?.workspace, offset },
        { progress },
      )
    }
    const includeSubagents = cmd === '/track' && rest.split(/\s+/).includes('--include-subagents')
    if (includeSubagents)
      rest = rest
        .split(/\s+/)
        .filter((a) => a !== '--include-subagents')
        .join(' ')
    const list = rest
      ? this.choose(thread, rest)
      : targets(JSON.parse(this.selection(thread)?.refs || 'null'))
    progress?.(cmd === '/track' ? '正在建立监听' : '正在核对会话状态')
    if (cmd === '/track') return this.observer.track(thread, list, { includeSubagents })
    return this.progress.status(list)
  }
  // Retain a verifiable reference even when the model omits its citations.
  // Keep tool output out of the footer except for bounded literal identifiers.
  annotate(answer, pages) {
    if (!answer?.reply || !pages.length) return answer
    const lines = new Set()
    const evidence = new Map()
    for (const page of pages)
      if (page.day) for (const row of page.sessions) if (row.source) evidence.set(row.source, row)
    // Resolve model citations only against IDs from this turn's tool output.
    // Keep full refs in the original answer for the native source cards.
    if (evidence.size) {
      const cited = new Set()
      const reply = answer.reply
        .replace(/\[(S[1-9]\d*)\]/g, (token, key) => {
          if (evidence.has(key)) cited.add(evidence.get(key).ref)
          return ''
        })
        .replace(/[ \t]+(?=[，。；！？])/g, '')
        .replace(/[ \t]+\n/g, '\n')
        .trim()
      if (reply) answer = { ...answer, reply }
      for (const ref of [...cited].slice(0, 8)) lines.add('`' + ref.replaceAll('`', '') + '`')
    }
    const literal = (v) =>
      '`' +
      String(v)
        .replace(/[\s`]+/g, ' ')
        .slice(0, 840) +
      '`'
    for (const page of pages) {
      if (page.watches) {
        for (const w of page.watches)
          lines.add((w.watch || '未订阅') + ' · ' + literal(w.ref + (w.turn ? '#' + w.turn : '')))
        continue
      }
      if (page.day)
        lines.add(
          [page.day, page.timezone, '按消息时间', page.workspace && literal(page.workspace)]
            .filter(Boolean)
            .join(' · '),
        )
      if (page.day) {
        lines.add(
          '核对候选 ' +
            page.scanned +
            ' / ' +
            page.candidates +
            '，其中 ' +
            page.sessions.length +
            ' 个会话列入回顾。' +
            (page.coverage?.automationOnly ? '另有 ' + page.coverage.automationOnly + ' 个自动会话。' : '') +
            (page.next != null ? '还有下一页。' : '') +
            (page.gaps?.length ? '有 ' + page.gaps.length + ' 个会话缺少可验证消息。' : ''),
        )
        if (page.issues?.length) lines.add(page.issues.join('、'))
      } else if (page.partial) lines.add('仅覆盖部分记录。' + (page.issues || []).join('、'))
      for (const s of page.sessions) {
        if (page.day && evidence.size) continue
        const cite = s.messages?.at(-1)?.cite || s.ref + (s.turn ? '#' + s.turn : '')
        if (!answer.reply.includes(cite) || s.online !== true)
          lines.add(literal(cite) + (s.online === true ? '' : s.online === false ? ' · 离线' : ' · 心跳未知'))
        if (s.sessionState === 'completed') lines.add('completed 仅表示运行结束，业务结果仍需核实。')
      }
    }
    if (!lines.size) return answer
    const visible = [...lines].slice(0, 20)
    if (lines.size > visible.length) visible.push('引用已节选。')
    return { ...answer, reply: answer.reply + '\n\n核对依据\n' + visible.map((s) => '- ' + s).join('\n') }
  }
  tools(meta, capture = () => {}, finish) {
    const { thread, text, background, child, progress } = meta
    const cache = new Map()
    const cursors = new Map()
    const sourceIds = new Map()
    const selection = child ? undefined : this.selection(thread)
    const last = JSON.parse(selection?.refs || 'null')
    const resolve = (refs) => targets(refs || last)
    return [
      tool(
        'fleet_status',
        '并行核对指定会话当前状态和证据。refs 为逗号分隔 REF 或 REF#TURN，省略沿用本对话上次选中组。',
        ['refs'],
        async ({ refs }) => {
          const list = resolve(refs)
          const result = await this.progress.status(list)
          if (!background && !child && named(text, list) && result.sessions.every((s) => !s.error))
            this.choose(thread, list)
          capture(result)
          return result
        },
        [],
      ),
      tool(
        'fleet_activity',
        '按消息时间查实际工作。普通日报、工作回顾和需要本人跟进的清单务必传 format=brief，直接生成最终简报。需继续查证、组合其他操作、全量明细时省略 format。day 默认 today，workspace 传绝对目录或 selected 使用已选目录，跨目录时省略。首次不传 offset。仅当 next 有数字时保持筛选条件续查，例如 next 为 12 就传 offset="12"。next 为 null 时不要翻页。',
        ['day', 'workspace', 'machine', 'engine', 'offset', 'format'],
        async (opts, signal) => {
          const workspace = opts.workspace === 'selected' ? selection?.workspace : opts.workspace || undefined
          if (opts.workspace === 'selected' && !workspace)
            return { error: '缺少明确目录，请询问用户或让用户 /workspace 绝对路径。' }
          const scope = JSON.stringify([opts.day || 'today', workspace, opts.machine, opts.engine])
          const offset = opts.offset === 'next' ? cursors.get(scope) : Number(opts.offset ?? 0)
          if (!Number.isSafeInteger(offset) || offset < 0)
            return {
              error: '无可用的下一页。请保留原筛选条件，首次查询省略 offset，后续传上页 next 的数字值。',
              code: 'invalid_offset',
            }
          const result = await this.progress.activity(
            { ...opts, workspace, offset },
            { cache, progress, summary: true },
          )
          cursors.set(scope, result.next)
          let page = compactActivity(result, sourceIds)
          // Explicit attention signals are evidence for the model, not a score.
          if (!meta.background && !meta.child) {
            const watched = new Set(this.observer.watches(thread).map((w) => w.ref))
            const selected = new Set(last?.map((t) => t.ref))
            for (const row of page.sessions) {
              if (watched.has(row.ref)) row.watched = true
              if (selected.has(row.ref)) row.selected = true
            }
          }
          if (
            finish &&
            this.review &&
            !child &&
            !background &&
            opts.format === 'brief' &&
            !page.offset &&
            page.next == null &&
            page.sessions.length
          ) {
            const { config, interest } = this.review(thread)
            progress?.('正在按原文判断需要你跟进的事项')
            const originals = new Map(result.sessions.map((s) => [s.ref, s[finalEvidence]]))
            const report = await brief(config, page, { currentUser: text, ...interest }, originals, signal)
            if (report) {
              page = {
                ...page,
                priority: true,
                sessions: page.sessions
                  .filter((s) => report.selected.has(s.source))
                  .map(({ ref, title, source }) => ({ ref, title, source })),
              }
              finish(report.reply)
            } else {
              // Keep the evidence bounded on timeout. Never feed a second
              // full transcript or an earlier answer to the router.
              page.sessions = page.sessions.map(
                ({ source, ref, title, request, latestRequest, reply, messages }) => ({
                  source,
                  ref,
                  title,
                  request,
                  latestRequest,
                  reply,
                  messages,
                }),
              )
            }
          } else if (
            this.review &&
            !child &&
            !background &&
            page.sessions.length > 8 &&
            !page.offset &&
            page.next == null
          ) {
            const { config, interest } = this.review(thread)
            progress?.('正在核对哪些事情需要你跟进')
            page = await prioritize(config, page, { currentUser: text, ...interest }, signal)
            if (page.priority) {
              const originals = new Map(result.sessions.map((s) => [s.ref, s[finalEvidence]]))
              for (const row of page.sessions) if (originals.get(row.ref)) row.reply = originals.get(row.ref)
            }
          }
          capture(page)
          return page
        },
        [],
      ),
      ...watchTools(this, meta, capture),
    ]
  }
}

function compactActivity(page, sourceIds) {
  const automation = {}
  const visible = []
  for (const row of page.sessions) {
    if (row.automation) {
      automation[row.automation] = (automation[row.automation] || 0) + 1
      continue
    }
    if (!sourceIds.has(row.ref)) sourceIds.set(row.ref, 'S' + (sourceIds.size + 1))
    visible.push({ ...row, source: sourceIds.get(row.ref) })
  }
  page = {
    ...page,
    automation,
    withMessages: page.sessions.length,
    sessions: visible,
    coverage: {
      candidatesScanned: page.scanned,
      matchedChats: visible.length,
      automationOnly: page.sessions.length - visible.length,
      unreadable: page.gaps.length,
    },
    notice:
      '仅汇总当前工具返回的 sessions。扫描数和会话数均非任务数。自动审查等仅统计。证据是消息节选，不能声称覆盖全天；未证实的请求或计划不能写成成果。',
  }

  // The same reporting rules apply on small days and short final pages.
  page.outputGuide =
    '由你结合本人目标、反复追问、任务、监听和实际影响取舍，优先有后果的交付和本人需介入的事。watched 和 selected 仅表示关注，消息数量、测试次数、上次日报的篇幅不代表重要性。每项只采用该来源直接支持的事实；没有明确关联的其他会话不得补入。不要汇报生成日报本身。普通回顾最多 6 行成果，每个项目只选一件最重要的变化，每行不超过 60 字。格式为「- **项目** 具体成果。[S编号]」。优先交付、合并、关键结论。省略日报自身的生成和测速。必须保留同项末尾的限定（如仅本地、未推送、已回退），直接写在该成果行内。按时间核对同一事项的最新结论。另可列用户明确要求审阅的草稿，标为“待你审阅”，保留暂不提交或暂不发送等原始限制，绝不推断审完会提交。仅有明确未决选项才标“待你决定”。没有则省略。应用最多显示 8 张来源卡片，每行只用一个能支持该行事实的当前来源。用户明确要详单时才展开。'
  // Return bounded evidence, not every message or timestamp repeated per row.
  if (page.scanned > 12) {
    // Keep time and role. The full ref already identifies the conversation
    // for a targeted read; avoid repeating long turn IDs in the overview.
    const excerpts = page.sessions.reduce((n, r) => n + r.highlights.length, 0)
    const width = Math.min(180, Math.max(48, Math.floor(12000 / Math.max(1, excerpts))))
    const sessions = page.sessions.map(
      ({
        source,
        ref,
        title,
        workspace,
        sessionState,
        count,
        messages,
        firstRequestAt,
        middleRequest,
        latestRequestAt,
        highlights,
      }) => {
        const first = messages.find((m) => m.role === 'user')
        const last = messages.findLast((m) => m.role === 'assistant')
        const latest = messages.findLast((m) => m.role === 'user')
        return {
          source,
          ref,
          title,
          workspace: workspace?.slice(0, 160),
          sessionState,
          count,
          request: first && dailyExcerpt(first.text, 96),
          requestAt: firstRequestAt?.slice(11),
          middleRequest,
          latestRequest: latest !== first ? dailyExcerpt(latest.text, 96) : undefined,
          latestRequestAt: latest !== first ? latestRequestAt?.slice(11) : undefined,
          highlights: highlights.length
            ? highlights.map(({ ts, role, text }) => ({
                ts: ts.slice(11),
                role,
                text: dailyExcerpt(text, width),
              }))
            : undefined,
          reply: last && dailyExcerpt(last.text, 288),
          replyAt: last?.ts?.slice(11),
          awaitingReply: !!latest && (!last || messages.indexOf(latest) > messages.indexOf(last)),
        }
      },
    )
    return {
      ...page,
      sessions,
      partial: true,
      excerpt: true,
    }
  }
  const sessions = page.sessions.map((row) => {
    const first = row.messages.find((m) => m.role === 'user')
    const latest = row.messages.findLast((m) => m.role === 'user')
    const assistant = row.messages.findLast((m) => m.role === 'assistant')
    const selected = row.messages.filter((m) => m === first || m === assistant || m === latest)
    const messages = selected.map((m) => ({ ...m, text: dailyExcerpt(m.text, 180) }))
    return {
      ...row,
      messages,
      awaitingReply: !!latest && row.messages.at(-1) === latest,
      partial: row.partial || row.count > messages.length || selected.some((m) => m.text.length > 180),
    }
  })
  return { ...page, sessions, partial: page.partial || sessions.some((r) => r.partial) }
}
