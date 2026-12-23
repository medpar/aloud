const region = navigator.language
const twelve = new Intl.DateTimeFormat(region, { hour: 'numeric' }).resolvedOptions().hour12
const lang = twelve ? 'en-US' : 'en-GB'

/** First day of the week where this person lives. 0 is Sunday. */
export const firstDay: number = (() => {
  const l = new Intl.Locale(region) as Intl.Locale & { getWeekInfo?: () => { firstDay: number }; weekInfo?: { firstDay: number } }
  return (l.getWeekInfo?.().firstDay ?? l.weekInfo?.firstDay ?? 1) % 7
})()

const kept = new Map<string, Intl.DateTimeFormat>()
function f(tz: string | undefined, o: Intl.DateTimeFormatOptions, l = lang) {
  const k = `${tz}|${l}|${JSON.stringify(o)}`
  let x = kept.get(k)
  if (!x) kept.set(k, (x = new Intl.DateTimeFormat(l, { ...o, timeZone: tz })))
  return x
}
type When = string | number | Date
const d = (w: When) => (w instanceof Date ? w : new Date(w))

export const time = (w: When, tz?: string) => f(tz, { hour: twelve ? 'numeric' : '2-digit', minute: '2-digit' }).format(d(w))
/** 2027-01-15, in the given timezone. */
export const dayKey = (w: When, tz?: string) => f(tz, { year: 'numeric', month: '2-digit', day: '2-digit' }, 'en-CA').format(d(w))
/** 2027-01-15T09:00, in the given timezone: what a date field takes. */
export const local = (w: When, tz?: string) => `${dayKey(w, tz)}T${f(tz, { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }, 'en-GB').format(d(w))}`

/* Days are handled as text such as 2027-01-15, at noon UTC, so no clock
   change can move them. */
const noon = (key: string) => new Date(key + 'T12:00:00Z')
export const addDays = (key: string, n: number) => {
  const x = noon(key)
  x.setUTCDate(x.getUTCDate() + n)
  return x.toISOString().slice(0, 10)
}
export const weekday = (key: string) => noon(key).getUTCDay()
export const weekStart = (key: string) => addDays(key, -((weekday(key) - firstDay + 7) % 7))
export const day = (key: string, o: Intl.DateTimeFormatOptions = { weekday: 'short', day: 'numeric', month: 'short' }) => f('UTC', o).format(noon(key))
export const dayNames = (style: 'short' | 'long' = 'short') => Array.from({ length: 7 }, (_, i) => day(addDays('2027-01-03', (i + firstDay) % 7), { weekday: style }))
export const dayName = (n: number, style: 'short' | 'long' = 'long') => day(addDays('2027-01-03', n), { weekday: style })

/** Today 17:30, Tomorrow 09:00, Thu 24 Dec 09:00. */
/** Today 09:00, Tomorrow 17:30, Fri 2 Oct 11:00. With `mid` it stands inside a sentence. */
export function when(w: When, tz?: string, mid?: boolean) {
  const key = dayKey(w, tz)
  const today = dayKey(Date.now(), tz)
  const name = key === today ? 'Today' : key === addDays(today, 1) ? 'Tomorrow' : key === addDays(today, -1) ? 'Yesterday' : day(key, { weekday: 'short', day: 'numeric', month: 'short', ...(key.slice(0, 4) !== today.slice(0, 4) && { year: 'numeric', weekday: undefined }) })
  return `${mid && /^(T|Y)[a-z]+(ay|ow)$/.test(name) ? name.toLowerCase() : name} ${time(w, tz)}`
}

/** 5 min, 3 h, 2 d: how long ago, for dense lists. */
export function ago(w: When) {
  const s = Math.max(0, (Date.now() - d(w).getTime()) / 1000)
  if (s < 60) return 'now'
  if (s < 3600) return `${Math.floor(s / 60)} min`
  if (s < 86400) return `${Math.floor(s / 3600)} h`
  if (s < 86400 * 7) return `${Math.floor(s / 86400)} d`
  return day(dayKey(w), { day: 'numeric', month: 'short' })
}

const short = new Intl.NumberFormat(lang, { notation: 'compact', maximumFractionDigits: 1 })
const full = new Intl.NumberFormat(lang)
export const num = (n: number) => full.format(n)
export const big = (n: number) => (Math.abs(n) < 10000 ? full.format(n) : short.format(n))
export const percent = (n: number) => new Intl.NumberFormat(lang, { style: 'percent', maximumFractionDigits: 1 }).format(n)
export const money = (n: number) => `$${n.toFixed(n < 1 && Math.round(n * 1000) % 10 ? 3 : 2)}`
export const bytes = (n: number) => (n < 1e6 ? `${Math.round(n / 1e3)} KB` : `${(n / 1e6).toFixed(n < 1e7 ? 1 : 0)} MB`)
export const many = (n: number, one: string, more = one + 's') => `${num(n)} ${n === 1 ? one : more}`
export const list = (items: string[]) => new Intl.ListFormat('en', { style: 'long', type: 'conjunction' }).format(items)
export const zones = () => Intl.supportedValuesOf('timeZone')
export const myZone = Intl.DateTimeFormat().resolvedOptions().timeZone
