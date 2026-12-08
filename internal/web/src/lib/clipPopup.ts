import type { ClipListItem } from '@/types'

export const KIND_COLORS: Record<ClipListItem['kind'], string> = {
  sentry: '#f59e0b',
  saved: '#60a5fa',
  recent: '#94a3b8',
}

type PopupClip = Pick<ClipListItem, 'clip_ts' | 'kind' | 'reason' | 'city'>

/**
 * Builds the map popup for a clip as DOM nodes.
 *
 * `reason` and `city` come from event.json on the footage drive, so they are
 * untrusted: every field is set with textContent, never parsed as HTML, and the
 * play button gets a real listener instead of an inline onclick (which a CSP
 * would block anyway).
 */
export function buildClipPopup(
  clip: PopupClip,
  onPlay: () => void,
  doc: Document = document,
): HTMLElement {
  const el = (tag: string, className: string, text?: string) => {
    const node = doc.createElement(tag)
    node.className = className
    if (text != null) node.textContent = text
    return node
  }

  const root = el('div', 'clip-popup')
  const header = el('div', 'clip-popup__header')
  const time = new Date(clip.clip_ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  header.append(el('span', 'clip-popup__time', time))
  const kind = el('span', 'clip-popup__kind', clip.kind)
  kind.style.color = KIND_COLORS[clip.kind] ?? KIND_COLORS.recent
  header.append(kind)
  root.append(header)

  if (clip.reason) root.append(el('div', 'clip-popup__meta', clip.reason))
  if (clip.city) root.append(el('div', 'clip-popup__meta clip-popup__city', clip.city))

  const play = el('button', 'clip-popup__play', '▶ Play') as HTMLButtonElement
  play.type = 'button'
  play.addEventListener('click', onPlay)
  root.append(play)
  return root
}
