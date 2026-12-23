import { useState } from 'preact/hooks'
import { at, useData } from '../api'
import { dayName, firstDay, time, when } from '../format'
import { can, useMe, useProfile } from '../state'
import type { Post, PostList, Queue, Slot } from '../types'
import { act, askFor, Btn, Empty, Icon, Input, Menu, Waiting } from '../ui'
import { setQ } from '../route'

const touched = ['/v1/queues']

/** The weekly times posts take when they are added to the queue. */
export function QueueView() {
  const { id: profile } = useProfile()
  const res = useData<Queue[]>(at('/v1/queues', { profileId: profile }))
  const writer = can(useMe()?.role, 'editor')
  const make = async () => {
    const slots: Slot[] = [1, 2, 3, 4, 5].map((day) => ({ day, time: '09:00' }))
    await act('POST', '/v1/queues', { name: 'Weekdays', slots, ...(profile && { profileId: profile }) }, undefined, ...touched)
  }
  if (!res.data) return <Waiting of={res} />
  if (!res.data.length)
    return (
      <Empty title="Set times once, then just add posts">
        <p class="soft">A queue is a list of weekly times. Each post you or an agent adds takes the next free one.</p>
        {writer && <Btn main onClick={make}>Create a queue</Btn>}
      </Empty>
    )
  return (
    <div class="scroll page" style={{ gap: 36 }}>
      {res.data.map((q) => <One key={q.id} q={q} writer={writer} many={res.data!.length > 1} />)}
      {writer && <div><Btn icon="plus" onClick={make}>Another queue</Btn></div>}
    </div>
  )
}

function One({ q, writer, many }: { q: Queue; writer: boolean; many: boolean }) {
  const { data: next } = useData<string[]>(`/v1/queues/${q.id}/slots?count=8`)
  const { data: posts } = useData<PostList>(at('/v1/posts', { status: 'scheduled', profileId: q.profileId, limit: 100 }))
  const waiting = (posts?.data ?? []).filter((p: Post) => p.queueId === q.id)
  const save = (slots: Slot[]) => act('PATCH', `/v1/queues/${q.id}`, { slots }, undefined, ...touched)
  const days = Array.from({ length: 7 }, (_, i) => (i + firstDay) % 7)
  return (
    <section class="stack" style={{ gap: 14 }}>
      <div class="row">
        <h2 class="grow">{q.name}</h2>
        {writer && (
          <Menu label={`Actions for ${q.name}`} actions={[
            { label: 'Rename', do: async () => {
              const name = await askFor({ title: 'Rename the queue', yes: 'Save', field: { label: 'Name', value: q.name, required: true } })
              if (name) await act('PATCH', `/v1/queues/${q.id}`, { name }, undefined, ...touched)
            } },
            { label: 'Delete', icon: 'bin', danger: true, do: async () => {
              if ((await askFor({ title: `Delete ${q.name}?`, body: 'Posts that already have a time keep it.', yes: 'Delete', danger: true })) !== null) await act('DELETE', `/v1/queues/${q.id}`, undefined, 'Deleted', ...touched)
            } },
          ]} />
        )}
      </div>
      <div class="week-times">
        {days.map((d) => (
          <Day key={d} day={d} slots={q.slots.filter((s) => s.day === d)} writer={writer}
            add={(t) => save([...q.slots, { day: d, time: t }])} remove={(t) => save(q.slots.filter((s) => s.day !== d || s.time !== t))} />
        ))}
      </div>
      <p class="soft">
        {waiting.length ? `${waiting.length} waiting in ${many ? 'this' : 'the'} queue. ` : ''}
        {next?.length ? <>Next free: {next.slice(0, 3).map((s, i) => <span key={s}>{i > 0 && ', '}<button type="button" class="link" onClick={() => setQ({ write: 'new', at: s })}>{when(s, q.timezone)}</button></span>)}. </> : 'No free times. '}
        Times are in {q.timezone.replace(/_/g, ' ')}.
      </p>
    </section>
  )
}

function Day({ day, slots, writer, add, remove }: { day: number; slots: Slot[]; writer: boolean; add: (t: string) => Promise<unknown>; remove: (t: string) => void }) {
  const [adding, setAdding] = useState(false)
  const [t, setT] = useState('17:00')
  const sorted = [...slots].sort((a, b) => a.time.localeCompare(b.time))
  return (
    <div>
      <div class="row" style={{ minHeight: 28 }}><span class="strong grow">{dayName(day)}</span>{writer && !adding && <Btn plain icon="plus" label={`Add a time on ${dayName(day)}`} onClick={() => setAdding(true)} />}</div>
      {sorted.map((s) => (
        <div key={s.time} class="at">
          {time(`2027-01-03T${s.time}:00Z`, 'UTC')}
          {writer && <button type="button" class="btn plain square" style={{ height: 24, width: 24 }} aria-label={`Remove ${s.time} on ${dayName(day)}`} onClick={() => remove(s.time)}><Icon name="close" size={11} /></button>}
        </div>
      ))}
      {adding && (
        <form class="stack" style={{ gap: 6 }} onSubmit={async (e) => { e.preventDefault(); await add(t); setAdding(false) }}>
          <Input label={<span class="hush">Time</span>} type="time" value={t} onInput={setT} required autoFocus />
          <div class="row"><Btn type="submit">Add</Btn><Btn plain icon="close" label="Cancel" onClick={() => setAdding(false)} /></div>
        </form>
      )}
    </div>
  )
}
