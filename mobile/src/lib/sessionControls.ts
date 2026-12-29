import type { MachineCLI } from './api'

// Machine capabilities arrive asynchronously. Only the implicit suggestion
// may be replaced when an installed engine list becomes available.
export function selectNewEngine(suggestion: string, choice: string | undefined, clis?: MachineCLI[]) {
  if (choice !== undefined) return choice
  if (clis?.some(cli => cli.installed && cli.cli === suggestion)) return suggestion
  return clis?.find(cli => cli.installed)?.cli ?? suggestion
}

// Only a managed worker's turn ID can address /cancel. Imported history,
// synthetic transcript groups and the session ID cannot identify a live turn.
export function cancelTarget(live: boolean, id?: string) {
  return live && id && /^turn_[0-9a-f]{24}$/.test(id) ? id : undefined
}

export function incompatibleSetting(effort: string, supported: readonly string[]) {
  return !!effort && supported.length > 0 && !supported.includes(effort)
}
