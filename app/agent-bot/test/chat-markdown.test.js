import assert from 'node:assert/strict'
import test from 'node:test'
import { stripVTControlCharacters as strip } from 'node:util'
import width from 'string-width'
import { markdown, renderReply } from '../src/chat-markdown.js'

const md = [
  '# 今日进展',
  '',
  '> **已完成** *检查*，~~旧结论~~',
  '',
  '3. [证据](https://example.org)',
  '   - [x] `npm test`',
  '   - [ ] 复查',
  '',
  '```sh',
  '  echo "**原样**"',
  '```',
].join('\n')
const options = { tty: true, color: true, columns: 70 }

test('Markdown styles, quotes, task lists and literal fenced code work with and without color', () => {
  const rendered = renderReply({ reply: md }, 'today', options)
  assert.match(rendered, /\x1b\[1m/)
  const plain = strip(rendered)
  assert.equal(plain, markdown(md, { ...options, color: false }))
  assert.match(plain, /^今日进展\n─+/)
  assert.match(plain, /│ 已完成 检查，旧结论/)
  assert.match(plain, /3\. 证据 \(https:\/\/example.org\)\n   ☑ npm test\n   ☐ 复查/)
  assert.match(plain, /╭─ sh\n│   echo "\*\*原样\*\*"\n╰─/)
})

test('tables wrap by terminal cells, preserve alignment and stack on narrow terminals', () => {
  const source =
    '| 项目 | 内容 | 数量 |\n|:-|:-:|-:|\n| **中文** | ✅ 通过<br>第二行 | 42 |\n| CLI | `agent-bot-long-identifier` | 1 |'
  for (const columns of [32, 45, 88]) {
    const lines = markdown(source, { columns, color: true }).split('\n')
    const size = width(lines[0])
    assert.ok(size < columns && size > 24)
    assert.ok(lines.every((line) => width(line) === size))
    assert.match(strip(lines.join('\n')), /第二行/)
    assert.match(strip(lines.find((line) => line.includes('CLI'))), /│ +1 │$/)
  }
  const stacked = markdown(source, { columns: 24, color: false })
  assert.match(stacked, /项目  中文/)
  assert.match(stacked, /数量  42/)
  assert.ok(stacked.split('\n').every((line) => width(line) < 24))
})

test('TTY strips injected controls and formats commands while pipes preserve raw output', () => {
  const text = '**状态** \x1b[2J\x1b]52;c;ZGF0YQ==\x07正常'
  assert.equal(strip(renderReply({ reply: text }, '', options)), '状态 正常')
  assert.doesNotMatch(renderReply({ reply: text }, '', options), /\x1b\]|\x1b\[2J|\x07/)
  assert.equal(renderReply({ reply: md }, '', { tty: false }), md)
  const data = { machines: [{ machine: 'mac', online: true }] }
  assert.match(strip(renderReply(data, '/machines', options)), /^在线机器 1 \/ 1/)
  assert.equal(renderReply(data, '/machines', { tty: false }), JSON.stringify(data, null, 2))
  const raw = { plan: '**保留**' }
  assert.equal(renderReply(raw, '/send', options), JSON.stringify(raw, null, 2))
})
