import { uuid } from 'expo'

import type { Catalog, Ref } from './api'
import { readSecret, writeSecret } from './storage'

export type SessionSpeed = 'default' | 'priority'

export function supportsFast(catalog: Catalog | undefined, model: string): boolean {
  const id = model || catalog?.default
  return !!id && catalog?.models?.some(item => item.id === id && item.fast === true) === true
}

function keyFor(scope: string, ref: Ref, managedID?: string): string {
  const id = JSON.stringify([scope, ref.machine, ref.engine, ref.native_id || '', managedID || ''])
  return 'oneagent.speed.' + uuid.v5(id, uuid.namespace.url)
}

const writes = new Map<string, Promise<void>>()

export async function saveSessionSpeed(scope: string, ref: Ref, speed: SessionSpeed, managedID?: string): Promise<void> {
  if (!scope || (!ref.native_id && !managedID)) return
  const key = ref.native_id
    ? keyFor(scope, ref)
    : keyFor(scope, { ...ref, native_id: '' }, managedID)
  const write = (writes.get(key) ?? Promise.resolve()).catch(() => {}).then(() => writeSecret(key, speed))
  writes.set(key, write)
  try {
    await write
  } finally {
    if (writes.get(key) === write) writes.delete(key)
  }
}

export async function loadSessionSpeed(scope: string, ref: Ref, managedID?: string): Promise<SessionSpeed | ''> {
  if (!scope || !ref.native_id) return ''
  let key = keyFor(scope, ref)
  await writes.get(key)?.catch(() => {})
  let value = await readSecret(key)
  if (value == null && managedID) {
    key = keyFor(scope, { ...ref, native_id: '' }, managedID)
    await writes.get(key)?.catch(() => {})
    value = await readSecret(key)
  }
  return value === 'default' || value === 'priority' ? value : ''
}
