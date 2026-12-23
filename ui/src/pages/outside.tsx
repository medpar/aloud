import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import { api, problem, refresh, useData } from '../api'
import { many, when } from '../format'
import { go, usePlace } from '../route'
import { useProfile, useTitle } from '../state'
import type { ConnectPick, ConnectResult, Media, Note as Remark, Platform, Post, UploadTicket } from '../types'
import { chooseFiles, upload } from '../upload'
import { Area, Btn, Check, Input, Mark, networkNames, Note, Pick, say, Wordmark } from '../ui'
import { ChooseFrom, Fields, Steps } from './accounts'
import { Allowed, levels } from './agents'
import { Seen } from './seen'

/* Pages people open from a link, without a user here. */
export function Outside() {
  const { path } = usePlace()
  const [, kind, token] = path.split('/')
  return kind === 'c' ? <Connect token={token} /> : kind === 'p' ? <Shared token={token} /> : kind === 'u' ? <Upload token={token} /> : <Consent />
}

const Sheet = ({ wide, children }: { wide?: boolean; children: ComponentChildren }) => <main class="door"><div class={wide ? 'wide' : ''}><Wordmark /><div class="sheet">{children}</div></div></main>
const Gone = ({ error }: { error: unknown }) => <Sheet><p>{problem(error)}</p></Sheet>

/* ---------- a client connects their accounts ---------- */

function Connect({ token }: { token: string }) {
  const { q } = usePlace()
  const base = `/public/connect/${token}`
  const { data, error } = useData<{ profile: string; platforms: Platform[] }>(base)
  const pick = useData<ConnectPick>(!!q.pick && `/public/pick/${q.pick}`)
  const [open, setOpen] = useState<Platform>()
  const [values, setValues] = useState<Record<string, string>>({})
  const [wrong, setWrong] = useState<unknown>()
  const [done, setDone] = useState('')
  useTitle('Connect your accounts')
  if (error) return <Gone error={error} />
  if (!data) return null
  const start = async (p: Platform) => {
    setWrong(undefined)
    try {
      const out = await api<ConnectResult>('POST', `${base}/${p.id}`, { fields: Object.fromEntries(Object.entries(values).filter(([, v]) => v.trim())) })
      if (out.url) return location.assign(out.url)
      if (out.pick) return go(`/c/${token}?pick=${out.pick.state}`)
      setDone(p.name)
      setOpen(undefined)
      setValues({})
    } catch (e) {
      setWrong(e)
    }
  }
  const fields = open && !open.app?.length ? (open.connect ?? []) : []
  return (
    <Sheet wide>
      {open ? (
        <>
          <h1>Connect {open.name}</h1>
          {!!wrong && <Note kind="bad">{problem(wrong)}</Note>}
          {fields.length ? <><Steps of={open.setup ?? []} />{open.setupUrl && <div><a class="btn" href={open.setupUrl} target="_blank" rel="noreferrer">Open {open.name}</a></div>}<form class="stack" onSubmit={(e) => { e.preventDefault(); void start(open) }}><Fields of={fields} values={values} onInput={setValues} /><button type="submit" hidden /></form></> : <p>{open.name} asks you to sign in and allow {data.profile} to publish. Your password stays with {open.name}.</p>}
          <div class="row"><Btn main disabled={fields.some((f) => f.required && !values[f.key]?.trim())} onClick={() => start(open)}>{fields.length ? 'Connect' : `Continue to ${open.name}`}</Btn><Btn onClick={() => { setOpen(undefined); setWrong(undefined) }}>Back</Btn></div>
        </>
      ) : (
        <>
          <h1>Connect your accounts</h1>
          {q.error && <Note kind="bad">{q.error}</Note>}
          {(q.connected || done) && <Note>{done ? `${done} is connected.` : 'Your account is connected.'} You can add another one or close this page.</Note>}
          <p class="soft">{data.profile} will be able to publish on them and answer comments. You can stop it any time in the settings of each network.</p>
          <div class="networks">{data.platforms.map((p) => <button key={p.id} type="button" onClick={() => { setOpen(p); setValues({}) }}><Mark of={p.id} size={18} quiet />{p.name}</button>)}</div>
        </>
      )}
      {pick.data && <ChooseFrom pick={pick.data} close={() => go(`/c/${token}`)} finish={async (accounts) => { await api('POST', '/public/pick', { state: q.pick, accounts }); go(`/c/${token}?connected=1`) }} />}
    </Sheet>
  )
}

/* ---------- someone looks at a post and answers ---------- */

