import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { createServer } from 'node:http'
import { once } from 'node:events'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { cliSkill, readSession } from '../skills/oneagent/cli.js'
import assert from 'node:assert/strict'
import { lookup } from '../skills/oneagent/lookup.js'
import { Progress } from '../skills/oneagent/progress.js'
import { localTime } from '../src/fleet.js'
import { hash, makeGateway } from '../src/gateway.js'

const home = mkdtempSync(join(tmpdir(), 'skill-contract-'))
const uuid = '019abcef-1234-1234-abcd-123456789abc'
const ref = 'mac:codex:' + uuid
const ts = '2026-12-30T05:06:07Z'
const row = {
  machine: 'mac',
  native_id: uuid,
  engine: 'codex',
  cwd: '/repo',
  status: 'incomplete',
  incomplete_reason: 'input_required',
  started_at: ts,
  updated_at: ts,
  title: '调研智能体驱动的 K8S 运维平台',
  turn_id: 't1',
}
const events = Array.from({ length: 20 }, (_, i) => ({
  type: 'user',
  turn_id: 't' + i,
  text: i === 19 ? '工作台设计稿等待验收' : 'event ' + i,
  ts: i === 8 ? ts : i < 8 ? '2026-12-28T01:01:01Z' : '2027-01-01T01:01:01Z',
}))
const requests = []
const server = createServer((req, res) => {
  requests.push(req.method)
  const path = new URL(req.url, 'http://localhost').pathname
  res.setHeader('content-type', 'application/json')
  res.end(
    JSON.stringify(
      path.endsWith('/machines')
        ? [{ machine: 'mac', online: true }]
        : path.endsWith('/sessions')
          ? { sessions: [row] }
          : path.endsWith('/events')
            ? { events }
            : row,
    ),
  )
})
server.listen(0, '127.0.0.1')
await once(server, 'listening')
try {
  const url = 'http://127.0.0.1:' + server.address().port
  const dir = join(home, '.config', 'oneagent')
  mkdirSync(dir, { recursive: true })
  writeFileSync(join(dir, 'config.toml'), '[remote]\nenabled=true\nurl="' + url + '"\ntoken="mock"\n')
  const cli = cliSkill(
    process.argv[2] || fileURLToPath(new URL('../bin/oneagent', import.meta.url)),
    (file, args, opts) => promisify(execFile)(file, args, { ...opts, env: { ...opts.env, HOME: home } }),
    hash(url + '\0mock'),
  )
  assert.equal((await cli.machines())[0].online, true)
  assert.equal((await cli.sessions()).sessions[0].ref, ref)
  const sample = await cli.read(ref)
  assert.ok(sample.partial)
  assert.ok(!sample.messages.some((m) => m.turn === 't8'))
  if (process.argv[2]) {
    assert.equal(sample.next, 2)
    const recent = { query: 'event', role: 'user', tail: 'true', limit: '2' }
    const last = await cli.read(ref, recent)
    assert.deepEqual(
      last.messages.map((m) => m.index),
      [17, 18],
    )
    assert.equal(last.next, 2)
    assert.deepEqual(
      (await cli.read(ref, { ...recent, offset: last.next })).messages.map((m) => m.index),
      [15, 16],
    )
    const day = localTime(ts).slice(0, 10)
    const catalogue = await cli.activityCatalogue({ day })
    assert.equal(catalogue.candidate_only, true)
    assert.equal(catalogue.sessions[0].ref, ref)
    const users = await cli.read(ref, { day, role: 'user' })
    assert.equal(users.messages.length, 1)
    assert.equal(users.messages[0].index, 8)
    assert.equal((await cli.read(ref, { day, role: 'assistant' })).total, 0)
    assert.equal((await cli.sessions({ query: uuid.slice(0, 8) })).sessions[0].ref, ref)
  }
  const api = makeGateway({ url, token: 'mock' })
  api.skill = cli
  // A supplied new binary must pass natively. Only the bundled legacy
  // binary may rely on the scoped compatibility path in this fixture.
  const read = process.argv[2] ? cli.read : (ref, opts) => readSession(api, ref, opts)
  const middle = await read(ref, { query: 'event 8', turn: 't8', offset: '0', limit: '1', chars: '80' })
  assert.equal(middle.total, 1)
  assert.equal(middle.next, null)
  assert.equal(middle.messages[0].index, 8)
  assert.equal(middle.messages[0].text, 'event 8')
  const result = await lookup(api, null, { text: 'K8s Agent 工作台 如何了' }).sessions({
    query: 'K8s Agent 工作台',
  })
  assert.equal(result.sessions[0].match.by, 'title+body')
  assert.equal(result.evidence.next, 2)
  assert.equal(result.evidence.ref, ref)
  const data = await new Progress(api).activity({ day: localTime(ts).slice(0, 10), workspace: '/repo' })
  assert.deepEqual(
    data.sessions[0].messages.map((m) => m.turn),
    ['t8'],
  )
  assert.ok(requests.every((m) => m === 'GET'))
  console.log('CLI and scoped transcript OK. Read-only requests:', requests.length)
} finally {
  server.close()
}
