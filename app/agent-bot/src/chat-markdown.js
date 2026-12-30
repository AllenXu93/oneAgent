import { stripVTControlCharacters } from 'node:util'
import { marked } from 'marked'
import width from 'string-width'
import wrap from 'wrap-ansi'
import { display } from './format.js'

// Replies include untrusted transcripts. Only the renderer may emit terminal controls.
const clean = (text) =>
  stripVTControlCharacters(text.replace(/\r\n?/g, '\n')).replace(/[\x00-\x08\x0b-\x1f\x7f-\x9f]/g, '')
const fit = (text, cols) => wrap(text, Math.max(2, cols), { hard: true, trim: false })
const indent = (text, prefix, continuation = prefix) => prefix + text.replaceAll('\n', '\n' + continuation)

function table(token, cols, inline, bold, dim) {
  const rows = [token.header, ...token.rows].map((row) => row.map((cell) => inline(cell.tokens)))
  const [header, ...body] = rows
  const available = cols - 3 * header.length - 1
  if (available < 6 * header.length) {
    // Stacked fields keep wide tables readable on narrow screens.
    return (body.length ? body : [header])
      .map((row) =>
        row.map((value, i) => fit(bold(header[i]) + (body.length ? '  ' + value : ''), cols)).join('\n'),
      )
      .join('\n\n')
  }
  const sizes = header.map(() => 2)
  for (const row of rows)
    row.forEach((cell, i) => {
      for (const line of cell.split('\n')) sizes[i] = Math.max(sizes[i], width(line))
    })
  // Share space equally among long columns after fitting short ones.
  let free = available
  const shortest = sizes.map((_, i) => i).sort((a, b) => sizes[a] - sizes[b])
  shortest.forEach((col, i) => {
    sizes[col] = Math.min(sizes[col], Math.floor(free / (sizes.length - i)))
    free -= sizes[col]
  })
  const rule = (a, b, c) => dim(a + sizes.map((n) => '─'.repeat(n + 2)).join(b) + c)
  const lines = [rule('╭', '┬', '╮')]
  for (const row of rows) {
    const cells = row.map((value, i) => fit(value, sizes[i]).split('\n'))
    const height = Math.max(...cells.map((cell) => cell.length))
    for (let line = 0; line < height; line++) {
      const fields = cells.map((cell, i) => {
        const value = cell[line] || ''
        const gap = Math.max(0, sizes[i] - width(value))
        const left = token.align[i] === 'right' ? gap : token.align[i] === 'center' ? Math.floor(gap / 2) : 0
        return ' '.repeat(left) + (row === header ? bold(value) : value) + ' '.repeat(gap - left)
      })
      lines.push(dim('│') + ' ' + fields.join(' ' + dim('│') + ' ') + ' ' + dim('│'))
    }
    if (row === header && body.length) lines.push(rule('├', '┼', '┤'))
  }
  lines.push(rule('╰', '┴', '╯'))
  return lines.join('\n')
}

export function markdown(
  source,
  {
    columns = process.stdout.columns || 88,
    color = !process.env.NO_COLOR && process.env.TERM !== 'dumb',
  } = {},
) {
  const text = clean(source)
  const style = (open, close) => (value) => {
    if (!color || !value) return value
    const start = '\x1b[' + open + 'm',
      end = '\x1b[' + close + 'm'
    return start + value.replaceAll(end, end + start) + end
  }
  const bold = style(1, 22),
    dim = style(2, 22),
    accent = style(36, 39),
    code = style(33, 39)
  const italic = style(3, 23),
    strike = style(9, 29),
    underline = style(4, 24)
  function inline(tokens) {
    return tokens
      .map((t) => {
        const value = t.tokens ? inline(t.tokens) : (t.text ?? t.raw)
        switch (t.type) {
          case 'checkbox':
            return ''
          case 'strong':
            return bold(value)
          case 'em':
            return italic(value)
          case 'del':
            return strike(value)
          case 'codespan':
            return code(t.text)
          case 'br':
            return '\n'
          case 'html':
            return /^<br\s*\/?>$/i.test(value) ? '\n' : value
          case 'link':
          case 'image': {
            const label = value || t.href
            const url = label === t.href ? '' : ' (' + t.href + ')'
            return underline(accent(label)) + url
          }
          default:
            return value
        }
      })
      .join('')
  }
  function blocks(tokens, cols) {
    const out = []
    for (const t of tokens) {
      switch (t.type) {
        case 'space':
          if (out.length) out.push('')
          break
        case 'def':
        case 'checkbox':
          break
        case 'heading': {
          if (out.length && out.at(-1)) out.push('')
          const title = fit(inline(t.tokens), cols)
          out.push(bold(t.depth <= 2 ? accent(title) : title))
          if (t.depth === 1) out.push(dim('─'.repeat(Math.min(cols, width(title)))))
          break
        }
        case 'hr':
          out.push(dim('─'.repeat(Math.min(cols, 64))))
          break
        case 'blockquote':
          out.push(indent(blocks(t.tokens, cols - 2), dim('│ ')))
          break
        case 'code': {
          const lang = t.lang?.split(/\s/)[0]
          out.push(dim(lang ? '╭─ ' + lang : '╭─'))
          out.push(indent(code(t.text), dim('│ ')))
          out.push(dim('╰─'))
          break
        }
        case 'list':
          t.items.forEach((item, i) => {
            const bullet = item.task ? (item.checked ? '☑ ' : '☐ ') : t.ordered ? t.start + i + '. ' : '• '
            const n = width(bullet)
            out.push(indent(blocks(item.tokens, cols - n), accent(bullet), ' '.repeat(n)))
          })
          break
        case 'table':
          out.push(table(t, cols, inline, bold, dim))
          if (t.raw.endsWith('\n\n') && t !== tokens.at(-1)) out.push('')
          break
        default:
          out.push(fit(t.tokens ? inline(t.tokens) : (t.text ?? t.raw), cols))
      }
    }
    return out.join('\n')
  }
  try {
    return blocks(marked.lexer(text), Math.max(12, columns - 1))
  } catch {
    // Malformed or deeply nested Markdown should not hide a completed reply.
    return text
  }
}

export function renderReply(data, question = '', { tty = process.stdout.isTTY, ...opts } = {}) {
  const raw = data.reply || data.error || JSON.stringify(data, null, 2)
  if (!tty) return raw
  // Preserve unformatted JSON for commands without a dedicated display form.
  const value = question || (data.watch && data.state) ? display(data, question) : raw
  return value === raw && !data.reply && !data.error ? clean(raw) : markdown(value, opts)
}
