import { useEffect, useRef, useState } from 'preact/hooks'
import { api, at, problem, refresh, useData, usePages } from '../api'
import { ago, day, dayKey, time, when } from '../format'
import { setQ, usePlace } from '../route'
import { can, useAccounts, useMe, useProfile, useTitle } from '../state'
import type { Contact, Item, Thread } from '../types'
import { act, askFor, Btn, Check, Empty, Face, Filter, Icon, Input, Mark, networkNames, Note, Panel, say, Search, Waiting } from '../ui'

const kinds: [string, string][] = [['', 'All'], ['comment', 'Comments'], ['dm', 'Messages'], ['mention', 'Mentions'], ['review', 'Reviews']]
const touched = ['/v1/inbox', '/v1/overview']

export function Inbox() {
  const { q } = usePlace()
  useTitle('Inbox')
  const people = q.show === 'people'
  return (
    <>
      <div class="bar">
        <h1>Inbox</h1>
        <nav class="tabs" aria-label="Kind">
          {kinds.map(([v, l]) => <a key={v} href={at('/inbox', { kind: v })} aria-current={!people && (q.kind ?? '') === v ? 'page' : undefined}>{l}</a>)}
          <a href="/inbox?show=people" aria-current={people ? 'page' : undefined}>People</a>
        </nav>
        {!people && <Filters />}
      </div>
      {people ? <People /> : <Talks />}
    </>
  )
}

function Filters() {
  const { q } = usePlace()
  const { accounts } = useAccounts()
  return (
    <div class="row end wrap">
      <Search label="Search" value={q.q ?? ''} onInput={(v) => setQ({ q: v }, true)} />
      <Filter label="State" value={q.state} onInput={(v) => setQ({ state: v })} choices={[['', 'Open'], ['unread', 'Unread'], ['done', 'Done']]} />
      {accounts.length > 1 && <Filter label="Account" value={q.account} onInput={(v) => setQ({ account: v })} choices={[['', 'All accounts'], ...accounts.map((a): [string, string] => [a.id, `${networkNames[a.platform]} ${a.username || a.name}`])]} />}
    </div>
  )
}

export const who = (c?: Contact) => c?.name || c?.username || 'Someone'

function Talks() {
  const { q } = usePlace()
  const { id: profile } = useProfile()
  const res = usePages<Thread>(at('/v1/inbox', { kind: q.kind, status: q.state === 'done' ? 'done' : 'open', unread: q.state === 'unread', accountId: q.account, q: q.q, profileId: profile, limit: 40 }))
  const list = res.items
  const now = q.talk
  const open = (id?: string) => setQ({ talk: id }, !!now && !!id)
  useEffect(() => {
    const keys = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || (e.target as Element).closest('input, textarea, select, dialog')) return
      const i = list.findIndex((t) => t.id === now)
      const to = e.key === 'j' ? list[i + 1] : e.key === 'k' ? list[i - 1] : undefined
      if (to) open(to.id)
      else if (e.key === 'r') document.querySelector<HTMLElement>('.answer textarea')?.focus()
      else if (e.key === 'e' && now) document.querySelector<HTMLElement>('[data-done]')?.click()
      else return
      e.preventDefault()
    }
    addEventListener('keydown', keys)
    return () => removeEventListener('keydown', keys)
  }, [list, now])
  if (!list.length)
    return res.loading || res.error ? <Waiting of={res} /> : (
      <Empty title={q.q || q.account || q.state === 'done' ? 'Nothing here' : 'You are all caught up'}>
        <p class="soft">Comments, messages, mentions and reviews from your accounts arrive here.</p>
      </Empty>
    )
  return (
    <div class={`inbox ${now ? 'reading' : ''}`}>
      <div class="list">
        {list.map((t) => (
          <a key={t.id} class={`talk ${t.unread ? 'unread' : ''}`} href={at('/inbox', { ...q, talk: t.id })} aria-current={t.id === now ? 'true' : undefined}>
            <Face src={t.contact?.avatar} name={who(t.contact)} />
            <span class="row"><span class="cut grow name">{who(t.contact)}</span>{!!t.unread && <span class="new"><span class="hush">New: </span>{t.unread}</span>}<span class="soft small">{ago(t.lastAt)}</span></span>
            <span class="row soft"><Mark of={t.platform} size={13} /><span class="cut">{!!t.rating && `${t.rating} of 5. `}{t.snippet}</span></span>
          </a>
        ))}
        {res.more && <p style={{ padding: 16 }}><Btn onClick={res.more}>Show more</Btn></p>}
      </div>
      {now ? <Talk key={now} id={now} next={() => { const i = list.findIndex((t) => t.id === now); open((list[i + 1] ?? list[i - 1])?.id) }} /> : <div class="chat"><p class="soft" style={{ margin: 'auto' }}>Choose a conversation to read it.</p></div>}
    </div>
  )
}

