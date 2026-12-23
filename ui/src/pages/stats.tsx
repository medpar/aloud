import { useEffect, useRef, useState } from 'preact/hooks'
import { at, useData, usePages } from '../api'
import { big, day, dayKey, dayNames, firstDay, many, num, percent, time, weekday } from '../format'
import { setQ, usePlace } from '../route'
import { can, useAccounts, useMe, useProfile, useTitle } from '../state'
import type { Report, ShortLink } from '../types'
import { act, askFor, Btn, copy, Empty, Filter, Mark, networkNames, Search, Waiting } from '../ui'

const periods: [string, string][] = [['7', 'Last 7 days'], ['30', 'Last 30 days'], ['90', 'Last 90 days'], ['365', 'Last year']]
type Metric = 'engagement' | 'views' | 'followers' | 'posts'

export function Stats() {
  const { q } = usePlace()
  const { id: profile } = useProfile()
  const { accounts } = useAccounts()
  useTitle('Stats')
  const links = q.show === 'links'
  const filters = { profileId: profile, days: q.days ?? '30', accountId: q.account }
  const res = useData<Report>(!links && at('/v1/stats', { ...filters, limit: 10, sort: q.sort }))
  const last = useRef<Report | undefined>(undefined)
  if (res.data) last.current = res.data
  const r = res.data ?? last.current
  return (
    <>
      <div class="bar">
        <h1>Stats</h1>
        <nav class="tabs" aria-label="View">
          <a href="/stats" aria-current={!links ? 'page' : undefined}>Posts</a>
          <a href="/stats?show=links" aria-current={links ? 'page' : undefined}>Links</a>
        </nav>
        {!links && (
          <div class="row end wrap">
            <Filter label="Period" value={q.days ?? '30'} onInput={(v) => setQ({ days: v === '30' ? undefined : v })} choices={periods} />
            {accounts.length > 1 && <Filter label="Account" value={q.account} onInput={(v) => setQ({ account: v })} choices={[['', 'All accounts'], ...accounts.map((a): [string, string] => [a.id, `${networkNames[a.platform]} ${a.username || a.name}`])]} />}
            <a class="btn big-only" href={at('/v1/stats/export', filters)} download data-out>Export CSV</a>
          </div>
        )}
      </div>
      {links ? <Links /> : r ? <Results r={r} old={!res.data} /> : <Waiting of={res} />}
    </>
  )
}

const change = (now: number, before: number) => (before ? (now - before) / before : undefined)

