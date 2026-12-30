export function excerpt(text, size) {
  if (text.length <= size) return text
  const tail = Math.floor(size / 3)
  return (
    text.slice(0, size - tail - 3).replace(/[\uD800-\uDBFF]$/, '') +
    ' … ' +
    text.slice(-tail).replace(/^[\uDC00-\uDFFF]/, '')
  )
}
