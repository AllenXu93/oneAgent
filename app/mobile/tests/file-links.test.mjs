import { test } from 'node:test'
import assert from 'node:assert/strict'

import { fileTargetAtLine } from '../src/lib/fileLinks.ts'

test('relative paths resolve against the session working directory', () => {
  assert.deepEqual(fileTargetAtLine('src/main.go', '/repo'), { path: '/repo/src/main.go', line: 0 })
  assert.deepEqual(fileTargetAtLine('src/main.go:42', '/repo'), { path: '/repo/src/main.go', line: 42 })
  assert.deepEqual(fileTargetAtLine('src/main.go:42:7', '/repo'), { path: '/repo/src/main.go', line: 42 })
  assert.deepEqual(fileTargetAtLine('src/main.go#L12C3', '/repo'), { path: '/repo/src/main.go', line: 12 })
  assert.deepEqual(fileTargetAtLine('../../etc/passwd', '/repo'), { path: '/etc/passwd', line: 0 })
})

test('file and sandbox links keep their path and line', () => {
  assert.deepEqual(fileTargetAtLine('file:///repo/a.ts:5', '/repo'), { path: '/repo/a.ts', line: 5 })
  assert.deepEqual(fileTargetAtLine('file://localhost/repo/a.ts', '/repo'), { path: '/repo/a.ts', line: 0 })
  assert.deepEqual(fileTargetAtLine('sandbox:/repo/b.ts', '/repo'), { path: '/repo/b.ts', line: 0 })
})

test('web links and anchors are not files', () => {
  for (const href of ['https://example.com/a.ts', 'http://example.com', 'mailto:a@b.c', '#section', '']) {
    assert.equal(fileTargetAtLine(href, '/repo'), null, href)
  }
  assert.equal(fileTargetAtLine('README.md', ''), null)
  assert.equal(fileTargetAtLine('~/secret', '/repo'), null)
})

test('external Markdown links only allow ordinary web destinations without credentials', async () => {
  const { externalWebLink } = await import('../src/lib/fileLinks.ts')
  assert.equal(externalWebLink('https://example.org/docs?lang=zh#read'), 'https://example.org/docs?lang=zh#read')
  assert.equal(externalWebLink('http://localhost:8000/docs'), 'http://localhost:8000/docs')
  for (const link of ['file:///private/a', 'intent://demo', 'javascript:alert(1)', 'data:text/html,hi',
    'oneagent://session', 'https://a:b@example.org', 'https:\\example.org', 'https://x\ny', '//example.org']) {
    assert.equal(externalWebLink(link), null)
  }
})
