import { createContext, useContext } from 'react'
import { Platform, useColorScheme } from 'react-native'

// Desktop neutrals with status colors tuned for small labels on mobile.
export type Scheme = 'light' | 'dark'

export interface Palette {
  canvas: string
  sidebar: string
  surface: string
  bubble: string
  input: string
  hover: string
  pressed: string
  border: string
  text: string
  muted: string
  tint: string
  accent: string
  accentText: string
  success: string
  running: string
  warning: string
  danger: string
  overlay: number
}

const light: Palette = {
  canvas: '#FFFFFF',
  sidebar: '#F5F7F8',
  surface: '#FFFFFF',
  bubble: '#E9F4F2',
  input: '#FFFFFF',
  hover: '#EFF3F4',
  pressed: '#DFE7E8',
  border: '#DFE5E7',
  text: '#1C252C',
  muted: '#5A6873',
  tint: '#E0F3EF',
  accent: '#08766D',
  accentText: '#FFFFFF',
  success: '#177449',
  running: '#255EB5',
  warning: '#945100',
  danger: '#BD2424',
  overlay: 0.32,
}

const dark: Palette = {
  canvas: '#14181D',
  sidebar: '#101419',
  surface: '#1C2229',
  bubble: '#203934',
  input: '#1C2229',
  hover: '#252D35',
  pressed: '#313B44',
  border: '#313B44',
  text: '#F2F2F2',
  muted: '#A7B4BF',
  tint: '#1A3B3A',
  accent: '#6CDACB',
  accentText: '#14181D',
  success: '#6DDBA3',
  running: '#80B7FF',
  warning: '#F9B968',
  danger: '#FF777D',
  overlay: 0.55,
}

export function paletteFor(scheme: Scheme): Palette {
  return scheme === 'dark' ? dark : light
}

export type Display = { theme: Scheme | 'system'; density: 'compact' | 'regular'; size: 15 | 16 | 18 }
export const defaults: Display = { theme: 'system', density: 'regular', size: 16 }
export const DisplayContext = createContext<{
  display: Display
  update: (change: Partial<Display>) => void
  saveError: boolean
  reduceMotion: boolean
}>({ display: defaults, update: () => {}, saveError: false, reduceMotion: true })

export function useTheme() {
  const prefs = useContext(DisplayContext)
  const system = useColorScheme() === 'dark' ? 'dark' : 'light'
  const scheme = prefs.display.theme === 'system' ? system : prefs.display.theme
  return { ...prefs, scheme, c: paletteFor(scheme) }
}

export const radius = 10
export const mono = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' })
