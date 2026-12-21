import { ref } from 'vue'

export type ThemeMode = 'light' | 'dark'

const THEME_STORAGE_KEY = 'puqnas_theme'

function readInitialTheme(): ThemeMode {
  if (typeof window !== 'undefined') {
    const stored = window.localStorage.getItem(THEME_STORAGE_KEY)
    if (stored === 'dark' || stored === 'light') {
      document.documentElement.dataset.theme = stored
      return stored
    }
    document.documentElement.dataset.theme = 'light'
  }
  return 'light'
}

const currentTheme = ref<ThemeMode>(readInitialTheme())

export function useTheme() {
  function setTheme(next: ThemeMode) {
    currentTheme.value = next
    if (typeof document !== 'undefined') {
      document.documentElement.dataset.theme = next
    }
    if (typeof window !== 'undefined') {
      window.localStorage.setItem(THEME_STORAGE_KEY, next)
    }
  }

  return {
    theme: currentTheme,
    setTheme,
  }
}
