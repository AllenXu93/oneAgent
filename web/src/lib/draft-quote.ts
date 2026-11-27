export interface DraftQuote {
  source: string
  anchor: string
  text: string
  comment: string
}

export function composeQuotedMessage(quotes: DraftQuote[], text: string): string {
  let hasComment = false
  const blocks = quotes.map((quote) => {
    const block = quote.text.split('\n').map((line) => `> ${line}`).join('\n')
    const comment = quote.comment.trim()
    if (!comment) return block
    hasComment = true
    return `${block}\n\n评论：${comment}`
  })
  if (text.trim()) blocks.push(text.trim())
  else if (blocks.length && !hasComment) blocks.push('请只处理上面引用的内容。')
  return blocks.join('\n\n')
}
