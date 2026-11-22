const policy = "default-src 'none'; img-src data:; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; navigate-to 'none'"

export function ReportPreview({ html, background }: { html: string; background: string }) {
  if (typeof document === 'undefined') return null
  // Render only the static report. Removing the attributes from interactive
  // links also prevents the sandbox from navigating its own frame.
  const template = document.createElement('template')
  template.innerHTML = html
  for (const node of template.content.querySelectorAll('meta[http-equiv],base,iframe,object,embed,link')) node.remove()
  for (const node of template.content.querySelectorAll('a,area,form')) {
    node.removeAttribute('href')
    node.removeAttribute('xlink:href')
    node.removeAttribute('action')
  }
  return <iframe
    title="报告预览"
    sandbox=""
    style={{ flex: 1, border: 0, width: '100%', background }}
    srcDoc={'<!doctype html><meta http-equiv="Content-Security-Policy" content="' + policy + '">' + template.innerHTML}
  />
}
