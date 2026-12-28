// Only a managed worker's turn ID can address /cancel. Imported history,
// synthetic transcript groups and the session ID cannot identify a live turn.
export function cancelTarget(live: boolean, id?: string) {
  return live && id && /^turn_[0-9a-f]{24}$/.test(id) ? id : undefined
}

export function incompatibleSetting(effort: string, supported: readonly string[]) {
  return !!effort && supported.length > 0 && !supported.includes(effort)
}