function Talk({ id, next }: { id: string; next: () => void }) {
  const res = useData<Thread>(`/v1/inbox/${id}`)
  const t = res.data
  const writer = can(useMe()?.role, 'editor')
  const end = useRef<HTMLDivElement>(null)
  const [person, setPerson] = useState(false)
  useEffect(() => { end.current?.scrollIntoView() }, [t?.items?.length])
  useEffect(() => {
    if (t?.unread && writer) void api('PATCH', `/v1/inbox/${id}`, { read: true }).then(() => refresh(...touched), () => {})
  }, [t?.unread, writer])
  if (!t) return <div class="chat"><Waiting of={res} /></div>
  const done = async () => {
    const finish = t.status !== 'done'
    if (await act('PATCH', `/v1/inbox/${id}`, { status: finish ? 'done' : 'open' }, undefined, ...touched)) {
      if (finish) {
        say('Marked as done', 'Undo', () => void act('PATCH', `/v1/inbox/${id}`, { status: 'open' }, undefined, ...touched))
        next()
      }
    }
  }
  const link = t.post?.url ?? t.items?.findLast((i) => i.url)?.url
  let before = ''
  return (
    <div class="chat">
      <header>
        <span class="only-small"><Btn plain icon="left" label="Back to the list" onClick={() => setQ({ talk: undefined })} /></span>
        <Face src={t.contact?.avatar} name={who(t.contact)} />
        <button type="button" class="cut grow" style={{ background: 'none', border: 0, padding: 0, textAlign: 'left', cursor: 'pointer' }} onClick={() => setPerson(true)} disabled={!t.contact} title="About this person">
          <div class="strong cut">{who(t.contact)}</div>
          <div class="soft small cut">{t.contact?.username && `@${t.contact.username.replace(/^@/, '')} `}on {networkNames[t.platform]}, to {t.username}</div>
        </button>
        {link && <a class="btn big-only" href={link} target="_blank" rel="noreferrer">Open on {networkNames[t.platform]}</a>}
        {writer && <button type="button" class="btn" data-done onClick={done}><Icon name="check" />{t.status === 'done' ? 'Reopen' : 'Done'}</button>}
      </header>
      <div class="said">
        {t.post && <div class="about">{t.post.image && <img class="thumb" src={t.post.image} alt="" />}<div class="grow"><div class="soft small">On your post</div>{t.post.id ? <a href={at('/inbox', { talk: id, post: t.post.id })} style={{ textDecoration: 'none' }}>{t.post.text}</a> : t.post.text}</div></div>}
        {!!t.rating && <p class="strong">Rated {t.rating} out of 5</p>}
        {t.items?.map((i) => {
          const key = dayKey(i.at)
          const name = key !== before && t.items!.length > 1 ? day(key, { weekday: 'long', day: 'numeric', month: 'long' }) : ''
          before = key
          return <div key={i.id} style={{ display: 'contents' }}>{name && <p class="soft small" style={{ textAlign: 'center' }}>{name}</p>}<Bubble i={i} t={t} writer={writer} /></div>
        })}
        <div ref={end} />
      </div>
      {writer && <Answer t={t} />}
      {person && t.contact && <Person id={t.contact.id} close={() => setPerson(false)} />}
    </div>
  )
}

