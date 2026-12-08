import { describe, expect, it } from 'vitest'
import { DEFAULT_PREFS, parsePrefs } from '../playbackPrefs'
import { SEEK_STEP_SECONDS, shortcutFor } from '../playbackKeys'

describe('parsePrefs', () => {
  it('returns defaults for nothing stored or junk', () => {
    expect(parsePrefs(null)).toEqual(DEFAULT_PREFS)
    expect(parsePrefs('not json')).toEqual(DEFAULT_PREFS)
    expect(parsePrefs('42')).toEqual(DEFAULT_PREFS)
  })

  it('keeps valid fields and drops invalid ones', () => {
    const p = parsePrefs(
      JSON.stringify({ showHud: false, rate: 2, speedUnit: 'kmh', autoplayNext: 'yes' }),
    )
    expect(p).toEqual({ ...DEFAULT_PREFS, showHud: false, rate: 2, speedUnit: 'kmh' })
    expect(parsePrefs(JSON.stringify({ rate: 1e9, speedUnit: 'knots' }))).toEqual(DEFAULT_PREFS)
  })
})

describe('shortcutFor', () => {
  const key = (k: string, mods: Partial<Record<'ctrlKey' | 'metaKey' | 'altKey', boolean>> = {}) =>
    shortcutFor({ key: k, ctrlKey: false, metaKey: false, altKey: false, ...mods })

  it('maps playback keys', () => {
    expect(key(' ')).toEqual({ kind: 'toggle' })
    expect(key('ArrowLeft')).toEqual({ kind: 'seek', seconds: -SEEK_STEP_SECONDS })
    expect(key('N')).toEqual({ kind: 'next' })
    expect(key('3')).toEqual({ kind: 'focusCamera', index: 2 })
    expect(key('7')).toBeNull()
    expect(key('x')).toBeNull()
  })

  it('leaves modified keys to the browser', () => {
    expect(key('n', { ctrlKey: true })).toBeNull()
    expect(key('m', { metaKey: true })).toBeNull()
    expect(key('ArrowLeft', { altKey: true })).toBeNull()
  })
})
