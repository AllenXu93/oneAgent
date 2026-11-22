import type { Ref, Session } from './api'

export function parentRef(session: Session): Ref | null {
  const id = session.parent_thread_id
  if (!id || id === session.native_id) return null
  return { machine: session.machine, engine: session.engine, native_id: id }
}

// Resolve the main conversation by reference. The home screen may only have
// loaded the last page or may be filtering this parent out.
export async function mainSession(current: Session, load: (ref: Ref) => Promise<Session>): Promise<Session | null> {
  const seen = new Set([current.native_id])
  let parent: Session | null = null
  let ref = parentRef(current)
  while (ref) {
    if (seen.has(ref.native_id)) return null
    seen.add(ref.native_id)
    const row = await load(ref)
    if (row.machine !== ref.machine || row.engine !== ref.engine || row.native_id !== ref.native_id) return null
    parent = row
    ref = parentRef(row)
  }
  return parent
}
