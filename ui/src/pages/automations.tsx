import { useState } from 'preact/hooks'
import { api, problem, refresh, useData, usePages } from '../api'
import { ago, list as join, many, when } from '../format'
import { setQ, usePlace } from '../route'
import { can, useAccounts, useMe, useTitle } from '../state'
import type { Automation, Condition, Run, Step, Trigger } from '../types'
import { act, Area, askFor, Btn, Check, Empty, Input, Mark, Menu, networkNames, Panel, Pick, Shell, Switch, Waiting, say } from '../ui'

const touched = ['/v1/automations']
const triggers: [string, string][] = [
  ['comment', 'Someone comments'], ['message', 'Someone sends a message'], ['mention', 'Someone mentions you'], ['review', 'Someone leaves a review'],
  ['post_published', 'A post goes out'], ['post_performance', 'A post does well'], ['post_failed', 'A post fails'],
  ['rss', 'A feed has something new'], ['webhook', 'Another program calls'], ['account_disconnected', 'An account disconnects'], ['manual', 'Only when I run it'],
]
const stepNames: Record<string, string> = {
  reply: 'Answer', private_reply: 'Send them a private message', message: 'Write in your private chat', like: 'Like it', hide: 'Hide it', delete: 'Delete it', tag: 'Tag the person', untag: 'Remove a tag',
  wait: 'Wait', post: 'Create a post', comment: 'Comment on the post', repost: 'Repost it from other accounts', webhook: 'Call another program', stop: 'Stop here',
}
const people = ['comment', 'message', 'mention', 'review']
function stepsFor(t: string) {
  const all = ['wait', 'post', 'webhook', 'stop']
  if (people.includes(t)) return ['reply', ...(t === 'comment' ? ['private_reply'] : []), 'message', 'like', ...(t === 'comment' ? ['hide', 'delete'] : []), 'tag', 'untag', ...all]
  if (t === 'post_published' || t === 'post_performance') return ['comment', 'repost', ...all]
  if (t === 'manual') return ['message', 'reply', 'tag', 'untag', ...all]
  return all
}
const words: Record<string, string> = {
  comment: '{name}, {username}, {text}, {link}', message: '{name}, {username}, {text}', mention: '{name}, {username}, {text}, {link}', review: '{name}, {rating}, {text}',
  post_published: '{text}, {link}, {platform}', post_performance: '{text}, {link}, {platform}', post_failed: '{text}, {error}, {platform}, {username}, {link}',
  rss: '{title}, {link}, {text}', webhook: 'any field of the call, such as {title}', account_disconnected: '{platform}, {username}, {error}', manual: '{name}, {username}',
}

type Draft = globalThis.Pick<Automation, 'name' | 'enabled' | 'oncePerPerson' | 'trigger' | 'steps'>
const start = (type: string, steps: Step[], name = '', more: Partial<Trigger> = {}, oncePerPerson = false): Draft => ({ name, enabled: true, oncePerPerson, trigger: { type, ...more }, steps })
const recipes: { title: string; says: string; draft: Draft }[] = [
  { title: 'Send a link to whoever comments a word', says: 'They comment “guide”, they get it in private.', draft: start('comment', [{ type: 'private_reply', text: 'Here it is, {name}: https://' }, { type: 'reply', text: 'Sent it to your messages.' }], 'Send the guide', { keywords: ['guide'] }, true) },
  { title: 'Share every new article', says: 'Reads the feed of your blog and posts it.', draft: start('rss', [{ type: 'post', text: '{title}\n\n{link}', to: ['all'], at: 'queue' }], 'New articles', { feed: '' }) },
  { title: 'Repost what does well', says: 'When a post gets enough likes, other accounts share it.', draft: start('post_performance', [{ type: 'repost' }], 'Repost the best', { metric: 'likes', above: 100 }) },
  { title: 'Welcome new messages', says: 'An answer at any hour, once per person.', draft: start('message', [{ type: 'reply', text: 'Thanks for writing, {name}. We answer within a day.' }], 'Welcome', {}, true) },
  { title: 'Hide comments with certain words', says: 'Spam disappears before people see it.', draft: start('comment', [{ type: 'hide' }], 'Hide spam', { keywords: ['crypto', 'giveaway'] }) },
  { title: 'Tell your tools when a post fails', says: 'Calls a program with what went wrong.', draft: start('post_failed', [{ type: 'webhook', url: 'https://' }], 'Post failed') },
]

