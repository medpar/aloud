import type { ComponentChildren, RefObject } from 'preact'
import { createPortal } from 'preact/compat'
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'preact/hooks'
import { api, problem, refresh } from './api'
import { marks } from './marks'

/* ---------- marks and icons ---------- */

const Grille = () => (
  <svg viewBox="0 0 24 24" aria-hidden="true" fill="currentColor">
    {[3, 12, 21].map((y) => <g key={y}><circle cx={2.6} cy={y} r={1.3} /><circle cx={10} cy={y} r={2.2} /><circle cx={20} cy={y} r={3.2} fill={y === 12 ? 'var(--mark)' : undefined} /></g>)}
  </svg>
)

export const Wordmark = ({ href }: { href?: string }) =>
  href ? <a class="wordmark" href={href} aria-label="Vocero, go to posts"><Grille />Vocero</a> : <span class="wordmark"><Grille />Vocero</span>

export const networkNames: Record<string, string> = {
  x: 'X', instagram: 'Instagram', facebook: 'Facebook', threads: 'Threads', linkedin: 'LinkedIn', tiktok: 'TikTok', youtube: 'YouTube', pinterest: 'Pinterest',
  bluesky: 'Bluesky', mastodon: 'Mastodon', googlebusiness: 'Google Business', telegram: 'Telegram', discord: 'Discord', slack: 'Slack',
}

/** A network's logo. With `quiet` the name stands next to it already. */
export const Mark = ({ of, size = 16, bad, quiet }: { of: string; size?: number; bad?: boolean; quiet?: boolean }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" role={quiet ? undefined : 'img'} aria-hidden={quiet} aria-label={quiet ? undefined : networkNames[of] ?? of} class={bad ? 'bad' : undefined}>
    {!quiet && <title>{(networkNames[of] ?? of) + (bad ? ', failed' : '')}</title>}
    <path fill="currentColor" d={marks[of] ?? 'M4 4h16v16H4z'} />
  </svg>
)

const icons = {
  plus: 'M8 2.5v11M2.5 8h11',
  close: 'M3.5 3.5l9 9M12.5 3.5l-9 9',
  left: 'M10 3L5 8l5 5',
  right: 'M6 3l5 5-5 5',
  more: 'M3 8h.01M8 8h.01M13 8h.01',
  alert: 'M8 4.5v4.2M8 11.5h.01M8 1.5a6.5 6.5 0 100 13 6.5 6.5 0 000-13z',
  check: 'M3 8.5l3.2 3.2L13 4.8',
  copy: 'M5.5 5.5v-3h8v8h-3M2.5 5.5h8v8h-8z',
  image: 'M2 3h12v10H2zM2 11l3.5-3.5 3 3L11 8l3 3M6 6h.01',
  up: 'M8 13V3M3.5 7.5L8 3l4.5 4.5',
  down: 'M8 3v10M3.5 8.5L8 13l4.5-4.5',
  out: 'M9.5 2.5h4v4M13.5 2.5L7.5 8.5M11.5 9.5v4h-9v-9h4',
  heart: 'M8 13.5S2 10 2 6.2A3.1 3.1 0 018 4.8a3.1 3.1 0 016 1.4C14 10 8 13.5 8 13.5z',
  bin: 'M2.5 4h11M6 4V2.5h4V4M4 4l.7 9.5h6.6L12 4',
}
export type IconName = keyof typeof icons
export const Icon = ({ name, size = 16 }: { name: IconName; size?: number }) => (
  <svg width={size} height={size} viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width={name === 'more' ? 2.2 : 1.5} stroke-linecap="square" aria-hidden="true">
    <path d={icons[name]} />
  </svg>
)

/* ---------- controls ---------- */

interface BtnProps {
  children?: ComponentChildren
  main?: boolean
  plain?: boolean
  danger?: boolean
  icon?: IconName
  /** Name for people who cannot see the icon, for buttons without text. */
  label?: string
  onClick?: (e: MouseEvent) => unknown
  disabled?: boolean
  type?: 'button' | 'submit'
  class?: string
  title?: string
}

/** A button that waits for its own work: it cannot be pressed twice. */
export function Btn({ children, main, plain, danger, icon, label, onClick, disabled, type = 'button', class: extra, title }: BtnProps) {
  const [busy, setBusy] = useState(false)
  const live = useRef(true)
  useEffect(() => () => void (live.current = false), [])
  const cls = ['btn', main && 'main-action', plain && 'plain', danger && 'danger', !children && 'square', extra].filter(Boolean).join(' ')
  return (
    <button type={type} class={cls} disabled={disabled || busy} aria-label={label} title={title ?? label}
      onClick={(e) => {
        const r = onClick?.(e as unknown as MouseEvent)
        if (r instanceof Promise) {
          setBusy(true)
          void r.finally(() => live.current && setBusy(false))
        }
      }}>
      {icon && <Icon name={icon} />}
      {children}
    </button>
  )
}

