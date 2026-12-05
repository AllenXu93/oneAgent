import { createContext, useContext } from 'react'

import type { FileTarget } from './fileLinks'

export interface FileLinkHandler {
  cwd: string
  open: (target: FileTarget) => void
}

export const FileLinkContext = createContext<FileLinkHandler | null>(null)

export function useFileLinks(): FileLinkHandler | null {
  return useContext(FileLinkContext)
}
