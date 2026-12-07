import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

// 容器日志抽屉的「复制」:局域网 http 下 navigator.clipboard 不存在,
// 早前直接调它 → 抛错 → 弹「浏览器不支持或无剪贴板权限」。
// 现在走共享复制工具,内部退回 textarea + execCommand('copy') —— 复制应当真的成功。
const getServerLogsMock = vi.fn()
const subscribeServerLogsMock = vi.fn()

vi.mock('../../api/servers', () => ({
  getServerLogs: (...a: unknown[]) => getServerLogsMock(...a),
  subscribeServerLogs: (...a: unknown[]) => subscribeServerLogsMock(...a),
}))

import ContainerLogsDrawer from './ContainerLogsDrawer.vue'
import { useToast } from '../../composables/useToast'

function setClipboard(value: unknown): void {
  Object.defineProperty(navigator, 'clipboard', { value, configurable: true })
}

function setSecure(value: boolean): void {
  Object.defineProperty(window, 'isSecureContext', { value, configurable: true })
}

async function mountDrawer() {
  const wrapper = mount(ContainerLogsDrawer, {
    props: { serverId: 's1', containerName: 'nginx' },
  })
  await flushPromises()
  return wrapper
}

/** 工具栏里那个「复制」按钮(和「清屏」挨着,按文案认)。 */
function copyButton(wrapper: Awaited<ReturnType<typeof mountDrawer>>) {
  const btn = wrapper.findAll('button').find((b) => b.text().includes('复制'))
  if (!btn) throw new Error('复制按钮不在')
  return btn
}

describe('ContainerLogsDrawer 复制日志', () => {
  beforeEach(() => {
    useToast().clear()
    getServerLogsMock.mockReset().mockResolvedValue({
      lines: [{ text: 'hello' }, { text: 'world' }],
    })
    subscribeServerLogsMock.mockReset()
  })

  afterEach(() => {
    setClipboard(undefined)
    setSecure(false)
    delete (document as unknown as Record<string, unknown>).execCommand
  })

  it('普通 http(无 navigator.clipboard)也复制成功,不弹「需 https」', async () => {
    setClipboard(undefined)
    setSecure(false)
    const exec = vi.fn().mockReturnValue(true)
    ;(document as unknown as { execCommand: unknown }).execCommand = exec

    const wrapper = await mountDrawer()
    await copyButton(wrapper).trigger('click')
    await flushPromises()

    expect(exec).toHaveBeenCalledWith('copy')
    const toasts = useToast().toasts.value
    expect(toasts.some((t) => t.type === 'error')).toBe(false)
    expect(toasts.some((t) => t.title.includes('已复制'))).toBe(true)
  })

  it('两条路都失败才报错', async () => {
    setClipboard(undefined)
    setSecure(false)
    ;(document as unknown as { execCommand: unknown }).execCommand = vi.fn().mockReturnValue(false)

    const wrapper = await mountDrawer()
    await copyButton(wrapper).trigger('click')
    await flushPromises()

    const toasts = useToast().toasts.value
    expect(toasts.some((t) => t.type === 'error')).toBe(true)
    expect(toasts.some((t) => t.title.includes('已复制'))).toBe(false)
  })

  it('安全上下文走 navigator.clipboard', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    setClipboard({ writeText })
    setSecure(true)

    const wrapper = await mountDrawer()
    await copyButton(wrapper).trigger('click')
    await flushPromises()

    expect(writeText).toHaveBeenCalledWith('hello\nworld')
    expect(useToast().toasts.value.some((t) => t.type === 'error')).toBe(false)
  })
})
