import { Platform, useColorScheme } from 'react-native'

// The desktop's enconvo palette, copied value for value. The phone should not
// invent a second visual language: a session looks the same on both screens.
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
  accent: string
  accentText: string
  success: string
  warning: string
  danger: string
  overlay: string
}

const light: Palette = {
  canvas: '#FFFFFF',
  sidebar: '#F6F7F8',
  surface: '#FFFFFF',
  bubble: '#F5F6F9',
  input: '#FFFFFF',
  hover: '#F2F3F6',
  pressed: '#E8E9ED',
  border: '#E9EAED',
  text: '#333333',
  // #6E7178 keeps muted text at 4.5:1 against sidebar #F6F7F8.
  muted: '#6E7178',
  accent: '#333333',
  accentText: '#FFFFFF',
  success: '#29AC42',
  warning: '#E58A12',
  danger: '#F03B3B',
  overlay: 'rgba(0,0,0,0.32)',
}

const dark: Palette = {
  canvas: '#1C1C1E',
  sidebar: '#151517',
  surface: '#232429',
  bubble: '#2E2E2E',
  input: '#232429',
  hover: '#2E3035',
  pressed: '#3A3C42',
  border: '#3A3C42',
  text: '#F2F2F2',
  muted: '#8E929B',
  accent: '#F2F2F2',
  accentText: '#1C1C1E',
  success: '#79FF92',
  warning: '#FFA02C',
  danger: '#FF5A61',
  overlay: 'rgba(0,0,0,0.55)',
}

export function paletteFor(scheme: Scheme): Palette {
  return scheme === 'dark' ? dark : light
}

export function useTheme(): { scheme: Scheme; c: Palette } {
  const scheme: Scheme = useColorScheme() === 'dark' ? 'dark' : 'light'
  return { scheme, c: paletteFor(scheme) }
}

export const radius = 10
export const mono = Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' })
