import { ref, onUnmounted } from 'vue'
import { shouldResync } from '@/lib/playback'

// requestVideoFrameCallback is in the DOM lib since TypeScript 4.9 but the
// @vue/tsconfig dom preset may not expose it; augment here to be safe.
interface VideoFrameMetadata {
  mediaTime: number
  presentationTime: DOMHighResTimeStamp
  expectedDisplayTime: DOMHighResTimeStamp
  width: number
  height: number
  presentedFrames: number
  processingDuration?: number
}

interface RVFCVideo extends HTMLVideoElement {
  requestVideoFrameCallback(
    cb: (now: DOMHighResTimeStamp, meta: VideoFrameMetadata) => void,
  ): number
  cancelVideoFrameCallback(handle: number): void
}

function hasRVFC(v: HTMLVideoElement): v is RVFCVideo {
  return 'requestVideoFrameCallback' in v
}

// HTMLMediaElement.HAVE_METADATA, spelled out so the composable also runs
// where the DOM globals don't exist (unit tests in node).
const HAVE_METADATA = 1

// ── composable ────────────────────────────────────────────────────────────────

export function usePlaybackSync() {
  // Index-matched to clip.segments order; index 0 = front = master.
  const videos: (HTMLVideoElement | null)[] = []

  const playing = ref(false)
  const currentTime = ref(0)
  const duration = ref(0)
  const rate = ref(1)

  let rvfcHandle = -1
  let rafHandle = -1

  // Scrub session: while the user drags the seek bar / map dot, the sync loop is
  // frozen and the videos are paused so live previewing is smooth; on commit
  // (seek) playback resumes if it was running.
  const scrubbing = ref(false)
  let scrubWasPlaying = false
  let scrubRaf = -1
  let scrubTarget = 0

  function master(): HTMLVideoElement | null {
    return videos[0] ?? null
  }

  // ── sync loop ───────────────────────────────────────────────────────────────

  function syncSlaves(masterT: number) {
    for (let i = 1; i < videos.length; i++) {
      const v = videos[i]
      if (!v) continue
      if (shouldResync(masterT, v.currentTime)) {
        v.currentTime = masterT
      }
    }
  }

  function onFrame(_now: DOMHighResTimeStamp, meta: VideoFrameMetadata) {
    const t = meta.mediaTime
    currentTime.value = t
    syncSlaves(t)
    if (playing.value) {
      const m = master()
      if (m && hasRVFC(m)) {
        rvfcHandle = m.requestVideoFrameCallback(onFrame)
      }
    }
  }

  function onRaf() {
    const m = master()
    if (!m) return
    const t = m.currentTime
    currentTime.value = t
    syncSlaves(t)
    if (playing.value) {
      rafHandle = requestAnimationFrame(onRaf)
    }
  }

  function startLoop() {
    stopLoop()
    const m = master()
    if (!m) return
    if (hasRVFC(m)) {
      rvfcHandle = m.requestVideoFrameCallback(onFrame)
    } else {
      rafHandle = requestAnimationFrame(onRaf)
    }
  }

  function stopLoop() {
    if (rvfcHandle >= 0) {
      const m = master()
      if (m && hasRVFC(m)) m.cancelVideoFrameCallback(rvfcHandle)
      rvfcHandle = -1
    }
    if (rafHandle >= 0) {
      cancelAnimationFrame(rafHandle)
      rafHandle = -1
    }
  }

  // ── controls ────────────────────────────────────────────────────────────────

  function play() {
    const m = master()
    if (!m) return
    playing.value = true
    for (const v of videos) v?.play().catch(() => {})
    startLoop()
  }

  function pause() {
    playing.value = false
    stopLoop()
    for (const v of videos) v?.pause()
  }

  function toggle() {
    if (playing.value) pause()
    else play()
  }

  function clampTime(t: number): number {
    return Math.max(0, Math.min(t, duration.value || 0))
  }

  function flushScrub() {
    scrubRaf = -1
    for (const v of videos) {
      if (v) v.currentTime = scrubTarget
    }
  }

  // Continuous live preview while dragging. Begins a scrub session on the first
  // call: freezes the sync loop and pauses media (remembering play intent) so the
  // dot/HUD/videos all track the drag without the loop fighting currentTime.
  function scrub(t: number) {
    const clamped = clampTime(t)
    if (!scrubbing.value) {
      scrubbing.value = true
      scrubWasPlaying = playing.value
      stopLoop()
      for (const v of videos) v?.pause()
    }
    currentTime.value = clamped
    scrubTarget = clamped
    if (scrubRaf < 0) scrubRaf = requestAnimationFrame(flushScrub)
  }

  function endScrub() {
    if (scrubRaf >= 0) {
      cancelAnimationFrame(scrubRaf)
      scrubRaf = -1
    }
    scrubbing.value = false
    const t = currentTime.value
    for (const v of videos) {
      if (v) v.currentTime = t
    }
    if (scrubWasPlaying) {
      for (const v of videos) v?.play().catch(() => {})
      startLoop()
    }
    scrubWasPlaying = false
  }

  function seek(t: number) {
    const clamped = clampTime(t)
    currentTime.value = clamped
    if (scrubbing.value) {
      // Commit an in-progress scrub session (resumes playback if it was playing).
      scrubTarget = clamped
      endScrub()
      return
    }
    for (const v of videos) {
      if (v) v.currentTime = clamped
    }
  }

  function seekBy(delta: number) {
    seek(currentTime.value + delta)
  }

  function setRate(r: number) {
    rate.value = r
    for (const v of videos) {
      if (v) v.playbackRate = r
    }
  }

  // ── registration ────────────────────────────────────────────────────────────

  // The last real element registered at each index. Vue calls a function ref
  // with null and then the same element again on every re-render, so a null
  // does not mean the element is gone; only a different element replacing it
  // (or the old one leaving the DOM) does.
  const lastEl: (HTMLVideoElement | null)[] = []
  let masterEl: HTMLVideoElement | null = null
  let playWhenLoaded = false

  const onMasterMetadata = () => {
    duration.value = masterEl?.duration || 0
    if (playWhenLoaded) {
      playWhenLoaded = false
      play()
    }
  }
  const onMasterEnded = () => {
    playing.value = false
    stopLoop()
    for (const v of videos) v?.pause()
  }
  const onMasterSeeked = () => {
    // During a scrub session we drive currentTime + slaves directly; ignore
    // the per-frame seek events so they don't fight the scrub target.
    if (scrubbing.value || !masterEl) return
    currentTime.value = masterEl.currentTime
    syncSlaves(masterEl.currentTime)
  }
  // While the master buffers, hold the other cameras so they don't run ahead.
  const onMasterWaiting = () => {
    if (!playing.value) return
    for (let i = 1; i < videos.length; i++) videos[i]?.pause()
  }
  const onMasterPlaying = () => {
    if (!playing.value) return
    for (let i = 1; i < videos.length; i++) videos[i]?.play().catch(() => {})
  }
  const masterListeners: [string, () => void][] = [
    ['loadedmetadata', onMasterMetadata],
    ['ended', onMasterEnded],
    ['seeked', onMasterSeeked],
    ['waiting', onMasterWaiting],
    ['playing', onMasterPlaying],
  ]

  function setMaster(el: HTMLVideoElement | null) {
    if (el === masterEl) return
    for (const [ev, fn] of masterListeners) masterEl?.removeEventListener(ev, fn)
    masterEl = el
    for (const [ev, fn] of masterListeners) el?.addEventListener(ev, fn)
    if (el && el.readyState >= HAVE_METADATA) onMasterMetadata()
  }

  // Stops a video that has left the page from buffering in the background.
  function release(el: HTMLVideoElement) {
    if (el.isConnected) return
    el.pause()
    el.removeAttribute('src')
    el.load()
  }

  function registerVideo(index: number, el: HTMLVideoElement | null) {
    videos[index] = el
    if (!el) return
    const prev = lastEl[index]
    lastEl[index] = el
    if (index === 0) setMaster(el)
    if (prev === el) return // the same element re-registered on a re-render

    if (prev) release(prev)
    // A newly mounted element (e.g. after a focus change) starts at 0 and
    // paused; bring it in line with the others.
    el.playbackRate = rate.value
    if (currentTime.value > 0) el.currentTime = currentTime.value
    if (playing.value) {
      el.play().catch(() => {})
      if (index === 0) startLoop() // the loop runs on the master element
    }
  }

  // Starts playback once the master video has loaded its metadata (or now, if
  // it already has). Used to autoplay the next clip.
  function playWhenReady() {
    if (masterEl && masterEl.readyState >= HAVE_METADATA) play()
    else playWhenLoaded = true
  }

  function getVideo(index: number): HTMLVideoElement | null {
    return videos[index] ?? null
  }

  function reset() {
    pause()
    if (scrubRaf >= 0) {
      cancelAnimationFrame(scrubRaf)
      scrubRaf = -1
    }
    scrubbing.value = false
    scrubWasPlaying = false
    playWhenLoaded = false
    setMaster(null)
    videos.length = 0
    lastEl.length = 0
    currentTime.value = 0
    duration.value = 0
  }

  onUnmounted(() => {
    stopLoop()
    setMaster(null)
  })

  return {
    registerVideo,
    getVideo,
    playWhenReady,
    reset,
    playing,
    currentTime,
    duration,
    rate,
    play,
    pause,
    toggle,
    seek,
    scrub,
    seekBy,
    setRate,
  }
}
