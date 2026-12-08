import type * as maplibregl from 'maplibre-gl'
import { addArrowImage, addPinImage } from '@/lib/map'

// Sources and layers of the browse map (TrackMap.vue). Kept apart from the
// component so its event handling reads without ~150 lines of paint
// properties in between.

export const TRACK_SRC = 'track'
export const ENDPOINTS_SRC = 'endpoints'
export const MARKERS_SRC = 'markers'
export const SPIDER_SRC = 'spider'
export const SPIDER_LEGS_SRC = 'spider-legs'

export function emptyFC(): GeoJSON.FeatureCollection {
  return { type: 'FeatureCollection', features: [] }
}

/**
 * Adds the browse map's images, sources (all empty) and layers: the track line
 * with direction arrows and start/end pins, the clustered clip markers, and
 * the spider used to separate co-located markers. Call once the style has
 * loaded. selectedClipId is highlighted from the start.
 */
export function addTrackMapLayers(map: maplibregl.Map, selectedClipId: number | null) {
  addArrowImage(map)
  addPinImage(map, 'pin-start', '#34d399')
  addPinImage(map, 'pin-end', '#f87171')

  // ── Track ────────────────────────────────────────────────────────────────
  map.addSource(TRACK_SRC, { type: 'geojson', data: emptyFC() })
  map.addSource(ENDPOINTS_SRC, { type: 'geojson', data: emptyFC() })

  map.addLayer({
    id: 'track-line',
    type: 'line',
    source: TRACK_SRC,
    layout: { 'line-join': 'round', 'line-cap': 'round' },
    paint: { 'line-color': '#4f8ef7', 'line-width': 2.5, 'line-opacity': 0.85 },
  })

  map.addLayer({
    id: 'track-arrows',
    type: 'symbol',
    source: TRACK_SRC,
    layout: {
      'symbol-placement': 'line',
      'symbol-spacing': 60,
      'icon-image': 'track-arrow',
      'icon-size': 0.9,
      'icon-rotation-alignment': 'map',
      'icon-keep-upright': false,
      'icon-allow-overlap': false,
    },
  })

  map.addLayer({
    id: 'track-endpoints',
    type: 'symbol',
    source: ENDPOINTS_SRC,
    layout: {
      'icon-image': ['match', ['get', 'role'], 'start', 'pin-start', 'pin-end'],
      'icon-size': 1,
      'icon-allow-overlap': true,
    },
  })

  // ── Markers ──────────────────────────────────────────────────────────────
  map.addSource(MARKERS_SRC, {
    type: 'geojson',
    data: emptyFC(),
    cluster: true,
    clusterMaxZoom: 16,
    clusterRadius: 40,
  })

  // Cluster circles
  map.addLayer({
    id: 'markers-clusters',
    type: 'circle',
    source: MARKERS_SRC,
    filter: ['has', 'point_count'],
    paint: {
      'circle-color': ['step', ['get', 'point_count'], '#4f8ef7', 5, '#a78bfa', 20, '#f59e0b'],
      'circle-radius': ['step', ['get', 'point_count'], 14, 5, 18, 20, 22],
      'circle-stroke-width': 2,
      'circle-stroke-color': 'rgba(255,255,255,0.2)',
    },
  })

  map.addLayer({
    id: 'markers-cluster-count',
    type: 'symbol',
    source: MARKERS_SRC,
    filter: ['has', 'point_count'],
    layout: {
      'text-field': '{point_count_abbreviated}',
      'text-font': ['Noto Sans Bold'],
      'text-size': 11,
    },
    paint: { 'text-color': '#fff' },
  })

  // Individual (unclustered) markers
  map.addLayer({
    id: 'markers-unclustered',
    type: 'circle',
    source: MARKERS_SRC,
    filter: ['!', ['has', 'point_count']],
    paint: {
      'circle-radius': 6,
      'circle-color': [
        'match',
        ['get', 'kind'],
        'sentry',
        '#f59e0b',
        'saved',
        '#60a5fa',
        '#94a3b8',
      ],
      'circle-stroke-width': 2,
      'circle-stroke-color': [
        'case',
        ['==', ['get', 'id'], selectedClipId ?? -1],
        '#fff',
        'rgba(255,255,255,0.25)',
      ],
      'circle-stroke-opacity': 1,
    },
  })

  // ── Spider ───────────────────────────────────────────────────────────────
  map.addSource(SPIDER_SRC, { type: 'geojson', data: emptyFC() })
  map.addSource(SPIDER_LEGS_SRC, { type: 'geojson', data: emptyFC() })

  map.addLayer({
    id: 'spider-legs',
    type: 'line',
    source: SPIDER_LEGS_SRC,
    paint: { 'line-color': 'rgba(255,255,255,0.25)', 'line-width': 1 },
  })

  map.addLayer({
    id: 'spider-markers',
    type: 'circle',
    source: SPIDER_SRC,
    paint: {
      'circle-radius': 7,
      'circle-color': [
        'match',
        ['get', 'kind'],
        'sentry',
        '#f59e0b',
        'saved',
        '#60a5fa',
        '#94a3b8',
      ],
      'circle-stroke-width': 2,
      'circle-stroke-color': 'rgba(255,255,255,0.5)',
    },
  })
}
