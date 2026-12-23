import { useState } from 'preact/hooks'
import { api, at, problem, refresh, useData, usePages } from '../api'
import { ago, day, dayKey, many, time, when } from '../format'
import { setQ, usePlace } from '../route'
import { can, useMe, useOverview, useProfile, useTitle } from '../state'
import type { Activity, Delivery, Key, Webhook } from '../types'
import { act, askFor, Box, Btn, Check, Empty, Input, Menu, Note, Pick, Shell, Switch, Waiting } from '../ui'

const tabs: [string, string][] = [['', 'Connected'], ['webhooks', 'Webhooks'], ['activity', 'Activity']]

export function Agents() {
  const { q } = usePlace()
  const admin = can(useMe()?.role, 'admin')
  useTitle('Agents')
  const show = q.show ?? ''
  return (
    <>
      <div class="bar">
        <h1>Agents</h1>
        <nav class="tabs" aria-label="View">
          {tabs.filter(([v]) => admin || v !== 'webhooks').map(([v, l]) => <a key={v} href={at('/agents', { show: v })} aria-current={show === v ? 'page' : undefined}>{l}</a>)}
        </nav>
        {admin && show !== 'activity' && <span class="end"><Btn main icon="plus" onClick={() => setQ({ new: '1' })}>{show ? 'New webhook' : 'New key'}</Btn></span>}
      </div>
      {show === 'webhooks' ? <Webhooks /> : show === 'activity' ? <Log /> : <Main admin={admin} />}
    </>
  )
}

/* ---------- agents and how to connect one ---------- */

const access: Record<string, string> = { read: 'Only reads', write: 'Posts and answers', full: 'Everything, accounts and settings too' }

