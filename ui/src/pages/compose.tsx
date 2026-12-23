import type { ComponentChildren } from 'preact'
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'preact/hooks'
import { api, ApiError, at, problem, refresh, useData } from '../api'
import { count } from '../count'
import { dayKey, list, local, many, money, num, when } from '../format'
import { setQ, usePlace } from '../route'
import { useAccounts, usePlatforms, useProfile } from '../state'
import type { Account, Group, Issue, Media, NetworkChoice, NetworkField, Platform, Post, Queue } from '../types'
import { act, Area, askFor, Btn, Check, Icon, Input, Mark, Menu, networkNames, Note, Panel, Pick, say, Seg, Waiting } from '../ui'
import { chooseFiles, upload } from '../upload'
import { Library } from './library'
import { Seen } from './seen'

interface Part { text: string; media: string[] }
interface Own { text?: string; media?: string[]; thread?: Part[]; firstComment?: string; options?: Record<string, any> }
interface Form {
  text: string
  media: string[]
  thread: Part[]
  firstComment: string
  to: string[]
  own: Record<string, Own>
  options: Record<string, Record<string, any>>
  time: 'at' | 'queue' | 'now' | 'draft'
  at: string
  repeat: string
  times: string
  tags: string
  track: boolean
  ask: boolean
}
const blank: Form = { text: '', media: [], thread: [], firstComment: '', to: [], own: {}, options: {}, time: 'at', at: '', repeat: '', times: '', tags: '', track: false, ask: false }

/** Files on screen, by id, so a post made of ids can show names and alt text. */
const files = new Map<string, Media>()
const parts = (t?: Post['thread']): Part[] => (t ?? []).map((p) => (typeof p === 'string' ? { text: p, media: [] } : { text: p.text, media: p.media ? [p.media].flat() : [] }))

function fromPost(p: Post, zone?: string): Form {
  p.media?.forEach((m) => files.set(m.id, m))
  const own: Form['own'] = {}
  for (const t of p.targets) {
    const c = t.custom
    if (c) own[t.accountId] = { ...(c.text !== undefined && { text: c.text }), ...(c.media && { media: [c.media].flat() }), ...(c.thread && { thread: parts(c.thread) }), ...(c.firstComment !== undefined && { firstComment: c.firstComment }), ...(c.options && { options: c.options }) }
  }
  return {
    ...blank, own,
    text: p.text, media: (p.media ?? []).map((m) => m.id), thread: parts(p.thread), firstComment: p.firstComment ?? '', to: p.targets.map((t) => t.accountId), options: p.options ?? {},
    time: p.status === 'draft' && !p.at ? 'draft' : p.queueId ? 'queue' : 'at', at: p.at ? local(p.at, zone) : '', repeat: p.repeat?.unit ?? '', times: p.repeat?.count ? String(p.repeat.count) : '', tags: (p.tags ?? []).join(', '), ask: p.status === 'review',
  }
}

function body(f: Form, zone: string | undefined, was?: Post) {
  const custom: Record<string, Own> = {}
  for (const id of f.to) {
    const o = f.own[id]
    if (o && Object.keys(o).length) custom[id] = o
  }
  const sameQueue = f.time === 'queue' && was?.queueId
  return {
    text: f.text, media: f.media, thread: f.thread.filter((t) => t.text.trim() || t.media.length), firstComment: f.firstComment, to: f.to, options: f.options, custom,
    at: sameQueue ? was!.at : f.time === 'at' ? f.at : f.time, timezone: zone,
    ...((f.repeat || was?.repeat) && { repeat: f.repeat ? { unit: f.repeat, every: 1, ...(Number(f.times) > 0 && { count: Number(f.times) }) } : { unit: 'none' } }),
    tags: f.tags.split(',').map((t) => t.trim()).filter(Boolean),
    ...(f.track && { trackLinks: true }),
    ...((f.ask || was?.status === 'review') && { review: f.ask }),
  }
}

const saved = 'writing'
const nextHour = (zone?: string) => local(Math.ceil((Date.now() + 15 * 60e3) / 3600e3) * 3600e3, zone)

