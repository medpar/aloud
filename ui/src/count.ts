/* How each network counts characters. The server has the last word; this is
   only so the number moves while you type. See internal/social/text.go. */
const links = /https?:\/\/[^\s<>"']+/g
const cells = new Intl.Segmenter()

export function count(s: string, unit: string) {
  let n = 0
  switch (unit) {
    case 'runes':
      return [...s].length
    case 'graphemes':
      return [...cells.segment(s)].length
    case 'mastodon':
      s = s.replace(links, () => ((n += 23), ''))
      return n + [...s.replace(/(@[\w.-]+)@[\w.-]+\.\w+/g, '$1')].length
    case 'x':
      s = s.replace(links, () => ((n += 23), ''))
      for (const { segment } of cells.segment(s)) {
        if (/\p{Extended_Pictographic}|\p{Regional_Indicator}|\u20e3/u.test(segment) && !/^[\d#*©®™]$/u.test(segment)) {
          n += 2
          continue
        }
        for (const c of segment) {
          const p = c.codePointAt(0)!
          n += p <= 0x10ff || (p >= 0x2000 && p <= 0x200d) || (p >= 0x2010 && p <= 0x201f) || (p >= 0x2032 && p <= 0x2037) ? 1 : 2
        }
      }
      return n
    default:
      return s.length
  }
}
