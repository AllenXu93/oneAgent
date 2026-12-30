import { isAbsolute } from 'node:path'
import { Client } from '@modelcontextprotocol/sdk/client/index.js'
import { StdioClientTransport } from '@modelcontextprotocol/sdk/client/stdio.js'
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js'
import { check } from '../errors.js'

const safe = /^[A-Za-z0-9_-]{1,48}$/
function transport(s) {
  if (s.command) return new StdioClientTransport({ command: s.command, args: s.args || [], stderr: 'ignore' })
  return new StreamableHTTPClientTransport(new URL(s.url), { requestInit: { redirect: 'error' } })
}

// One session per model run. No cross-thread current directory, credentials,
// server state or resource catalogue. Explicitly exposed tools only.
export class MCP {
  constructor(servers = {}) {
    this.servers = Object.entries(servers)
    for (const [name, s] of this.servers) {
      check(
        safe.test(name) &&
          !!s.command !== !!s.url &&
          Array.isArray(s.tools) &&
          s.tools.length &&
          s.tools.every(
            (t) => typeof t === 'string' && safe.test(t) && ('mcp__' + name + '__' + t).length <= 64,
          ) &&
          (!s.background || (Array.isArray(s.background) && s.background.every((t) => s.tools.includes(t)))),
        'MCP 需要合法名称、唯一连接方式和允许的工具列表',
      )
      if (s.command)
        check(
          isAbsolute(s.command) &&
            (!s.args || (Array.isArray(s.args) && s.args.every((a) => typeof a === 'string'))),
          'MCP 命令需要绝对路径',
        )
      else {
        const url = new URL(s.url)
        check(
          !url.username &&
            !url.password &&
            !url.hash &&
            !url.search &&
            (url.protocol === 'https:' ||
              (url.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(url.hostname))),
          'MCP 需要 HTTPS 或本机回环地址',
        )
      }
    }
  }
  async open(background, signal) {
    const clients = [],
      tools = [],
      failures = []
    async function close() {
      await Promise.allSettled(clients.map((c) => c.close()))
    }
    await Promise.all(
      this.servers.map(async ([name, s]) => {
        const allow = background ? s.background || [] : s.tools
        if (!allow.length) return
        const client = new Client({ name: 'pi-task-harness', version: '1.0.0' })
        clients.push(client)
        try {
          const limit = AbortSignal.timeout(12000)
          const opts = { timeout: 10000, signal: signal ? AbortSignal.any([limit, signal]) : limit }
          await client.connect(transport(s), opts)
          const available = new Map()
          let cursor
          do {
            const page = await client.listTools(cursor ? { cursor } : {}, opts)
            for (const t of page.tools) if (allow.includes(t.name)) available.set(t.name, t)
            cursor = page.nextCursor
          } while (cursor && available.size < allow.length && !opts.signal.aborted)
          for (const t of available.values()) {
            const id = 'mcp__' + name + '__' + t.name
            tools.push({
              name: id,
              label: id,
              description: (t.description || t.name).slice(0, 1000),
              parameters: t.inputSchema,
              async execute(_id, args, abort) {
                try {
                  const r = await client.callTool({ name: t.name, arguments: args }, undefined, {
                    timeout: 30000,
                    signal: abort,
                  })
                  if (r.isError) throw Error()
                  const text =
                    r.structuredContent == null
                      ? r.content
                          .filter((c) => c.type === 'text')
                          .map((c) => c.text)
                          .join('\n')
                      : JSON.stringify(r.structuredContent)
                  return {
                    content: [
                      {
                        type: 'text',
                        text: text.slice(0, 16000) + (text.length > 16000 ? '\n[truncated]' : ''),
                      },
                    ],
                    details: {},
                  }
                } catch {
                  throw new Error('MCP 工具调用未成功，不要假定动作已完成')
                }
              },
            })
          }
          if (available.size !== new Set(allow).size) failures.push(name)
        } catch {
          failures.push(name)
          await client.close().catch(() => {})
        }
      }),
    )
    return { tools: tools.sort((a, b) => a.name.localeCompare(b.name)), failures, close }
  }
}
