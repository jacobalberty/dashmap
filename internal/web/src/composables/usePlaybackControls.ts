import { onMounted, onUnmounted, ref, watch } from 'vue'
import { parsePrefs, type PlaybackPrefs } from '@/lib/playbackPrefs'
import { shortcutFor, type PlaybackShortcut } from '@/lib/playbackKeys'

const PREFS_KEY = 'dashmap-playback-prefs'

/** Playback prefs, loaded from and saved to localStorage. */
export function usePlaybackPrefs() {
  let raw: string | null = null
  try {
    raw = localStorage.getItem(PREFS_KEY)
  } catch {
    // storage unavailable (private mode, blocked): defaults
  }
  const prefs = ref<PlaybackPrefs>(parsePrefs(raw))
  watch(
    prefs,
    (p) => {
      try {
        localStorage.setItem(PREFS_KEY, JSON.stringify(p))
      } catch {
        // ignore storage errors
      }
    },
    { deep: true },
  )
  return prefs
}

/**
 * Calls onShortcut for playback key presses while the component is mounted,
 * ignoring presses aimed at form fields.
 */
export function usePlaybackKeyboard(onShortcut: (s: PlaybackShortcut) => void) {
  function onKeyDown(e: KeyboardEvent) {
    const t = e.target
    if (
      t instanceof HTMLInputElement ||
      t instanceof HTMLSelectElement ||
      t instanceof HTMLTextAreaElement
    )
      return
    const s = shortcutFor(e)
    if (!s) return
    if (s.kind === 'toggle' || s.kind === 'seek') e.preventDefault() // no page scroll
    onShortcut(s)
  }
  onMounted(() => window.addEventListener('keydown', onKeyDown))
  onUnmounted(() => window.removeEventListener('keydown', onKeyDown))
}
