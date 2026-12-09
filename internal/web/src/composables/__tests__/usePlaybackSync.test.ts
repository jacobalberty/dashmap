import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { effectScope } from 'vue'
import { usePlaybackSync } from '../usePlaybackSync'

// A stand-in for <video>: just the state and events the sync uses.
class FakeVideo {
  currentTime = 0
  paused = true
  playbackRate = 1
  readyState = 0
  duration = 60
  isConnected = true
  src: string | null = 'clip.mp4'
  listeners: Record<string, Set<() => void>> = {}
  play() {
    this.paused = false
    return Promise.resolve()
  }
  pause() {
    this.paused = true
  }
  load() {}
  removeAttribute(name: string) {
    if (name === 'src') this.src = null
  }
  addEventListener(ev: string, fn: () => void) {
    ;(this.listeners[ev] ??= new Set()).add(fn)
  }
  removeEventListener(ev: string, fn: () => void) {
    this.listeners[ev]?.delete(fn)
  }
  emit(ev: string) {
    for (const fn of this.listeners[ev] ?? []) fn()
  }
}

const asVideo = (v: FakeVideo) => v as unknown as HTMLVideoElement

// The master has loaded its metadata, as it has once a clip is on screen
// (seeks are clamped to the duration).
function setup() {
  const scope = effectScope()
  const sync = scope.run(() => usePlaybackSync())!
  const master = new FakeVideo()
  master.readyState = 1
  const slave = new FakeVideo()
  sync.registerVideo(0, asVideo(master))
  sync.registerVideo(1, asVideo(slave))
  return { sync, master, slave, scope }
}

beforeEach(() => {
  vi.stubGlobal(
    'requestAnimationFrame',
    vi.fn(() => 1),
  )
  vi.stubGlobal('cancelAnimationFrame', vi.fn())
  vi.spyOn(console, 'warn').mockImplementation(() => {}) // onUnmounted outside a component
})
afterEach(() => vi.unstubAllGlobals())

describe('usePlaybackSync', () => {
  it('plays, pauses and seeks every camera together', () => {
    const { sync, master, slave } = setup()
    sync.play()
    expect([master.paused, slave.paused]).toEqual([false, false])
    sync.seek(5)
    expect([master.currentTime, slave.currentTime]).toEqual([5, 5])
    sync.pause()
    expect([master.paused, slave.paused]).toEqual([true, true])
  })

  it('brings a newly mounted camera in line (focus change mid-playback)', () => {
    const { sync } = setup()
    sync.setRate(2)
    sync.play()
    sync.seek(12)
    const replacement = new FakeVideo()
    sync.registerVideo(1, asVideo(replacement))
    expect(replacement).toMatchObject({ currentTime: 12, paused: false, playbackRate: 2 })
  })

  it('does not stack listeners when Vue re-registers the same element', () => {
    const { sync, master } = setup()
    for (let i = 0; i < 5; i++) {
      sync.registerVideo(0, null)
      sync.registerVideo(0, asVideo(master))
    }
    expect(master.listeners.ended.size).toBe(1)
  })

  it('moves the listeners when the master element changes, and releases the old one', () => {
    const { sync, master } = setup()
    const next = new FakeVideo()
    master.isConnected = false
    sync.registerVideo(0, asVideo(next))
    expect(master.listeners.ended.size).toBe(0)
    expect(next.listeners.ended.size).toBe(1)
    expect(master.src).toBeNull() // stops buffering in the background
  })

  it('holds the other cameras while the master buffers, and stops them at the end', () => {
    const { sync, master, slave } = setup()
    sync.play()
    master.emit('waiting')
    expect(slave.paused).toBe(true)
    master.emit('playing')
    expect(slave.paused).toBe(false)
    master.emit('ended')
    expect(sync.playing.value).toBe(false)
    expect(slave.paused).toBe(true)
  })

  it('playWhenReady starts once the master has metadata', () => {
    const scope = effectScope()
    const sync = scope.run(() => usePlaybackSync())!
    const master = new FakeVideo()
    sync.registerVideo(0, asVideo(master))
    sync.playWhenReady()
    expect(sync.playing.value).toBe(false)
    master.readyState = 1
    master.emit('loadedmetadata')
    expect(sync.playing.value).toBe(true)
    expect(sync.duration.value).toBe(60)
  })
})