export function Compose({ id }: { id: string }) {
  const { zone } = useProfile()
  const { data: was, error, loading } = useData<Post>(id !== 'new' && `/v1/posts/${id}`)
  const { data: accounts } = useAccounts()
  const close = () => setQ({ write: undefined, at: undefined })
  if (error || loading || !accounts || !zone) return <Panel title="" width={1040} onClose={close}><Waiting of={{ error, loading: true }} /></Panel>
  return <Writer was={was} zone={was?.timezone ?? zone} close={close} />
}

function Writer({ was, zone, close }: { was?: Post; zone: string; close: () => void }) {
  const { q } = usePlace()
  const { id: profile } = useProfile()
  const { accounts, byId } = useAccounts()
  const platforms = usePlatforms()
  const [restored, setRestored] = useState(false)
  const start = useMemo((): Form => {
    if (was) return fromPost(was, zone)
    const day = q.at
    const when = !day ? nextHour(zone) : day.length > 10 ? local(day, zone) : day === dayKey(Date.now(), zone) ? nextHour(zone) : `${day}T09:00`
    try {
      const kept = JSON.parse(localStorage.getItem(saved) ?? 'null')
      if (kept?.form && (kept.form.text || kept.form.media.length)) {
        kept.files.forEach((m: Media) => files.set(m.id, m))
        setRestored(true)
        return { ...blank, ...kept.form, to: kept.form.to.filter((id: string) => byId.has(id)), ...(day ? { at: when, time: 'at' } : kept.form.at < local(Date.now(), zone) && { at: when }) }
      }
    } catch {}
    return { ...blank, at: when }
  }, [])
  const [f, setForm] = useState(start)
  const [tab, setTab] = useState('')
  const [preview, setPreview] = useState(false)
  const [check, setCheck] = useState<Post>()
  const [wrong, setWrong] = useState<unknown>()
  const sent = useRef(false)
  const set = (c: Partial<Form> | ((f: Form) => Partial<Form>)) => setForm((f) => ({ ...f, ...(typeof c === 'function' ? c(f) : c) }))
  const dirty = JSON.stringify(f) !== JSON.stringify(start)

  // What is being written survives closing the panel or the browser, down to the last letter.
  useLayoutEffect(() => {
    if (was || sent.current) return
    try {
      if (f.text || f.media.length || f.thread.length) localStorage.setItem(saved, JSON.stringify({ form: f, files: [f.media, ...f.thread.map((t) => t.media)].flat().map((id) => files.get(id)).filter(Boolean) }))
      else localStorage.removeItem(saved)
    } catch {} // private windows may refuse to store anything
  }, [f])

  const chosen = f.to.map((id) => byId.get(id)).filter(Boolean) as Account[]
  const full = !!(f.text.trim() || f.media.length || f.thread.length || Object.values(f.own).some((o) => o.text || o.media?.length))
  // The server checks while you write, with the same rules it publishes by.
  useEffect(() => {
    if (!f.to.length || !full) {
      setCheck(undefined)
      setWrong(undefined)
      return
    }
    let old = false
    const t = setTimeout(async () => {
      try {
        const out = await api<Post>(was ? 'PATCH' : 'POST', was ? `/v1/posts/${was.id}` : '/v1/posts', { ...body(f, zone, was), dryRun: true })
        if (!old) setCheck(out), setWrong(undefined)
      } catch (e) {
        if (!old) setWrong(e), setCheck(undefined)
      }
    }, 450)
    return () => { old = true; clearTimeout(t) }
  }, [f])

  const active = chosen.find((a) => a.id === tab)
  useEffect(() => { if (tab && !active) setTab('') }, [active])
  const own = active ? (f.own[active.id] ?? {}) : undefined
  const setOwn = (id: string, c: Own) => set((f) => {
    const next: Own = { ...f.own[id], ...c }
    for (const k of Object.keys(next) as (keyof Own)[]) if (next[k] === undefined) delete next[k]
    return { own: { ...f.own, [id]: next } }
  })
  const alone = (a: Account) => chosen.filter((x) => x.platform === a.platform).length < 2
  const option = (a: Account, k: string) => f.own[a.id]?.options?.[k] ?? f.options[a.platform]?.[k]
  const setOption = (a: Account, k: string, v: any) => {
    const put = (o: Record<string, any> = {}) => {
      const next = { ...o, [k]: v }
      if (v === undefined || v === '') delete next[k]
      return next
    }
    if (alone(a)) set((f) => ({ options: { ...f.options, [a.platform]: put(f.options[a.platform]) } }))
    if (!alone(a) || f.own[a.id]?.options?.[k] !== undefined) setOwn(a.id, { options: put(f.own[a.id]?.options) })
  }

  const threads = chosen.some((a) => platforms.get(a.platform)?.features.includes('thread'))
  const comments = chosen.some((a) => platforms.get(a.platform)?.limits.firstComment)
  const issues = check?.issues ?? []
  const errors = issues.filter((i) => i.level === 'error')

  const send = async (time = f.time) => {
    const form = { ...f, time }
    try {
      const out = await api<Post>(was ? 'PATCH' : 'POST', was ? `/v1/posts/${was.id}` : '/v1/posts', body(form, zone, was))
      sent.current = true
      localStorage.removeItem(saved)
      refresh('/v1/posts', '/v1/overview', '/v1/queues')
      say(out.status === 'draft' ? 'Draft saved' : out.status === 'review' ? 'Sent for approval' : time === 'now' ? 'Going out now' : `Scheduled for ${when(out.at!, zone, true)}`)
      time === 'now' ? setQ({ write: undefined, at: undefined, post: out.id }) : close()
    } catch (e) {
      setWrong(e)
      if (e instanceof ApiError && e.issues.length) setCheck({ ...(check ?? ({} as Post)), issues: e.issues })
    }
  }
  const leave = async () => {
    if (was && dirty && !sent.current && (await askFor({ title: 'Leave without saving?', body: 'Your changes to this post will be lost.', yes: 'Leave', danger: true })) === null) return
    close()
  }

  const nextSlot = useNextSlot(profile)
  const label = f.time === 'draft' ? 'Save draft' : f.ask ? 'Ask for approval' : f.time === 'now' ? 'Publish now' : f.time === 'queue' ? 'Add to queue' : 'Schedule'
  const text = own?.text ?? f.text
  const media = own?.media ?? f.media
  const required = !active ? [...new Map(chosen.map((a) => [a.platform, a])).values()].filter((a) => platforms.get(a.platform)?.options?.some((o) => o.required || issues.some((i) => i.field === o.key))) : []

  return (
    <Panel title={was ? 'Edit post' : 'New post'} width={1040} onClose={leave}
      foot={
        <>
          <div class="grow small soft">{summary(f, check, errors, chosen, zone, nextSlot)}</div>
          {f.time !== 'draft' && (!was || was.status === 'draft') && <Btn onClick={() => send('draft')} disabled={!full}>Save draft</Btn>}
          <Btn main onClick={() => send()} disabled={!full || (f.time !== 'draft' && (!f.to.length || !!errors.length))}>{label}</Btn>
        </>
      }>
      <div class="compose">
        <div>
          {restored && <Note><span class="row"><span class="grow">This is what you were writing last time.</span><button type="button" class="link" onClick={() => { localStorage.removeItem(saved); setRestored(false); setForm({ ...blank, at: nextHour(zone) }) }}>Start over</button></span></Note>}
          <div>
            <div class="row" style={{ alignItems: 'flex-end' }}>
              <div class="versions grow" role="tablist" aria-label="Version">
                {chosen.length > 0 && <button type="button" role="tab" aria-selected={!active} onClick={() => setTab('')}>{chosen.length > 1 ? 'Everyone' : 'Post'}</button>}
                {(chosen.length > 1 || chosen.some((a) => platforms.get(a.platform)?.options?.length)) && chosen.map((a) => {
                  const o = f.own[a.id]
                  const bad = errors.some((i) => i.accountId === a.id)
                  return (
                    <button key={a.id} type="button" role="tab" aria-selected={active === a} aria-label={`${networkNames[a.platform]} ${a.username || a.name}`} title={`${networkNames[a.platform]} ${a.username || a.name}`} onClick={() => setTab(a.id)}>
                      <Mark of={a.platform} bad={bad} />
                      {active === a && <span>{networkNames[a.platform]}</span>}
                      {(o?.text !== undefined || o?.media) && <span class="own" title="Has its own version" />}
                    </button>
                  )
                })}
              </div>
              {full && <button type="button" class="link small" style={{ paddingBottom: 8 }} onClick={() => setPreview(!preview)}>{preview ? 'Write' : 'Preview'}</button>}
            </div>
            {preview ? (
              <div style={{ borderTop: '1px solid var(--edge)', paddingTop: 16 }}>
                <Seen platform={active?.platform ?? chosen[0]?.platform ?? 'x'} account={active ?? chosen[0]} text={text} media={media.map((id) => files.get(id) ?? ({ id, kind: 'image' } as Media))} thread={(own?.thread ?? f.thread).map((t) => t.text)} title={active ? option(active, 'title') : undefined} />
              </div>
            ) : (
              <Editor
                key={tab} text={text} media={media} autoFocus={!was && !active}
                placeholder={active ? `Same as everyone. Write here to change it on ${networkNames[active.platform]} only.` : 'What do you want to say?'}
                limit={tightest(active ? [active] : chosen.filter((a) => f.own[a.id]?.text === undefined), platforms, text)}
                onText={(v) => (active ? setOwn(active.id, { text: v === f.text ? undefined : v }) : set({ text: v }))}
                onMedia={(m) => (active ? setOwn(active.id, { media: m(media) }) : set((f) => ({ media: m(f.media) })))}
                tools={active && (own?.text !== undefined || own?.media) && <Btn plain onClick={() => setOwn(active.id, { text: undefined, media: undefined, thread: undefined })}>Use the text for everyone</Btn>}
              />
            )}
          </div>

          {!active && !preview && (
            <>
              {f.thread.map((t, i) => (
                <div key={i} class="stack" style={{ gap: 5 }}>
                  <div class="row"><span class="strong grow">Post {i + 2} of the thread</span><Btn plain icon="bin" label="Remove from the thread" onClick={() => set((f) => ({ thread: f.thread.filter((_, j) => j !== i) }))} /></div>
                  <Editor part text={t.text} media={t.media} autoFocus={!t.text} placeholder="Continue the thread" limit={tightest(chosen.filter((a) => platforms.get(a.platform)?.features.includes('thread')), platforms, t.text)}
                    onText={(v) => set((f) => ({ thread: f.thread.map((x, j) => (j === i ? { ...x, text: v } : x)) }))}
                    onMedia={(m) => set((f) => ({ thread: f.thread.map((x, j) => (j === i ? { ...x, media: m(x.media) } : x)) }))} />
                </div>
              ))}
              {threads && <div><Btn icon="plus" onClick={() => set((f) => ({ thread: [...f.thread, { text: '', media: [] }] }))}>{f.thread.length ? 'Add another post' : 'Make it a thread'}</Btn></div>}
              {comments && <Area label="First comment" rows={2} value={f.firstComment} onInput={(v) => set({ firstComment: v })} placeholder="Goes under the post as soon as it is out. A good place for links and hashtags." />}
            </>
          )}
          {active && !preview && <Options account={active} platform={platforms.get(active.platform)} get={(k) => option(active, k)} set={(k, v) => setOption(active, k, v)} issues={issues.filter((i) => i.accountId === active.id)} />}
          {!preview && required.map((a) => (
            <Options key={a.platform} account={a} platform={platforms.get(a.platform)} only={(o) => !!o.required || issues.some((i) => i.platform === a.platform && i.field === o.key)} get={(k) => option(a, k)} set={(k, v) => setOption(a, k, v)} issues={issues.filter((i) => i.platform === a.platform)} />
          ))}
        </div>

        <div>
          <Accounts accounts={accounts.length ? accounts : [...byId.values()]} to={f.to} onInput={(to) => set({ to })} platforms={platforms} />
          <section class="stack">
            <h3>When</h3>
            <Seg label="When" value={f.time} onInput={(v) => set({ time: v as Form['time'] })} choices={[['at', 'Schedule'], ['queue', 'Queue'], ['now', 'Now'], ['draft', 'Draft']]} />
            {f.time === 'at' && (
              <>
                <Input label="Date and time" type="datetime-local" value={f.at} min={local(Date.now(), zone)} onInput={(v) => set({ at: v })} help={zone.replace(/_/g, ' ')} />
                <div class="row" style={{ alignItems: 'flex-start' }}>
                  <div class="grow"><Pick label="Repeat" value={f.repeat} onInput={(v) => set({ repeat: v })} choices={[['', 'Once'], ['day', 'Every day'], ['week', 'Every week'], ['month', 'Every month']]} /></div>
                  {f.repeat && <div style={{ width: 110 }}><Input label="Times" type="number" min="2" value={f.times} onInput={(v) => set({ times: v })} placeholder="Always" /></div>}
                </div>
              </>
            )}
            {f.time === 'queue' && (nextSlot ? <p class="soft">Takes the next free time: {when(nextSlot, zone, true)}.</p> : <Note>There are no queue times yet. <a href={at('/posts', { view: 'queue' })}>Choose them</a>.</Note>)}
            {f.time === 'draft' && <p class="soft">Stays here until you schedule it.</p>}
          </section>
          <Checks issues={issues} wrong={wrong} check={check} chosen={chosen} open={(id) => { setPreview(false); setTab(id) }} />
          <details>
            <summary class="strong" style={{ cursor: 'pointer' }}>More</summary>
            <div class="stack" style={{ paddingTop: 12 }}>
              <Check checked={f.ask} onInput={(on) => set({ ask: on })} help="It waits until someone approves it.">Ask for approval</Check>
              <Check checked={f.track} onInput={(on) => set({ track: on })} help="Links become short ones from this server.">Count clicks on links</Check>
              <Input label="Tags" value={f.tags} onInput={(v) => set({ tags: v })} help="Only you see them. Separate with commas." />
            </div>
          </details>
        </div>
      </div>
    </Panel>
  )
}

