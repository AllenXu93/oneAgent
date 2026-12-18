export type SessionSpeed = 'default' | 'priority'

export function loadSessionSpeed(ref: string): SessionSpeed | '' {
  try {
    const value = localStorage.getItem('oneagent.speed.' + ref)
    return value === 'default' || value === 'priority' ? value : ''
  } catch {
    return ''
  }
}

export function saveSessionSpeed(ref: string, speed: SessionSpeed): void {
  try {
    localStorage.setItem('oneagent.speed.' + ref, speed)
  } catch {
    // The open conversation still keeps its in-memory selection.
  }
}
