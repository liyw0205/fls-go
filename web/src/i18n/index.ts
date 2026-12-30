import { ref, watch } from 'vue'
import { enUS } from './en-US'

// Incremental i18n: the shipped copy is Chinese and the Chinese source string
// doubles as the message key, so unwrapped components stay Chinese forever and
// translated pages flip together with the locale. en-US.ts must cover every
// key (type-checked); a missing translation falls back to the Chinese source
// rather than leaking an internal key.
export const locales = ['zh-CN', 'en-US'] as const
export type Locale = typeof locales[number]

const storageKey = 'fls-go.locale'

function storedLocale(): Locale | null {
  try {
    const value = localStorage.getItem(storageKey)
    if (value === 'zh-CN' || value === 'en-US') return value
  } catch { /* storage may be blocked; fall back to detection */ }
  return null
}

export function detectedLocale(): Locale {
  const stored = storedLocale()
  if (stored) return stored
  return /^zh\b/i.test(navigator.language ?? '') ? 'zh-CN' : 'en-US'
}

export const locale = ref<Locale>(detectedLocale())

watch(locale, next => {
  document.documentElement.lang = next
  try { localStorage.setItem(storageKey, next) } catch { /* preference is best-effort */ }
}, { immediate: true, flush: 'sync' })

export function setLocale(next: Locale): void {
  locale.value = next
}

// Toggle helper for the switcher buttons.
export function toggleLocale(): void {
  locale.value = locale.value === 'zh-CN' ? 'en-US' : 'zh-CN'
}

const placeholder = /\{([a-zA-Z][a-zA-Z0-9_]*)\}/g

export function msg(source: string, params?: Record<string, string | number>): string {
  let value = source
  if (locale.value === 'en-US') value = enUS[source] ?? source
  if (!params) return value
  return value.replace(placeholder, (token, name: string) =>
    Object.prototype.hasOwnProperty.call(params, name) ? String(params[name]) : token)
}

export function useI18n(): { locale: typeof locale; msg: typeof msg; setLocale: typeof setLocale; toggleLocale: typeof toggleLocale } {
  return { locale, msg, setLocale, toggleLocale }
}
