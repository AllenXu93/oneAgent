import { readSession } from './cli.js'
import { readResult, uuidPrefix } from '../../src/session-read.js'
import { identity } from './progress.js'

const intent =
  /如何|怎么样|咋样|进[展度]|成果|结果|到哪|做了什么|完成|做完|好了[吗没]|状态|卡[在住]|阻塞|最新情况|progress|status|outcome/i
const skip =
  /只(?:看|查|列|要)(?:一下)?(?:会话)?(?:列表|标题|状态|元数据)|(?:别|不要|不用|禁止).{0,6}(?:读|正文|内容|消息)/
const compact = (value) =>
  value
    .normalize('NFKC')
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]/gu, '')
const idQuery = /^[a-f\d]{8}[a-f\d-]{0,28}$/i
const subject = (value) =>
  value
    .trim()
    .replace(/^(?:请|帮我|给我|看看|看下|看一下|查一下|查查|查询|关于|会话|项目|\s)+/, '')
    .replace(
      /(?:\s|的|这个|那个|项目|会话|现在|最近|目前|最新|进展|进度|成果|结果|状态|如何|怎么样|咋样|情况|到哪|了|呢|吗|[?？。！!，,])+$/,
      '',
    )
    .replace(/^[“「《"']|[”」》"']$/g, '')
    .trim()

function match(row, query, terms) {
  const id = row.ref?.split(':').at(-1)
  const title = compact(row.title || '')
  if (row.ref === query || id === query) return { by: 'id', confidence: 'high' }
  if (uuidPrefix(query, id)) return { by: 'uuid-prefix', confidence: 'high' }
  const target = compact(query)
  const found = terms.filter((t) => title.includes(compact(t)))
  if (target && title === target) return { by: 'title', confidence: 'high' }
  if (
    !idQuery.test(query) &&
    !query.includes(':') &&
    ((target.length >= 3 && title.includes(target)) || (terms.length > 1 && found.length === terms.length))
  )
    return { by: 'keywords', confidence: 'high', terms: found }
  return { by: 'candidate', confidence: 'low', terms: found }
}

const distinctive = (term) => !/^(agent|codex|会话|项目|查询|工作|进度|进展)$/i.test(term)

function corroborate(row, terms, evidence) {
  // A single weak title is a reason to check the transcript, not a selection.
  // Require a different, non-generic part of the requested title in the body.
  const missing = terms.filter((t) => distinctive(t) && !row.match.terms.includes(t))
  if (!missing.length) return false
  const body = evidence.messages.map((m) => compact(m.text))
  if (!missing.every((term) => body.some((message) => message.includes(compact(term))))) return false
  row.match = { ...row.match, by: 'title+body', confidence: 'high', bodyTerms: missing }
  return true
}

// A growing conversation pushes the original decision out of the tail.
// Probe only the unconfirmed topic terms of one candidate. Preserve the
// original cursor and latest messages, never send a full transcript.
async function checkMiddle(api, meta, row, terms, evidence) {
  if (corroborate(row, terms, evidence)) return true
  if (!evidence.partial) return false
  const missing = terms.filter(
    (t) =>
      distinctive(t) &&
      !row.match.terms.includes(t) &&
      !evidence.messages.some((m) => compact(m.text).includes(compact(t))),
  )
  if (!missing.length || missing.length > 2) return false
  meta.progress?.('首尾节选不足，正在检索会话正文')
  evidence.searches = []
  for (const query of missing) {
    const search = { count: 0 }
    evidence.searches.push(search)
    try {
      const page = await readSession(api, row.ref, { query, limit: 8, chars: 500 })
      if (page.ref !== row.ref || !Array.isArray(page.messages)) throw new Error()
      const matches = readResult(page, { query, chars: 500 }).messages.filter(
        (m) =>
          Number.isSafeInteger(m.index) &&
          m.index >= 0 &&
          ['assistant', 'user'].includes(m.role) &&
          compact(m.text).includes(compact(query)),
      )
      search.count = matches.length
      if (!matches.length) return false
      // Preserve both a deliverable and the latest matching discussion.
      const artifact = matches.findLast(
        (m) => m.role === 'assistant' && /(?:\]\(|\.(?:md|pdf|yaml|json|html)\b)/i.test(m.text),
      )
      for (const m of new Set([artifact || matches[0], matches.at(-1)])) {
        const old = evidence.messages.findIndex((item) => item.index === m.index)
        if (old < 0) evidence.messages.push(m)
        else evidence.messages[old] = m
      }
      evidence.messages.sort((a, b) => a.index - b.index)
    } catch {
      search.failed = true
      return false
    }
  }
  return corroborate(row, terms, evidence)
}

function incomplete(page) {
  return !!(page.partial || page.next != null || page.total > page.sessions.length || Number(page.offset) > 0)
}

export function lookup(api, fleet, meta) {
  const known = new Set()
  const { text = '' } = meta
  const progress = intent.test(text) && !skip.test(text)
  const topic = subject(text)
  const refs = [...new Set(text.match(/[a-z0-9_.@-]+(?::[a-z0-9_.@-]+)*:[\w-]+:[a-z0-9_.@~-]+/gi) || [])]
  const specific =
    topic.length <= 80 &&
    /^[\p{L}\d\s_.+-]+$/u.test(topic) &&
    /[a-z\d]/i.test(topic) &&
    !/今天|今日|哪些|所有|全部|这几个|各个|做了什么|workspace/i.test(topic)
  const search = (options) => (fleet || api.skill || api).sessions(options)

  async function sessions(options) {
    const raw = options.query?.trim() || (progress && refs.length === 1 ? refs[0] : '')
    let query = raw.includes(':') ? raw : subject(raw) || raw
    // Recover the full title when the model sent only one of its words.
    if (
      progress &&
      specific &&
      !idQuery.test(query) &&
      !query.includes(':') &&
      compact(topic).includes(compact(query)) &&
      (!query || compact(topic).length > compact(query).length)
    )
      query = topic
    const terms = [...new Set(query.match(/[a-z\d]+|[\p{Script=Han}]+/giu) || [])].filter(
      (t) => t.length >= 2,
    )
    // Default only an unfiltered listing to today's updates. Search and
    // explicit filters keep their scope, including when continuing a page.
    const allDates = options.day === 'all'
    if (allDates) options = { ...options, day: undefined }
    else if (
      !query &&
      !options.day &&
      !options.target &&
      !options.machine &&
      !options.engine &&
      !options.status &&
      !options.archived &&
      !options.workspace &&
      !options.cwd
    )
      options = { ...options, day: 'today' }
    let page = await search({ ...options, ...(query && { query }) })
    let searched = query
    if (!page.sessions.length && !page.partial && page.next == null && !page.total && query) {
      if (idQuery.test(query) && api.skill && api.sessions) {
        // Older CLIs only match complete native IDs.
        page = await api.sessions({ ...options, query })
      } else if (!idQuery.test(query) && !query.includes(':')) {
        const keys = terms.filter((t) => t !== query && distinctive(t))
        for (const key of keys.slice(0, 2)) {
          searched = key
          page = await search({ ...options, query: key })
          if (page.sessions.length || incomplete(page)) break
        }
      }
    }
    // A keyword like K8s may match years of history. For a progress
    // request only, try one bounded recency filter before asking the user.
    // Never infer identity from recency. Still require body corroboration.
    if (
      progress &&
      specific &&
      !allDates &&
      searched !== query &&
      page.total > 1 &&
      !page.partial &&
      !options.day &&
      !Number(options.offset) &&
      !/昨|上周|上月|去年|以前|之前|前天|[年月日]|\d{4}-\d{2}/.test(text) &&
      terms.filter(distinctive).length >= 2 &&
      !page.sessions.some((row) => match(row, query, terms).confidence === 'high')
    ) {
      const recent = await search({ ...options, query: searched, day: 'today', basis: 'updated' })
      if (recent.total === 1 && recent.sessions.length === 1 && !incomplete(recent)) {
        page = { ...recent, narrowedFrom: page.total, scope: '仅核对今天更新的唯一候选，不代表全部历史' }
      }
    }
    const result = { ...page }
    delete result.evidence
    for (const row of page.sessions) if (row.ref) known.add(row.ref)
    if (!query) return result
    result.searched = searched
    result.sessions = page.sessions.map((row) => ({ ...row, match: match(row, query, terms) }))
    const hits = result.sessions.filter((row) => row.ref && row.match.confidence === 'high')
    const exact = hits.filter((r) => r.match.by === 'id' || r.match.by === 'title')
    const candidate = result.sessions.length === 1 && result.sessions[0]
    const verify =
      !hits.length &&
      candidate?.ref &&
      !idQuery.test(query) &&
      !query.includes(':') &&
      candidate.match.terms.some(distinctive) &&
      terms.some((t) => distinctive(t) && !candidate.match.terms.includes(t))
    const explicit = refs.length === 1 && hits.find((row) => row.ref === refs[0])
    const best =
      explicit || (exact.length === 1 ? exact[0] : hits.length === 1 ? hits[0] : verify ? candidate : null)
    if (verify) result.needsConfirmation = true
    if (!best || ((incomplete(page) || Number(options.offset)) && best.ref !== query && !explicit)) {
      if (result.sessions.length) result.needsConfirmation = true
      return result
    }
    if (!progress || best.evidence || options.brief === 'true') return result
    identity(best.ref)
    meta.progress?.(verify ? '找到候选会话，正在核对正文' : '已定位会话，正在核对正文')
    if (!meta.child) fleet?.observeRead?.(meta, result, best.ref)
    try {
      const data = await readSession(api, best.ref, { chars: 600 })
      if (data.ref !== best.ref || !Array.isArray(data.messages)) throw new Error()
      const messages =
        data.messages.length <= 8 ? data.messages : [...data.messages.slice(0, 2), ...data.messages.slice(-6)]
      result.evidence = readResult(
        {
          ref: best.ref,
          status: data.status,
          timezone: data.timezone,
          partial: data.partial || data.messages.length > messages.length,
          total: data.total ?? data.messageCount,
          next: data.next,
          messages,
        },
        { chars: 600 },
      )
      if (verify && (await checkMiddle(api, meta, best, terms, result.evidence)))
        delete result.needsConfirmation
    } catch {
      result.evidence = { ref: best.ref, partial: true, error: '未读到正文，无法确认实际进展' }
    }
    return result
  }

  async function read({ ref, ...options }) {
    const id = ref.split(':').at(-1)
    const digits = id.replaceAll('-', '')
    const looksShort = digits.length >= 8 && digits.length < 32
    const padded = !text.includes(ref) && /0{6,}$/.test(digits)
    if (!ref.includes(':') || (!known.has(ref) && /^[0-9a-f]+$/i.test(digits) && (looksShort || padded)))
      return { error: '请用 sessions 查询至少 8 位 UUID 前缀，使用列表原始完整 ref，禁止补零或猜测' }
    identity(ref)
    return readSession(api, ref, options)
  }
  return { sessions, read }
}
