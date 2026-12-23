import { useState } from 'preact/hooks'
import { api, at, problem, refresh, useData } from '../api'
import { ago, big, many, money, when } from '../format'
import { setQ } from '../route'
import { can, useAccounts, useMe, usePlatforms, useProfile } from '../state'
import type { Link, Media, Note as Words, Post, Target } from '../types'
import { act, askFor, Btn, Mark, Menu, networkNames, Note, Panel, say, Waiting } from '../ui'
import { statusName, statusTone, Thumb } from './posts'

const touched = ['/v1/posts', '/v1/overview', '/v1/queues']
const metrics: [string, string][] = [['views', 'views'], ['impressions', 'impressions'], ['reach', 'reached'], ['likes', 'likes'], ['comments', 'comments'], ['shares', 'shares'], ['saves', 'saves'], ['clicks', 'clicks']]

export function PostPanel({ id }: { id: string }) {
  const res = useData<Post>(`/v1/posts/${id}`)
  const p = res.data
  const { zone } = useProfile()
  const me = useMe()
  const platforms = usePlatforms()
  const close = () => setQ({ post: undefined })
  if (!p) return <Panel title="Post" onClose={close}><Waiting of={res} /></Panel>

  const writer = can(me?.role, 'editor')
  const path = `/v1/posts/${p.id}`
  const editable = ['draft', 'review', 'scheduled', 'failed'].includes(p.status)
  const live = p.targets.filter((t) => t.status === 'published')
  const failed = p.targets.filter((t) => t.status === 'failed')
  const has = (feature: string) => live.some((t) => platforms.get(t.platform)?.features.includes(feature))
  const remove = async () => {
    if ((await askFor({ title: 'Delete this post?', body: live.length ? 'It leaves Vocero but stays on the networks. To take it down there, use Remove from networks.' : 'It will not go out.', yes: 'Delete', danger: true })) === null) return
    if (await act('DELETE', path, undefined, 'Post deleted', ...touched)) close()
  }
  const takeDown = async () => {
    if ((await askFor({ title: 'Remove it from the networks?', body: `It disappears from ${many(live.length, 'account')} where that is possible. This cannot be undone.`, yes: 'Remove', danger: true })) === null) return
    await act('POST', path + '/unpublish', {}, 'Removed', ...touched)
  }
  const edit = async () => {
    const text = await askFor({ title: 'Edit the published text', body: 'It changes on the networks that allow it.', yes: 'Save changes', field: { label: 'Text', value: p.text, required: true, long: true } })
    if (text !== null) await act('POST', path + '/edit', { text }, 'Changed', ...touched)
  }
  const duplicate = async () => {
    const copy = await act<Post>('POST', path + '/duplicate', {}, undefined, ...touched)
    if (copy) setQ({ post: undefined, write: copy.id })
  }
  const share = async () => {
    const link = await act<Link>('POST', path + '/share', { canApprove: p.status === 'review' })
    if (!link) return
    try {
      await navigator.clipboard.writeText(link.url)
      say(p.status === 'review' ? 'Link copied. Whoever opens it can approve the post.' : 'Link copied. It works for 14 days.')
    } catch {
      await askFor({ title: 'Share this link', yes: 'Done', field: { label: 'Link', value: link.url } })
    }
  }
  const decide = async (approve: boolean) => {
    let note: string | null = ''
    if (!approve) note = await askFor({ title: 'What should change?', body: `${p.author} will see this next to the post.`, yes: 'Send back', field: { label: 'Note', required: true, long: true } })
    if (note !== null) await act('POST', path + '/review', { approve, note, seen: p.updatedAt }, approve ? 'Approved' : 'Sent back', ...touched)
  }

  return (
    <Panel title={<span class={statusTone[p.status]}>{statusName[p.status]}</span>} onClose={close}
      tools={writer && <Menu label="More actions" actions={[
        { label: 'Duplicate', icon: 'copy', do: duplicate },
        { label: 'Copy a link to share', icon: 'out', do: share },
        has('edit') && { label: 'Edit published text', do: edit },
        has('delete') && { label: 'Remove from networks', do: takeDown, danger: true },
        { label: 'Delete', icon: 'bin', do: remove, danger: true },
      ]} />}
      foot={writer && (editable || failed.length > 0) && (
        <>
          {p.status === 'review' && <><Btn main onClick={() => decide(true)}>Approve</Btn><Btn onClick={() => decide(false)}>Ask for changes</Btn></>}
          {editable && <Btn main={p.status === 'draft' || p.status === 'scheduled'} onClick={() => setQ({ post: undefined, write: p.id })}>Edit</Btn>}
          {failed.length > 0 && <Btn main onClick={() => act('POST', path + '/retry', {}, 'Trying again', ...touched)}>Try again</Btn>}
          {['draft', 'scheduled'].includes(p.status) && <Btn onClick={() => act('PATCH', path, { at: 'now' }, 'Going out now', ...touched)}>Publish now</Btn>}
        </>
      )}>
      <div class="inside">
        <section class="stack">
          <p class="soft">
            {p.at ? when(p.at, zone) : 'No date'}, by {p.author}
            {p.repeat && `. Repeats every ${p.repeat.unit}${p.repeat.count ? `, ${p.repeat.count - (p.repeat.done ?? 0)} to go` : ''}`}
            {!!p.estimatedCost && `. Costs ${money(p.estimatedCost)}`}
          </p>
          {p.review?.status === 'changes' && <Note kind="warn"><b>{p.review.by} asked for changes.</b> {p.review.note}</Note>}
          {p.text ? <p style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere', fontSize: 15, lineHeight: 1.5 }}>{p.text}</p> : <p class="soft">No text</p>}
          {!!p.media?.length && <Pictures media={p.media} />}
          {!!p.thread?.length && (
            <ol class="stack">
              {p.thread.map((t, i) => <li key={i} style={{ whiteSpace: 'pre-wrap', borderTop: '1px solid var(--line)', paddingTop: 12 }}>{typeof t === 'string' ? t : t.text}</li>)}
            </ol>
          )}
          {p.firstComment && <p><span class="soft">First comment: </span>{p.firstComment}</p>}
          {!!p.tags?.length && <p class="soft small">Tagged {p.tags.join(', ')}</p>}
        </section>
        <Targets p={p} writer={writer} />
        <Notes id={p.id} writer={writer} />
      </div>
    </Panel>
  )
}

const Pictures = ({ media }: { media: Media[] }) => (
  <div class="row wrap">
    {media.map((m) => m.purged || !m.url ? <span key={m.id} class="thumb file" style={{ width: 120, height: 120 }} title="The file was cleaned up after publishing.">Cleaned up</span> : (
      <a key={m.id} href={m.url} target="_blank" rel="noreferrer" title={m.alt || m.name}><Thumb id={m.id} kind={m.kind} size={media.length > 1 ? 120 : 220} /></a>
    ))}
  </div>
)

const targetName: Record<string, string> = { held: 'On hold', pending: 'Scheduled', publishing: 'Going out', published: 'Published', failed: 'Failed', removed: 'Removed' }

function Targets({ p, writer }: { p: Post; writer: boolean }) {
  const { byId } = useAccounts(true)
  if (!p.targets.length) return <Note>Not going anywhere yet. Edit it to choose accounts.</Note>
  return (
    <section>
      {p.targets.map((t) => (
        <div key={t.id} style={{ borderTop: '1px solid var(--line)', padding: '11px 0' }}>
          <div class="row">
            <Mark of={t.platform} />
            <span class="cut">{t.username}</span>
            {t.url ? <a class="end" href={t.url} target="_blank" rel="noreferrer">Open on {networkNames[t.platform]}</a> : <span class={`end ${t.status === 'failed' ? 'bad' : 'soft'}`}>{t.retryAt ? `Trying again ${when(t.retryAt, undefined, true)}` : targetName[t.status]}</span>}
          </div>
          <Result t={t} p={p} writer={writer} reconnect={byId.get(t.accountId)?.status === 'reconnect'} />
        </div>
      ))}
    </section>
  )
}

function Result({ t, p, writer, reconnect }: { t: Target; p: Post; writer: boolean; reconnect: boolean }) {
  const shown = metrics.filter(([k]) => t.stats?.[k] !== undefined)
  const live = async () => {
    const url = await askFor({ title: `Is it live on ${networkNames[t.platform]}?`, body: 'Vocero lost the answer while publishing. If you can see the post there, mark it as published so it is not sent twice.', yes: 'It is live', field: { label: 'Link to the post (optional)' } })
    if (url !== null) await act('POST', `/v1/posts/${p.id}/confirm`, { accountId: t.accountId, ...(url && { url }) }, 'Marked as published', ...touched)
  }
  return (
    <div style={{ paddingLeft: 24 }}>
      {t.custom?.text !== undefined && <p style={{ whiteSpace: 'pre-wrap', marginTop: 4 }}>{t.custom.text}</p>}
      {t.error && (
        <p style={{ marginTop: 4 }}>
          <span class="bad">{t.error.message}</span> {t.error.fix}{' '}
          {writer && reconnect && <a href={at('/accounts', { again: t.accountId })}>Reconnect it</a>}
          {writer && t.error.kind === 'uncertain' && t.status === 'failed' && <button type="button" class="link" onClick={live}>I can see it there</button>}
        </p>
      )}
      {t.warnings?.map((w) => <p key={w} class="soft">{w}</p>)}
      {(shown.length > 0 || !!t.cost) && (
        <p class="soft small row wrap" style={{ gap: '2px 14px', marginTop: 4 }}>
          {shown.map(([k, label]) => <span key={k}><span style={{ color: 'var(--ink)' }}>{big(t.stats![k])}</span> {label}</span>)}
          {!!t.cost && <span>{money(t.cost)} spent</span>}
        </p>
      )}
    </div>
  )
}

export function Notes({ id, writer }: { id: string; writer: boolean }) {
  const { data } = useData<Words[]>(`/v1/posts/${id}/notes`)
  const [text, setText] = useState('')
  const add = async () => {
    try {
      await api('POST', `/v1/posts/${id}/notes`, { text })
      setText('')
      refresh(`/v1/posts/${id}/notes`)
    } catch (e) {
      say(problem(e))
    }
  }
  if (!writer && !data?.length) return null
  return (
    <section class="stack">
      <h3>Notes for the team</h3>
      {data?.map((n) => <div key={n.id}><span class="strong">{n.author}</span> <span class="soft small">{ago(n.at)}</span><p style={{ whiteSpace: 'pre-wrap' }}>{n.text}</p></div>)}
      {writer && (
        <form class="row" onSubmit={(e) => { e.preventDefault(); if (text.trim()) void add() }}>
          <input class="input" aria-label="Add a note" placeholder="Add a note" value={text} onInput={(e) => setText(e.currentTarget.value)} />
          <Btn type="submit" disabled={!text.trim()}>Add</Btn>
        </form>
      )}
    </section>
  )
}
