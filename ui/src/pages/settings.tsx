import type { ComponentChildren } from 'preact'
import { useState } from 'preact/hooks'
import { api, problem, refresh, useData } from '../api'
import { when, zones } from '../format'
import { can, theme, useMe, useOverview, useProfile, useTitle } from '../state'
import type { Link, Member, OpenInvite, Profile, Settings as Workspace } from '../types'
import { act, askFor, Box, Btn, Input, Menu, Note, Pick, Seg, Shell } from '../ui'

export function Settings() {
  const over = useOverview()
  const me = useMe()
  const admin = can(me?.role, 'admin')
  useTitle('Settings')
  return (
    <>
      <div class="bar"><h1>Settings</h1></div>
      <div class="scroll">
        <div class="sheets">
          {admin && over && <General key={over.settings.name} s={over.settings} />}
          <Profiles admin={admin} />
          {admin && <People me={me?.id} owner={me?.role === 'owner'} />}
          <You />
          {over && <p class="soft small">Vocero {over.version}. <a href="/openapi.json" data-out target="_blank" rel="noreferrer">API description</a></p>}
        </div>
      </div>
    </>
  )
}

const Part = ({ title, says, children }: { title: string; says?: string; children: ComponentChildren }) => (
  <section><div><h2>{title}</h2>{says && <p class="soft">{says}</p>}</div><div class="stack">{children}</div></section>
)

function General({ s }: { s: Workspace }) {
  const [name, setName] = useState(s.name)
  const [days, setDays] = useState(String(s.mediaDays || ''))
  const same = name === s.name && days === String(s.mediaDays || '')
  return (
    <Part title="Workspace">
      <form class="stack" onSubmit={(e) => { e.preventDefault(); void act('PATCH', '/v1/settings', { name, mediaDays: Number(days) || 0 }, 'Saved', '/v1/settings', '/v1/overview') }}>
        <Input label="Name" value={name} onInput={setName} />
        <Input label="Delete published media after this many days" type="number" min="0" value={days} onInput={setDays} placeholder="Keep it" help="Saves disk space. A small picture stays, and nothing changes on the networks." />
        <div><Btn type="submit" main disabled={same || !name.trim()}>Save changes</Btn></div>
      </form>
    </Part>
  )
}

function Profiles({ admin }: { admin: boolean }) {
  const { profiles } = useProfile()
  const [open, setOpen] = useState<Profile | 'new'>()
  const remove = async (p: Profile) => {
    if ((await askFor({ title: `Delete ${p.name}?`, body: 'Only a profile without accounts can be deleted.', yes: 'Delete', danger: true })) !== null) await act('DELETE', `/v1/profiles/${p.id}`, undefined, 'Deleted', '/v1/profiles')
  }
  return (
    <Part title="Profiles" says="One for each brand or client. Each has its own accounts, queue and time zone.">
      <div class="lines">
        {profiles.map((p) => (
          <div key={p.id}>
            <span class="strong grow cut">{p.name}</span><span class="soft">{p.timezone.replace(/_/g, ' ')}</span>
            {admin && <Menu label={`Actions for ${p.name}`} actions={[{ label: 'Change', do: () => setOpen(p) }, profiles.length > 1 && { label: 'Delete', danger: true, do: () => remove(p) }]} />}
          </div>
        ))}
      </div>
      {admin && <div><Btn icon="plus" onClick={() => setOpen('new')}>New profile</Btn></div>}
      {open && <ProfileBox p={open === 'new' ? undefined : open} zone={profiles[0]?.timezone} close={() => setOpen(undefined)} />}
    </Part>
  )
}

function ProfileBox({ p, zone, close }: { p?: Profile; zone?: string; close: () => void }) {
  const [name, setName] = useState(p?.name ?? '')
  const [tz, setTz] = useState(p?.timezone ?? zone ?? 'UTC')
  const save = async () => {
    if (await act(p ? 'PATCH' : 'POST', p ? `/v1/profiles/${p.id}` : '/v1/profiles', { name, timezone: tz }, 'Saved', '/v1/profiles', '/v1/posts', '/v1/queues')) close()
  }
  return (
    <Box title={p ? 'Change profile' : 'New profile'} onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        <Input label="Name" value={name} onInput={setName} required autoFocus />
        <Pick label="Time zone" value={tz} onInput={setTz} choices={[...new Set([tz, ...zones()])].map((z) => [z, z.replace(/_/g, ' ')])} />
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!name.trim()}>{p ? 'Save changes' : 'Create profile'}</Btn></div>
      </form>
    </Box>
  )
}

