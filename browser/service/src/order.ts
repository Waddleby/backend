const dialogs = ['dialog', 'alertdialog'], menus = ['banner', 'navigation', 'contentinfo']
// A menu can also hold one of these: a message, or the content itself.
const more = ['dialog', 'alertdialog', 'alert', 'status', 'paragraph', 'main']

/**
 * Puts open dialogs first and the menus around a page last, so that the first
 * part of the text is what the page is about. The page's own structure decides,
 * not its words, and nothing is left out.
 */
export function contentFirst(text: string) {
  // Every other job waits for this.
  if (text.length > 1_000_000) return text
  const lines = text.split('\n'), depth = lines.map((l) => l.length - l.trimStart().length), role = lines.map((l) => /^\s*- '?([a-z]+)/.exec(l)?.[1] ?? '')
  const title = lines.map((l, i) => role[i] === 'heading' && l.includes('[level=1]')), main = role.indexOf('main'), first: string[] = [], kept: string[] = [], last: string[] = []
  /** The line after the last one that belongs to the element in line `i`. */
  const end = (i: number) => {
    let n = i + 1
    while (n < lines.length && depth[n]! > depth[i]!) n++
    return n
  }
  // What the page itself calls its content keeps its own menus.
  let content = 0
  for (let i = 0; i < lines.length;) {
    const is = role[i]!
    if (is === 'main') content = Math.max(content, end(i))
    const menu = i >= content && (menus.includes(is) || is === 'complementary' && i < main)
    if (menu || is === 'iframe' || dialogs.includes(is)) {
      const next = end(i)
      let stays = false
      // The title of the page and the button of a form stay as well.
      if (menu) for (let n = i; n < next && !stays; n++) stays = title[n]! || more.includes(role[n]!) || is === 'contentinfo' && role[n] === 'button'
      if (!stays) {
        const to = menu ? last : is === 'iframe' ? kept : first
        for (let n = i; n < next; n++) to.push(to === kept ? lines[n]! : lines[n]!.slice(depth[i]))
        i = next
        continue
      }
    }
    kept.push(lines[i]!)
    i++
  }
  return [...first, ...kept, ...last].join('\n')
}