function Bubble({ i, t, writer }: { i: Item; t: Thread; writer: boolean }) {
  const moderate = async (action: string) => {
    if (action === 'delete' && (await askFor({ title: 'Delete this comment?', body: `It disappears from ${networkNames[t.platform]} for everyone.`, yes: 'Delete', danger: true })) === null) return
    await act('POST', `/v1/inbox/${i.id}/moderate`, { action }, undefined, ...touched)
  }
  const able = (a: string) => writer && t.can.includes(a) && i.kind !== 'dm'
  return (
    <div class={`bubble ${i.mine ? 'mine' : ''} ${i.hidden ? 'hidden' : ''}`}>
      {i.attachments?.map((a) => (a.kind === 'image' ? <a key={a.url} href={a.url} target="_blank" rel="noreferrer"><img src={a.url} alt="Attached picture" /></a> : <p key={a.url}><a href={a.url} target="_blank" rel="noreferrer">Attached {a.kind}</a></p>))}
      {i.text && <div class="text">{i.text}</div>}
      <div class="meta">
        <span>{i.mine ? (i.sentBy ? `${i.sentBy}, ` : '') : t.kind === 'comment' && i.author && who(i.author) !== who(t.contact) ? `${who(i.author)}, ` : ''}{time(i.at)}</span>
        {!!i.likes && <span>{i.likes === 1 ? '1 like' : `${i.likes} likes`}</span>}
        {i.hidden && <span>Hidden</span>}
        {!i.mine && able('like') && <button type="button" class="link" onClick={() => moderate(i.liked ? 'unlike' : 'like')}>{i.liked ? 'Liked' : 'Like'}</button>}
        {!i.mine && able('hide') && <button type="button" class="link" onClick={() => moderate(i.hidden ? 'unhide' : 'hide')}>{i.hidden ? 'Show' : 'Hide'}</button>}
        {able('delete') && <button type="button" class="link" onClick={() => moderate('delete')}>Delete</button>}
      </div>
    </div>
  )
}

/* Unsent answers stay while you look at other conversations. */
const unsent = new Map<string, string>()

function Answer({ t }: { t: Thread }) {
  const [text, setText] = useState(unsent.get(t.id) ?? '')
  const [hidden, setHidden] = useState(false)
  const both = t.can.includes('reply') && t.can.includes('private_reply')
  const late = t.replyUntil && Date.parse(t.replyUntil) < Date.now()
  const change = (v: string) => { setText(v); v ? unsent.set(t.id, v) : unsent.delete(t.id) }
  if (!t.can.includes('reply') && !t.can.includes('private_reply')) return <div class="answer"><p class="soft">{networkNames[t.platform]} does not let other apps answer this. Open it there.</p></div>
  if (late) return <div class="answer"><p class="soft">{networkNames[t.platform]} only allows answers for a limited time after someone writes. This one closed {when(t.replyUntil!, undefined, true)}.</p></div>
  const send = async () => {
    try {
      await api('POST', `/v1/inbox/${t.id}/reply`, { text, ...((hidden || !t.can.includes('reply')) && { private: true }) })
      change('')
      refresh(...touched)
      if (hidden) say('Sent as a private message')
    } catch (e) {
      say(problem(e))
    }
  }
  return (
    <form class="answer" onSubmit={(e) => { e.preventDefault(); void send() }}>
      <textarea class="input" aria-label="Your answer" placeholder={hidden ? 'Write a private message' : 'Write an answer'} value={text} onInput={(e) => change(e.currentTarget.value)} onKeyDown={(e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && text.trim()) { e.preventDefault(); void send() } }} />
      <div class="row">
        {both && <Check checked={hidden} onInput={setHidden}>Send privately</Check>}
        {t.replyUntil && <span class="soft small">You can answer until {when(t.replyUntil, undefined, true)}</span>}
        <span class="end"><Btn main disabled={!text.trim()} onClick={send}>Send</Btn></span>
      </div>
    </form>
  )
}