function useNextSlot(profile: string) {
  const { data } = useData<Queue[]>(at('/v1/queues', { profileId: profile }))
  return data?.map((q) => q.next).filter(Boolean).sort()[0]
}

function summary(f: Form, check: Post | undefined, errors: Issue[], chosen: Account[], zone: string, slot?: string): ComponentChildren {
  if (!chosen.length) return 'Choose where it goes.'
  if (f.time === 'draft') return 'Only a draft. Nothing goes out.'
  if (errors.length) return <span class="bad">{many(errors.length, 'thing')} to fix before it can go out.</span>
  const names = chosen.length > 3 ? many(chosen.length, 'account') : list(chosen.map((a) => networkNames[a.platform]))
  const time = f.time === 'now' ? 'as soon as you press the button' : f.time === 'queue' ? (slot ? when(slot, zone, true) : 'in the queue') : check?.at ? when(check.at, zone, true) : ''
  return `${names}, ${time}${check?.estimatedCost ? `. X charges ${money(check.estimatedCost)}` : ''}`
}

interface Limit { max: number; used: number; who: string }
/** The account with the least room left. */
function tightest(accounts: Account[], platforms: Map<string, Platform>, text: string): Limit | undefined {
  let out: Limit | undefined
  for (const a of accounts) {
    const l = platforms.get(a.platform)?.limits
    if (!l?.text) continue
    const used = count(text, l.textUnit)
    if (!out || l.text - used < out.max - out.used) out = { max: l.text, used, who: networkNames[a.platform] }
  }
  return out
}

