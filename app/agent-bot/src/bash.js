import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { check, UserError } from './gateway.js'

const first = new Map([
  ['pwd', 'pwd'], ['ls', 'ls'], ['ls -l', 'ls -l'], ['ls -la', 'ls -la'],
  ['date', 'date'], ['whoami', 'whoami'], ['uname', 'uname'], ['uname -a', 'uname -a'],
  ['git status', 'git status --short'], ['git status --short', 'git status --short'],
  ['git branch --show-current', 'git branch --show-current'], ['git log --oneline', 'git log --oneline -10']
])
const git = 'git --no-pager --no-optional-locks -c core.fsmonitor=false -c core.hooksPath=/dev/null -c log.showSignature=false'
export const bashHelp = '本机只读 Bash：pwd、ls [-l|-la]、date、whoami、uname [-a]、git status --short、git log --oneline、git branch --show-current。可接 | head -n 5、tail -n 5、wc -l、sort、uniq。'

// Only interpolate a bounded decimal count. No user-supplied shell expressions,
// filenames, redirections, startup files or inherited credential environment.
export async function bash(command, cwd = process.cwd()) {
  check(typeof command === 'string' && command.length <= 300 && !/[\r\n]/.test(command), bashHelp)
  const parts = command.split('|').map(x => x.trim().replace(/ +/g, ' '))
  const base = first.get(parts.shift())
  check(base && parts.length <= 3, bashHelp)
  const commands = [base.replace(/^git /, git + ' ')]
  for (const item of parts) {
    const m = /^(head|tail) -n ([1-9]\d?|100)$/.exec(item)
    if (m) commands.push(m[1] + ' -n ' + Number(m[2]))
    else {
      check(['wc -l', 'sort', 'uniq', 'head', 'tail'].includes(item), bashHelp)
      commands.push(item)
    }
  }
  try {
    const { stdout } = await promisify(execFile)('/bin/bash', ['--noprofile', '--norc', '-c', commands.join(' | ')],
      { cwd, timeout: 5000, maxBuffer: 65536, env: { PATH: '/usr/bin:/bin', GIT_CONFIG_NOSYSTEM: '1',
        GIT_CONFIG_GLOBAL: '/dev/null', GIT_TERMINAL_PROMPT: '0', LANG: 'en_US.UTF-8' } })
    return { cwd, output: stdout.slice(0, 8000), truncated: stdout.length > 8000 }
  } catch {
    throw new UserError('命令失败、超时或输出过长。请检查本机 BOT_SHELL_CWD 和 Git 仓库。')
  }
}
