import { describe, expect, it, vi } from 'vitest'
import { defineComponent, h, ref, withDirectives, nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import { vBackdropClose } from './backdropClose'

function mountScrim(handler: () => void) {
  const Host = defineComponent({
    setup() {
      return () =>
        withDirectives(
          h('div', { class: 'scrim' }, [h('div', { class: 'dialog' }, '弹层内容')]),
          [[vBackdropClose, handler]],
        )
    },
  })
  const wrapper = mount(Host)
  const scrim = wrapper.get('.scrim').element
  const dialog = wrapper.get('.dialog').element
  return { wrapper, scrim, dialog }
}

function pointer(target: Element, type: string): void {
  target.dispatchEvent(new Event(type, { bubbles: true }))
}

function click(target: Element): void {
  target.dispatchEvent(new MouseEvent('click', { bubbles: true }))
}

describe('vBackdropClose', () => {
  it('按下和松开都在遮罩上时才关闭', () => {
    const handler = vi.fn()
    const { scrim } = mountScrim(handler)
    pointer(scrim, 'pointerdown')
    pointer(scrim, 'pointerup')
    click(scrim)
    expect(handler).toHaveBeenCalledTimes(1)
  })

  it('在弹层内按下、滑出去松开(浏览器把 click 派发给遮罩)不关闭', () => {
    const handler = vi.fn()
    const { scrim, dialog } = mountScrim(handler)
    pointer(dialog, 'pointerdown')
    pointer(dialog, 'pointerup')
    click(scrim)
    expect(handler).not.toHaveBeenCalled()
  })

  it('从遮罩按下、拖进弹层松开不关闭', () => {
    const handler = vi.fn()
    const { scrim, dialog } = mountScrim(handler)
    pointer(scrim, 'pointerdown')
    pointer(dialog, 'pointerup')
    click(scrim)
    expect(handler).not.toHaveBeenCalled()
  })

  it('在弹层内按下、滑到遮罩松开不关闭', () => {
    const handler = vi.fn()
    const { scrim, dialog } = mountScrim(handler)
    pointer(dialog, 'pointerdown')
    pointer(scrim, 'pointerup')
    click(scrim)
    expect(handler).not.toHaveBeenCalled()
  })

  it('没有按下记录的程序化 click 不关闭,且拦截后下一次正常点击仍可用', () => {
    const handler = vi.fn()
    const { scrim, dialog } = mountScrim(handler)
    click(scrim)
    expect(handler).not.toHaveBeenCalled()

    pointer(dialog, 'pointerdown')
    pointer(dialog, 'pointerup')
    click(scrim)
    pointer(scrim, 'pointerdown')
    pointer(scrim, 'pointerup')
    click(scrim)
    expect(handler).toHaveBeenCalledTimes(1)
  })

  it('绑定更新后调用新的处理函数', async () => {
    const first = vi.fn()
    const second = vi.fn()
    const handler = ref<() => void>(first)
    const Host = defineComponent({
      setup() {
        return () =>
          withDirectives(
            h('div', { class: 'scrim' }, [h('div', { class: 'dialog' })]),
            [[vBackdropClose, () => handler.value()]],
          )
      },
    })
    const wrapper = mount(Host)
    const scrim = wrapper.get('.scrim').element
    handler.value = second
    await nextTick()
    pointer(scrim, 'pointerdown')
    pointer(scrim, 'pointerup')
    click(scrim)
    expect(first).not.toHaveBeenCalled()
    expect(second).toHaveBeenCalledTimes(1)
  })
})
