import { useState } from 'preact/hooks'
import { at, problem, usePages } from '../api'
import { bytes, many } from '../format'
import { can, useMe } from '../state'
import type { Link, Media } from '../types'
import { act, askFor, Btn, copy, Empty, Filter, Menu, say, Search, Waiting } from '../ui'
import { chooseFiles, upload } from '../upload'

/** Every file sent to Vocero. With pick it is for choosing some. */
export function Library({ pick }: { pick?: (m: Media[]) => void }) {
  const [kind, setKind] = useState('')
  const [find, setFind] = useState('')
  const [picked, setPicked] = useState<Media[]>([])
  const [busy, setBusy] = useState(0)
  const [over, setOver] = useState(false)
  const res = usePages<Media>(at('/v1/media', { kind, q: find, limit: 60 }))
  const writer = can(useMe()?.role, 'editor')
  const items = res.items.filter((m) => !m.purged)
  const add = async (list: File[]) => {
    setBusy((n) => n + list.length)
    for (const f of list) {
      try {
        await upload(f)
      } catch (e) {
        say(`${f.name}: ${problem(e)}`)
      }
      setBusy((n) => n - 1)
    }
  }
  const ask = async () => {
    const link = await act<Link>('POST', '/v1/upload-links', {})
    if (link) await copy(link.url, 'Upload link copied. Anyone with it can send you files.')
  }
  const press = (m: Media) => {
    if (pick) setPicked(picked.includes(m) ? picked.filter((x) => x !== m) : [...picked, m])
    else open(m.url, '_blank', 'noreferrer')
  }
  return (
    <div class="scroll page" style={{ gap: 16, background: over ? 'var(--wash)' : undefined }} onDragOver={(e) => { if (e.dataTransfer?.types.includes('Files')) { e.preventDefault(); setOver(true) } }} onDragLeave={() => setOver(false)}
      onDrop={(e) => { e.preventDefault(); setOver(false); void add([...e.dataTransfer!.files]) }}>
      <div class="row wrap">
        <Search label="Search files" value={find} onInput={setFind} />
        <Filter label="Kind" value={kind} onInput={setKind} choices={[['', 'All files'], ['image', 'Images'], ['video', 'Videos'], ['document', 'Documents']]} />
        {!!busy && <span class="soft">Uploading {many(busy, 'file')}</span>}
        <span class="end row">
          {writer && !pick && <Btn onClick={ask}>Copy an upload link</Btn>}
          {writer && <Btn onClick={async () => add(await chooseFiles())}>Upload</Btn>}
          {pick && <Btn main disabled={!picked.length} onClick={() => pick(picked)}>{picked.length ? `Add ${many(picked.length, 'file')}` : 'Add'}</Btn>}
        </span>
      </div>
      <Waiting of={res} />
      {!res.loading && !items.length && !res.error && <Empty title={find || kind ? 'Nothing matches' : 'No files yet'}><p class="soft">Drop images and videos here, or let your agents upload them.</p></Empty>}
      <div class="library">
        {items.map((m) => (
          <figure key={m.id}>
            <button type="button" class={`shot ${picked.includes(m) ? 'chosen' : ''}`} aria-pressed={pick ? picked.includes(m) : undefined} aria-label={m.name} onClick={() => press(m)}>
              {m.kind === 'document' ? <span class="thumb file" style={{ width: '100%', height: '100%' }}>PDF</span> : <img src={`/v1/media/${m.id}/thumb`} alt={m.alt ?? ''} loading="lazy" style={{ width: '100%', height: '100%', objectFit: 'cover' }} />}
            </button>
            {!!m.seconds && <span class="length">{Math.floor(m.seconds / 60)}:{String(Math.round(m.seconds % 60)).padStart(2, '0')}</span>}
            <figcaption class="row">
              <span class="grow"><span class="cut" style={{ display: 'block' }} title={m.name}>{m.name}</span><span class="soft">{m.width ? `${m.width} × ${m.height}, ` : ''}{bytes(m.size)}</span></span>
              {!pick && writer && (
                <Menu label={`Actions for ${m.name}`} actions={[
                  m.kind === 'image' && { label: m.alt ? 'Change the description' : 'Describe it', do: async () => {
                    const alt = await askFor({ title: 'Describe this image', body: 'For people who cannot see it. Networks read it aloud.', yes: 'Save', field: { label: 'Description', value: m.alt, long: true } })
                    if (alt !== null) await act('PATCH', `/v1/media/${m.id}`, { alt }, 'Saved', '/v1/media')
                  } },
                  { label: 'Copy id', icon: 'copy', do: () => copy(m.id) },
                  { label: 'Delete', icon: 'bin', danger: true, do: async () => {
                    if ((await askFor({ title: `Delete ${m.name}?`, body: 'Posts that already went out keep it on the networks.', yes: 'Delete', danger: true })) !== null) await act('DELETE', `/v1/media/${m.id}`, undefined, 'Deleted', '/v1/media')
                  } },
                ]} />
              )}
            </figcaption>
          </figure>
        ))}
      </div>
      {res.more && <div><Btn onClick={res.more}>Show more</Btn></div>}
    </div>
  )
}