export function Automations() {
  const { q } = usePlace()
  const res = useData<Automation[]>('/v1/automations')
  const writer = can(useMe()?.role, 'editor')
  useTitle('Automations')
  const [recipe, setRecipe] = useState<Draft>()
  const close = () => { setRecipe(undefined); setQ({ edit: undefined }) }
  const open = q.edit === 'new' ? (recipe ?? start('comment', [{ type: 'reply', text: '' }])) : res.data?.find((a) => a.id === q.edit)
  if (!res.data) return <Waiting of={res} />
  return (
    <>
      <div class="bar"><h1>Automations</h1>{writer && <span class="end"><Btn main icon="plus" onClick={() => { setRecipe(undefined); setQ({ edit: 'new' }) }}>New automation</Btn></span>}</div>
      <div class="scroll">
        {res.data.length > 0 && (
          <table class="table flush fold">
            <thead><tr><th style={{ width: 44 }}>On</th><th>Name</th><th>What it does</th><th class="n">Runs</th><th class="n">Last run</th></tr></thead>
            <tbody>
              {res.data.map((a) => (
                <tr key={a.id} class="open" onClick={() => setQ({ edit: a.id })}>
                  <td onClick={(e) => e.stopPropagation()}><Switch on={a.enabled} label={`${a.name} is on`} onInput={(enabled) => writer && act('PATCH', `/v1/automations/${a.id}`, { enabled }, undefined, ...touched)} /></td>
                  <td style={{ whiteSpace: 'nowrap', order: -1 }}><button type="button" class="strong" style={{ background: 'none', border: 0, padding: 0, cursor: 'pointer' }}>{a.name}</button></td>
                  <td class="full soft first"><span class="cut" style={{ display: 'block' }}>{describe(a)}</span></td>
                  <td class="n big-only">{a.runs}{!!a.failed && <span class="bad small"> {a.failed} failed</span>}</td>
                  <td class="n soft big-only" style={{ whiteSpace: 'nowrap' }}>{a.lastRunAt ? ago(a.lastRunAt) : 'Never'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {writer && (
          <section class="page" style={{ gap: 12 }}>
            <h2>{res.data.length ? 'Ideas to start from' : 'Let Vocero answer, share and tidy up for you'}</h2>
            <div class="ideas">
              {recipes.map((r) => <button key={r.title} type="button" onClick={() => { setRecipe(r.draft); setQ({ edit: 'new' }) }}><span class="strong">{r.title}</span><span class="soft">{r.says}</span></button>)}
            </div>
          </section>
        )}
        {!writer && !res.data.length && <Empty title="No automations yet" />}
      </div>
      {q.edit && open && <Editor key={q.edit} from={open} saved={'id' in open ? (open as Automation) : undefined} close={close} writer={writer} />}
    </>
  )
}

export function describe(a: Draft) {
  const t = a.trigger
  let on = triggers.find(([k]) => k === t.type)?.[1] ?? t.type
  if (t.keywords?.length) on += ` “${t.keywords.join('” or “')}”`
  if (t.type === 'post_performance') on = `A post reaches ${t.above} ${t.metric}`
  if (t.platforms?.length) on += ` on ${join(t.platforms.map((p) => networkNames[p] ?? p))}`
  return `${on}: ${a.steps.map((s) => (s.type === 'wait' ? `wait ${s.for}` : (stepNames[s.type] ?? s.type).toLowerCase())).join(', then ')}`
}

const words2 = (v: string) => v.split(',').map((x) => x.trim()).filter(Boolean)

function Editor({ from, saved, close, writer }: { from: Draft; saved?: Automation; close: () => void; writer: boolean }) {
  const [d, setD] = useState<Draft>({ name: from.name, enabled: from.enabled, oncePerPerson: from.oncePerPerson, trigger: from.trigger, steps: from.steps })
  const [keys, setKeys] = useState((from.trigger.keywords ?? []).join(', '))
  const [error, setError] = useState<unknown>()
  const { accounts } = useAccounts(true)
  const t = d.trigger
  const setT = (c: Partial<Trigger>) => setD((d) => ({ ...d, trigger: { ...d.trigger, ...c } }))
  const setStep = (i: number, c: Partial<Step>) => setD((d) => ({ ...d, steps: d.steps.map((s, j) => (j === i ? { ...s, ...c } : s)) }))
  const move = (i: number, n: number) => setD((d) => { const steps = [...d.steps]; const [s] = steps.splice(i, 1); steps.splice(i + n, 0, s); return { ...d, steps } })
  const allowed = stepsFor(t.type)
  const save = async () => {
    setError(undefined)
    try {
      const out = await api<Automation>(saved ? 'PATCH' : 'POST', saved ? `/v1/automations/${saved.id}` : '/v1/automations', { ...d, name: d.name.trim() || triggers.find(([k]) => k === t.type)![1] })
      refresh(...touched)
      say(saved ? 'Saved' : 'It is on')
      out.trigger.type === 'webhook' && !saved ? setQ({ edit: out.id }) : close()
    } catch (e) {
      setError(e)
    }
  }
  const remove = async () => {
    if ((await askFor({ title: `Delete ${saved!.name}?`, yes: 'Delete', danger: true, body: 'What it already did stays.' })) !== null && (await act('DELETE', `/v1/automations/${saved!.id}`, undefined, 'Deleted', ...touched))) close()
  }
  const inbox = people.includes(t.type)
  return (
    <Panel title={saved ? saved.name : 'New automation'} width={680} onClose={close}
      tools={saved && writer && <Menu label="More actions" actions={[t.type === 'manual' && { label: 'Run it now', do: () => act('POST', `/v1/automations/${saved.id}/run`, {}, 'Started', ...touched) }, { label: 'Delete', icon: 'bin', danger: true, do: remove }]} />}
      foot={writer && <><span class="grow">{!!error && <span class="bad">{problem(error)}</span>}</span><Btn main onClick={save}>{saved ? 'Save changes' : 'Turn it on'}</Btn></>}>
      <div class="inside">
        <Input label="Name" value={d.name} onInput={(name) => setD({ ...d, name })} placeholder="What you will recognise it by" />
        <section class="stack">
          <h2>When</h2>
          <Pick label={<span class="hush">When</span>} value={t.type} choices={triggers} onInput={(type) => setD((d) => { const ok = stepsFor(type); const steps = d.steps.filter((s) => ok.includes(s.type)); return { ...d, trigger: { type, ...(d.trigger.accounts && { accounts: d.trigger.accounts }), ...(type === 'post_performance' && { metric: 'likes', above: 100 }) }, steps: steps.length ? steps : [{ type: ok[0] }] } })} />
          {(inbox || t.type === 'post_published') && <Input label="Only with these words" value={keys} onInput={(v) => { setKeys(v); setT({ keywords: words2(v) }) }} placeholder="Any text" help="Whole words, separated by commas." />}
          {inbox && !!t.keywords?.length && <Check checked={!!t.exact} onInput={(exact) => setT({ exact })}>Only when they write nothing else</Check>}
          {t.type === 'review' && <Pick label="Rating" value={String(t.maxRating ?? '')} onInput={(v) => setT({ maxRating: v ? Number(v) : undefined })} choices={[['', 'Any'], ['1', '1 star'], ['2', '2 stars or less'], ['3', '3 stars or less'], ['4', '4 stars or less']]} />}
          {t.type === 'post_performance' && <div class="row" style={{ alignItems: 'flex-end' }}><div class="grow"><Pick label="When it reaches" value={t.metric ?? 'likes'} onInput={(metric) => setT({ metric })} choices={[['likes', 'Likes'], ['comments', 'Comments'], ['shares', 'Shares'], ['saves', 'Saves'], ['views', 'Views'], ['impressions', 'Impressions'], ['clicks', 'Clicks']]} /></div><div style={{ width: 140 }}><Input label="This many" type="number" min="1" value={String(t.above ?? '')} onInput={(v) => setT({ above: Number(v) })} /></div></div>}
          {t.type === 'rss' && <Input label="Address of the feed" type="url" value={t.feed ?? ''} onInput={(feed) => setT({ feed })} placeholder="https://example.com/feed.xml" />}
          {t.type === 'webhook' && (saved?.url ? <div class="field"><span class="label">Send a POST with JSON here</span><Shell text={saved.url} wrapped /></div> : <p class="soft">You get its address after saving.</p>)}
          {!['rss', 'webhook', 'manual'].includes(t.type) && accounts.length > 1 && (
            <details open={!!t.accounts?.length || !!t.platforms?.length}>
              <summary style={{ cursor: 'pointer' }}>{t.accounts?.length ? `On ${many(t.accounts.length, 'account')}` : t.platforms?.length ? `On ${join(t.platforms.map((p) => networkNames[p] ?? p))}` : 'On every account'}</summary>
              <div class="accounts" style={{ paddingTop: 8 }}>
                {accounts.map((a) => {
                  const on = t.accounts?.length ? t.accounts.includes(a.id) : !!t.platforms?.includes(a.platform)
                  const now = accounts.filter((x) => (t.accounts?.length ? t.accounts.includes(x.id) : t.platforms?.includes(x.platform))).map((x) => x.id)
                  return <Check key={a.id} checked={on} onInput={(on) => { const next = on ? [...now, a.id] : now.filter((x) => x !== a.id); setT({ accounts: next.length ? next : undefined, platforms: undefined }) }}><span class="row"><Mark of={a.platform} />{a.username || a.name}</span></Check>
                })}
              </div>
            </details>
          )}
          {inbox && <Check checked={d.oncePerPerson} onInput={(oncePerPerson) => setD({ ...d, oncePerPerson })}>Only once per person</Check>}
        </section>
        <section class="stack">
          <h2>Then</h2>
          <ol class="steps">
            {d.steps.map((s, i) => (
              <li key={i}>
                <div class="card">
                  <div class="row">
                    <div class="grow"><Pick label={<span class="hush">Step {i + 1}</span>} value={s.type} onInput={(type) => setStep(i, { type })} choices={allowed.map((k) => [k, stepNames[k]])} /></div>
                    <Menu label={`Actions for step ${i + 1}`} actions={[
                      !s.if && { label: 'Only if', do: () => setStep(i, { if: { field: inbox ? 'text' : 'text', is: 'contains', value: '' } }) },
                      i > 0 && { label: 'Move up', icon: 'up', do: () => move(i, -1) }, i < d.steps.length - 1 && { label: 'Move down', icon: 'down', do: () => move(i, 1) },
                      d.steps.length > 1 && { label: 'Remove', icon: 'bin', danger: true, do: () => setD({ ...d, steps: d.steps.filter((_, j) => j !== i) }) },
                    ]} />
                  </div>
                  {s.if && <If c={s.if} onInput={(c) => setStep(i, { if: c })} />}
                  <Details s={s} set={(c) => setStep(i, c)} hint={words[t.type]} />
                </div>
              </li>
            ))}
          </ol>
          <div style={{ paddingLeft: 40 }}><Btn icon="plus" onClick={() => setD({ ...d, steps: [...d.steps, { type: allowed[0] }] })}>Add a step</Btn></div>
        </section>
        {saved && <Runs id={saved.id} />}
      </div>
    </Panel>
  )
}

function If({ c, onInput }: { c: Condition; onInput: (c?: Condition) => void }) {
  return (
    <div class="row" style={{ alignItems: 'flex-end' }}>
      <div class="grow"><Input label="Only if" value={c.field} onInput={(field) => onInput({ ...c, field })} list="fields" /></div>
      <div class="grow"><Pick label={<span class="hush">Comparison</span>} value={c.is} onInput={(is) => onInput({ ...c, is })} choices={[['contains', 'contains'], ['not_contains', 'does not contain'], ['equals', 'is'], ['not_equals', 'is not'], ['above', 'is above'], ['below', 'is below']]} /></div>
      <div class="grow"><Input label={<span class="hush">Value</span>} value={c.value} onInput={(value) => onInput({ ...c, value })} /></div>
      <Btn plain icon="close" label="Remove the condition" onClick={() => onInput(undefined)} />
      <datalist id="fields">{['text', 'name', 'username', 'rating', 'tags', 'link'].map((v) => <option key={v} value={v} />)}</datalist>
    </div>
  )
}

function Details({ s, set, hint }: { s: Step; set: (c: Partial<Step>) => void; hint: string }) {
  const { accounts } = useAccounts(true)
  const [more, setMore] = useState((s.variations ?? []).join('\n'))
  const to = s.to ? [s.to].flat() : []
  const text = (label: string) => (
    <>
      <Area label={label} rows={s.type === 'post' ? 4 : 2} value={s.text ?? ''} onInput={(text) => set({ text })} help={`You can use ${hint}.`} />
      {s.variations !== undefined ? <Area label="Other ways to say it" rows={3} value={more} onInput={(v) => { setMore(v); set({ variations: v.split('\n').map((x) => x.trim()).filter(Boolean) }) }} help="One per line. Vocero takes turns, so it does not repeat itself." /> : <div><button type="button" class="link" onClick={() => set({ variations: [] })}>Add other ways to say it</button></div>}
    </>
  )
  switch (s.type) {
    case 'reply': case 'private_reply': case 'message': case 'comment':
      return text('Text')
    case 'tag': case 'untag':
      return <Input label="Tag" value={s.tag ?? ''} onInput={(tag) => set({ tag })} />
    case 'wait':
      return <Input label="How long" value={s.for ?? ''} onInput={(v) => set({ for: v })} placeholder="10m, 2h or 3d" />
    case 'webhook':
      return <Input label="Address" type="url" value={s.url ?? ''} onInput={(url) => set({ url })} placeholder="https://" help="Vocero sends it a signed POST with what happened." />
    case 'repost': case 'post':
      return (
        <>
          {s.type === 'post' && text('Text of the post')}
          <fieldset><legend>{s.type === 'post' ? 'Where' : 'From'}</legend>
            <div class="accounts">
              {s.type === 'post' && <Check checked={to.includes('all')} onInput={(on) => set({ to: on ? ['all'] : [] })}>Every account</Check>}
              {!to.includes('all') && accounts.map((a) => <Check key={a.id} checked={to.includes(a.id) || to.includes(a.platform)} onInput={(on) => set({ to: on ? [...to, a.id] : to.filter((x) => x !== a.id && x !== a.platform) })}><span class="row"><Mark of={a.platform} />{a.username || a.name}</span></Check>)}
            </div>
          </fieldset>
          {s.type === 'post' && <Pick label="When it goes out" value={s.at ?? 'now'} onInput={(at) => set({ at })} choices={[['now', 'Right away'], ['queue', 'Next free time in the queue'], ['draft', 'Keep it as a draft'], ...(s.at && !['now', 'queue', 'draft'].includes(s.at) ? [[s.at, s.at] as [string, string]] : [])]} />}
          {s.type === 'post' && <Check checked={!!s.review} onInput={(review) => set({ review })}>Ask for approval first</Check>}
        </>
      )
  }
  return null
}

const runNames: Record<string, string> = { waiting: 'Waiting', running: 'Running', done: 'Done', stopped: 'Stopped', failed: 'Failed' }

function Runs({ id }: { id: string }) {
  const res = usePages<Run>(`/v1/automations/${id}/runs?limit=10`)
  if (!res.items.length) return null
  return (
    <section class="stack">
      <h2>Lately</h2>
      {res.items.map((r) => (
        <details key={r.id} style={{ borderTop: '1px solid var(--line)', paddingTop: 9 }}>
          <summary style={{ cursor: 'pointer' }}><span class={r.status === 'failed' ? 'bad' : ''}>{runNames[r.status]}</span> <span class="soft">{when(r.at)}{r.about.name || r.about.username ? `, ${r.about.name || r.about.username}` : ''}{r.about.text ? `: ${r.about.text.slice(0, 80)}` : ''}</span></summary>
          <ul class="stack" style={{ gap: 4, padding: '8px 0 0 16px' }}>
            {r.log?.map((l, i) => <li key={i} class={l.ok ? 'soft' : 'bad'}>{l.did}</li>)}
            {r.nextAt && <li class="soft">Continues {when(r.nextAt, undefined, true)}</li>}
          </ul>
        </details>
      ))}
      {res.more && <div><Btn onClick={res.more}>Show more</Btn></div>}
    </section>
  )
}
