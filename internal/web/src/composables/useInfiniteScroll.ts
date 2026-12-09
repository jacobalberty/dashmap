import { onUnmounted, watch, type Ref, type WatchSource } from 'vue'

/**
 * Calls onMore whenever `sentinel` scrolls into view.
 *
 * The sentinel usually sits at the end of a list rendered with v-if/v-for, so
 * the element appears, disappears and is replaced as the list changes. The
 * observer follows the ref rather than observing once on mount, when the
 * element may not exist yet.
 *
 * An observer only reports changes, so a sentinel still in view after a page
 * has loaded would never fire again. Pass `recheck` (e.g. the item count) to
 * observe it afresh whenever that changes, which reports its current state.
 */
export function useInfiniteScroll(
  sentinel: Ref<Element | null | undefined>,
  onMore: () => void,
  recheck?: WatchSource,
) {
  const observer = new IntersectionObserver(
    (entries) => {
      if (entries.some((e) => e.isIntersecting)) onMore()
    },
    { threshold: 0.1 },
  )
  watch(
    sentinel,
    (el, old) => {
      if (old) observer.unobserve(old)
      if (el) observer.observe(el)
    },
    { immediate: true, flush: 'post' },
  )
  if (recheck) {
    watch(
      recheck,
      () => {
        const el = sentinel.value
        if (!el) return
        observer.unobserve(el)
        observer.observe(el)
      },
      { flush: 'post' },
    )
  }
  onUnmounted(() => observer.disconnect())
}
