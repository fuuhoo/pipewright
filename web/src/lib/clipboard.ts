/**
 * 复制文本到剪贴板,返回是否成功。
 *
 * `navigator.clipboard` 只在安全上下文(https / localhost)存在,局域网访问
 * `http://192.168.x.x:8080` 时它是 undefined,直接调用会抛错。此时退回隐藏
 * textarea + execCommand('copy')——这条老路在普通 http 下依然可用。
 */
export async function copyToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard && window.isSecureContext) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      // 权限被拒或不支持,继续走兜底
    }
  }
  return legacyCopy(text)
}

function legacyCopy(text: string): boolean {
  const previous = document.activeElement as HTMLElement | null
  const el = document.createElement('textarea')
  el.value = text
  el.setAttribute('readonly', '')
  el.style.position = 'fixed'
  el.style.top = '0'
  el.style.left = '0'
  el.style.opacity = '0'
  document.body.appendChild(el)
  // 先聚焦再全选:部分浏览器只在元素处于焦点状态时把 execCommand('copy') 的内容
  // 取成当前选区,漏掉 focus() 会复制出上一段选中的东西(甚至空)。
  el.focus()
  el.select()
  el.setSelectionRange(0, text.length)
  try {
    return typeof document.execCommand === 'function' && document.execCommand('copy')
  } catch {
    return false
  } finally {
    document.body.removeChild(el)
    previous?.focus?.()
  }
}
