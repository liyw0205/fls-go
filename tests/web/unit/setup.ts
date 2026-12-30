// Existing UI suites assert the shipped Chinese copy, and jsdom reports an
// en-US navigator like Playwright's default browser. Pin the interface to the
// Chinese source before any test module imports the i18n singleton.
localStorage.setItem('fls-go.locale', 'zh-CN')
