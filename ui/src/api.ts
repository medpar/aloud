import { useCallback, useEffect, useState } from 'preact/hooks'
import type { Issue } from './types'

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public fix = '',
    public field = '',
    public issues: Issue[] = [],
  ) {
    super(message)
  }
}

export const problem = (e: unknown) => (e instanceof ApiError ? [e.message, e.fix].filter(Boolean).join(' ') : 'Vocero did not answer. Check your connection.')

export async function api<T = unknown>(method: string, path: string, body?: unknown): Promise<T> {
  const file = body instanceof FormData || body instanceof Blob
  const res = await fetch(path, {
    method,
    headers: body === undefined || file ? {} : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : file ? (body as BodyInit) : JSON.stringify(body),
  })
  const out = (res.headers.get('Content-Type') ?? '').includes('json') ? await res.json() : null
  if (res.ok) return out as T
  const e = out?.error ?? {}
  if (res.status === 401 && path.startsWith('/v1/')) signedOut.forEach((f) => f())
  throw new ApiError(res.status, e.code ?? '', e.message ?? `The server answered ${res.status}.`, e.fix, e.field, e.issues)
}

export const signedOut = new Set<() => void>()

/* Every GET is kept by its address and shared by everything on screen that
   asks for it. News from the server marks what it touches as old. */
interface Entry {
  data?: any
  error?: unknown
  old: boolean
  asking?: Promise<void>
  watch: Set<() => void>
}
const kept = new Map<string, Entry>()

function entry(path: string) {
  let e = kept.get(path)
  if (!e) kept.set(path, (e = { old: true, watch: new Set() }))
  return e
}

function ask(path: string, e = entry(path)): Promise<void> {
  if (e.asking) return e.asking
  e.old = false
  e.asking = api('GET', path)
    .then(
      (data) => {
        e.data = data
        e.error = undefined
      },
      (error) => {
        e.error = error
      },
    )
    .then(() => {
      e.asking = undefined
      e.watch.forEach((f) => f())
      if (e.old && e.watch.size) return ask(path, e)
    })
  return e.asking
}

export function refresh(...starts: string[]) {
  for (const [path, e] of kept) {
    if (!starts.some((s) => path.startsWith(s))) continue
    e.old = true
    if (e.watch.size) void ask(path, e)
    else if (!e.asking) kept.delete(path)
  }
}

export interface Data<T> {
  data?: T
  error?: unknown
  loading: boolean
}

export function useData<T>(path: string | null | false | undefined): Data<T> {
  const [, draw] = useState(0)
  useEffect(() => {
    if (!path) return
    const e = entry(path)
    const f = () => draw((n) => n + 1)
    e.watch.add(f)
    if (e.old) void ask(path, e)
    else if (e.data !== shown?.data || e.error !== shown?.error) f() // it came after drawing and before watching
    return () => void e.watch.delete(f)
  }, [path])
  const e = path ? kept.get(path) : undefined
  const shown = e && { data: e.data, error: e.error }
  return { data: e?.data, error: e?.error, loading: !!path && !e?.data && !e?.error }
}

/** Lists that come in pages: more() adds the next one. */
export function usePages<T>(path: string) {
  const [count, setCount] = useState(1)
  const [, draw] = useState(0)
  useEffect(() => setCount(1), [path])
  const pages: { data: T[]; next?: string }[] = []
  let cursor: string | undefined
  let last: Entry | undefined
  const paths: string[] = []
  for (let i = 0; i < count; i++) {
    const p = cursor ? `${path}${path.includes('?') ? '&' : '?'}cursor=${encodeURIComponent(cursor)}` : path
    paths.push(p)
    last = entry(p)
    if (!last.data) break
    pages.push(last.data)
    cursor = last.data.next
    if (!cursor) break
  }
  const key = paths.join(' ')
  const shown = { data: last?.data, error: last?.error }
  useEffect(() => {
    const f = () => draw((n) => n + 1)
    const list = paths.map((p) => [p, entry(p)] as const)
    for (const [p, e] of list) {
      e.watch.add(f)
      if (e.old) void ask(p, e)
    }
    if (last?.data !== shown.data || last?.error !== shown.error) f()
    return () => list.forEach(([, e]) => e.watch.delete(f))
  }, [key])
  const more = useCallback(() => setCount((n) => n + 1), [])
  return { items: pages.flatMap((p) => p.data), more: cursor ? more : undefined, error: last?.error, loading: !pages.length && !last?.error }
}

const touches: Record<string, string[]> = {
  posts: ['/v1/posts', '/v1/overview', '/v1/queues', '/v1/stats', '/v1/activity'],
  inbox: ['/v1/inbox', '/v1/overview', '/v1/contacts', '/v1/automations'],
  accounts: ['/v1/accounts', '/v1/overview', '/v1/platforms', '/v1/groups', '/v1/stats'],
}

export function listen() {
  const src = new EventSource('/v1/events')
  let first = true
  src.onmessage = (m) => refresh(...(touches[m.data] ?? []))
  src.onopen = () => {
    if (!first) refresh('/v1/') // something may have changed while we were away
    first = false
  }
  return () => src.close()
}

/** Address with only the parameters that have a value. */
export function at(path: string, q: Record<string, string | number | boolean | undefined | null>) {
  const s = new URLSearchParams()
  for (const [k, v] of Object.entries(q)) if (v !== undefined && v !== null && v !== '' && v !== false) s.set(k, String(v))
  const t = s.toString()
  return t ? `${path}?${t}` : path
}
