import DOMPurify from 'dompurify'
import { marked } from 'marked'

marked.setOptions({ gfm: true, breaks: true })

// Agent output is untrusted: a model can echo a script tag from a repository
// file. Sanitize every rendered message before it reaches {@html}.
export function renderMarkdown(text: string): string {
  const html = marked.parse(text ?? '', { async: false }) as string
  return DOMPurify.sanitize(html, {
    USE_PROFILES: { html: true },
    FORBID_TAGS: ['style', 'form', 'input', 'button'],
    FORBID_ATTR: ['style'],
  })
}
