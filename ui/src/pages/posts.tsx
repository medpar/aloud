import { useEffect, useMemo, useState } from 'preact/hooks'
import { api, at, problem, refresh, useData, usePages } from '../api'
import { addDays, big, day, dayKey, dayNames, many, time, weekStart, when } from '../format'
import { NewPost } from '../main'
import { setQ, usePlace } from '../route'
import { can, useAccounts, useMe, useProfile, useTitle } from '../state'
import type { Post, Queue } from '../types'
import { act, askFor, Btn, Check, Empty, Filter, Mark, networkNames, say, Search, Waiting } from '../ui'
import { Library } from './library'
import { QueueView } from './queue'

export const statusName: Record<string, string> = {
  draft: 'Draft', review: 'Needs approval', scheduled: 'Scheduled', publishing: 'Going out', published: 'Published', partial: 'Partly failed', failed: 'Failed', removed: 'Removed',
}
export const statusTone: Record<string, string> = { review: 'warn', partial: 'bad', failed: 'bad', published: 'soft', draft: 'soft', removed: 'soft' }

const small = matchMedia('(max-width: 760px)')

export function Posts() {
  const { q } = usePlace()
  const { id: profile } = useProfile()
  const { accounts, data: all } = useAccounts()
  const [narrow, setNarrow] = useState(small.matches)
  useEffect(() => {
    const f = () => setNarrow(small.matches)
    small.addEventListener('change', f)
    return () => small.removeEventListener('change', f)
  }, [])
  useTitle('Posts')
  const view = q.view ?? 'month'
  const tab = (v: string, label: string) => <a key={v} href={at('/posts', { view: v === 'month' ? undefined : v })} aria-current={view === v ? 'page' : undefined}>{label}</a>
  const filters = { profileId: profile, status: q.status, accountId: q.account, q: q.q }
  const posts = view === 'month' || view === 'week' || view === 'list'
  return (
    <>
      <div class="bar">
        <h1>Posts</h1>
        <nav class="tabs" aria-label="View">
          {tab('month', narrow ? 'Calendar' : 'Month')}
          {!narrow && tab('week', 'Week')}
          {tab('list', 'List')}
          {tab('queue', 'Queue')}
          {tab('media', 'Media')}
        </nav>
        <div class="row end wrap">
          {posts && (
            <>
              <Search label="Search posts" value={q.q ?? ''} onInput={(v) => setQ({ q: v }, true)} />
              <Filter label="Status" value={q.status} onInput={(v) => setQ({ status: v })} choices={[['', 'Any status'], ...['scheduled', 'review', 'draft', 'published'].map((s): [string, string] => [s, statusName[s]]), ['failed,partial', 'Failed']]} />
              {accounts.length > 1 && <Filter label="Account" value={q.account} onInput={(v) => setQ({ account: v })} choices={[['', 'All accounts'], ...accounts.map((a): [string, string] => [a.id, `${networkNames[a.platform]} ${a.username || a.name}`])]} />}
            </>
          )}
          <NewPost />
        </div>
      </div>
      {posts && all && !all.length && <div class="strip">Nothing can go out yet. <a class="btn main" href="/accounts">Connect an account</a></div>}
      {view === 'queue' ? <QueueView /> : view === 'media' ? <Library /> : view === 'list' ? <List filters={filters} /> : <Calendar filters={filters} view={narrow ? 'agenda' : (view as 'month' | 'week')} />}
    </>
  )
}

type Filters = { profileId: string; status?: string; accountId?: string; q?: string }

/** What the row says about how the post did, or what it needs. */
export const engagement = (p: Post) => {
  let n = 0
  let any = false
  for (const t of p.targets)
    for (const k of ['likes', 'comments', 'shares', 'saves', 'clicks']) {
      if (t.stats?.[k] === undefined) continue
      n += t.stats[k]
      any = true
    }
  return any ? n : undefined
}
const title = (p: Post) => p.text.split('\n')[0] || (p.media?.length ? many(p.media.length, 'file') + ' without text' : 'Empty draft')
export const Networks = ({ of, size = 14 }: { of: Post; size?: number }) => (
  <span class="marks">
    {of.targets.map((t) => <Mark key={t.id} of={t.platform} size={size} bad={t.status === 'failed'} />)}
  </span>
)

/* ---------- calendar ---------- */

