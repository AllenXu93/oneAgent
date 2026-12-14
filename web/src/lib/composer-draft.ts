// Composer drafts are scoped by the session they will be sent to and the send
// mode. A handoff additionally belongs to one (machine, engine) destination, so
// switching destination can never leak the draft into another target.
export interface DraftTarget {
  machine: string
  engine: string
}

export type HandoffStatus = 'idle' | 'scanning' | 'empty' | 'error' | 'busy' | 'ready'

export interface HandoffView {
  active: boolean
  target: DraftTarget | null
  status: HandoffStatus
}

export const IDLE_HANDOFF: HandoffView = { active: false, target: null, status: 'idle' }

// \u0000 cannot appear in a machine/engine/session id, so the key stays unique.
export function draftKey(source: string, target?: DraftTarget | null): string {
  if (!target) return `chat\u0000${source}`
  return `handoff\u0000${source}\u0000${target.machine}\u0000${target.engine}`
}

export function handoffReady(view: HandoffView): boolean {
  return view.active && view.status === 'ready'
}