export function Field({ label, help, error, children, aside }: { label: ComponentChildren; help?: ComponentChildren; error?: string; aside?: ComponentChildren; children: (id: string, says: string) => ComponentChildren }) {
  const id = useId()
  return (
    <div class="field">
      <label for={id}>{label}{aside && <span class="soft small" style={{ fontWeight: 400 }}>{aside}</span>}</label>
      {children(id, id + 'h')}
      {(error || help) && <div id={id + 'h'} class={error ? 'problem' : 'help'}>{error || help}</div>}
    </div>
  )
}

type Common = { label: ComponentChildren; help?: ComponentChildren; error?: string; aside?: ComponentChildren; value: string; onInput: (v: string) => void; required?: boolean; placeholder?: string; autoFocus?: boolean }
export function Input({ label, help, error, aside, value, onInput, type = 'text', ...rest }: Common & { type?: string; autocomplete?: string; min?: string; max?: string; step?: string; list?: string; name?: string; maxLength?: number }) {
  return (
    <Field label={label} help={help} error={error} aside={aside}>
      {(id, says) => <input {...rest} id={id} class="input" type={type as "text"} value={value} aria-invalid={!!error} aria-describedby={help || error ? says : undefined} onInput={(e) => onInput(e.currentTarget.value)} />}
    </Field>
  )
}
export function Area({ label, help, error, aside, value, onInput, rows = 3, ...rest }: Common & { rows?: number }) {
  return (
    <Field label={label} help={help} error={error} aside={aside}>
      {(id, says) => <textarea {...rest} id={id} class="input" rows={rows} value={value} aria-invalid={!!error} aria-describedby={help || error ? says : undefined} onInput={(e) => onInput(e.currentTarget.value)} />}
    </Field>
  )
}
export type Choice = [value: string, label: string]
export function Pick({ label, help, error, value, onInput, choices }: { label: ComponentChildren; help?: ComponentChildren; error?: string; value: string; onInput: (v: string) => void; choices: Choice[] }) {
  return (
    <Field label={label} help={help} error={error}>
      {(id, says) => (
        <select id={id} class="pick" value={value} aria-describedby={help || error ? says : undefined} onChange={(e) => onInput(e.currentTarget.value)}>
          {choices.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
        </select>
      )}
    </Field>
  )
}
/** A filter: the first choice means no filter. */
export const Filter = ({ label, value, onInput, choices }: { label: string; value?: string; onInput: (v: string) => void; choices: Choice[] }) => (
  <select class="pick auto" aria-label={label} value={value ?? ''} onChange={(e) => onInput(e.currentTarget.value)}>
    {choices.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
  </select>
)
export const Check = ({ checked, onInput, children, help, disabled, part }: { checked: boolean; onInput: (on: boolean) => void; children?: ComponentChildren; help?: ComponentChildren; disabled?: boolean; part?: boolean }) => (
  <label class="check">
    <input type="checkbox" checked={checked} disabled={disabled} ref={(el) => { if (el) el.indeterminate = !!part && !checked }} onChange={(e) => onInput(e.currentTarget.checked)} />
    <span class="grow">{children}{help && <span class="help">{help}</span>}</span>
  </label>
)
export const Switch = ({ on, onInput, label }: { on: boolean; onInput: (on: boolean) => void; label: string }) => (
  <input type="checkbox" role="switch" class="switch" checked={on} aria-label={label} onClick={(e) => e.stopPropagation()} onChange={(e) => onInput(e.currentTarget.checked)} />
)
export const Seg = ({ value, onInput, choices, label }: { value: string; onInput: (v: string) => void; choices: Choice[]; label: string }) => (
  <div class="seg" role="group" aria-label={label}>
    {choices.map(([v, l]) => <button key={v} type="button" aria-pressed={v === value} onClick={() => onInput(v)}>{l}</button>)}
  </div>
)

/** Searches when the person stops typing. */
export function Search({ value, onInput, label }: { value: string; onInput: (v: string) => void; label: string }) {
  const [text, setText] = useState(value)
  const sent = useRef(value)
  useEffect(() => {
    if (value !== sent.current) setText((sent.current = value))
  }, [value])
  useEffect(() => {
    if (text === sent.current) return
    const t = setTimeout(() => onInput((sent.current = text)), 250)
    return () => clearTimeout(t)
  }, [text])
  return <input class="input search" type="search" data-search placeholder={label} aria-label={label} value={text} onInput={(e) => setText(e.currentTarget.value)} />
}

/* ---------- people and pictures ---------- */

export const Face = ({ src, name, size }: { src?: string; name: string; size?: number }) => {
  const [broken, setBroken] = useState(false)
  const s = size ? { width: size, height: size } : undefined
  return src && !broken ? <img class="face" src={src} alt="" style={s} loading="lazy" onError={() => setBroken(true)} /> : <span class="face" style={s} aria-hidden="true">{(name.replace(/^@/, '')[0] ?? '?').toUpperCase()}</span>
}

/* ---------- states ---------- */

export const Note = ({ kind, children }: { kind?: 'warn' | 'bad'; children: ComponentChildren }) => (
  <div class={`note ${kind ?? ''}`} role={kind === 'bad' ? 'alert' : undefined}>
    {kind && <Icon name="alert" />}
    <div class="grow">{children}</div>
  </div>
)
export const Empty = ({ title, children }: { title: string; children?: ComponentChildren }) => (
  <div class="empty">
    <h2>{title}</h2>
    {children}
  </div>
)
/** Shows what a request is up to, until it has data. */
export const Waiting = ({ of }: { of: { error?: unknown; loading: boolean } }) => (of.error ? <div class="page"><Note kind="bad">{problem(of.error)}</Note></div> : of.loading ? <p class="loading">Loading</p> : null)

/* ---------- panels, dialogs and menus ---------- */

function useModal(ref: RefObject<HTMLDialogElement | null>, onClose: () => void) {
  useLayoutEffect(() => {
    const d = ref.current!
    if (!d.open) d.showModal()
    if (!d.querySelector('[autofocus]')) d.focus() // not the close button
    return () => d.close()
  }, [])
  return {
    onCancel: (e: Event) => {
      if (e.target !== ref.current) return
      e.preventDefault()
      onClose()
    },
    onMouseDown: (e: MouseEvent) => {
      if (e.target === ref.current) onClose() // the backdrop
    },
  }
}

export function Panel({ title, onClose, children, foot, width, tools }: { title: ComponentChildren; onClose: () => void; children: ComponentChildren; foot?: ComponentChildren; width?: number; tools?: ComponentChildren }) {
  const ref = useRef<HTMLDialogElement>(null)
  const on = useModal(ref, onClose)
  const id = useId()
  return createPortal(
    <dialog ref={ref} class="panel" tabIndex={-1} aria-labelledby={id} style={width ? { '--w': `${width}px` } : undefined} {...on}>
      <header>
        <h2 id={id} class="grow cut">{title}</h2>
        {tools}
        <Btn plain icon="close" label="Close" onClick={onClose} />
      </header>
      {children}
      {foot && <footer>{foot}</footer>}
    </dialog>,
    document.body,
  )
}

export function Box({ title, onClose, children }: { title: string; onClose: () => void; children: ComponentChildren }) {
  const ref = useRef<HTMLDialogElement>(null)
  const on = useModal(ref, onClose)
  const id = useId()
  return createPortal(
    <dialog ref={ref} class="box" tabIndex={-1} aria-labelledby={id} {...on}>
      <h2 id={id} style={{ marginBottom: 10 }}>{title}</h2>
      {children}
    </dialog>,
    document.body,
  )
}

export interface Action {
  label: string
  icon?: IconName
  danger?: boolean
  href?: string
  do?: () => unknown
}
export function Menu({ label, actions, text, icon = 'more' }: { label: string; actions: (Action | null | false | undefined)[]; text?: string; icon?: IconName }) {
  const menu = useRef<HTMLDivElement>(null)
  const id = useId()
  const list = actions.filter(Boolean) as Action[]
  if (!list.length) return null
  const open = (e: MouseEvent) => {
    e.stopPropagation()
    const m = menu.current!
    const r = (e.currentTarget as Element).getBoundingClientRect()
    m.togglePopover()
    if (!m.matches(':popover-open')) return
    const box = m.getBoundingClientRect()
    m.style.left = `${Math.max(8, Math.min(r.right - box.width, innerWidth - box.width - 8))}px`
    m.style.top = `${r.bottom + 4 + box.height > innerHeight ? Math.max(8, r.top - box.height - 4) : r.bottom + 4}px`
    m.querySelector<HTMLElement>('button, a')?.focus()
  }
  const keys = (e: KeyboardEvent) => {
    const step = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0
    if (!step) return
    e.preventDefault()
    const all = [...menu.current!.querySelectorAll<HTMLElement>('button, a')]
    all[(all.indexOf(document.activeElement as HTMLElement) + step + all.length) % all.length]?.focus()
  }
  return (
    <>
      <button type="button" class={`btn ${text ? '' : 'plain square'}`} aria-haspopup="menu" aria-controls={id} aria-label={text ? undefined : label} title={text ? undefined : label} onClick={open as any}>
        {text ?? <Icon name={icon} />}
      </button>
      <div ref={menu} id={id} popover="auto" class="menu" role="menu" onKeyDown={keys as any} onClick={(e) => e.stopPropagation()}>
        {list.map((a) =>
          a.href ? (
            <a key={a.label} role="menuitem" href={a.href} target={a.href.startsWith('http') ? '_blank' : undefined} rel="noreferrer" onClick={() => menu.current!.hidePopover()}>{a.icon && <Icon name={a.icon} />}{a.label}</a>
          ) : (
            <button key={a.label} type="button" role="menuitem" class={a.danger ? 'bad' : ''} onClick={() => { menu.current!.hidePopover(); a.do?.() }}>{a.icon && <Icon name={a.icon} />}{a.label}</button>
          ),
        )}
      </div>
    </>
  )
}

/* ---------- messages and questions ---------- */

interface Toast { id: number; text: string; undo?: () => void; label?: string }
let toasts: Toast[] = []
let drawToasts = () => {}
export function say(text: string, label?: string, undo?: () => void) {
  const t = { id: Date.now() + Math.random(), text, undo, label }
  toasts = [...toasts.slice(-2), t]
  drawToasts()
  setTimeout(() => {
    toasts = toasts.filter((x) => x !== t)
    drawToasts()
  }, undo ? 7000 : 4500)
}

interface Question { title: string; body?: ComponentChildren; yes: string; danger?: boolean; field?: { label: string; value?: string; required?: boolean; long?: boolean }; answer: (v: string | null) => void }
let question: Question | null = null
/** Asks before something that cannot be undone, or for one line of text. Null means no. */
export const askFor = (q: Omit<Question, 'answer'>) => new Promise<string | null>((done) => {
  question = { ...q, answer: (v) => { question = null; drawToasts(); done(v) } }
  drawToasts()
})

function QuestionBox({ q }: { q: Question }) {
  const [text, setText] = useState(q.field?.value ?? '')
  return (
    <Box title={q.title} onClose={() => q.answer(null)}>
      <form onSubmit={(e) => { e.preventDefault(); if (!q.field?.required || text.trim()) q.answer(text) }}>
        {q.body && <p class="soft">{q.body}</p>}
        {q.field && (q.field.long ? <Area label={q.field.label} value={text} onInput={setText} autoFocus /> : <Input label={q.field.label} value={text} onInput={setText} autoFocus />)}
        <div class="row" style={{ justifyContent: 'flex-end' }}>
          <Btn onClick={() => q.answer(null)}>Cancel</Btn>
          <Btn type="submit" main={!q.danger} danger={q.danger}>{q.yes}</Btn>
        </div>
      </form>
    </Box>
  )
}

export function Voice() {
  const [, draw] = useState(0)
  const ref = useRef<HTMLDivElement>(null)
  drawToasts = () => draw((n) => n + 1)
  useEffect(() => {
    // The top layer keeps messages above open panels.
    const el = ref.current!
    if (el.matches(':popover-open')) el.hidePopover()
    if (toasts.length) el.showPopover()
  }, [toasts])
  return (
    <>
      <div ref={ref} class="toasts" popover="manual" role="status" aria-live="polite">
        {toasts.map((t) => (
          <div key={t.id} class="toast">
            <span>{t.text}</span>
            {t.undo && <button type="button" onClick={() => { toasts = toasts.filter((x) => x !== t); drawToasts(); t.undo!() }}>{t.label}</button>}
          </div>
        ))}
      </div>
      {question && <QuestionBox key={question.title} q={question} />}
    </>
  )
}

/** Sends a change, says how it went, and brings the screen up to date. Undefined means it failed. */
export async function act<T>(method: string, path: string, body?: unknown, done?: string, ...touched: string[]): Promise<T | undefined> {
  try {
    const out = await api<T>(method, path, body)
    if (touched.length) refresh(...touched)
    if (done) say(done)
    return out
  } catch (e) {
    say(problem(e))
  }
}

export async function copy(text: string, what = 'Copied') {
  try {
    await navigator.clipboard.writeText(text)
    say(what)
  } catch {
    say('The browser did not allow copying. Select the text instead.')
  }
}

export const Shell = ({ text, wrapped }: { text: string; wrapped?: boolean }) => (
  <div class={`shell ${wrapped ? 'wrapped' : ''}`}>
    <pre tabIndex={0}>{text}</pre>
    <Btn plain icon="copy" label="Copy" onClick={() => copy(text)} />
  </div>
)
