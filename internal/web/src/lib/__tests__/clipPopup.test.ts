import { describe, expect, it, vi } from 'vitest'
import { buildClipPopup } from '../clipPopup'

// Minimal stand-in for the DOM: the tests run in node, and the builder only
// needs createElement / append / addEventListener / textContent.
class FakeNode {
  className = ''
  textContent: string | null = null
  type = ''
  style: Record<string, string> = {}
  children: FakeNode[] = []
  listeners: Record<string, () => void> = {}
  constructor(public tagName: string) {}
  append(...nodes: FakeNode[]) {
    this.children.push(...nodes)
  }
  addEventListener(ev: string, fn: () => void) {
    this.listeners[ev] = fn
  }
  get innerHTML(): string {
    throw new Error('builder must not rely on innerHTML')
  }
}
const fakeDoc = { createElement: (tag: string) => new FakeNode(tag) } as unknown as Document

function texts(n: FakeNode): string[] {
  return [n.textContent ?? '', ...n.children.flatMap(texts)].filter(Boolean)
}

describe('buildClipPopup', () => {
  it('puts untrusted event fields in textContent', () => {
    const evil = '<img src=x onerror=alert(1)>'
    const root = buildClipPopup(
      { clip_ts: '2026-01-01T12:00:00Z', kind: 'sentry', reason: evil, city: evil },
      () => {},
      fakeDoc,
    ) as unknown as FakeNode
    expect(texts(root).filter((t) => t === evil)).toHaveLength(2)
  })

  it('wires the play button to the callback', () => {
    const onPlay = vi.fn()
    const root = buildClipPopup(
      { clip_ts: '2026-01-01T12:00:00Z', kind: 'recent', reason: null, city: null },
      onPlay,
      fakeDoc,
    ) as unknown as FakeNode
    const button = root.children.find((c) => c.tagName === 'button')!
    expect(button.type).toBe('button')
    button.listeners.click()
    expect(onPlay).toHaveBeenCalledOnce()
  })
})