function Shared({ token }: { token: string }) {
  const path = `/public/post/${token}`
  const { data, error } = useData<{ post: Post; canApprove: boolean; notes: Remark[] }>(path)
  const [name, setName] = useState(localStorage.getItem('guest') ?? '')
  const [note, setNote] = useState('')
  const [tab, setTab] = useState(0)
  const [wrong, setWrong] = useState<unknown>()
  useTitle('A post to look at')
  if (error) return <Gone error={error} />
  if (!data) return null
  const p = data.post
  const t = p.targets[tab]
  const own = t?.custom
  const parts = ((own?.thread ?? p.thread ?? []) as (string | { text: string })[]).map((x) => (typeof x === 'string' ? x : x.text))
  const answer = async (approve: boolean) => {
    setWrong(undefined)
    try {
      await api('POST', path, { name, approve, note, seen: p.updatedAt })
      localStorage.setItem('guest', name)
      setNote('')
      refresh(path)
      say(approve ? 'Approved' : 'Sent back with your note')
    } catch (e) {
      setWrong(e)
      refresh(path) // it may have changed
    }
  }
  const state: Record<string, string> = { review: 'Waits for your answer', draft: 'Sent back for changes', scheduled: 'Approved', published: 'Published', failed: 'Could not be published', partial: 'Published in part', publishing: 'Being published' }
  return (
    <Sheet wide>
      <h1>{state[p.status] ?? 'A post'}{p.at && (p.status === 'scheduled' || p.status === 'review') ? `, planned for ${when(p.at, undefined, true)}` : ''}</h1>
      {p.targets.length > 1 && <div class="tabs" role="tablist" aria-label="Network">{p.targets.map((x, i) => <button key={x.id} type="button" role="tab" aria-selected={i === tab} onClick={() => setTab(i)}>{networkNames[x.platform]}</button>)}</div>}
      <Seen platform={t?.platform ?? 'x'} account={t ? { username: t.username ?? '', name: t.username ?? '' } : undefined} text={own?.text ?? p.text} media={p.media ?? []} thread={parts} link />
      {data.notes.map((n) => <p key={n.id}><span class="strong">{n.author}</span> <span class="soft small">{when(n.at)}</span><br />{n.text}</p>)}
      {data.canApprove && (
        <form class="stack" onSubmit={(e) => { e.preventDefault(); void answer(true) }}>
          {!!wrong && <Note kind="bad">{problem(wrong)}</Note>}
          <Input label="Your name" value={name} onInput={setName} autocomplete="name" required />
          <Area label="Note" value={note} onInput={setNote} help="Needed when you ask for changes." />
          <div class="row"><Btn type="submit" main disabled={!name.trim()}>Approve</Btn><Btn disabled={!name.trim() || !note.trim()} onClick={() => answer(false)}>Ask for changes</Btn></div>
        </form>
      )}
    </Sheet>
  )
}

/* ---------- someone sends files to an agent ---------- */

function Upload({ token }: { token: string }) {
  const path = `/public/upload/${token}`
  const { data, error } = useData<UploadTicket>(path)
  const [busy, setBusy] = useState('')
  const [wrong, setWrong] = useState<unknown>()
  const [over, setOver] = useState(false)
  useTitle('Send files')
  if (error) return <Gone error={error} />
  if (!data) return null
  const send = async (files: File[]) => {
    setWrong(undefined)
    for (const [i, f] of files.entries()) {
      const count = files.length > 1 ? `${i + 1} of ${files.length}, ` : ''
      setBusy(`Sending ${count}0%`)
      try {
        await upload(f, (n) => setBusy(`Sending ${count}${Math.round(n * 100)}%`), `/u/${token}`)
      } catch (e) {
        setWrong(e)
        break
      }
    }
    setBusy('')
    refresh(path)
  }
  return (
    <Sheet>
      <h1>Send files to your agent</h1>
      {!!wrong && <Note kind="bad">{problem(wrong)}</Note>}
      <button type="button" class={`drop ${over ? 'over' : ''}`} disabled={!!busy} onClick={async () => send(await chooseFiles())} onDragOver={(e) => { e.preventDefault(); setOver(true) }} onDragLeave={() => setOver(false)} onDrop={(e) => { e.preventDefault(); setOver(false); void send([...(e.dataTransfer?.files ?? [])]) }}>
        <span class="strong">{busy || 'Choose files or drop them here'}</span><span class="soft">Pictures, videos and PDFs</span>
      </button>
      {!!data.media.length && <><p>{many(data.media.length, 'file')} arrived. Go back to your agent and tell it you are done.</p><ul class="soft">{data.media.map((m: Media) => <li key={m.id} class="cut">{m.name}</li>)}</ul></>}
    </Sheet>
  )
}

/* ---------- an agent asks for access ---------- */

function Consent() {
  const query = location.search.slice(1)
  const { data, error } = useData<{ client: string; host: string; access: string }>(`/oauth/consent?${query}`)
  const { profiles } = useProfile()
  const [level, setLevel] = useState<string>()
  const [review, setReview] = useState(false)
  const [only, setOnly] = useState<string[]>([])
  const [wrong, setWrong] = useState<unknown>()
  const [sent, setSent] = useState(false)
  useTitle('Connect an agent')
  if (error) return <Gone error={error} />
  if (!data) return null
  const access = level ?? data.access
  const answer = async (approve: boolean) => {
    try {
      const { url } = await api<{ url: string }>('POST', '/oauth/consent', { query, approve, access, review, profiles: only })
      setSent(true)
      location.assign(url)
    } catch (e) {
      setWrong(e)
    }
  }
  if (sent) return <Sheet><h1>Done</h1><p>Go back to {data.client}. You can close this page.</p></Sheet>
  return (
    <Sheet>
      <h1>Let {data.client} in?</h1>
      <p class="soft">It will act in your name. You can remove it later under Agents.{!/^(localhost|127\.0\.0\.1|\[::1\])/.test(data.host) && ` You go back to ${data.host}.`}</p>
      {!!wrong && <Note kind="bad">{problem(wrong)}</Note>}
      <Pick label="What it can do" value={access} onInput={setLevel} choices={levels} />
      {access !== 'read' && <Check checked={review} onInput={setReview} help="Otherwise they go out when it schedules them.">A person approves its posts first</Check>}
      <Allowed profiles={profiles} chosen={only} onInput={setOnly} />
      <div class="row"><Btn main onClick={() => answer(true)}>Allow</Btn><Btn onClick={() => answer(false)}>Do not allow</Btn></div>
    </Sheet>
  )
}