/* ---------- the text and its files ---------- */

interface Going { id: number; name: string; done: number; url?: string }

function Editor({ text, media, onText, onMedia, limit, placeholder, part, tools, autoFocus }: {
  text: string; media: string[]; onText: (v: string) => void; onMedia: (change: (m: string[]) => string[]) => void; limit?: Limit; placeholder: string; part?: boolean; tools?: ComponentChildren; autoFocus?: boolean
}) {
  const [going, setGoing] = useState<Going[]>([])
  const [over, setOver] = useState(false)
  const [library, setLibrary] = useState(false)
  const [, draw] = useState(0)
  const drag = useRef('')
  const add = async (picked: File[]) => {
    await Promise.all(picked.map(async (file) => {
      const id = Math.random()
      const url = file.type.startsWith('image/') ? URL.createObjectURL(file) : undefined
      setGoing((g) => [...g, { id, name: file.name, done: 0, url }])
      try {
        const m = await upload(file, (done) => setGoing((g) => g.map((x) => (x.id === id ? { ...x, done } : x))))
        files.set(m.id, m)
        onMedia((l) => [...l, m.id])
      } catch (e) {
        say(problem(e))
      } finally {
        setGoing((g) => g.filter((x) => x.id !== id))
        if (url) URL.revokeObjectURL(url)
      }
    }))
  }
  const taken = (e: DragEvent | ClipboardEvent) => [...((e as DragEvent).dataTransfer ?? (e as ClipboardEvent).clipboardData)!.files]
  const describe = async (m: Media) => {
    const alt = await askFor({ title: 'Describe this image', body: 'For people who cannot see it. Networks read it aloud.', yes: 'Save', field: { label: 'Description', value: m.alt, long: true } })
    if (alt === null) return
    const out = await act<Media>('PATCH', `/v1/media/${m.id}`, { alt }, undefined, '/v1/media')
    if (out) files.set(m.id, out), draw((n) => n + 1)
  }
  const moveTo = (to: string) => {
    const from = drag.current
    if (!from || from === to) return
    onMedia((l) => {
      const next = l.filter((x) => x !== from)
      next.splice(l.indexOf(to), 0, from)
      return next
    })
  }
  const left = limit ? limit.max - limit.used : 0
  return (
    <div class={`editor ${part ? 'part' : ''} ${over ? 'drop' : ''}`} onDragOver={(e) => { if (e.dataTransfer?.types.includes('Files')) { e.preventDefault(); setOver(true) } }} onDragLeave={() => setOver(false)}
      onDrop={(e) => { const f = taken(e); setOver(false); if (f.length) { e.preventDefault(); void add(f) } }}>
      <textarea aria-label={placeholder} placeholder={placeholder} value={text} autoFocus={autoFocus} onInput={(e) => onText(e.currentTarget.value)} onPaste={(e) => { const f = taken(e); if (f.length) { e.preventDefault(); void add(f) } }} />
      {(!!media.length || !!going.length) && (
        <div class="pics">
          {media.map((id) => {
            const m = files.get(id)
            return (
              <div key={id} class="pic" draggable onDragStart={() => (drag.current = id)} onDragOver={(e) => { if (drag.current) e.preventDefault() }} onDrop={() => moveTo(id)} onDragEnd={() => (drag.current = '')}>
                {m?.kind === 'document' ? <span class="thumb file" style={{ width: '100%', height: '100%' }}>PDF</span> : <img src={`/v1/media/${id}/thumb`} alt={m?.alt ?? m?.name ?? ''} draggable={false} />}
                {m?.kind === 'image' && <button type="button" class={`alt ${m.alt ? 'set' : ''}`} aria-label={m.alt ? 'Change the description' : 'Describe the image'} title={m.alt || 'Describe the image'} onClick={() => describe(m)}>Alt</button>}
                <button type="button" aria-label={`Remove ${m?.name ?? 'file'}`} title="Remove" onClick={() => onMedia((l) => l.filter((x) => x !== id))}><Icon name="close" size={12} /></button>
              </div>
            )
          })}
          {going.map((g) => <div key={g.id} class="pic" title={g.name}>{g.url && <img src={g.url} alt="" style={{ opacity: 0.5 }} />}<div class="wait" style={{ transform: `scaleX(${g.done})` }} role="progressbar" aria-label={`Uploading ${g.name}`} aria-valuenow={Math.round(g.done * 100)} /></div>)}
        </div>
      )}
      <div class="foot">
        <Menu text="Add media" label="Add media" actions={[{ label: 'Upload from this device', icon: 'up', do: async () => add(await chooseFiles()) }, { label: 'Choose from the library', icon: 'image', do: () => setLibrary(true) }]} />
        {tools}
        {limit && <span class={`count ${left < 0 ? 'bad' : ''}`} title={`${limit.who} allows ${num(limit.max)}`}>{left < 0 ? `${num(-left)} too many for ${limit.who}` : left < limit.max * 0.25 || left < 100 ? `${num(left)} left on ${limit.who}` : num(limit.used)}</span>}
      </div>
      {library && <Panel title="Library" width={760} onClose={() => setLibrary(false)}><Library pick={(m) => { m.forEach((x) => files.set(x.id, x)); onMedia((l) => [...l, ...m.map((x) => x.id).filter((id) => !l.includes(id))]); setLibrary(false) }} /></Panel>}
    </div>
  )
}

