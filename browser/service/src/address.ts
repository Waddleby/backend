/** What the owner typed, as an address or a search. Undefined if Chrome must not open it. */
export function address(typed: string, search: string): string | undefined {
  const text = typed.trim()
  if (!text) return
  if (/^[a-z][a-z0-9+.-]*:/i.test(text) && !/^[^/:\s]+:\d+(\/|$)/.test(text)) return page(text)
  const host = text.split(/[/?#]/)[0]!
  if (!/\s/.test(text) && /^[^.\s]+(\.[^.\s]+)+(:\d+)?$/.test(host)) return page('https://' + text)
  return search + encodeURIComponent(text)
}
/** Only web pages. Never a local file, a script or one of Chrome's own pages. */
export function page(link: string): string | undefined {
  try {
    const url = new URL(link)
    return ['http:', 'https:'].includes(url.protocol) && url.hostname && !url.username && !url.password ? url.href : undefined
  } catch {
    return
  }
}
export const site = (link: string) => {
  try {
    return new URL(link).hostname.replace(/^www\./, '')
  } catch {
    return ''
  }
}
