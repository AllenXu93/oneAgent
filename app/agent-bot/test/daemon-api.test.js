import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { daemonAPI } from '../src/daemon-api.js'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'

test('daemon queries remain scoped across two concurrent background monitor cycles', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'oa-api-'))
  const socket = join(dir, 'api.sock')
  const seen = []
  const server = createServer(async (req, res) => {
    let body = ''
    for await (const chunk of req) body += chunk
    if (req.url === '/fleet/turn-completions') return res.end('{"items":[],"next":1}')
    const { cwd, all } = JSON.parse(body)
    seen.push([cwd, all])
    res.end('{"sessions":[]}')
  })
  t.after(() => { server.close(); rmSync(dir, {recursive: true, force: true}) })
  await new Promise((resolve, reject) => server.once('error', reject).listen(socket, resolve))
  const api = daemonAPI(socket)
  const bot = new Bot({api, shared: true})
  api.attach(bot)
  t.after(() => bot.db.close())
  const request = assistant(bot, { name:'test', enabled:true, read: () => ({model:'k3'}) })
  const create = cwd => request({op:'create', host_id:'mini', id:'request-'+cwd, cwd:'/'+cwd}).thread_id
  const a = create('a'), b = create('b')
  await assert.rejects(api.sessions(), /缺少助理工作目录绑定/)
  for (let i=0;i<2;i++) {
    await Promise.all([a,b].map(id => bot.events.monitors.boundedScan(id, 'completions', '')))
  }
  assert.deepEqual(seen.sort(), [['/a',false],['/a',false],['/b',false],['/b',false]])
})
