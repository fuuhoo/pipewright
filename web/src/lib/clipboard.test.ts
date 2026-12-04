import { afterEach, describe, expect, it, vi } from 'vitest'

import { copyToClipboard } from './clipboard'

function setClipboard(value: unknown): void {
  Object.defineProperty(navigator, 'clipboard', { value, configurable: true })
}

function setSecure(value: boolean): void {
  Object.defineProperty(window, 'isSecureContext', { value, configurable: true })
}

afterEach(() => {
  vi.restoreAllMocks()
  setClipboard(undefined)
  setSecure(false)
  delete (document as unknown as Record<string, unknown>).execCommand
})

describe('copyToClipboard', () => {
  it('uses the async clipboard in a secure context', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    setClipboard({ writeText })
    setSecure(true)

    await expect(copyToClipboard('hello')).resolves.toBe(true)
    expect(writeText).toHaveBeenCalledWith('hello')
  })

  it('falls back to execCommand when clipboard is missing (plain http)', async () => {
    setClipboard(undefined)
    setSecure(false)
    const exec = vi.fn().mockReturnValue(true)
    ;(document as unknown as { execCommand: unknown }).execCommand = exec

    await expect(copyToClipboard('hello')).resolves.toBe(true)
    expect(exec).toHaveBeenCalledWith('copy')
    // 兜底的 textarea 用完即删
    expect(document.querySelector('textarea')).toBeNull()
  })

  it('falls back when writeText rejects (permission denied)', async () => {
    setClipboard({ writeText: vi.fn().mockRejectedValue(new Error('denied')) })
    setSecure(true)
    const exec = vi.fn().mockReturnValue(true)
    ;(document as unknown as { execCommand: unknown }).execCommand = exec

    await expect(copyToClipboard('hello')).resolves.toBe(true)
    expect(exec).toHaveBeenCalledWith('copy')
  })

  it('reports failure when both paths fail', async () => {
    setClipboard(undefined)
    setSecure(false)
    ;(document as unknown as { execCommand: unknown }).execCommand = vi.fn().mockReturnValue(false)

    await expect(copyToClipboard('hello')).resolves.toBe(false)
  })
})
