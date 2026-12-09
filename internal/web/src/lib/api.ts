import type {
  Envelope,
  Car,
  CalendarDay,
  ClipListItem,
  ClipMarker,
  TrackPoint,
  ClipDetail,
  ClipTrackPoint,
  Status,
  ClipsMeta,
  MarkersMeta,
  TrackMeta,
} from '@/types'

class APIError extends Error {
  constructor(
    public code: string,
    message: string,
  ) {
    super(message)
    this.name = 'APIError'
  }
}

export interface RequestOptions {
  /** Aborts the request, e.g. when a newer one supersedes it. */
  signal?: AbortSignal
}

type Params = Record<string, string | undefined>

/**
 * GETs an API path and unwraps the { data, meta, error } envelope.
 *
 * Errors are always APIErrors: the envelope's own error when the API sent
 * one, or an `http_<status>` error when the response was not a usable
 * envelope (a proxy's HTML error page, an empty body, a non-2xx status).
 */
async function request<T, M = unknown>(
  path: string,
  params?: Params,
  opts?: RequestOptions,
): Promise<{ data: T; meta: M }> {
  const url = new URL(path, location.origin)
  for (const [k, v] of Object.entries(params ?? {})) {
    if (v !== undefined && v !== '') url.searchParams.set(k, v)
  }
  const res = await fetch(url.toString(), { signal: opts?.signal })
  let env: (Envelope<T> & { meta: M }) | null = null
  try {
    env = await res.json()
  } catch {
    // not JSON; reported below
  }
  if (env?.error) throw new APIError(env.error.code, env.error.message)
  if (!res.ok || !env) {
    throw new APIError(
      `http_${res.status}`,
      `request failed: ${res.status} ${res.statusText ?? ''}`.trim(),
    )
  }
  return { data: env.data, meta: env.meta }
}

async function apiGet<T>(path: string, params?: Params, opts?: RequestOptions): Promise<T> {
  return (await request<T>(path, params, opts)).data
}

export function getCars(): Promise<Car[]> {
  return apiGet<Car[]>('/api/cars')
}

export function getCalendar(
  params: {
    from?: string
    to?: string
    tz?: string
    car?: string
  },
  opts?: RequestOptions,
): Promise<CalendarDay[]> {
  return apiGet<CalendarDay[]>(
    '/api/calendar',
    {
      from: params.from,
      to: params.to,
      tz: params.tz,
      car: params.car,
    },
    opts,
  )
}

export function getClips(
  params: {
    from: string
    to: string
    car?: string
    kind?: string
    limit?: number
    offset?: number
  },
  opts?: RequestOptions,
): Promise<{ data: ClipListItem[]; meta: ClipsMeta }> {
  return request<ClipListItem[], ClipsMeta>(
    '/api/clips',
    {
      from: params.from,
      to: params.to,
      car: params.car,
      kind: params.kind,
      limit: params.limit?.toString(),
      offset: params.offset?.toString(),
    },
    opts,
  )
}

export function getClipMarkers(
  params: {
    from: string
    to: string
    car?: string
  },
  opts?: RequestOptions,
): Promise<{ data: ClipMarker[]; meta: MarkersMeta }> {
  return request<ClipMarker[], MarkersMeta>(
    '/api/clip-markers',
    {
      from: params.from,
      to: params.to,
      car: params.car,
    },
    opts,
  )
}

export function getTrack(
  params: {
    from: string
    to: string
    car?: string
  },
  opts?: RequestOptions,
): Promise<{ data: TrackPoint[][]; meta: TrackMeta }> {
  return request<TrackPoint[][], TrackMeta>(
    '/api/track',
    {
      from: params.from,
      to: params.to,
      car: params.car,
    },
    opts,
  )
}

export function getClipDetail(id: number, opts?: RequestOptions): Promise<ClipDetail> {
  return apiGet<ClipDetail>(`/api/clips/${id}`, undefined, opts)
}

export function getClipTrack(id: number, opts?: RequestOptions): Promise<ClipTrackPoint[]> {
  return apiGet<ClipTrackPoint[]>(`/api/clips/${id}/track`, undefined, opts)
}

export function getStatus(car?: string): Promise<Status> {
  return apiGet<Status>('/api/status', { car })
}

export { APIError }
