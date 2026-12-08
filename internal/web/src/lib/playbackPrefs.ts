export interface PlaybackPrefs {
  autoplayNext: boolean
  showHud: boolean
  mapExpanded: boolean
  rate: number
  speedUnit: 'mph' | 'kmh'
}

export const DEFAULT_PREFS: PlaybackPrefs = {
  autoplayNext: true,
  showHud: true,
  mapExpanded: true,
  rate: 1,
  speedUnit: 'mph',
}

/**
 * Parses stored prefs. localStorage may hold anything (an older version's
 * shape, a hand edit), so each field is kept only if it has the right type and
 * range, and defaults fill the rest: a bad value can't reach the video rate or
 * the HUD.
 */
export function parsePrefs(raw: string | null): PlaybackPrefs {
  const prefs = { ...DEFAULT_PREFS }
  let stored: Record<string, unknown> = {}
  try {
    const parsed: unknown = JSON.parse(raw ?? '{}')
    if (parsed && typeof parsed === 'object') stored = parsed as Record<string, unknown>
  } catch {
    return prefs
  }
  for (const key of ['autoplayNext', 'showHud', 'mapExpanded'] as const) {
    if (typeof stored[key] === 'boolean') prefs[key] = stored[key]
  }
  if (typeof stored.rate === 'number' && stored.rate >= 0.25 && stored.rate <= 16)
    prefs.rate = stored.rate
  if (stored.speedUnit === 'mph' || stored.speedUnit === 'kmh') prefs.speedUnit = stored.speedUnit
  return prefs
}