function Results({ r, old }: { r: Report; old: boolean }) {
  const [metric, setMetric] = useState<Metric>('engagement')
  const seen = (s: Record<string, number>) => s.impressions ?? s.views ?? s.reach
  if (!r.totals.posts && !r.followers)
    return (
      <Empty title="No numbers yet">
        <p class="soft">Vocero starts counting when your first posts are out, and reads older posts from accounts that allow it.</p>
        <a class="btn" href="/accounts">See accounts</a>
      </Empty>
    )
  const views = r.days.reduce((a, d) => a + d.views, 0)
  const figures: { id: Metric; name: string; value: string; was?: string; up?: boolean }[] = []
  const add = (id: Metric, name: string, value: number, c?: number) => figures.push({ id, name, value: big(value), ...(c !== undefined && { was: `${c > 0 ? '+' : ''}${percent(c)}`, up: c >= 0 }) })
  add('engagement', 'Engagement', r.totals.engagement, change(r.totals.engagement, r.previous.engagement))
  add('views', 'Seen', views, change(seen(r.totals.stats) ?? 0, seen(r.previous.stats ?? {}) ?? 0))
  if (r.followers !== undefined) figures.push({ id: 'followers', name: 'Followers', value: big(r.followers), ...(r.followersGained !== undefined && { was: `${r.followersGained >= 0 ? '+' : ''}${num(r.followersGained)}`, up: r.followersGained >= 0 }) })
  add('posts', 'Posts', r.totals.posts, change(r.totals.posts, r.previous.posts))
  const most = Math.max(1, ...r.accounts.map((a) => a.engagement))
  const accounts = [...r.accounts].sort((a, b) => b.engagement - a.engagement)
  return (
    <div class="scroll" style={{ opacity: old ? 0.5 : 1, transition: 'opacity 0.15s' }}>
      <div class="pickers" role="group" aria-label="Metric in the chart">
        {figures.map((f) => (
          <button key={f.id} type="button" aria-pressed={metric === f.id} onClick={() => setMetric(f.id)}>
            <span>{f.name}</span>
            <strong>{f.value}</strong>
            {f.was && <span class={f.id === 'posts' ? 'soft' : f.up ? 'good' : 'bad'} title="Against the same number of days before">{f.was}</span>}
          </button>
        ))}
      </div>
      <div class="page" style={{ gap: 36 }}>
        <Days r={r} metric={metric} />
        <section class="sideways">
          <h2>Accounts</h2>
          <table class="table">
            <thead><tr><th>Account</th><th class="n">Followers</th><th class="n">Posts</th><th class="n big-only">Seen</th><th class="n big-only">Rate</th><th class="n">Engagement</th><th class="big-only" style={{ width: '26%' }}><span class="hush">Share</span></th></tr></thead>
            <tbody>
              {accounts.map((a) => (
                <tr key={a.accountId}>
                  <td><span class="row"><Mark of={a.platform} />{a.username}</span></td>
                  <td class="n">{a.followers === undefined ? '' : big(a.followers)} {!!a.followersGained && <span class={`small ${a.followersGained > 0 ? 'good' : 'bad'}`}>{a.followersGained > 0 && '+'}{num(a.followersGained)}</span>}</td>
                  <td class="n">{a.posts}</td>
                  <td class="n big-only">{seen(a.stats) === undefined ? <span class="soft">Not shared</span> : big(seen(a.stats)!)}</td>
                  <td class="n big-only">{a.engagementRate === undefined ? '' : percent(a.engagementRate)}</td>
                  <td class="n">{big(a.engagement)}</td>
                  <td class="big-only"><div class="meter" style={{ width: `${(a.engagement / most) * 100}%` }} /></td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
        {r.bestTimes.length > 0 && <Times r={r} />}
        <Best r={r} />
      </div>
    </div>
  )
}

/* ---------- one metric, day by day ---------- */

function nice(max: number) {
  if (max <= 4) return [1, 2, 3, 4].slice(0, Math.max(1, Math.ceil(max)))
  const raw = max / 4
  const p = 10 ** Math.floor(Math.log10(raw))
  const step = [1, 2, 2.5, 5, 10].map((m) => m * p).find((s) => s >= raw && Number.isInteger(s))!
  return Array.from({ length: Math.ceil(max / step) }, (_, i) => step * (i + 1))
}

function Days({ r, metric }: { r: Report; metric: Metric }) {
  const box = useRef<HTMLDivElement>(null)
  const [width, setWidth] = useState(900)
  const [at, setAt] = useState<number>()
  useEffect(() => {
    const o = new ResizeObserver(([e]) => setWidth(e.contentRect.width))
    o.observe(box.current!)
    return () => o.disconnect()
  }, [])
  const line = metric === 'followers'
  // Long periods are read by week. Followers are a level, so the week keeps its last value.
  const days = r.days.length > 100 && !line ? weeks(r) : r.days
  const values = days.map((d) => d[metric])
  const known = values.filter((v): v is number => v !== undefined)
  const low = line ? Math.min(...known) : 0
  const high = Math.max(...known, line ? low + 1 : 1)
  const base = line ? Math.max(0, low - (high - low) * 0.15) : 0
  const ticks = line ? spread(base, high) : nice(high)
  const top = Math.max(ticks[ticks.length - 1], high)
  const left = 48
  const h = 200
  const w = width - left
  const step = w / values.length
  const x = (i: number) => left + step * (i + 0.5)
  const y = (v: number) => h - ((v - base) / (top - base)) * (h - 8)
  const bar = Math.max(1, Math.min(24, step - 2))
  const every = Math.max(1, Math.ceil(values.length / Math.max(2, Math.floor(w / 92))))
  const label = { engagement: 'Engagement', views: 'Seen', followers: 'Followers', posts: 'Posts' }[metric]
  const move = (e: PointerEvent) => {
    const i = Math.floor((e.clientX - box.current!.getBoundingClientRect().left - left) / step)
    setAt(i >= 0 && i < values.length ? i : undefined)
  }
  const keys = (e: KeyboardEvent) => {
    const s = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0
    if (!s) return
    e.preventDefault()
    setAt(Math.max(0, Math.min(values.length - 1, (at ?? (s > 0 ? -1 : values.length)) + s)))
  }
  const name = (d: { day: string }) => (days === r.days ? day(d.day, { weekday: 'short', day: 'numeric', month: 'short' }) : `Week of ${day(d.day, { day: 'numeric', month: 'short' })}`)
  let path = ''
  let pen = false
  values.forEach((v, i) => {
    if (v === undefined) return void (pen = false)
    path += `${pen ? 'L' : 'M'}${x(i).toFixed(1)} ${y(v).toFixed(1)}`
    pen = true
  })
  return (
    <figure class="chart" ref={box} tabIndex={0} role="group" aria-label={`${label} by ${days === r.days ? 'day' : 'week'}. Use the arrow keys to read values.`} onPointerMove={move} onPointerLeave={() => setAt(undefined)} onKeyDown={keys} onBlur={() => setAt(undefined)}>
      <svg height={h + 26} style={{ height: h + 26 }} aria-hidden="true">
        {ticks.map((t) => <g key={t}><line class="grid" x1={left} x2={width} y1={y(t)} y2={y(t)} /><text x={left - 10} y={y(t) + 4} text-anchor="end">{big(t)}</text></g>)}
        <line x1={left} x2={width} y1={h} y2={h} stroke="var(--edge)" />
        {days.map((d, i) => i % every === 0 && <text key={d.day} x={x(i)} y={h + 20} text-anchor="middle">{day(d.day, { day: 'numeric', month: 'short' })}</text>)}
        {line ? (
          <>
            {at !== undefined && values[at] !== undefined && <line x1={x(at)} x2={x(at)} y1={0} y2={h} stroke="var(--edge)" />}
            <path class="curve" d={path} />
            {at !== undefined && values[at] !== undefined && <circle cx={x(at)} cy={y(values[at]!)} r={5} fill="var(--mark)" stroke="var(--ink)" stroke-width={2} />}
          </>
        ) : (
          values.map((v, i) => !!v && <rect key={i} class={`bar-mark ${i === at ? 'on' : ''}`} x={x(i) - bar / 2} y={y(v)} width={bar} height={h - y(v)} />)
        )}
      </svg>
      {at !== undefined && (
        <div class="tip" role="status" style={{ position: 'absolute', left: Math.min(Math.max(x(at), 80), width - 80), top: -6, translate: '-50% -100%' }}>
          <b>{values[at] === undefined ? 'No data' : num(values[at]!)}</b> {name(days[at])}
        </div>
      )}
    </figure>
  )
}

const spread = (from: number, to: number) => {
  const raw = (to - from) / 4
  const p = 10 ** Math.floor(Math.log10(raw || 1))
  const step = Math.max(1, [1, 2, 5, 10].map((m) => m * p).find((s) => s >= raw)!)
  const out: number[] = []
  for (let v = Math.ceil(from / step) * step; v <= to + step * 0.2; v += step) out.push(v)
  return out.length ? out : [to]
}

function weeks(r: Report) {
  const out: Report['days'] = []
  for (const d of r.days) {
    if (!out.length || weekday(d.day) === firstDay) out.push({ ...d })
    else {
      const w = out[out.length - 1]
      w.posts += d.posts
      w.engagement += d.engagement
      w.views += d.views
    }
  }
  return out
}

/* ---------- when posts do best ---------- */

function Times({ r }: { r: Report }) {
  const cell = new Map(r.bestTimes.map((t) => [`${t.day} ${t.hour}`, t]))
  const max = Math.max(...r.bestTimes.map((t) => t.averageEngagement))
  const best = [...r.bestTimes].filter((t) => t.posts > 1 || r.bestTimes.every((x) => x.posts < 2)).sort((a, b) => b.averageEngagement - a.averageEngagement).slice(0, 3)
  const names = dayNames()
  const hour = (h: number) => time(`2027-01-03T${String(h).padStart(2, '0')}:00:00Z`, 'UTC')
  return (
    <section class="stack sideways">
      <h2>When your posts do best</h2>
      <p class="soft">Average engagement by the hour a post went out, over the last 90 days. The best {many(best.length, 'hour')} in yellow.</p>
      <div class="heat" role="table" aria-label="Average engagement by day and hour">
        <span />
        {Array.from({ length: 24 }, (_, h) => <span key={h} class="hour">{h % 3 === 0 ? hour(h) : ''}</span>)}
        {names.map((n, row) => {
          const d = (row + firstDay) % 7
          return (
            <div key={n} role="row" style={{ display: 'contents' }}>
              <span role="rowheader">{n}</span>
              {Array.from({ length: 24 }, (_, h) => {
                const t = cell.get(`${d} ${h}`)
                const says = t ? `${n} ${hour(h)}: ${num(Math.round(t.averageEngagement))} on average, ${many(t.posts, 'post')}` : ''
                return <i key={h} role="cell" title={says} aria-label={says || undefined} style={t ? { background: best.includes(t) ? 'var(--mark)' : `color-mix(in oklab, var(--ink) ${Math.round(12 + 68 * (t.averageEngagement / max))}%, var(--stone))` } : undefined} />
              })}
            </div>
          )
        })}
      </div>
    </section>
  )
}

function Best({ r }: { r: Report }) {
  const { q } = usePlace()
  const sorts: [string, string][] = [['', 'Engagement'], ['impressions', 'Impressions'], ['likes', 'Likes'], ['comments', 'Comments'], ['shares', 'Shares'], ['saves', 'Saves']]
  if (!r.posts.length) return null
  return (
    <section>
      <div class="row"><h2 class="grow">Best posts</h2><Filter label="Sort by" value={q.sort} onInput={(v) => setQ({ sort: v })} choices={sorts} /></div>
      <table class="table fold" style={{ marginTop: 6 }}>
        <thead><tr><th>Post</th><th>Went out</th><th class="n">Likes</th><th class="n">Comments</th><th class="n">Shares</th><th class="n">Seen</th><th class="n">Engagement</th></tr></thead>
        <tbody>
          {r.posts.map((p) => {
            const seen = p.stats.impressions ?? p.stats.views ?? p.stats.reach
            const cell = (n?: number) => (n === undefined ? '' : big(n))
            return (
              <tr key={p.id} class={p.postId ? 'open' : ''} onClick={() => p.postId && setQ({ post: p.postId })}>
                <td class="full first"><span class="row" style={{ gap: 10 }}><Mark of={p.platform} /><span class="cut">{p.postId ? <a href={at('/stats', { ...q, post: p.postId })} style={{ textDecoration: 'none' }}>{p.text || 'Without text'}</a> : p.url ? <a href={p.url} target="_blank" rel="noreferrer">{p.text || 'Without text'}</a> : p.text}</span></span></td>
                <td class="soft" style={{ whiteSpace: 'nowrap' }}>{day(dayKey(p.at, r.timezone), { day: 'numeric', month: 'short' })}</td>
                <td class="n big-only">{cell(p.stats.likes)}</td>
                <td class="n big-only">{cell(p.stats.comments)}</td>
                <td class="n big-only">{cell(p.stats.shares)}</td>
                <td class="n big-only">{cell(seen)}</td>
                <td class="n strong">{big(p.engagement)}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </section>
  )
}

/* ---------- short links ---------- */

function Links() {
  const res = usePages<ShortLink>('/v1/links?limit=50')
  const writer = can(useMe()?.role, 'editor')
  const [find, setFind] = useState('')
  const make = async () => {
    const url = await askFor({ title: 'New short link', body: 'It leaves from this server and counts every click by a person.', yes: 'Create', field: { label: 'Address', required: true, value: 'https://' } })
    if (!url) return
    const l = await act<ShortLink>('POST', '/v1/links', { url }, undefined, '/v1/links')
    if (l) await copy(l.short, 'Short link copied')
  }
  const items = res.items.filter((l) => (l.url + l.short).toLowerCase().includes(find.toLowerCase()))
  if (res.loading || res.error) return <Waiting of={res} />
  if (!res.items.length) return <Empty title="No links yet"><p class="soft">Turn on “Count clicks on links” when you write a post, or make a short link to use anywhere.</p>{writer && <Btn onClick={make}>New short link</Btn>}</Empty>
  return (
    <div class="scroll">
      <div class="row" style={{ padding: '14px 20px' }}><Search label="Search links" value={find} onInput={setFind} />{writer && <span class="end"><Btn onClick={make}>New short link</Btn></span>}</div>
      <table class="table flush fold">
        <thead><tr><th>Goes to</th><th>Short link</th><th class="n">Clicks</th></tr></thead>
        <tbody>{items.map((l) => <tr key={l.code}><td class="full first"><a class="cut" style={{ display: 'block' }} href={l.url} target="_blank" rel="noreferrer">{l.url}</a></td><td><button type="button" class="link" title="Copy" onClick={() => copy(l.short, 'Short link copied')}>{l.short.replace(/^https?:\/\//, '')}</button></td><td class="n strong">{num(l.clicks)}</td></tr>)}</tbody>
      </table>
      {res.more && <p style={{ padding: 20 }}><Btn onClick={res.more}>Show more</Btn></p>}
    </div>
  )
}