function Main({ admin }: { admin: boolean }) {
  const { q } = usePlace()
  const res = useData<Key[]>(admin && '/v1/keys')
  const { profiles } = useProfile()
  const [edit, setEdit] = useState<Key>()
  const close = () => { setEdit(undefined); setQ({ new: undefined }) }
  const remove = async (k: Key) => {
    if ((await askFor({ title: `Remove ${k.name}?`, body: 'It stops working right away. The posts it made stay.', yes: 'Remove', danger: true })) !== null) await act('DELETE', `/v1/keys/${k.id}`, undefined, 'Removed', '/v1/keys')
  }
  return (
    <div class="scroll">
      {!!res.data?.length && (
        <table class="table flush fold">
          <thead><tr><th>Agent</th><th>What it can do</th><th>Its posts</th><th class="n">Last used</th><th /></tr></thead>
          <tbody>
            {res.data.map((k) => (
              <tr key={k.id}>
                <td><span class="strong">{k.name}</span> <span class="soft small">{k.kind === 'key' ? `key ending in ${k.hint}` : 'signed in'}</span></td>
                <td class="soft first half">{access[k.access]}{!!k.profiles?.length && profiles.length > 1 && `, in ${k.profiles.map((id) => profiles.find((p) => p.id === id)?.name).filter(Boolean).join(', ')}`}</td>
                <td class="first" style={{ whiteSpace: 'nowrap' }}>{k.access === 'read' ? '' : k.review ? 'Wait for approval' : 'Go out on their own'}</td>
                <td class="n soft big-only" style={{ whiteSpace: 'nowrap' }}>{k.lastUsedAt ? ago(k.lastUsedAt) : 'Never'}</td>
                <td><Menu label={`Actions for ${k.name}`} actions={[{ label: 'Change', do: () => setEdit(k) }, { label: 'Remove', danger: true, do: () => remove(k) }]} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <Guide />
      {(q.new || edit) && <KeyBox key={edit?.id} k={edit} close={close} />}
    </div>
  )
}

const local = /^(localhost|127\.|\[::1\]|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.)/

function Guide() {
  const [who, setWho] = useState('claude')
  const url = location.origin
  const mcp = `${url}/mcp`
  const skill = (dir: string) => `mkdir -p ${dir}/vocero && curl -fsSL ${url}/skill.md -o ${dir}/vocero/SKILL.md`
  const hidden = !useOverview()?.public || local.test(location.host)
  const ask = 'Look at how our posts did this month, then schedule three for next week at the best times.'
  const guides: Record<string, { name: string; steps: [string, string?][] }> = {
    claude: { name: 'Claude Code', steps: [
      ['Add Vocero in your terminal.', `claude mcp add --scope user --transport http vocero ${mcp}`],
      ['Sign in. Your browser opens and asks what the agent may do.', 'claude mcp login vocero'],
      ['Optional: teach it how to write good posts here.', skill('~/.claude/skills')],
      ['Ask for something.', ask],
    ] },
    codex: { name: 'Codex', steps: [
      ['Add Vocero in your terminal.', `codex mcp add vocero --url ${mcp}`],
      ['Sign in. Your browser opens and asks what the agent may do.', 'codex mcp login vocero'],
      ['Optional: teach it how to write good posts here.', skill('~/.agents/skills')],
      ['Ask for something.', ask],
    ] },
    cursor: { name: 'Cursor', steps: [
      ['Add this to ~/.cursor/mcp.json. Cursor then asks you to sign in.', JSON.stringify({ mcpServers: { vocero: { url: mcp } } }, null, 2)],
      ['Ask for something.', ask],
    ] },
    app: { name: 'Claude app', steps: [
      ['Open claude.ai/customize/connectors, press Add, then Add custom connector, and paste this address.', mcp],
      ['Keep OAuth as the way to sign in, press Add, and allow it here.'],
      ['In a chat, press +, then Connectors, and turn Vocero on.'],
      ['Ask for something.', ask],
    ] },
    api: { name: 'Your own code', steps: [
      ['Make a key with “New key” above and keep it in the environment.', 'export VOCERO_KEY=voc_…'],
      ['Send a post. Without “at” it goes out now; “queue” takes the next free time.', `curl ${url}/v1/posts \\\n  -H "Authorization: Bearer $VOCERO_KEY" \\\n  -H "Content-Type: application/json" \\\n  -d '{"text": "Hello from our API", "to": ["all"], "at": "queue"}'`],
      ['Every call is described here.', `${url}/openapi.json`],
    ] },
  }
  const g = guides[who]
  return (
    <section class="page">
      <h2>Connect an agent</h2>
      <div class="guide">
        <div class="choose" role="group" aria-label="Agent">
          {Object.entries(guides).map(([k, v]) => <button key={k} type="button" aria-pressed={k === who} onClick={() => setWho(k)}>{v.name}</button>)}
        </div>
        <div class="stack">
          {who === 'app' && hidden && <Note kind="warn">The Claude app connects from the internet, so it needs Vocero on a public HTTPS address with the usual port. Claude Code and Codex work with this address as it is.</Note>}
          <ol class="steps">
            {g.steps.map(([says, code]) => <li key={says}><p style={{ paddingTop: 4 }}>{says}</p>{code && <Shell text={code} wrapped={!code.includes('\n')} />}</li>)}
          </ol>
          {who !== 'api' && who !== 'app' && <p class="soft small">For a server without a browser, make a key and send it as <code>Authorization: Bearer</code>.</p>}
        </div>
      </div>
    </section>
  )
}

export function Allowed({ profiles, chosen, onInput }: { profiles: { id: string; name: string }[]; chosen: string[]; onInput: (v: string[]) => void }) {
  if (profiles.length < 2) return null
  return (
    <fieldset>
      <legend>Profiles it can use</legend>
      <div class="accounts">
        <Check checked={!chosen.length} onInput={() => onInput([])}>All of them</Check>
        {profiles.map((p) => <Check key={p.id} checked={chosen.includes(p.id)} onInput={(on) => onInput(on ? [...chosen, p.id] : chosen.filter((x) => x !== p.id))}>{p.name}</Check>)}
      </div>
    </fieldset>
  )
}
export const levels: [string, string][] = [['write', 'Post, answer and read'], ['read', 'Only read'], ['full', 'Everything, accounts and settings too']]

function KeyBox({ k, close }: { k?: Key; close: () => void }) {
  const { profiles } = useProfile()
  const [name, setName] = useState(k?.name ?? '')
  const [level, setLevel] = useState(k?.access ?? 'write')
  const [review, setReview] = useState(k?.review ?? false)
  const [only, setOnly] = useState(k?.profiles ?? [])
  const [made, setMade] = useState<string>()
  const [error, setError] = useState<unknown>()
  const save = async () => {
    setError(undefined)
    try {
      const out = await api<Key>(k ? 'PATCH' : 'POST', k ? `/v1/keys/${k.id}` : '/v1/keys', { name, access: level, review, profiles: only })
      refresh('/v1/keys')
      out.key ? setMade(out.key) : close()
    } catch (e) {
      setError(e)
    }
  }
  if (made)
    return (
      <Box title="Copy the key now" onClose={close}>
        <div class="stack">
          <p>Vocero does not show it again.</p>
          <Shell text={made} wrapped />
          <p class="soft">With Claude Code on a machine without a browser:</p>
          <Shell text={`claude mcp add --scope user --transport http vocero ${location.origin}/mcp --header "Authorization: Bearer ${made}"`} wrapped />
          <div class="row" style={{ justifyContent: 'flex-end' }}><Btn main onClick={close}>Done</Btn></div>
        </div>
      </Box>
    )
  return (
    <Box title={k ? `Change ${k.name}` : 'New key'} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        {!!error && <Note kind="bad">{problem(error)}</Note>}
        <Input label="Which agent or program uses it" value={name} onInput={setName} placeholder="Codex on the build server" required autoFocus />
        <Pick label="What it can do" value={level} onInput={setLevel} choices={levels} />
        {level !== 'read' && <Check checked={review} onInput={setReview} help="Its posts wait in Posts until someone approves them.">A person approves its posts first</Check>}
        <Allowed profiles={profiles} chosen={only} onInput={setOnly} />
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!name.trim()}>{k ? 'Save changes' : 'Create key'}</Btn></div>
      </form>
    </Box>
  )
}

/* ---------- webhooks ---------- */

const events: [string, [string, string][]][] = [
  ['Posts', [['post.scheduled', 'Scheduled'], ['post.review_requested', 'Waits for approval'], ['post.approved', 'Approved'], ['post.changes_requested', 'Sent back'], ['post.published', 'Published'], ['post.partial', 'Published only in part'], ['post.failed', 'Failed']]],
  ['Inbox', [['comment.received', 'Comment'], ['message.received', 'Message'], ['mention.received', 'Mention'], ['review.received', 'Review']]],
  ['Accounts', [['account.connected', 'Connected'], ['account.disconnected', 'Disconnected']]],
]
const eventNames = new Map(events.flatMap(([, l]) => l))

function Webhooks() {
  const { q } = usePlace()
  const res = useData<Webhook[]>('/v1/webhooks')
  const log = usePages<Delivery>('/v1/deliveries?limit=30')
  const [edit, setEdit] = useState<Webhook>()
  const close = () => { setEdit(undefined); setQ({ new: undefined }) }
  const both = ['/v1/webhooks', '/v1/deliveries']
  const remove = async (w: Webhook) => {
    if ((await askFor({ title: `Delete ${w.name}?`, body: 'It stops receiving events.', yes: 'Delete', danger: true })) !== null) await act('DELETE', `/v1/webhooks/${w.id}`, undefined, 'Deleted', ...both)
  }
  if (!res.data) return <Waiting of={res} />
  return (
    <div class="scroll">
      {!res.data.length && <Empty title="No webhooks yet"><p class="soft">Vocero can call your own program when a post goes out, a comment arrives or an account disconnects.</p></Empty>}
      {!!res.data.length && (
        <table class="table flush fold">
          <thead><tr><th style={{ width: 44 }}>On</th><th>Webhook</th><th>Events</th><th>Status</th><th /></tr></thead>
          <tbody>
            {res.data.map((w) => (
              <tr key={w.id}>
                <td><Switch on={w.enabled} label={`${w.name} is on`} onInput={(enabled) => act('PATCH', `/v1/webhooks/${w.id}`, { enabled }, undefined, ...both)} /></td>
                <td class="full first"><div class="strong">{w.name}</div><div class="soft small cut">{w.url}</div></td>
                <td class="soft">{w.events.length >= eventNames.size || !w.events.length ? 'All of them' : w.events.length > 3 ? many(w.events.length, 'event') : w.events.map((e) => eventNames.get(e) ?? e).join(', ')}</td>
                <td>{w.failures ? <span class="bad">Failed {many(w.failures, 'time')} in a row</span> : <span class="soft">Working</span>}</td>
                <td><Menu label={`Actions for ${w.name}`} actions={[
                  { label: 'Send a test', do: () => act('POST', `/v1/webhooks/${w.id}/test`, {}, 'Test sent', ...both) },
                  { label: 'Change', do: () => setEdit(w) },
                  { label: 'Delete', danger: true, do: () => remove(w) },
                ]} /></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {!!log.items.length && (
        <section class="page" style={{ gap: 4 }}>
          <h2 style={{ marginBottom: 6 }}>Sent in the last 14 days</h2>
          {log.items.map((d) => (
            <details key={d.id} class="entry">
              <summary><span class={d.status === 'failed' ? 'bad' : d.status === 'delivered' ? '' : 'warn'}>{d.status === 'delivered' ? 'Delivered' : d.status === 'failed' ? 'Failed' : 'Trying again'}</span> <span>{eventNames.get(d.event) ?? d.event}</span> <span class="soft">to {res.data!.find((w) => w.id === d.webhookId)?.name}, {when(d.createdAt, undefined, true)}</span></summary>
              <div class="stack" style={{ padding: '10px 0' }}>
                <p class="soft">{d.code ? `Answered with ${d.code}` : 'No answer'}{d.attempts > 1 && ` after ${d.attempts} tries`}{d.retryAt && `. Next try ${when(d.retryAt, undefined, true)}`}</p>
                {d.answer && <Shell text={d.answer} wrapped />}
                <Shell text={tidy(d.payload)} />
                <div><Btn onClick={() => act('POST', `/v1/deliveries/${d.id}/retry`, {}, 'Sent again', '/v1/deliveries')}>Send again</Btn></div>
              </div>
            </details>
          ))}
          {log.more && <p style={{ paddingTop: 12 }}><Btn onClick={log.more}>Show more</Btn></p>}
        </section>
      )}
      {(q.new || edit) && <WebhookBox key={edit?.id} w={edit} close={close} />}
    </div>
  )
}

const tidy = (s: string) => {
  try {
    return JSON.stringify(JSON.parse(s), null, 2)
  } catch {
    return s
  }
}

function WebhookBox({ w, close }: { w?: Webhook; close: () => void }) {
  const [name, setName] = useState(w?.name ?? '')
  const [url, setUrl] = useState(w?.url ?? '')
  const [on, setOn] = useState(w?.events ?? ['post.published', 'post.failed', 'account.disconnected'])
  const [secret, setSecret] = useState<string>()
  const [error, setError] = useState<unknown>()
  const save = async () => {
    setError(undefined)
    try {
      const out = await api<Webhook>(w ? 'PATCH' : 'POST', w ? `/v1/webhooks/${w.id}` : '/v1/webhooks', { name: name || new URL(url).host, url, events: on })
      refresh('/v1/webhooks')
      out.secret ? setSecret(out.secret) : close()
    } catch (e) {
      setError(e instanceof TypeError ? new Error('Write a complete address that starts with https://') : e)
    }
  }
  if (secret)
    return (
      <Box title="Copy the signing secret now" onClose={close}>
        <div class="stack">
          <p>Every call is signed with it, the way standardwebhooks.com describes, so your program can check that it comes from Vocero.</p>
          <Shell text={secret} wrapped />
          <div class="row" style={{ justifyContent: 'flex-end' }}><Btn main onClick={close}>Done</Btn></div>
        </div>
      </Box>
    )
  return (
    <Box title={w ? `Change ${w.name}` : 'New webhook'} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        {!!error && <Note kind="bad">{problem(error)}</Note>}
        <Input label="Address that receives the events" type="url" value={url} onInput={setUrl} placeholder="https://" required autoFocus />
        <Input label="Name" aside="Optional" value={name} onInput={setName} />
        {events.map(([group, list]) => (
          <fieldset key={group}>
            <legend>{group}</legend>
            <div class="accounts">{list.map(([v, l]) => <Check key={v} checked={on.includes(v)} onInput={(yes) => setOn(yes ? [...on, v] : on.filter((x) => x !== v))}>{l}</Check>)}</div>
          </fieldset>
        ))}
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!url || !on.length}>{w ? 'Save changes' : 'Create webhook'}</Btn></div>
      </form>
    </Box>
  )
}

/* ---------- who did what ---------- */

function Log() {
  const res = usePages<Activity>('/v1/activity?limit=60')
  if (!res.items.length) return res.loading || res.error ? <Waiting of={res} /> : <Empty title="Nothing has happened yet" />
  let before = ''
  return (
    <div class="scroll">
      <div class="page" style={{ gap: 0 }}>
        {res.items.map((a) => {
          const key = dayKey(a.at)
          const head = key !== before
          before = key
          const post = a.subject?.startsWith('post_') ? a.subject : ''
          return (
            <div key={a.id}>
              {head && <h3 style={{ padding: '18px 0 6px' }}>{day(key, { weekday: 'long', day: 'numeric', month: 'long' })}</h3>}
              <div class="did">
                <span class="soft">{time(a.at)}</span>
                <span class="cut"><span class="strong">{a.actor}</span> {post ? <a href={at('/agents', { show: 'activity', post })}>{a.action}</a> : a.action}{a.detail && <span class="soft">: {a.detail}</span>}</span>
              </div>
            </div>
          )
        })}
        {res.more && <p style={{ paddingTop: 16 }}><Btn onClick={res.more}>Show more</Btn></p>}
      </div>
    </div>
  )
}
