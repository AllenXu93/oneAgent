// Include notices for packages actually used in the bundle, including nested versions.
import { readFileSync, readdirSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'

const [, , base, output, metadata = join(base, 'inputs.json')] = process.argv
const inputs = JSON.parse(readFileSync(metadata, 'utf8')).inputs
const packages = new Set()
for (const file of Object.keys(inputs)) {
  const parts = file.split('/')
  const index = parts.lastIndexOf('node_modules')
  if (index < 0) continue
  const end = index + (parts[index + 1].startsWith('@') ? 3 : 2)
  packages.add(parts.slice(0, end).join('/'))
}

const notices = []
// pi v1.5.0 publishes MIT metadata without the monorepo license in the npm tarballs.
// https://github.com/earendil-works/pi/blob/v1.5.0/LICENSE
const piPackages = new Set(['pi-agent-core', 'pi-ai', 'pi-schema', 'pi-telemetry'].map(id => '@earendil-works/' + id))
for (const id of [...packages].sort()) {
  const dir = join(base, id)
  const { name, version, license } = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'))
  const files = readdirSync(dir, { withFileTypes: true })
    .filter(entry => entry.isFile() && /^(licen[sc]e|notice|copying)([.-]|$)/i.test(entry.name))
    .map(entry => entry.name).sort()
  if (!files.some(file => /^(licen[sc]e|copying)/i.test(file))) {
    if (piPackages.has(name) && version === '1.5.0' && license === 'MIT') {
      notices.push(`${name}@${version} (MIT)`, readFileSync(new URL('./LICENSE.pi', import.meta.url), 'utf8'))
      continue
    }
    throw new Error(`Review missing license for ${name}@${version}`)
  }
  notices.push(`${name}@${version} (${license ?? 'see license below'})`,
    ...files.map(file => readFileSync(join(dir, file), 'utf8')))
}
writeFileSync(output, notices.join('\n\n') + '\n')