/* ---------- where it goes ---------- */

function Accounts({ accounts, to, onInput, platforms }: { accounts: Account[]; to: string[]; onInput: (to: string[]) => void; platforms: Map<string, Platform> }) {
  const { data: groups } = useData<Group[]>('/v1/groups')
  const usable = accounts.filter((a) => a.status !== 'paused')
  const all = usable.length > 0 && usable.every((a) => to.includes(a.id))
  const [find, setFind] = useState('')
  const shown = usable.filter((a) => `${networkNames[a.platform]} ${a.username} ${a.name}`.toLowerCase().includes(find.toLowerCase()))
  const mine = (groups ?? []).filter((g) => g.accounts.some((id) => usable.some((a) => a.id === id)))
  return (
    <section class="stack" style={{ gap: 8 }}>
      <div class="row"><h3 class="grow">Where</h3>{usable.length > 1 && <button type="button" class="link small" onClick={() => onInput(all ? [] : usable.map((a) => a.id))}>{all ? 'Clear' : 'Choose all'}</button>}</div>
      {usable.length > 12 && <input class="input" type="search" placeholder="Find an account" aria-label="Find an account" value={find} onInput={(e) => setFind(e.currentTarget.value)} />}
      {!!mine.length && <div class="row wrap">{mine.map((g) => <Btn key={g.id} onClick={() => onInput(g.accounts.filter((id) => usable.some((a) => a.id === id)))}>{g.name}</Btn>)}</div>}
      <div class="accounts">
        {shown.map((a) => (
          <Check key={a.id} checked={to.includes(a.id)} onInput={(on) => onInput(on ? usable.filter((x) => x.id === a.id || to.includes(x.id)).map((x) => x.id) : to.filter((x) => x !== a.id))}>
            <span class="row"><Mark of={a.platform} /><span class="cut grow">{a.username || a.name}</span>{a.status === 'reconnect' && <span class="bad small">Reconnect</span>}{a.platform === 'x' && a.via !== 'buffer' && !!platforms.size && <span class="soft small">from $0.015</span>}</span>
          </Check>
        ))}
      </div>
      {!usable.length && <Note>No accounts yet. <a href="/accounts">Connect one</a> to publish. You can save drafts meanwhile.</Note>}
    </section>
  )
}

