import { afterEach, expect, it } from 'vitest'
import { createApp, h, nextTick, ref, type App } from 'vue'
import TaskEnvEditor from '../../../../web/src/components/TaskEnvEditor.vue'

type EditorApi = { validate(): boolean }
const apps: App[] = []

async function mount(keys: string[]) {
  const patches: (Record<string, string | null> | undefined)[] = []
  const editor = ref<EditorApi | null>(null)
  const host = document.createElement('div')
  document.body.append(host)
  const app = createApp({
    setup() {
      return () => h(TaskEnvEditor, { keys, ref: editor, onChange: (patch: Record<string, string | null> | undefined) => patches.push(patch) })
    },
  })
  app.mount(host)
  apps.push(app)
  await nextTick()
  return { host, patches, api: () => editor.value! }
}


const input = (host: HTMLElement, label: string) => host.querySelector<HTMLInputElement>(`[aria-label="${label}"]`)!
const typeInput = (el: HTMLInputElement, value: string) => { el.value = value; el.dispatchEvent(new Event('input', { bubbles: true })) }
const addButton = (host: HTMLElement) => [...host.querySelectorAll<HTMLButtonElement>('button')].find(button => button.textContent?.includes('添加变量'))!
const flush = async () => { for (let round = 0; round < 4; round += 1) { await new Promise(resolve => setTimeout(resolve, 0)); await nextTick() } }

afterEach(() => { while (apps.length) apps.pop()?.unmount(); document.body.innerHTML = '' })

it('emits a patch that only carries touched keys, null deletions and new rows', async () => {
  const { host, patches } = await mount(['TOKEN', 'AUDIT'])
  expect(host.textContent).toContain('TOKEN')
  expect(host.textContent).toContain('2 / 200 项')
  // 未改动时不产生补丁，保存请求里也就不会出现 env 字段。
  expect(patches.at(-1)).toBeUndefined()

  typeInput(input(host, '覆盖环境变量 TOKEN 的值'), 'rotated-value')
  await flush()
  expect(patches.at(-1)).toEqual({ TOKEN: 'rotated-value' })

  host.querySelector<HTMLButtonElement>('[aria-label="删除环境变量 AUDIT"]')!.click()
  await flush()
  expect(patches.at(-1)).toEqual({ TOKEN: 'rotated-value', AUDIT: null })
  expect(host.textContent).toContain('1 / 200 项')

  host.querySelector<HTMLButtonElement>('[aria-label="恢复环境变量 AUDIT"]')!.click()
  await flush()
  expect(patches.at(-1)).toEqual({ TOKEN: 'rotated-value' })
})

it('adds free-form variables and keeps only the filled rows in the patch', async () => {
  const { host, patches } = await mount([])
  expect(host.textContent).toContain('尚未设置环境变量')
  addButton(host).click()
  await flush()
  // 空行不计入补丁，用户可以先加一行再决定填什么。
  expect(patches.at(-1)).toBeUndefined()
  typeInput(input(host, '新环境变量名'), 'build_token')
  typeInput(input(host, '新环境变量的值'), 'secret')
  await flush()
  expect(patches.at(-1)).toEqual({ build_token: 'secret' })
  expect(host.textContent).toContain('1 / 200 项')
})

it('validates duplicate and invalid names before the form may submit', async () => {
  const { host, api } = await mount(['TOKEN'])
  addButton(host).click(); addButton(host).click()
  await flush()
  const names = host.querySelectorAll<HTMLInputElement>('[aria-label="新环境变量名"]')
  const values = host.querySelectorAll<HTMLInputElement>('[aria-label="新环境变量的值"]')
  typeInput(names[0]!, 'COPIED'); typeInput(values[0]!, 'one')
  typeInput(names[1]!, 'COPIED'); typeInput(values[1]!, 'two')
  await flush()
  expect(api().validate()).toBe(false)
  await flush()
  expect(host.textContent).toContain('重复')

  typeInput(names[1]!, '9BAD')
  await flush()
  expect(api().validate()).toBe(false)
  await flush()
  expect(host.textContent).toContain('只能使用字母、数字和下划线')

  typeInput(names[1]!, 'GOOD_KEY')
  await flush()
  expect(api().validate()).toBe(true)
  await flush()
  expect(host.textContent).not.toContain('只能使用字母、数字和下划线')
})
