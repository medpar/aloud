import { useEffect, useState } from 'preact/hooks'
import { api, ApiError, problem, refresh, useData } from '../api'
import { big, money, when } from '../format'
import { setQ, usePlace } from '../route'
import { can, useAccounts, useMe, usePlatforms, useProfile, useTitle } from '../state'
import type { Account, ConnectPick, ConnectResult, Group, Link, NetworkField, Platform } from '../types'
import { act, askFor, Box, Btn, Check, copy, Empty, Icon, Input, Mark, Menu, networkNames, Note, Panel, Pick, say, Waiting } from '../ui'

const touched = ['/v1/accounts', '/v1/overview', '/v1/platforms', '/v1/groups']

export function Accounts() {
  const { q } = usePlace()
  const { accounts, byId, data, error, loading } = useAccounts()
  const { profiles, id: profile } = useProfile()
  const platforms = usePlatforms()
  const admin = can(useMe()?.role, 'admin')
  useTitle('Accounts')
  // Back from the network's permission page.
  useEffect(() => {
    if (q.connected && data) {
      const a = byId.get(q.connected)
      refresh(...touched)
      say(a ? `${networkNames[a.platform]} account ${a.username || a.name} is connected` : 'Connected')
      setQ({ connected: undefined }, true)
    }
  }, [q.connected, !data])
  const again = q.again ? byId.get(q.again) : undefined
  const share = async () => {
    const link = await act<Link>('POST', '/v1/connect-links', profile ? { profileId: profile } : {})
    if (link) await copy(link.url, `Link copied. It works until ${when(link.expiresAt, undefined, true)}.`)
  }
  if (!data) return <Waiting of={{ error, loading }} />
  return (
    <>
      <div class="bar">
        <h1>Accounts</h1>
        {admin && <div class="row end"><Btn onClick={share} title="Someone without a user here can connect their own accounts with it">Copy a link for a client</Btn></div>}
      </div>
      <div class="scroll">
        {q.error && <div style={{ padding: '16px 20px 0' }}><Note kind="bad"><span class="row"><span class="grow">{q.error}</span><button type="button" class="link" onClick={() => setQ({ error: undefined }, true)}>Dismiss</button></span></Note></div>}
        {accounts.length > 0 && (
          <table class="table flush fold">
            <thead><tr><th>Account</th>{profiles.length > 1 && <th>Profile</th>}<th class="n">Followers</th><th>Status</th><th /></tr></thead>
            <tbody>
              {accounts.map((a) => (
                <tr key={a.id}>
                  <td><span class="row" style={{ gap: 12 }}><Mark of={a.platform} size={18} quiet /><span class="cut">{a.url ? <a href={a.url} target="_blank" rel="noreferrer">{a.username || a.name}</a> : a.username || a.name}</span><span class="soft big-only">{networkNames[a.platform]}{a.via === 'buffer' && ' through Buffer'}</span></span></td>
                  {profiles.length > 1 && <td class="soft big-only">{profiles.find((p) => p.id === a.profileId)?.name}</td>}
                  <td class="n big-only">{a.followers !== undefined && big(a.followers)}</td>
                  <td class="first half"><State a={a} admin={admin} /></td>
                  <td>{admin && <Actions a={a} />}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <div class="page" style={{ gap: 36 }}>
          {accounts.length > 1 && <Groups accounts={accounts} />}
          {admin ? (
            <section class="stack">
              <h2>{accounts.length ? 'Add an account' : 'Connect your first account'}</h2>
              <Networks of={[...platforms.values()].filter((p) => p.ready)} />
              {[...platforms.values()].some((p) => !p.ready) && (
                <>
                  <p class="soft" style={{ paddingTop: 12 }}>These only let registered apps publish. You make one for free, once, and Vocero shows every step.</p>
                  <Networks of={[...platforms.values()].filter((p) => !p.ready)} />
                </>
              )}
            </section>
          ) : (
            !accounts.length && <Empty title="No accounts yet"><p class="soft">Ask an admin of this workspace to connect one.</p></Empty>
          )}
        </div>
      </div>
      {q.add && platforms.get(q.add) && <Connect p={platforms.get(q.add)!} close={() => setQ({ add: undefined })} />}
      {again && platforms.get(again.platform) && <Connect p={platforms.get(again.platform)!} again={again} close={() => setQ({ again: undefined })} />}
      {q.pick && <Choose state={q.pick} close={() => setQ({ pick: undefined }, true)} />}
      {q.edit && byId.get(q.edit) && <Edit a={byId.get(q.edit)!} close={() => setQ({ edit: undefined })} />}
    </>
  )
}

const Networks = ({ of }: { of: Platform[] }) => (
  <div class="networks">
    {of.map((p) => <button key={p.id} type="button" onClick={() => setQ({ add: p.id })}><Mark of={p.id} size={18} quiet />{p.name.replace(' Profile', '')}</button>)}
  </div>
)

function State({ a, admin }: { a: Account; admin: boolean }) {
  if (a.status === 'reconnect') return <span class="row"><span class="grow"><span class="bad">Disconnected.</span> <span class="soft">{a.problem}</span></span>{admin && <Btn onClick={() => setQ({ again: a.id })}>Reconnect</Btn>}</span>
  if (a.status === 'paused') return <span class="soft">Paused</span>
  if (a.problem) return <span class="warn">{a.problem}</span>
  if (a.spentThisMonth || a.settings.monthlyCap) return <span class="soft">{money(a.spentThisMonth ?? 0)}{a.settings.monthlyCap ? ` of ${money(a.settings.monthlyCap)}` : ''} spent this month</span>
  return <span class="soft">Connected</span>
}

function Actions({ a }: { a: Account }) {
  const path = `/v1/accounts/${a.id}`
  return (
    <Menu label={`Actions for ${a.username || a.name}`} actions={[
      { label: 'Settings', do: () => setQ({ edit: a.id }) },
      { label: 'Update the numbers', do: () => act('POST', path + '/metrics', {}, 'Numbers updated', ...touched, '/v1/stats') },
      a.status === 'paused' ? { label: 'Resume', do: () => act('PATCH', path, { paused: false }, 'Publishing again', ...touched) } : { label: 'Pause', do: () => act('PATCH', path, { paused: true }, 'Paused. Its posts wait.', ...touched) },
      { label: 'Reconnect', do: () => setQ({ again: a.id }) },
      { label: 'Disconnect', danger: true, do: async () => {
        if ((await askFor({ title: `Disconnect ${a.username || a.name}?`, body: 'Its conversations and numbers leave Vocero, and what is scheduled for it does not go out. Nothing changes on the network.', yes: 'Disconnect', danger: true })) !== null) await act('DELETE', path, undefined, 'Disconnected', ...touched)
      } },
    ]} />
  )
}

function Edit({ a, close }: { a: Account; close: () => void }) {
  const { profiles } = useProfile()
  const [inbox, setInbox] = useState(a.settings.inbox !== false)
  const [metrics, setMetrics] = useState(a.settings.metrics !== false)
  const [cap, setCap] = useState(a.settings.monthlyCap ? String(a.settings.monthlyCap) : '')
  const [profile, setProfile] = useState(a.profileId)
  const paid = a.platform === 'x' && a.via !== 'buffer'
  const save = async () => {
    if (await act('PATCH', `/v1/accounts/${a.id}`, { settings: { inbox, metrics, ...(paid && { monthlyCap: Number(cap) || 0 }) }, ...(profile !== a.profileId && { profileId: profile }) }, 'Saved', ...touched)) close()
  }
  return (
    <Box title={`${networkNames[a.platform]} ${a.username || a.name}`} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        <Check checked={inbox} onInput={setInbox} help={paid ? 'X charges about $0.015 for each new comment or message, because it bills the person who wrote too.' : undefined}>Bring comments and messages to the inbox</Check>
        <Check checked={metrics} onInput={setMetrics} help={paid ? 'X charges $0.001 to $0.005 a day for each post it reads.' : undefined}>Read how posts are doing</Check>
        {paid && <Input label="Most to spend per month, in dollars" type="number" min="0" step="0.5" value={cap} onInput={setCap} placeholder="No limit" help="Vocero stops using X for the month when it gets there." />}
        {profiles.length > 1 && <Pick label="Profile" value={profile} onInput={setProfile} choices={profiles.map((p) => [p.id, p.name])} />}
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main>Save changes</Btn></div>
      </form>
    </Box>
  )
}

/* ---------- connecting ---------- */

const linked = (text: string) => text.split(/(https?:\/\/[^\s,]+[^\s,.])/).map((part, i) => (i % 2 ? <code key={i} style={{ overflowWrap: 'anywhere' }}>{part}</code> : part))

export function Steps({ of }: { of: string[] }) {
  return <ol class="steps">{of.map((s) => <li key={s}><p style={{ paddingTop: 4 }}>{linked(s)}</p></li>)}</ol>
}

export function Fields({ of, values, onInput, saved }: { of: NetworkField[]; values: Record<string, string>; onInput: (v: Record<string, string>) => void; saved?: string[] }) {
  return <>{of.map((f) => <Input key={f.key} label={f.label} aside={f.required ? undefined : 'Optional'} help={f.help} type={f.type === 'secret' ? 'password' : 'text'} autocomplete="off" value={values[f.key] ?? ''} placeholder={saved?.includes(f.key) ? 'Saved. Leave empty to keep it.' : undefined} required={f.required && !saved?.includes(f.key)} onInput={(v) => onInput({ ...values, [f.key]: v })} />)}</>
}

function Connect({ p, again, close }: { p: Platform; again?: Account; close: () => void }) {
  const { id: profile } = useProfile()
  const [app, setApp] = useState(false)
  const [error, setError] = useState<unknown>()
  const [values, setValues] = useState<Record<string, string>>({})
  const [secrets, setSecrets] = useState<Record<string, string>>({})
  const needsApp = !!p.app?.length
  const setting = needsApp && (!p.ready || app)
  // With a developer app, credentials are another way in, not the main one.
  const other = needsApp && p.connect?.length ? p.connect : undefined
  const fields = other ? [] : (p.connect ?? [])

  const start = async (given: Record<string, string>) => {
    setError(undefined)
    try {
      const out = await api<ConnectResult>('POST', `/v1/connect/${p.id}`, { fields: Object.fromEntries(Object.entries(given).filter(([, v]) => v.trim())), ...((again?.profileId || profile) && { profileId: again?.profileId ?? profile }) })
      if (out.url) return location.assign(out.url)
      if (out.pick) return setQ({ add: undefined, again: undefined, pick: out.pick.state })
      refresh(...touched)
      say(`${p.name} is connected`)
      close()
    } catch (e) {
      setError(e)
    }
  }
  const save = async () => {
    setError(undefined)
    try {
      await api('PUT', `/v1/platforms/${p.id}/app`, { values: Object.fromEntries(Object.entries(secrets).filter(([, v]) => v.trim())) })
      setSecrets({})
      setApp(false)
      refresh('/v1/platforms')
    } catch (e) {
      setError(e)
    }
  }
  const wrong = !!error && <Note kind="bad">{problem(error)}</Note>
  return (
    <Panel title={<span class="row" style={{ gap: 12 }}><Mark of={p.id} size={20} quiet />{setting ? `Set up ${p.name} once` : again ? `Reconnect ${again.username || again.name}` : `Connect ${p.name}`}</span>} onClose={close}
      foot={setting ? <><Btn main onClick={save}>Save and continue</Btn>{p.ready && <Btn onClick={() => setApp(false)}>Cancel</Btn>}</> : <><Btn main disabled={fields.some((f) => f.required && !values[f.key]?.trim())} onClick={() => start(values)}>{p.auth === 'oauth' ? `Continue to ${p.name}` : 'Connect'}</Btn>{needsApp && <Btn onClick={() => setApp(true)}>Change the developer app</Btn>}</>}>
      <div class="inside">
        {p.problem && <Note kind="warn">{p.problem}</Note>}
        {setting ? (
          <>
            <p>{p.name} only lets registered apps publish, so you create your own. It is free{p.id === 'x' ? ' to create, but X charges for each post' : ''}, it stays yours, and you do this once for all your {p.name} accounts.</p>
            {p.setupUrl && <div><a class="btn" href={p.setupUrl} target="_blank" rel="noreferrer">Open the developer page<Icon name="out" size={14} /></a></div>}
            <Steps of={p.setup ?? []} />
            <div class="stack">
              {p.callback && <Given label="Redirect URL" value={p.callback} />}
              {p.webhook && <Given label="Webhook URL" value={p.webhook} />}
              {p.verifyToken && <Given label="Verify token" value={p.verifyToken} />}
            </div>
            {wrong}
            <form class="stack" onSubmit={(e) => { e.preventDefault(); void save() }}><Fields of={p.app!} values={secrets} onInput={setSecrets} saved={p.saved} /><button type="submit" hidden /></form>
          </>
        ) : (
          <>
            {fields.length > 0 && p.setup && <Steps of={p.setup} />}
            {fields.length > 0 && p.setupUrl && p.auth !== 'oauth' && <div><a class="btn" href={p.setupUrl} target="_blank" rel="noreferrer">Open {p.name}<Icon name="out" size={14} /></a></div>}
            {!fields.length && <p>{p.name} asks you to sign in and allow Vocero to publish. Then you come back here.</p>}
            {wrong}
            {fields.length > 0 && <form class="stack" onSubmit={(e) => { e.preventDefault(); void start(values) }}><Fields of={fields} values={values} onInput={setValues} /><button type="submit" hidden /></form>}
          </>
        )}
        {other && (
          <details>
            <summary class="strong" style={{ cursor: 'pointer' }}>Post for free through your own Buffer account</summary>
            <div class="stack" style={{ paddingTop: 12 }}>
              <Note kind="warn">Buffer's terms do not allow automated use by services like this one, so Buffer could close the account you use. The official way is the safe one.</Note>
              <Fields of={other} values={values} onInput={setValues} />
              <div><Btn disabled={other.some((f) => f.required && !values[f.key]?.trim())} onClick={() => start(values)}>Connect through Buffer</Btn></div>
            </div>
          </details>
        )}
        {!!p.notes?.length && (
          <section class="stack">
            <h3>Good to know</h3>
            <ul class="stack soft" style={{ gap: 7 }}>{p.notes.map((n) => <li key={n}>{n}</li>)}</ul>
          </section>
        )}
      </div>
    </Panel>
  )
}

const Given = ({ label, value }: { label: string; value: string }) => (
  <div class="field"><span class="label">{label}</span><div class="shell wrapped"><pre>{value}</pre><Btn plain icon="copy" label={`Copy the ${label.toLowerCase()}`} onClick={() => copy(value)} /></div></div>
)

function Choose({ state, close }: { state: string; close: () => void }) {
  const res = useData<ConnectPick>(`/v1/connect/${state}`)
  return res.data ? (
    <ChooseFrom pick={res.data} close={close} finish={async (accounts) => {
      const out = await api<ConnectResult>('POST', '/v1/connect', { state, accounts })
      refresh(...touched)
      say(`${out.accounts?.length ?? 0} connected`)
      close()
    }} />
  ) : <Box title="Choose accounts" onClose={close}>{res.error ? <Note kind="bad">{problem(res.error)}</Note> : <p class="soft">Loading</p>}</Box>
}

export function ChooseFrom({ pick, close, finish }: { pick: ConnectPick; close: () => void; finish: (accounts: string[]) => Promise<void> }) {
  const [chosen, setChosen] = useState<string[]>(pick.options.length === 1 ? [pick.options[0].value] : [])
  const [error, setError] = useState<unknown>()
  return (
    <Box title={`Which ${networkNames[pick.platform]} accounts?`} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); finish(chosen).catch((x) => setError(x as ApiError)) }}>
        {!!error && <Note kind="bad">{problem(error)}</Note>}
        <div class="stack" style={{ maxHeight: '50vh', overflow: 'auto' }}>
          {pick.options.map((o) => <Check key={o.value} checked={chosen.includes(o.value)} onInput={(on) => setChosen(on ? [...chosen, o.value] : chosen.filter((v) => v !== o.value))}>{o.label}</Check>)}
        </div>
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!chosen.length}>Connect</Btn></div>
      </form>
    </Box>
  )
}

/* ---------- groups ---------- */

function Groups({ accounts }: { accounts: Account[] }) {
  const { data } = useData<Group[]>('/v1/groups')
  const [open, setOpen] = useState<Group | 'new'>()
  const writer = can(useMe()?.role, 'editor')
  const { byId } = useAccounts(true)
  if (!data || (!writer && !data.length)) return null
  return (
    <section class="stack">
      <div class="row"><h2 class="grow">Groups</h2>{writer && <Btn icon="plus" onClick={() => setOpen('new')}>New group</Btn>}</div>
      {!data.length && <p class="soft">Put accounts you often post to together under one name. Agents can use it too, as <code>group:name</code>.</p>}
      {data.map((g) => (
        <div key={g.id} class="row" style={{ borderTop: '1px solid var(--line)', paddingTop: 10 }}>
          <span class="strong">{g.name}</span>
          <span class="marks">{g.accounts.map((id) => byId.get(id)).filter(Boolean).map((a) => <Mark key={a!.id} of={a!.platform} />)}</span>
          {writer && <span class="end"><Menu label={`Actions for ${g.name}`} actions={[{ label: 'Change', do: () => setOpen(g) }, { label: 'Delete', danger: true, do: () => act('DELETE', `/v1/groups/${g.id}`, undefined, 'Group deleted', '/v1/groups') }]} /></span>}
        </div>
      ))}
      {open && <GroupBox g={open === 'new' ? undefined : open} accounts={accounts} close={() => setOpen(undefined)} />}
    </section>
  )
}

function GroupBox({ g, accounts, close }: { g?: Group; accounts: Account[]; close: () => void }) {
  const [name, setName] = useState(g?.name ?? '')
  const [ids, setIds] = useState(g?.accounts ?? [])
  const save = async () => {
    if (await act(g ? 'PATCH' : 'POST', g ? `/v1/groups/${g.id}` : '/v1/groups', { name, accounts: ids }, 'Group saved', '/v1/groups')) close()
  }
  return (
    <Box title={g ? 'Change group' : 'New group'} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        <Input label="Name" value={name} onInput={setName} required autoFocus />
        <div class="accounts">{accounts.map((a) => <Check key={a.id} checked={ids.includes(a.id)} onInput={(on) => setIds(on ? [...ids, a.id] : ids.filter((x) => x !== a.id))}><span class="row"><Mark of={a.platform} />{a.username || a.name}</span></Check>)}</div>
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!name.trim() || !ids.length}>Save group</Btn></div>
      </form>
    </Box>
  )
}