function Checks({ issues, wrong, check, chosen, open }: { issues: Issue[]; wrong: unknown; check?: Post; chosen: Account[]; open: (account: string) => void }) {
  const cap = chosen.find((a) => a.platform === 'x' && a.settings.monthlyCap)
  if (!issues.length && !wrong) return null
  const sorted = [...issues].sort((a, b) => (a.level === b.level ? 0 : a.level === 'error' ? -1 : 1))
  return (
    <section class="stack" aria-live="polite">
      <h3>Before it goes out</h3>
      {!!wrong && !issues.length && <Note kind="bad">{problem(wrong)}</Note>}
      <ul class="issues">
        {sorted.map((i, n) => (
          <li key={n}>
            {i.platform ? <Mark of={i.platform} /> : <span class={i.level === 'error' ? 'bad' : 'warn'}><Icon name="alert" /></span>}
            <div>
              <span class={i.level === 'error' ? 'bad' : ''}>{i.message}</span> {i.fix && <span class="soft">{i.fix}</span>}{' '}
              {i.accountId && i.field && !['cost', 'account'].includes(i.field) && chosen.length > 1 && <button type="button" class="link" onClick={() => open(i.accountId!)}>Change it there</button>}
              {i.field === 'cost' && cap && check && <span class="soft">{money(cap.spentThisMonth ?? 0)} of {money(cap.settings.monthlyCap!)} spent this month.</span>}
            </div>
          </li>
        ))}
      </ul>
    </section>
  )
}

