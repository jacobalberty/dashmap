import { onMounted, onUnmounted, ref, type Ref } from 'vue'
import * as maplibregl from 'maplibre-gl'
import { initPMTilesProtocol, resolveMapStyle } from '@/lib/map'

export interface MapLifecycleOptions {
  /** Map options other than container and style, read at creation time. */
  options: () => Omit<maplibregl.MapOptions, 'container' | 'style'>
  /** Runs right after the map is created (controls, early handlers). */
  onCreate?: (map: maplibregl.Map) => void
  /** Adds sources, layers and handlers. Runs once, when the style has loaded. */
  onLoad: (map: maplibregl.Map) => void
  /** Return false to skip creating the map, e.g. when there is nothing to show. */
  enabled?: () => boolean
}

/**
 * Creates a MapLibre map in `container` once the component mounts and removes
 * it on unmount.
 *
 * `ready` turns true once `onLoad` has added the sources, and stays true until
 * unmount. Watchers that push data should depend on it, so data that arrived
 * before the map loaded is drawn as soon as it does. (Checking `map.loaded()`
 * instead drops updates: it is false whenever tiles are loading or the camera
 * is moving.)
 *
 * Style resolution is async; if the component unmounts meanwhile, no map is
 * created, so none is leaked on a detached element.
 */
export function useMapLifecycle(
  container: Ref<HTMLElement | undefined>,
  opts: MapLifecycleOptions,
) {
  const ready = ref(false)
  let map: maplibregl.Map | null = null
  let unmounted = false

  onMounted(async () => {
    if (!container.value || opts.enabled?.() === false) return
    initPMTilesProtocol()
    const style = await resolveMapStyle()
    if (unmounted || !container.value) return
    const m = new maplibregl.Map({ ...opts.options(), container: container.value, style })
    map = m
    opts.onCreate?.(m)
    m.on('load', () => {
      if (unmounted) return
      opts.onLoad(m)
      ready.value = true
    })
  })

  onUnmounted(() => {
    unmounted = true
    ready.value = false
    map?.remove()
    map = null
  })

  return { ready }
}
