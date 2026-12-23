import { useEffect, useMemo } from 'preact/hooks'
import { at, useData } from './api'
import { setQ, usePlace } from './route'
import type { Account, Overview, Platform, Profile } from './types'

/** The profile being looked at. With one profile there is nothing to choose. */
export function useProfile() {
  const { data } = useData<Profile[]>('/v1/profiles')
  const place = usePlace()
  const id = place.q.profile ?? localStorage.getItem('profile') ?? ''
  const all = data ?? []
  const one = all.find((p) => p.id === id)
  return {
    profiles: all,
    profile: one ?? (all.length === 1 ? all[0] : undefined),
    /** Empty means all profiles. */
    id: one && all.length > 1 ? one.id : '',
    zone: (one ?? all[0])?.timezone,
    choose(next: string) {
      next ? localStorage.setItem('profile', next) : localStorage.removeItem('profile')
      setQ({ profile: next || undefined }, true)
    },
  }
}

export function useAccounts(everywhere = false) {
  const { id } = useProfile()
  const res = useData<Account[]>('/v1/accounts')
  const accounts = useMemo(() => (res.data ?? []).filter((a) => everywhere || !id || a.profileId === id), [res.data, id, everywhere])
  const byId = useMemo(() => new Map((res.data ?? []).map((a) => [a.id, a])), [res.data])
  return { ...res, accounts, byId }
}

export function usePlatforms() {
  const { data } = useData<Platform[]>('/v1/platforms')
  return useMemo(() => new Map((data ?? []).map((p) => [p.id, p])), [data])
}

export const useOverview = () => {
  const { id } = useProfile()
  return useData<Overview>(at('/v1/overview', { profileId: id })).data
}
export const useMe = () => useOverview()?.me
const levels: Record<string, number> = { viewer: 1, editor: 2, admin: 3, owner: 4 }
export const can = (role: string | undefined, need: 'editor' | 'admin') => (levels[role ?? ''] ?? 0) >= levels[need]

export function useTitle(title: string) {
  useEffect(() => {
    document.title = title === 'Vocero' ? title : `${title} – Vocero`
  }, [title])
}

export function theme(next?: string) {
  if (next !== undefined) next ? localStorage.setItem('theme', next) : localStorage.removeItem('theme')
  const now = localStorage.getItem('theme') ?? ''
  now ? (document.documentElement.dataset.theme = now) : delete document.documentElement.dataset.theme
  return now
}