/* ---------- settings of one network ---------- */

function Options({ account, platform, only, get, set, issues }: { account: Account; platform?: Platform; only?: (o: NetworkField) => boolean; get: (k: string) => any; set: (k: string, v: any) => void; issues: Issue[] }) {
  const fields = (platform?.options ?? []).filter((o) => !only || only(o))
  if (!fields.length) return null
  const tiktok = account.platform === 'tiktok' && !only
  return (
    <section class="stack">
      <h3 class="row"><Mark of={account.platform} />{platform!.name}</h3>
      {fields.map((o) => <Option key={o.key} o={o} account={account} value={get(o.key)} onInput={(v) => set(o.key, v)} error={issues.find((i) => i.level === 'error' && i.field === o.key)?.message} />)}
      {tiktok && <p class="soft small">By posting, you agree to TikTok's <a href="https://www.tiktok.com/legal/page/global/music-usage-confirmation/en" target="_blank" rel="noreferrer">Music Usage Confirmation</a>{get('brand_content_toggle') ? <> and <a href="https://www.tiktok.com/legal/page/global/bc-policy/en" target="_blank" rel="noreferrer">Branded Content Policy</a></> : null}.</p>}
    </section>
  )
}

export function Option({ o, account, value, onInput, error }: { o: NetworkField; account?: Account; value: any; onInput: (v: any) => void; error?: string }) {
  const { data } = useData<NetworkChoice[]>(o.type === 'choice' && !!account && `/v1/accounts/${account.id}/choices/${o.key}`)
  const label = o.label
  if (o.type === 'bool') return <Check checked={value ?? o.default ?? false} onInput={onInput} help={error ? <span class="bad">{error}</span> : o.help}>{label}</Check>
  if (o.type === 'select' || o.type === 'choice') {
    const choices = (o.type === 'choice' ? (data ?? []) : (o.values ?? [])).map((c): [string, string] => [c.value, c.label])
    const now = String(value ?? o.default ?? '')
    if (!choices.some(([v]) => v === now)) choices.unshift([now, now || (o.type === 'choice' && !data ? 'Loading' : 'Choose')])
    return <Pick label={label} help={o.help} error={error} value={now} onInput={(v) => onInput(v || undefined)} choices={choices} />
  }
  if (o.type === 'text') return <Area label={label} help={o.help} error={error} value={value ?? ''} onInput={onInput} aside={o.max ? `${count(value ?? '', 'utf16')}/${num(o.max)}` : undefined} />
  if (o.type === 'strings') return <Strings label={label} help={o.help ?? 'Separate with commas.'} error={error} value={value} onInput={onInput} />
  if (o.type === 'number') return <Input label={label} help={o.help} error={error} type="number" step="any" value={value === undefined ? '' : String(value)} onInput={(v) => onInput(v === '' ? undefined : Number(v))} placeholder={o.default !== undefined ? String(o.default) : undefined} />
  return <Input label={label} help={o.help} error={error} type={o.type === 'secret' ? 'password' : 'text'} autocomplete="off" value={value ?? ''} onInput={onInput} aside={o.max && value ? `${count(value, 'utf16')}/${num(o.max)}` : undefined} />
}

function Strings({ value, onInput, ...rest }: { label: string; help?: string; error?: string; value: string[] | undefined; onInput: (v: string[] | undefined) => void }) {
  const [text, setText] = useState((value ?? []).join(', '))
  return <Input {...rest} value={text} onInput={(v) => { setText(v); const l = v.split(',').map((x) => x.trim()).filter(Boolean); onInput(l.length ? l : undefined) }} />
}