function Calendar({ filters, view }: { filters: Filters; view: 'month' | 'week' | 'agenda' }) {
  const { q } = usePlace()
  const { zone } = useProfile()
  const today = dayKey(Date.now(), zone)
  const on = /^\d{4}-\d\d-\d\d$/.test(q.on ?? '') ? q.on : today
  const month = on.slice(0, 7)
  const weekly = view === 'week'
  const coming = view === 'agenda' && !q.on // on a phone, start with what is next
  const from = weekly ? weekStart(on) : coming ? today : view === 'agenda' ? month + '-01' : weekStart(month + '-01')
  const nextMonth = addDays(month + '-28', 5).slice(0, 7)
  const last = addDays(nextMonth + '-01', -1)
  const until = weekly ? addDays(from, 6) : coming ? addDays(today, 60) : view === 'agenda' ? last : addDays(weekStart(last), 6)
  const res = usePages<Post>(at('/v1/posts', { ...filters, from, until, limit: 200 }))
  useEffect(() => res.more?.(), [res.more])
  const days = useMemo(() => {
    const out = new Map<string, Post[]>()
    for (let d = from; d <= until; d = addDays(d, 1)) out.set(d, [])
    for (const p of res.items) if (p.at) out.get(dayKey(p.at, zone))?.push(p)
    for (const l of out.values()) l.sort((a, b) => a.at!.localeCompare(b.at!))
    return out
  }, [res.items, from, until, zone])
  const move = (n: number) => setQ({ on: weekly ? addDays(on, 7 * n) : coming && n < 0 ? month + '-01' : n < 0 ? addDays(month + '-01', -1).slice(0, 7) + '-01' : nextMonth + '-01' })
  const name = coming ? 'Coming up' : weekly
    ? `${day(from, { day: 'numeric', month: 'short' })} to ${day(until, { day: 'numeric', month: 'short', year: 'numeric' })}`
    : day(month + '-01', { month: 'long', year: 'numeric' })
  const writer = can(useMe()?.role, 'editor')
  const open = useOpenSlots(weekly && writer ? filters.profileId : null, res.items)
  const [over, setOver] = useState('')

  const drop = async (e: DragEvent, d: string) => {
    e.preventDefault()
    setOver('')
    const p = res.items.find((x) => x.id === e.dataTransfer!.getData('text/plain'))
    if (!p?.at || dayKey(p.at, zone) === d) return
    const before = p.at
    const hour = new Intl.DateTimeFormat('en-GB', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23', timeZone: zone }).format(new Date(p.at))
    const moved = await act<Post>('PATCH', `/v1/posts/${p.id}`, { at: `${d}T${hour}`, timezone: zone }, undefined, '/v1/posts', '/v1/overview')
    if (moved) {
      say(`Moved to ${when(moved.at!, zone, true)}`, 'Undo', () => void act('PATCH', `/v1/posts/${p.id}`, { at: before }, undefined, '/v1/posts', '/v1/overview'))
    }
  }

  const add = (d: string) => writer && d >= today && <Btn plain class="add" icon="plus" label={`New post on ${day(d)}`} onClick={() => setQ({ write: 'new', at: d })} />
  const head = (
    <div class="row" style={{ padding: view === 'agenda' ? '8px 4px 0 16px' : '10px 20px' }}>
      <h2 class="grow" style={{ padding: 0, fontSize: 'var(--head)' }}>{name}</h2>
      {coming || (view !== 'agenda' && today >= from && today <= until) ? null : <Btn onClick={() => setQ({ on: undefined })}>Today</Btn>}
      <Btn plain icon="left" label={weekly ? 'Previous week' : 'Previous month'} onClick={() => move(-1)} />
      <Btn plain icon="right" label={weekly ? 'Next week' : 'Next month'} onClick={() => move(1)} />
    </div>
  )
  if (res.error) return <Waiting of={res} />
  if (view === 'agenda') {
    const busy = [...days].filter(([, l]) => l.length)
    return (
      <div class="scroll agenda">
        {head}
        {busy.map(([d, l]) => (
          <section key={d}>
            <h2>{d === today ? `Today, ${day(d, { day: 'numeric', month: 'long' })}` : day(d, { weekday: 'long', day: 'numeric', month: 'long' })}</h2>
            {l.map((p) => <Entry key={p.id} p={p} zone={zone} />)}
          </section>
        ))}
        {!busy.length && !res.loading && <Nothing filtered={!!(filters.status || filters.accountId || filters.q)} />}
      </div>
    )
  }
  return (
    <div class="scroll" style={{ display: 'flex', flexDirection: 'column' }}>
      {head}
      <div class={`cal grow ${weekly ? 'week' : ''}`}>
        {weekly
          ? [...days.keys()].map((d) => <div key={d} class={`name ${d === today ? 'today' : ''}`}><span class="date">{day(d, { weekday: 'short', day: 'numeric' })}</span></div>)
          : dayNames().map((n) => <div key={n} class="name">{n}</div>)}
        {[...days].map(([d, l]) => {
          const shown = weekly || l.length < 6 ? l : l.slice(0, 4)
          return (
            <div key={d} class={`day ${!weekly && d.slice(0, 7) !== month ? 'out' : ''} ${d === today ? 'today' : ''} ${over === d ? 'over' : ''}`}
              onDragOver={(e) => { e.preventDefault(); if (over !== d) setOver(d) }} onDragLeave={(e) => !e.currentTarget.contains(e.relatedTarget as Node) && setOver('')} onDrop={(e) => drop(e, d)}>
              {!weekly && (
                <div class="top">
                  <span class="date">{Number(d.slice(8)) === 1 ? day(d, { day: 'numeric', month: 'short' }) : Number(d.slice(8))}</span>
                  {add(d)}
                </div>
              )}
              {weekly
                ? [...shown, ...open.filter((s) => dayKey(s, zone) === d)].sort((a, b) => (typeof a === 'string' ? a : a.at!).localeCompare(typeof b === 'string' ? b : b.at!)).map((x) =>
                    typeof x === 'string' ? <button key={x} type="button" class="slot" onClick={() => setQ({ write: 'new', at: x })}>{time(x, zone)} open</button> : <Entry key={x.id} p={x} zone={zone} size="card" writer={writer} />)
                : shown.map((p) => <Entry key={p.id} p={p} zone={zone} size={l.length < 3 ? 'roomy' : undefined} writer={writer} />)}
              {l.length > shown.length && <button type="button" class="more" onClick={() => setQ({ view: 'week', on: d })}>{l.length - shown.length} more</button>}
              {weekly && add(d)}
            </div>
          )
        })}
      </div>
    </div>
  )
}

/** Queue times that nothing has taken yet. */
function useOpenSlots(profile: string | null, posts: Post[]) {
  const { data } = useData<Queue[]>(profile !== null && at('/v1/queues', { profileId: profile }))
  const first = data?.[0]?.id
  const { data: slots } = useData<string[]>(first && `/v1/queues/${first}/slots?count=30`)
  return useMemo(() => {
    const taken = new Set(posts.map((p) => p.at?.slice(0, 16)))
    return (slots ?? []).filter((s) => !taken.has(s.slice(0, 16)))
  }, [slots, posts])
}

const signs: Record<string, [string, string]> = { review: ['warn', 'Approve'], failed: ['bad', 'Failed'], partial: ['bad', 'Failed'], draft: ['soft', 'Draft'], publishing: ['', 'Going out'] }

function Entry({ p, zone, size, writer }: { p: Post; zone?: string; size?: 'roomy' | 'card'; writer?: boolean }) {
  const sign = signs[p.status]
  const says = `${statusName[p.status]}, ${when(p.at!, zone)}. ${title(p)}`
  const drag = writer && ['scheduled', 'review', 'draft'].includes(p.status)
  const pic = size && p.media?.find((m) => m.kind === 'image' && !m.purged)
  return (
    <button type="button" class={`item ${p.status} ${size ?? ''}`} title={says} draggable={drag} onDragStart={(e) => e.dataTransfer!.setData('text/plain', p.id)} onClick={() => setQ({ post: p.id })}>
      <span class="line">
        <time dateTime={p.at}>{time(p.at!, zone)}</time>
        {sign && <span class={`sign ${sign[0]}`}>{sign[1]}</span>}
        {!size && <span class="cut">{title(p)}</span>}
      </span>
      {size && <span class="text">{p.text || title(p)}</span>}
      {pic && <img src={`/v1/media/${pic.id}/thumb`} alt="" loading="lazy" draggable={false} />}
      {size && <Networks of={p} size={size === 'card' ? 14 : 13} />}
    </button>
  )
}

/* ---------- list ---------- */

function Nothing({ filtered }: { filtered: boolean }) {
  const { accounts, data } = useAccounts()
  if (filtered) return <Empty title="Nothing matches"><p class="soft">No post fits these filters.</p><Btn onClick={() => setQ({ q: undefined, status: undefined, account: undefined })}>Clear filters</Btn></Empty>
  if (data && !accounts.length)
    return (
      <Empty title="Connect an account to begin">
        <p class="soft">Vocero publishes to the accounts you connect. After that, posts come from you or from your agents.</p>
        <a class="btn main-action" href="/accounts">Connect an account</a>
      </Empty>
    )
  return (
    <Empty title="No posts here yet">
      <p class="soft">Write one, or let Claude Code or Codex send them.</p>
      <div class="row"><NewPost /><a class="btn" href="/agents" style={{ marginTop: 6 }}>Connect an agent</a></div>
    </Empty>
  )
}

function List({ filters }: { filters: Filters }) {
  const { zone } = useProfile()
  const res = usePages<Post>(at('/v1/posts', { ...filters, limit: 50 }))
  const writer = can(useMe()?.role, 'editor')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const items = res.items
  const chosen = items.filter((p) => picked.has(p.id))
  const pick = (id: string, on: boolean) => {
    const next = new Set(picked)
    on ? next.add(id) : next.delete(id)
    setPicked(next)
  }
  const remove = async () => {
    const n = chosen.length
    if ((await askFor({ title: `Delete ${many(n, 'post')}?`, body: 'They leave Vocero. What is already on a network stays there.', yes: 'Delete', danger: true })) === null) return
    for (const p of chosen) if (!(await act('DELETE', `/v1/posts/${p.id}`))) break
    setPicked(new Set())
    refresh('/v1/posts', '/v1/overview')
    say(`Deleted ${many(n, 'post')}`)
  }
  const approve = async () => {
    for (const p of chosen) if (p.status === 'review') await act('POST', `/v1/posts/${p.id}/review`, { approve: true, seen: p.updatedAt })
    setPicked(new Set())
    refresh('/v1/posts', '/v1/overview')
  }
  if (res.error || res.loading) return <Waiting of={res} />
  if (!items.length) return <div class="scroll"><Nothing filtered={!!(filters.status || filters.accountId || filters.q)} /></div>
  return (
    <div class="scroll">
      <table class="table flush fold">
        <thead>
          <tr>
            {writer && <th style={{ width: 30 }}><Check checked={chosen.length === items.length} part={!!chosen.length} onInput={(on) => setPicked(new Set(on ? items.map((p) => p.id) : []))}><span class="hush">Select all</span></Check></th>}
            {chosen.length ? (
              <th colSpan={6}>
                <span class="row">
                  {many(chosen.length, 'post')} selected
                  {chosen.some((p) => p.status === 'review') && <Btn onClick={approve}>Approve</Btn>}
                  <Btn danger onClick={remove}>Delete</Btn>
                </span>
              </th>
            ) : (
              <><th>Post</th><th>Goes to</th><th>When</th><th>Status</th><th>Written by</th><th class="n">Engagement</th></>
            )}
          </tr>
        </thead>
        <tbody>
          {items.map((p) => {
            const pic = p.media?.find((m) => !m.purged)
            const n = engagement(p)
            return (
              <tr key={p.id} class="open" onClick={() => setQ({ post: p.id })}>
                {writer && <td class="big-only" onClick={(e) => e.stopPropagation()}><Check checked={picked.has(p.id)} onInput={(on) => pick(p.id, on)}><span class="hush">Select</span></Check></td>}
                <td class="full first">
                  <div class="row" style={{ gap: 12 }}>
                    {pic && <Thumb id={pic.id} kind={pic.kind} />}
                    <a class="cut" style={{ textDecoration: 'none' }} href={at('/posts', { view: 'list', post: p.id })}>{title(p)}</a>
                    {!!p.thread?.length && <span class="soft small" style={{ flex: 'none' }}>+{p.thread.length} in thread</span>}
                  </div>
                </td>
                <td><Networks of={p} /></td>
                <td style={{ whiteSpace: 'nowrap' }}>{p.at ? when(p.at, zone) : <span class="soft">No date</span>}</td>
                <td class={statusTone[p.status]} style={{ whiteSpace: 'nowrap' }}>{statusName[p.status]}</td>
                <td class="soft big-only" style={{ whiteSpace: 'nowrap' }}>{p.author}</td>
                <td class="n big-only">{n === undefined ? '' : big(n)}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
      {res.more && <p class="page"><Btn onClick={res.more}>Show more</Btn></p>}
      <div class="row big-only" style={{ padding: '12px 20px' }}><ListTools /></div>
    </div>
  )
}

function ListTools() {
  const writer = can(useMe()?.role, 'editor')
  if (!writer) return null
  const upload = () => {
    const f = document.createElement('input')
    f.type = 'file'
    f.accept = '.csv,text/csv'
    f.onchange = async () => {
      try {
        const out = await api<{ error?: { message: string }; index: number }[]>('POST', '/v1/posts/import', f.files![0])
        const bad = out.filter((r) => r.error)
        refresh('/v1/posts', '/v1/overview')
        say(bad.length ? `${out.length - bad.length} imported. Row ${bad[0].index + 1}: ${bad[0].error!.message}` : `${many(out.length, 'post')} imported`)
      } catch (e) {
        say(problem(e))
      }
    }
    f.click()
  }
  return <Btn onClick={upload}>Import a CSV</Btn>
}

export const Thumb = ({ id, kind, size }: { id: string; kind: string; size?: number }) => {
  const [broken, setBroken] = useState(false)
  const style = size ? { width: size, height: size } : undefined
  return kind === 'document' || broken ? <span class="thumb file" style={style}>{kind === 'video' ? 'Video' : 'PDF'}</span> : <img class="thumb" style={style} src={`/v1/media/${id}/thumb`} alt="" loading="lazy" onError={() => setBroken(true)} />
}
