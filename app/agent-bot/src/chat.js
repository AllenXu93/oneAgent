import { spawn } from 'node:child_process'
import { setTimeout as delay } from 'node:timers/promises'
import { connect } from 'node:net'
import { chatInput, decodeChatLine } from './chat-input.js'
import { renderReply } from './chat-markdown.js'
import { randomUUID } from 'node:crypto'

if (process.env.BOT_ASSISTANT_SOCKET) throw Error('共享助理请用 oneAgent 访问，本地聊天请使用独立配置')
let thread = 'local.cli'
const port = Number(process.env.PORT || 7811)
const secret = process.env.BOT_SECRET
if (!secret || !Number.isInteger(port) || port < 1 || port > 65535) {
  console.error('请检查 .env 的 BOT_SECRET 和 PORT')
  process.exit(1)
}
async function status(room, last = null) {
  const params = new URLSearchParams({ thread: room })
  if (last !== null) params.set('last', last)
  const res = await fetch('http://127.0.0.1:' + port + '/chat-status?' + params, {
    redirect: 'error',
    headers: { authorization: 'Bearer ' + secret },
    signal: AbortSignal.timeout(3000),
  })
  if (res.status === 404) return { reply: '当前服务为旧版，需重新启动服务才能查询进度和历史回复。' }
  if (!res.ok) throw Error('HTTP ' + res.status)
  return res.json()
}
function describe(data) {
  if (data.reply) {
    const reply = renderReply(data)
    return data.seq ? '助理 #' + data.seq + (reply.includes('\n') ? '\n' : ' · ') + reply : reply
  }
  const [current, ...queue] = data.pending
  const latest = data.latest ? '最近回复 #' + data.latest + '，输入 /last 查看。' : ''
  return (
    (current
      ? '#' + current.seq + ' ' + current.stage + (queue.length ? '，另有 ' + queue.length + ' 条排队' : '')
      : '没有进行中的消息。') +
    ' ' +
    latest
  )
}
const inspectCommand = (text) => text === '/status' || /^\/last(?:\s|$)/.test(text)
async function send(text, room = thread, report) {
  if (inspectCommand(text))
    return describe(await status(room, text === '/status' ? null : text.slice(5).trim()))
  const id = randomUUID()
  const url = 'http://127.0.0.1:' + port + '/messages'
  const headers = { authorization: 'Bearer ' + secret }
  const r = await fetch(url, {
    method: 'POST',
    redirect: 'error',
    headers: { ...headers, 'content-type': 'application/json', ...(report && { prefer: 'respond-async' }) },
    body: JSON.stringify({ id, thread: room, text }),
  })
  if (!r.ok) throw Error('HTTP ' + r.status)
  let data = await r.json()
  if (r.headers.get('Preference-Applied') === 'respond-async') {
    const query = new URLSearchParams({ thread: room, id })
    const start = Date.now()
    let previous
    while (data.pending) {
      const stage = '#' + data.seq + ' ' + data.stage + (data.ahead ? '，前面还有 ' + data.ahead + ' 条' : '')
      const elapsed = Math.floor((Date.now() - start) / 1000)
      const marker = stage + ' ' + Math.floor(elapsed / 10)
      if (previous !== marker) report('⌛ ' + stage + ' · ' + elapsed + ' 秒')
      previous = marker
      await delay(elapsed === 0 && !data.ahead && data.status === 'queued' ? 250 : 2000)
      const poll = await fetch(url + '?' + query, {
        headers,
        redirect: 'error',
        signal: AbortSignal.timeout(5000),
      })
      if (!poll.ok) throw Error('HTTP ' + poll.status)
      data = await poll.json()
    }
    data = data.result
  }
  return renderReply(data, text)
}
async function chat() {
  const arg = process.argv.slice(2).join(' ').trim()
  if (arg) return console.log(await send(arg))
  console.log(
    'agent-bot · 粘贴后按回车整段发送 · /status 进度 · /last 最近回复 · /switch 名称 切换会话 · /help 帮助 · /exit 退出',
  )
  let rl
  let sequence = 0
  const print = (value) => {
    if (!rl.closed) {
      process.stdout.cursorTo?.(0)
      process.stdout.clearLine?.(0)
    }
    console.log(value)
    if (!rl.closed) rl.prompt(true)
  }
  const pending = new Set()
  const notices = async (after) => {
    const r = await fetch(
      'http://127.0.0.1:' + port + '/notifications?' + (after == null ? 'latest=1' : 'after=' + after),
      {
        redirect: 'error',
        headers: { authorization: 'Bearer ' + secret },
        signal: AbortSignal.timeout(3000),
      },
    )
    if (!r.ok) throw Error('HTTP ' + r.status)
    return r.json()
  }
  let cursor,
    timer,
    polling = false
  if (process.stdin.isTTY) {
    try {
      cursor = (await notices()).after
    } catch {
      console.error('通知暂不可用')
    }
    timer = setInterval(async () => {
      if (polling) return
      polling = true
      try {
        const data = await notices(cursor)
        if (cursor == null) {
          cursor = data.after
          return
        }
        for (const item of data.items) {
          cursor = item.id
          if (item.thread !== thread) continue
          const reply = renderReply(item)
          print('通知' + (reply.includes('\n') ? '\n' : ' · ') + reply)
        }
      } catch {
        /* resume from the last received event */
      } finally {
        polling = false
      }
    }, 2000)
  }
  rl = chatInput(process.stdin, process.stdout)
  try {
    rl.setPrompt('你 > ')
    rl.prompt()
    for await (const line of rl) {
      const text = (process.stdin.isTTY ? decodeChatLine(line) : line).trim()
      if (text === '/exit') break
      if (/^\/switch(?:\s|$)/.test(text)) {
        const name = text.slice(7).trim()
        if (!/^[a-zA-Z0-9_.-]{0,80}$/.test(name)) console.log('请使用英文、数字、点、下划线或连字符')
        else {
          thread = name ? 'local.cli.' + name : 'local.cli'
          rl.setPrompt((name || '你') + ' > ')
        }
      } else if (text && process.stdin.isTTY) {
        const room = thread
        const label = '[' + ++sequence + '] '
        const show = (answer) => {
          const prefix = label + (room === thread ? '' : '[' + room + '] ')
          print(prefix.trimEnd() + (answer.includes('\n') ? '\n' : ' ') + answer)
        }
        if (!inspectCommand(text))
          console.log(label + '发送中 · ' + text.split('\n').length + ' 行 · 可继续输入')
        const job = send(text, room, show)
          .then(show)
          .catch((err) =>
            print(
              label +
                '请求失败 ' +
                (err.message.startsWith('HTTP') ? err.message : '') +
                '，可用 /status 或 /last 核对。',
            ),
          )
          .finally(() => pending.delete(job))
        pending.add(job)
      } else if (text) console.log(await send(text))
      rl.prompt()
    }
  } finally {
    clearInterval(timer)
    rl.close()
    if (pending.size) console.log('正在等待已发送的消息完成…')
    await Promise.all(pending)
  }
}
let child
async function ensureService() {
  const running = await new Promise((resolve, reject) => {
    const socket = connect(port, '127.0.0.1')
    socket.once('connect', () => {
      socket.destroy()
      resolve(true)
    })
    socket.once('error', (err) => (err.code === 'ECONNREFUSED' ? resolve(false) : reject(err)))
  })
  if (running) return
  if (process.env.BOT_CONTROL === '1') throw Error('控制模式请先单独启动 npm run start:local')
  console.error('正在启动临时只读服务，退出聊天时自动关闭…')
  const local = !process.env.ONEAGENT_TOKEN
  child = spawn(
    local ? 'python3' : process.execPath,
    local ? ['-I', 'src/start-local.py'] : ['src/main.js'],
    { stdio: ['ignore', 2, 2, 'ipc'], env: { ...process.env, BOT_CONTROL: '0' } },
  )
  await new Promise((resolve, reject) => {
    child.once('error', reject)
    child.once('exit', () => reject(Error('服务启动失败，请查看上面的错误')))
    child.once('message', (message) => (message === 'ready' ? resolve() : reject(Error('启动异常'))))
  })
}

try {
  await ensureService()
  await chat()
} catch (err) {
  console.error('agent-bot', err.cause?.code || err.message)
  process.exitCode = 1
} finally {
  if (child && child.exitCode === null) child.kill()
}
