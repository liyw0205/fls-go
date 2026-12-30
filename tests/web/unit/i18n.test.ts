import { afterEach, describe, expect, it } from 'vitest'
import { createApp, defineComponent, h, nextTick } from 'vue'
import { detectedLocale, locale, msg, setLocale, useI18n } from '../../../web/src/i18n'
import { enUS } from '../../../web/src/i18n/en-US'
import LanguageSwitch from '../../../web/src/components/LanguageSwitch.vue'

const cjk = /[\u4e00-\u9fff]/
const placeholders = (value: string) => [...value.matchAll(/\{([a-zA-Z][a-zA-Z0-9_]*)\}/g)].map(match => match[1]).sort()

afterEach(() => setLocale('zh-CN'))

describe('en-US catalog', () => {
  it('is pinned to the reviewed key set', () => {
    expect(Object.keys(enUS).sort()).toMatchSnapshot()
  })

  it('carries English values only and keeps placeholder parity with the Chinese source', () => {
    for (const [source, english] of Object.entries(enUS)) {
      expect(english, source).toBeTruthy()
      expect(cjk.test(english), `english value for ${source} still contains Chinese`).toBe(false)
      expect(placeholders(english), `placeholders for ${source}`).toEqual(placeholders(source))
    }
  })
})

describe('msg', () => {
  it('returns Chinese sources untouched while interpolating parameters', () => {
    expect(msg('任务')).toBe('任务')
    expect(msg('已选 {count} 项', { count: 3 })).toBe('已选 3 项')
    expect(msg('最近结果：')).toBe('最近结果：')
  })

  it('translates, interpolates and falls back to Chinese for unwrapped strings', () => {
    setLocale('en-US')
    expect(msg('任务')).toBe('Tasks')
    expect(msg('已选 {count} 项', { count: 3 })).toBe('3 selected')
    expect(msg('未收录的中文文案')).toBe('未收录的中文文案')
    // Unknown placeholders stay visible instead of vanishing.
    expect(msg('已选 {count} 项', { other: 1 })).toBe('{count} selected')
  })
})

describe('locale preference', () => {
  it('stores the choice and syncs the document language', () => {
    setLocale('en-US')
    expect(locale.value).toBe('en-US')
    expect(localStorage.getItem('fls-go.locale')).toBe('en-US')
    expect(document.documentElement.lang).toBe('en-US')
    setLocale('zh-CN')
    expect(localStorage.getItem('fls-go.locale')).toBe('zh-CN')
    expect(document.documentElement.lang).toBe('zh-CN')
  })

  it('prefers the stored choice and otherwise follows the browser language', () => {
    localStorage.setItem('fls-go.locale', 'zh-CN')
    expect(detectedLocale()).toBe('zh-CN')
    localStorage.setItem('fls-go.locale', 'en-US')
    expect(detectedLocale()).toBe('en-US')
    localStorage.setItem('fls-go.locale', 'garbage')
    // Invalid stored values fall back to detection; jsdom reports en-US.
    expect(detectedLocale()).toBe('en-US')
    localStorage.removeItem('fls-go.locale')
    expect(detectedLocale()).toBe('en-US')
  })
})

describe('reactive interface language', () => {
  it('re-renders mounted text when the language switch toggles', async () => {
    const { msg: t, locale: current } = useI18n()
    const root = document.createElement('div')
    document.body.append(root)
    const app = createApp(defineComponent({
      setup: () => () => h('div', [h('p', { class: 'probe' }, t('任务')), h(LanguageSwitch)]),
    }))
    app.mount(root)
    expect(root.querySelector('.probe')?.textContent).toBe('任务')
    expect(current.value).toBe('zh-CN')
    const englishButton = Array.from(root.querySelectorAll<HTMLButtonElement>('.language-switch button'))
      .find(button => button.textContent === 'English')
    englishButton?.click()
    await nextTick()
    expect(root.querySelector('.probe')?.textContent).toBe('Tasks')
    expect(englishButton?.getAttribute('aria-pressed')).toBe('true')
    app.unmount()
    root.remove()
  })
})