/* ---------- people ---------- */

function People() {
  const { q } = usePlace()
  const res = usePages<Contact>(at('/v1/contacts', { q: q.q, tag: q.tag, limit: 50 }))
  return (
    <div class="scroll">
      <div style={{ padding: '14px 20px' }}><Search label="Search people" value={q.q ?? ''} onInput={(v) => setQ({ q: v }, true)} /></div>
      <Waiting of={res} />
      {!res.loading && !res.items.length && !res.error && <Empty title={q.q ? 'Nobody matches' : 'Nobody has written yet'}><p class="soft">Everyone who comments or writes to you is kept here, with your notes and tags.</p></Empty>}
      {!!res.items.length && (
        <table class="table flush fold">
          <thead><tr><th>Name</th><th>Network</th><th>Tags</th><th class="n">Last wrote</th></tr></thead>
          <tbody>
            {res.items.map((c) => (
              <tr key={c.id} class="open" onClick={() => setQ({ person: c.id })}>
                <td class="full first"><span class="row"><Face src={c.avatar} name={who(c)} /><button type="button" class="cut" style={{ background: 'none', border: 0, padding: 0, cursor: 'pointer' }}>{who(c)}</button><span class="soft cut">{c.username !== c.name && c.username}</span></span></td>
                <td><span class="row"><Mark of={c.platform} quiet />{networkNames[c.platform]}</span></td>
                <td class="soft">{c.tags?.join(', ')}</td>
                <td class="n soft">{c.lastAt && ago(c.lastAt)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {res.more && <p style={{ padding: 20 }}><Btn onClick={res.more}>Show more</Btn></p>}
      {q.person && <Person id={q.person} close={() => setQ({ person: undefined })} />}
    </div>
  )
}

function Person({ id, close }: { id: string; close: () => void }) {
  const res = useData<Contact>(`/v1/contacts/${id}`)
  const c = res.data
  return <Panel title={c ? who(c) : 'Person'} width={460} onClose={close}>{c ? <Card c={c} close={close} /> : <Waiting of={res} />}</Panel>
}

function Card({ c, close }: { c: Contact; close: () => void }) {
  const [note, setNote] = useState(c.note ?? '')
  const [tags, setTags] = useState((c.tags ?? []).join(', '))
  const writer = can(useMe()?.role, 'editor')
  const save = async () => {
    if (await act('PATCH', `/v1/contacts/${c.id}`, { note, tags: tags.split(',').map((t) => t.trim()).filter(Boolean) }, 'Saved', '/v1/contacts', '/v1/inbox')) close()
  }
  return (
    <form class="inside" onSubmit={(e) => { e.preventDefault(); void save() }}>
      <div class="row" style={{ gap: 12 }}><Face src={c.avatar} name={who(c)} size={48} /><div><div class="row"><Mark of={c.platform} size={14} />{c.username || who(c)}</div>{c.url && <a href={c.url} target="_blank" rel="noreferrer">Open profile</a>}</div></div>
      {c.fields && Object.entries(c.fields).map(([k, v]) => <p key={k}><span class="soft">{k}: </span>{v}</p>)}
      <Input label="Tags" value={tags} onInput={setTags} help="Separate with commas. Automations can add them too." />
      <div class="field"><label for="note">Note</label><textarea id="note" class="input" rows={5} value={note} onInput={(e) => setNote(e.currentTarget.value)} /></div>
      {c.muted && <Note>Automations do not answer this person.</Note>}
      {writer && <div class="row"><Btn type="submit" main>Save changes</Btn><Btn onClick={() => act('PATCH', `/v1/contacts/${c.id}`, { muted: !c.muted }, undefined, '/v1/contacts')}>{c.muted ? 'Allow automations' : 'Stop automations for them'}</Btn></div>}
    </form>
  )
}
