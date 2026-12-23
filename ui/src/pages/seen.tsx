import { list, time } from '../format'
import type { Account, Media } from '../types'
import { Face, networkNames } from '../ui'

/* Where each network folds long text behind a "more" link. */
const folds: Record<string, number> = { instagram: 125, facebook: 480, linkedin: 210, threads: 500, x: 280, tiktok: 100, youtube: 150, pinterest: 100 }

/** A post roughly as people will meet it: who, words, pictures. */
export function Seen({ platform, account, text, media, thread, title, link }: { platform: string; account?: Pick<Account, 'username' | 'name' | 'avatar'>; text: string; media: Media[]; thread?: string[]; title?: string; link?: boolean }) {
  const fold = folds[platform] ?? Infinity
  const first = media.length && ['instagram', 'tiktok', 'youtube', 'pinterest'].includes(platform)
  const words = !!text && (
    <div class="says">
      {title && <div class="strong">{title}</div>}
      {text.slice(0, fold)}
      {text.length > fold && <span class="fold" title="People press more to read this">{text.slice(fold)}</span>}
    </div>
  )
  const shots = !!media.length && (
    <div class="shots">
      {media.slice(0, 4).map((m) => (m.kind === 'document' ? <span key={m.id} class="thumb file">{m.name || 'PDF'}</span> : m.kind === 'video' && m.url ? <video key={m.id} src={m.url} controls preload="metadata" /> : <img key={m.id} src={link && m.url ? m.url : `/v1/media/${m.id}/thumb`} alt={m.alt ?? ''} />))}
    </div>
  )
  const name = account?.name || account?.username || 'You'
  return (
    <div class="stack" style={{ gap: 8 }}>
      <article class="seen" aria-label={`Preview on ${networkNames[platform]}`}>
        <div class="who"><Face src={account?.avatar} name={name} size={34} /><div class="cut"><div class="strong cut">{name}</div><div class="soft small cut">{account?.username} {time(Date.now())}</div></div></div>
        {first ? <div style={{ paddingTop: 12 }}>{shots}{words}</div> : <>{words}{shots}</>}
      </article>
      {thread?.filter(Boolean).map((t, i) => <article key={i} class="seen"><div class="says">{t}</div></article>)}
      {text.length > fold && <p class="soft small">{networkNames[platform]} hides the grey part until people press more.</p>}
      {media.length > 4 && <p class="soft small">And {list([`${media.length - 4} more files`])}.</p>}
    </div>
  )
}
