import { createServer } from 'node:http'
import { timingSafeEqual } from 'node:crypto'
import { UserError, check } from './gateway.js'

export function server(bot, secret) {
  check(
    typeof secret === 'string' && /^[!-~]{32,}$/.test(secret),
    'BOT_SECRET 至少需要 32 个非空白 ASCII 字符',
  )
  const expected = Buffer.from('Bearer ' + secret)
  return createServer(async (req, res) => {
    function reply(status, payload) {
      res.writeHead(status, {
        'Content-Type': 'application/json; charset=utf-8',
        'Cache-Control': 'no-store',
      })
      res.end(JSON.stringify(payload))
    }
    try {
      const auth = Buffer.from(req.headers.authorization || '')
      if (auth.length !== expected.length || !timingSafeEqual(auth, expected))
        return reply(401, { error: 'unauthorized' })
      const url = new URL(req.url, 'http://localhost')
      function report(thread, id) {
        const data = bot.messageStatus(thread, id)
        if (!data) return reply(404, { error: 'message not found' })
        if (data.pending) res.setHeader('Retry-After', '2')
        return reply(data.pending ? 202 : 200, data)
      }
      if (req.method === 'GET' && url.pathname === '/messages')
        return report(url.searchParams.get('thread'), url.searchParams.get('id'))
      if (req.method === 'GET' && url.pathname === '/chat-status') {
        return reply(200, bot.chatStatus(url.searchParams.get('thread'), url.searchParams.get('last')))
      }
      if (req.method === 'GET' && url.pathname === '/notifications') {
        if (url.searchParams.get('latest') === '1')
          return reply(200, bot.engine.sql('SELECT coalesce(max(id),0) AS "after" FROM feed').get())
        return reply(200, { items: bot.notifications(Number(url.searchParams.get('after'))) })
      }
      if (req.method !== 'POST' || !['/messages', '/triggers'].includes(url.pathname))
        return reply(404, { error: 'not found' })
      const chunks = []
      let size = 0
      for await (const chunk of req) {
        size += chunk.length
        if (size > 40000) return reply(413, { error: 'message too long' })
        chunks.push(chunk)
      }
      const input = JSON.parse(Buffer.concat(chunks).toString())
      check(input && typeof input === 'object', '无效消息')
      if (url.pathname === '/triggers') {
        const event = bot.board.trigger({ ...input, source: 'http' })
        bot.board.pump()
        return reply(200, event)
      }
      // post validates and commits the inbox row synchronously before enqueueing.
      const work = bot.post(input)
      if (
        req.headers.prefer
          ?.toLowerCase()
          .split(',')
          .some((p) => p.trim() === 'respond-async')
      ) {
        Promise.resolve(work).catch(() => console.error('消息处理异常，请核对存储并恢复服务'))
        res.setHeader('Preference-Applied', 'respond-async')
        res.setHeader('Location', '/messages?' + new URLSearchParams({ thread: input.thread, id: input.id }))
        return report(input.thread, input.id)
      }
      const result = await work
      reply(result.pending ? 202 : 200, result)
    } catch (e) {
      if (e instanceof SyntaxError || e instanceof UserError) return reply(400, { error: e.message })
      reply(500, { error: 'internal error' })
    }
  })
}
