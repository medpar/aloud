import { useEffect, useState } from 'preact/hooks'

export interface Place {
  path: string
  q: Record<string, string>
}
const read = (): Place => ({ path: location.pathname.replace(/\/+$/, '') || '/', q: Object.fromEntries(new URLSearchParams(location.search)) })
let here = read()
const watch = new Set<() => void>()
const moved = () => {
  here = read()
  watch.forEach((f) => f())
}
addEventListener('popstate', moved)

export function go(to: string, replace = false) {
  if (to === location.pathname + location.search) return
  history[replace ? 'replaceState' : 'pushState'](null, '', to)
  moved()
}

/** Changes some parameters of the address and keeps the rest. */
export function setQ(change: Record<string, string | undefined>, replace = false) {
  const q = new URLSearchParams(location.search)
  for (const [k, v] of Object.entries(change)) v ? q.set(k, v) : q.delete(k)
  const s = q.toString()
  go(location.pathname + (s ? '?' + s : ''), replace)
}

export function usePlace() {
  const [, draw] = useState(0)
  useEffect(() => {
    const f = () => draw((n) => n + 1)
    watch.add(f)
    return () => void watch.delete(f)
  }, [])
  return here
}

document.addEventListener('click', (e) => {
  const a = (e.target as Element).closest?.('a')
  if (!a || e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || a.target || a.hasAttribute('download') || a.origin !== location.origin) return
  if (a.dataset.out !== undefined) return
  e.preventDefault()
  go(a.pathname + a.search)
})
