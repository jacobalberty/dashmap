/** What a key press in the playback view does. */
export type PlaybackShortcut =
  | { kind: 'toggle' }
  | { kind: 'seek'; seconds: number }
  | { kind: 'toggleHud' }
  | { kind: 'next' }
  | { kind: 'focusCamera'; index: number }

/** How far the arrow keys seek. */
export const SEEK_STEP_SECONDS = 10

type KeyLike = Pick<KeyboardEvent, 'key' | 'ctrlKey' | 'metaKey' | 'altKey'>

/**
 * Maps a key press to a playback shortcut, or null. Presses with Ctrl, Cmd or
 * Alt are left to the browser and OS (Ctrl+N, Cmd+M, Alt+Left, ...).
 */
export function shortcutFor(e: KeyLike): PlaybackShortcut | null {
  if (e.ctrlKey || e.metaKey || e.altKey) return null
  switch (e.key) {
    case ' ':
      return { kind: 'toggle' }
    case 'ArrowLeft':
      return { kind: 'seek', seconds: -SEEK_STEP_SECONDS }
    case 'ArrowRight':
      return { kind: 'seek', seconds: SEEK_STEP_SECONDS }
    case 'm':
    case 'M':
      return { kind: 'toggleHud' }
    case 'n':
    case 'N':
      return { kind: 'next' }
  }
  if (/^[1-6]$/.test(e.key)) return { kind: 'focusCamera', index: Number(e.key) - 1 }
  return null
}