const roles: [string, string][] = [['editor', 'Editor: posts and answers'], ['viewer', 'Viewer: only looks'], ['admin', 'Admin: also accounts, agents and people']]
const role: Record<string, string> = { owner: 'Owner', admin: 'Admin', editor: 'Editor', viewer: 'Viewer' }

function People({ me, owner }: { me?: string; owner: boolean }) {
  const { data } = useData<Member[]>('/v1/members')
  const { data: open } = useData<OpenInvite[]>('/v1/invites')
  const [invite, setInvite] = useState(false)
  const remove = async (m: Member) => {
    if ((await askFor({ title: `Remove ${m.name}?`, body: 'They cannot sign in any more, and the keys they made stop working.', yes: 'Remove', danger: true })) !== null) await act('DELETE', `/v1/members/${m.id}`, undefined, 'Removed', '/v1/members', '/v1/keys')
  }
  return (
    <Part title="People">
      <div class="lines">
        {data?.map((m) => (
          <div key={m.id}>
            <span class="grow cut"><span class="strong">{m.name}</span> <span class="soft">{m.email}</span></span>
            <span class="soft">{role[m.role]}</span>
            {m.id !== me && m.role !== 'owner' && <Menu label={`Actions for ${m.name}`} actions={[...(owner ? ['admin', 'editor', 'viewer'].filter((r) => r !== m.role).map((r) => ({ label: `Make ${r}`, do: () => act('PATCH', `/v1/members/${m.id}`, { role: r }, 'Changed', '/v1/members') })) : []), { label: 'Remove', danger: true, do: () => remove(m) }]} />}
          </div>
        ))}
        {open?.map((v) => (
          <div key={v.id}>
            <span class="grow cut soft">Invite from {v.by}, open until {when(v.expiresAt)}</span>
            <span class="soft">{role[v.role]}</span>
            <Btn plain onClick={() => act('DELETE', `/v1/invites/${v.id}`, undefined, 'The link does not work any more', '/v1/invites')}>Cancel</Btn>
          </div>
        ))}
      </div>
      <div><Btn icon="plus" onClick={() => setInvite(true)}>Invite someone</Btn></div>
      {invite && <InviteBox close={() => setInvite(false)} />}
    </Part>
  )
}

function InviteBox({ close }: { close: () => void }) {
  const [as, setAs] = useState('editor')
  const [link, setLink] = useState<Link>()
  return (
    <Box title="Invite someone" onClose={close}>
      {link ? (
        <div class="stack">
          <p>Send them this link. It works once, until {when(link.expiresAt, undefined, true)}.</p>
          <Shell text={link.url} wrapped />
          <div class="row" style={{ justifyContent: 'flex-end' }}><Btn main onClick={close}>Done</Btn></div>
        </div>
      ) : (
        <form onSubmit={async (e) => { e.preventDefault(); setLink(await act<Link>('POST', '/v1/invites', { role: as }, undefined, '/v1/invites')) }}>
          <Pick label="What they can do" value={as} onInput={setAs} choices={roles} />
          <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main>Create the link</Btn></div>
        </form>
      )}
    </Box>
  )
}

function You() {
  const [look, setLook] = useState(theme())
  const [change, setChange] = useState(false)
  const me = useMe()
  return (
    <Part title="You" says={me?.email}>
      <div class="field"><span class="label">Appearance</span><div><Seg label="Appearance" value={look} onInput={(v) => setLook(theme(v))} choices={[['', 'Like the system'], ['light', 'Light'], ['dark', 'Dark']]} /></div></div>
      <div class="row"><Btn onClick={() => setChange(true)}>Change password</Btn><Btn onClick={async () => { await api('POST', '/auth/logout').catch(() => {}); location.assign('/') }}>Sign out</Btn></div>
      {change && <PasswordBox close={() => setChange(false)} />}
    </Part>
  )
}

function PasswordBox({ close }: { close: () => void }) {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [error, setError] = useState<unknown>()
  const save = async () => {
    try {
      await api('POST', '/auth/password', { current, new: next })
      refresh('/auth/state')
      close()
    } catch (e) {
      setError(e)
    }
  }
  return (
    <Box title="Change password" onClose={close}>
      <form onSubmit={(e) => { e.preventDefault(); void save() }}>
        {!!error && <Note kind="bad">{problem(error)}</Note>}
        <Input label="Current password" type="password" autocomplete="current-password" value={current} onInput={setCurrent} required autoFocus />
        <Input label="New password" type="password" autocomplete="new-password" value={next} onInput={setNext} required help="At least 10 characters. Other browsers are signed out." />
        <div class="row" style={{ justifyContent: 'flex-end' }}><Btn onClick={close}>Cancel</Btn><Btn type="submit" main disabled={!current || !next}>Change password</Btn></div>
      </form>
    </Box>
  )
}
