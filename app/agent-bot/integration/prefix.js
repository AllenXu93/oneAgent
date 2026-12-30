// Only synthetic data crosses the loopback socket. Compare serialized requests
// received by an HTTP server, before any response is converted by Pi.
import { createServer } from 'node:http'
import { once } from 'node:events'
import { DatabaseSync } from 'node:sqlite'
import { performance } from 'node:perf_hooks'
import { pathToFileURL } from 'node:url'
import { Harness } from '../src/harness/index.js'
import { chatModel } from '../src/model-file.js'

export function usage(u) {
  return {
    input: u?.prompt_tokens ?? null,
    cacheRead: u?.prompt_tokens_details?.cached_tokens ?? u?.prompt_cache_hit_tokens ?? null,
    cacheWrite: u?.cache_creation_input_tokens ?? null,
    cost: u?.cost ?? null,
  }
}
function common(a, b) {
  let i = 0
  while (i < a.length && a[i] === b[i]) i++
  return i
}

export async function probe() {
  const requests = []
  const server = createServer(async (req, res) => {
    const bytes = []
    for await (const chunk of req) bytes.push(chunk)
    requests.push(Buffer.concat(bytes))
    const chunk = {
      id: 'probe',
      object: 'chat.completion.chunk',
      model: 'probe',
      choices: [{ index: 0, delta: { role: 'assistant', content: 'ok' }, finish_reason: 'stop' }],
    }
    res.writeHead(200, { 'content-type': 'text/event-stream' })
    res.end('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n')
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const metrics = []
  const model = chatModel(
    { model: 'probe', url: 'http://127.0.0.1:' + server.address().port + '/v1', key: 'offline' },
    async (url, init) => {
      const start = performance.now()
      const response = await fetch(url, init)
      const info = { ...usage(), firstTokenMs: null }
      metrics.push(info)
      let buffer = ''
      const decoder = new TextDecoder()
      const stream = response.body.pipeThrough(
        new TransformStream({
          transform(chunk, controller) {
            buffer += decoder.decode(chunk, { stream: true })
            const lines = buffer.split('\n')
            buffer = lines.pop()
            for (const line of lines) {
              if (!line.startsWith('data: {')) continue
              const data = JSON.parse(line.slice(6))
              if (data.choices?.[0]?.delta?.content && info.firstTokenMs == null)
                info.firstTokenMs = Math.round(performance.now() - start)
              if (data.usage) Object.assign(info, usage(data.usage))
            }
            controller.enqueue(chunk)
          },
        }),
      )
      return new Response(stream, { headers: response.headers, status: response.status })
    },
  )
  const cases = ['cold', 'repeat', 'fork1', 'fork2', 'spawn']
  try {
    const db = new DatabaseSync(':memory:')
    try {
      const h = new Harness({ db, model: () => model, config: { concurrency: 1 } })
      const seed = [
        { role: 'user', timestamp: 1, content: [{ type: 'text', text: 'synthetic history '.repeat(250) }] },
        {
          role: 'assistant',
          timestamp: 2,
          content: [{ type: 'text', text: 'seed reply' }],
          model: model.model.id,
          provider: model.model.provider,
          api: model.model.api,
          usage: { input: 0, output: 0, totalTokens: 0, cacheRead: 0, cacheWrite: 0, cost: {} },
          stopReason: 'stop',
        },
      ]
      for (const thread of ['a', 'b', 'origin']) h.sessions.commit(thread, 'main', 'seed', seed)
      for (const thread of ['a', 'b']) await h.turn({ thread, text: 'inspect' })
      for (const name of cases.slice(2)) {
        h.agents.start(
          'origin',
          'prompt',
          name,
          { goal: name, context: name === 'spawn' ? 'spawn' : 'fork' },
          'inspect',
        )
        await h.board.drain()
      }
    } finally {
      db.close()
    }
    const rows = requests.map((req) => JSON.parse(req.toString()))
    return cases.map((name, i) => ({
      name,
      wirePrefixBytes: common(requests[0], requests[i]),
      messagePrefixBytes: common(
        Buffer.from(JSON.stringify(rows[0].messages)),
        Buffer.from(JSON.stringify(rows[i].messages)),
      ),
      sameTools: JSON.stringify(rows[0].tools) === JSON.stringify(rows[i].tools),
      sameSystem: JSON.stringify(rows[0].messages[0]) === JSON.stringify(rows[i].messages[0]),
      inherited: JSON.stringify(rows[i]).includes('synthetic history'),
      ...metrics[i],
    }))
  } finally {
    server.close()
    server.closeAllConnections()
  }
}
if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) console.table(await probe())
