import { readFileSync } from 'node:fs'

// Resolve from src/ in both the source tree and the bundled assistant/src/main.mjs.
export const guide = readFileSync(new URL('../skills/oneagent/SKILL.md', import.meta.url), 'utf8').split(
  '## 外部 CLI',
)[0]
