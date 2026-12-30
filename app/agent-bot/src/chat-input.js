import { PassThrough } from 'node:stream'
import { createInterface } from 'node:readline/promises'

// Readline normally treats every CR/LF in a paste as an independent Enter.
// Decode terminal paste boundaries before key handling, even across reads.
const start = '\x1b[200~'
const end = '\x1b[201~'
// Keep readline's editing/history buffer on a single visual line. On Node
// versions with multiline editing, assigning raw newlines can reorder lines.
const lineBreak = '↵\u2063'
export function decodeChatLine(line) {
  return line.replaceAll(lineBreak, '\n')
}
export function chatInput(input, output) {
  if (!input.isTTY) return createInterface({ input, output })
  const keys = new PassThrough()
  keys.setRawMode = (value) => input.setRawMode(value)
  const rl = createInterface({ input: keys, output, terminal: true })
  let buffer = '',
    pasting = false,
    timer
  function insert(text) {
    const value = text
      .replace(/\r\n?/g, '\n')
      .replace(/[\x00-\x08\x0b-\x1f\x7f]/g, '')
      .replaceAll('\n', lineBreak)
    rl.line = rl.line.slice(0, rl.cursor) + value + rl.line.slice(rl.cursor)
    rl.cursor += value.length
    rl.prompt(true)
  }
  function receive(chunk) {
    clearTimeout(timer)
    buffer += chunk
    while (buffer) {
      if (pasting) {
        const at = buffer.indexOf(end)
        if (at < 0) return
        insert(buffer.slice(0, at))
        buffer = buffer.slice(at + end.length)
        pasting = false
        continue
      }
      const at = buffer.indexOf(start)
      if (at >= 0) {
        if (at) keys.write(buffer.slice(0, at))
        pasting = true
        buffer = buffer.slice(at + start.length)
        continue
      }
      const esc = buffer.lastIndexOf('\x1b')
      if (esc >= 0 && start.startsWith(buffer.slice(esc))) {
        if (esc) keys.write(buffer.slice(0, esc))
        buffer = buffer.slice(esc)
        timer = setTimeout(() => {
          keys.write(buffer)
          buffer = ''
        }, 100)
        return
      }
      // Some terminals do not support bracketed paste. Keep interior
      // newlines within one input packet together in that case.
      if (/[\r\n][^\r\n]/.test(buffer) && !buffer.includes('\x1b')) insert(buffer)
      else keys.write(buffer)
      buffer = ''
    }
  }
  const eof = () => keys.end()
  const restore = () => output.write('\x1b[?2004l')
  output.write('\x1b[?2004h')
  input.setEncoding('utf8')
  input.on('data', receive)
  input.once('end', eof)
  process.once('exit', restore)
  rl.once('close', () => {
    clearTimeout(timer)
    input.off('data', receive)
    input.off('end', eof)
    input.pause()
    process.off('exit', restore)
    restore()
  })
  return rl
}
