import type { Directive } from 'vue'

/**
 * 只有「按下和松开都落在遮罩本身」才算点背景关闭。
 *
 * 原来的 `@click.self` 只看 click 的目标:在弹层里拖选文字、鼠标滑出弹层再松开,
 * 浏览器会把 click 派发到两者的公共祖先(也就是遮罩)上,弹窗就被误关了。
 */
type BackdropHandler = () => void

interface BackdropState {
  handler: BackdropHandler | undefined
  pressedOnSelf: boolean
  releasedOnSelf: boolean
}

const states = new WeakMap<HTMLElement, BackdropState>()
const cleanups = new WeakMap<HTMLElement, () => void>()

function asHandler(value: unknown): BackdropHandler | undefined {
  return typeof value === 'function' ? (value as BackdropHandler) : undefined
}

export const vBackdropClose: Directive<HTMLElement, BackdropHandler> = {
  mounted(el, binding) {
    const state: BackdropState = {
      handler: asHandler(binding.value),
      pressedOnSelf: false,
      releasedOnSelf: false,
    }
    states.set(el, state)

    const onPointerDown = (event: Event) => {
      state.pressedOnSelf = event.target === el
      state.releasedOnSelf = false
    }
    const onPointerUp = (event: Event) => {
      state.releasedOnSelf = event.target === el
    }
    const onClick = (event: MouseEvent) => {
      const fromBackdrop = state.pressedOnSelf && state.releasedOnSelf && event.target === el
      state.pressedOnSelf = false
      state.releasedOnSelf = false
      if (fromBackdrop) state.handler?.()
    }

    el.addEventListener('pointerdown', onPointerDown)
    el.addEventListener('pointerup', onPointerUp)
    el.addEventListener('click', onClick)
    cleanups.set(el, () => {
      el.removeEventListener('pointerdown', onPointerDown)
      el.removeEventListener('pointerup', onPointerUp)
      el.removeEventListener('click', onClick)
    })
  },
  updated(el, binding) {
    const state = states.get(el)
    if (state) state.handler = asHandler(binding.value)
  },
  beforeUnmount(el) {
    cleanups.get(el)?.()
    cleanups.delete(el)
    states.delete(el)
  },
}

declare module '@vue/runtime-core' {
  interface GlobalDirectives {
    vBackdropClose: typeof vBackdropClose
  }
}
