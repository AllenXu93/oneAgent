import { createContext, useContext } from 'react'

import type { Session } from './api'
import type { FileTarget } from './fileLinks'

export interface FileLinkHandler {
  cwd: string
  open: (target: FileTarget) => void
}

// Only watch cards subscribe to list changes, so a status update does not
// cause every Markdown message to be parsed again.
export const SessionLinkContext = createContext<((target: string, watch?: boolean) => void) | null>(null)
export const WatchTargets = createContext<ReadonlyMap<string, Session | null>>(new Map())

export const FileLinkContext = createContext<FileLinkHandler | null>(null)

export function useFileLinks(): FileLinkHandler | null {
  return useContext(FileLinkContext)
}
