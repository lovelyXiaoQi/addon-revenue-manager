import { useCallback, useEffect, useLayoutEffect, useMemo, useState } from 'react'
import type * as React from 'react'

import {
  THEME_STORAGE_KEY,
  ThemeContext,
  isThemePreference,
  readStoredTheme,
  type ResolvedTheme,
  type ThemePreference,
} from '@/lib/theme'

const DARK_QUERY = '(prefers-color-scheme: dark)'

/**
 * 切换 <html> 的 dark 类。切换的那一帧临时关掉过渡（styles/base.css 的 data-theme-switching），
 * 否则所有带 transition-colors 的元素会一起慢慢变色。
 */
function applyTheme(resolved: ResolvedTheme) {
  const root = document.documentElement
  const dark = resolved === 'dark'
  if (root.classList.contains('dark') === dark) return
  root.dataset.themeSwitching = ''
  root.classList.toggle('dark', dark)
  requestAnimationFrame(() => requestAnimationFrame(() => delete root.dataset.themeSwitching))
}

/** 主题：偏好存 localStorage（与 public/theme.js 同一个键），跟随系统时监听系统深浅色变化。 */
export function ThemeProvider({ children }: { children: React.ReactNode }) {
  const [preference, setPreferenceState] = useState<ThemePreference>(readStoredTheme)
  const [systemDark, setSystemDark] = useState(() => window.matchMedia(DARK_QUERY).matches)

  useEffect(() => {
    const media = window.matchMedia(DARK_QUERY)
    const onChange = (event: MediaQueryListEvent) => setSystemDark(event.matches)
    media.addEventListener('change', onChange)
    return () => media.removeEventListener('change', onChange)
  }, [])

  // 另一个标签页改了主题，这里跟着变
  useEffect(() => {
    const onStorage = (event: StorageEvent) => {
      if (event.key === THEME_STORAGE_KEY) setPreferenceState(isThemePreference(event.newValue) ? event.newValue : 'system')
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])

  const resolved: ResolvedTheme = preference === 'system' ? (systemDark ? 'dark' : 'light') : preference

  useLayoutEffect(() => applyTheme(resolved), [resolved])

  const setPreference = useCallback((next: ThemePreference) => {
    setPreferenceState(next)
    try {
      window.localStorage.setItem(THEME_STORAGE_KEY, next)
    } catch {
      // 存不下就只对这次打开有效
    }
  }, [])

  const value = useMemo(() => ({ preference, resolved, setPreference }), [preference, resolved, setPreference])
  return <ThemeContext value={value}>{children}</ThemeContext>
}
