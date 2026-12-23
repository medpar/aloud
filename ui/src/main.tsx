import { render } from 'preact'
import { useEffect, useState } from 'preact/hooks'
import { listen, signedOut, useData } from './api'
import { Compose } from './pages/compose'
import { Door } from './pages/door'
import { PostPanel } from './pages/post'
import { Posts } from './pages/posts'
import { go, setQ, usePlace } from './route'
import { can, theme, useMe, useOverview, useProfile } from './state'
import type { ComponentType } from 'preact'
import { Btn, Icon, Menu, Voice, Wordmark } from './ui'

theme()

/** Loads a page when it is first opened. */
function later(load: () => Promise<ComponentType>) {
  let Page: ComponentType | undefined
  const Later = () => {
    const [, draw] = useState(0)
    useEffect(() => {
      if (!Page) void load().then((p) => { Page = p; draw(1) })
    }, [])
    return Page ? <Page /> : <p class="loading">Loading</p>
  }
  return Later
}

const pages: Record<string, ComponentType> = {
  '/posts': Posts,
  '/inbox': later(() => import('./pages/inbox').then((m) => m.Inbox)),
  '/stats': later(() => import('./pages/stats').then((m) => m.Stats)),
  '/automations': later(() => import('./pages/automations').then((m) => m.Automations)),
  '/accounts': later(() => import('./pages/accounts').then((m) => m.Accounts)),
  '/agents': later(() => import('./pages/agents').then((m) => m.Agents)),
  '/settings': later(() => import('./pages/settings').then((m) => m.Settings)),
}
const Outside = later(() => import('./pages/outside').then((m) => m.Outside))

function Side() {
  const place = usePlace()
  const o = useOverview()
  const { profiles, id, choose } = useProfile()
  const link = (to: string, label: string, sign?: { n: number; why: string; bad?: boolean }, small = true) => (
    <a href={to} aria-current={place.path.startsWith(to) ? 'page' : undefined} class={small ? '' : 'big-only'}>
      {label}
      {!!sign?.n && <b class={sign.bad ? 'bad' : ''} title={sign.why}><span class="hush">{sign.why}: </span>{sign.n}</b>}
    </a>
  )
  const waiting = o?.posts.review ?? 0
  const unread = Object.values(o?.unread ?? {}).reduce((a, b) => a + b, 0)
  const admin = can(o?.me.role, 'admin')
  return (
    <aside class="side">
      <Wordmark href="/posts" />
      {profiles.length > 1 && (
        <select class="pick" aria-label="Profile" value={id} onChange={(e) => choose(e.currentTarget.value)}>
          <option value="">All profiles</option>
          {profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
        </select>
      )}
      <nav class="nav" aria-label="Main">
        {link('/posts', 'Posts', { n: waiting, why: 'waiting for approval' })}
        {link('/inbox', 'Inbox', { n: unread, why: 'unread' })}
        {can(o?.me.role, 'editor') && <button type="button" class="only-small add" aria-label="New post" onClick={() => setQ({ write: 'new' })}><Icon name="plus" size={20} /></button>}
        {link('/stats', 'Stats')}
        {link('/automations', 'Automations', undefined, false)}
        {link('/accounts', 'Accounts', { n: o?.accountsToReconnect ?? 0, why: 'to reconnect', bad: true }, false)}
        {link('/agents', 'Agents', undefined, false)}
      </nav>
      <div class="last">
        <nav class="nav big-only" aria-label="Workspace">{link('/settings', 'Settings')}</nav>
        <div class="only-small" style={{ flex: 1 }}>
          <Menu label="More" text="More" actions={[
            { label: o?.accountsToReconnect ? `Accounts (${o.accountsToReconnect} to reconnect)` : 'Accounts', href: '/accounts' },
            { label: 'Automations', href: '/automations' },
            admin && { label: 'Agents', href: '/agents' },
            { label: 'Settings', href: '/settings' },
            ...(profiles.length > 1 ? [{ id: '', name: 'all profiles' }, ...profiles].filter((p) => p.id !== id).map((p) => ({ label: `Show ${p.name}`, do: () => choose(p.id) })) : []),
          ]} />
        </div>
      </div>
    </aside>
  )
}

function App() {
  const place = usePlace()
  useEffect(listen, [])
  useEffect(() => {
    if (!pages[place.path]) go('/posts', true)
  }, [place.path])
  useEffect(() => {
    const keys = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || (e.target as Element).closest('input, textarea, select, dialog, [contenteditable]')) return
      if (e.key === 'n' || e.key === 'c') setQ({ write: 'new' })
      else if (e.key === '/') document.querySelector<HTMLElement>('[data-search]')?.focus()
      else return
      e.preventDefault()
    }
    addEventListener('keydown', keys)
    return () => removeEventListener('keydown', keys)
  }, [])
  const Page = pages[place.path]
  return (
    <div class="app">
      <Side />
      <main class="main">{Page && <Page key={place.path} />}</main>
      {place.q.write ? <Compose key={place.q.write + (place.q.at ?? '')} id={place.q.write} /> : place.q.post && <PostPanel key={place.q.post} id={place.q.post} />}
    </div>
  )
}

/** A bar button present on every page that can start a post. */
export const NewPost = () => (can(useMe()?.role, 'editor') ? <span class="big-only"><Btn main icon="plus" onClick={() => setQ({ write: 'new' })}>New post</Btn></span> : null)

interface State { fresh: boolean; locked: boolean; signedIn: boolean; name: string }
function Root() {
  const place = usePlace()
  const [out, setOut] = useState(false)
  const { data, error } = useData<State>('/auth/state')
  useEffect(() => {
    const f = () => setOut(true)
    signedOut.add(f)
    return () => void signedOut.delete(f)
  }, [])
  if (/^\/(c|p|u)\//.test(place.path)) return <Outside />
  if (error) return <p class="loading">Vocero is not answering. Reload the page to try again.</p>
  if (!data) return null
  if (place.path.startsWith('/join/')) return <Door mode={data.fresh ? 'signup' : 'join'} />
  if (data.fresh) return <Door mode="signup" locked={data.locked} />
  if (!data.signedIn || out) return <Door mode="login" />
  if (place.path === '/oauth/authorize') return <Outside />
  return <App />
}

render(<><Root /><Voice /></>, document.getElementById('app')!)
