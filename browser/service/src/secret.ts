import type { Locator, Page } from 'patchright-core'

/** Passwords, one-time codes and card details. Nobody reads them back, and Pip never types them. */
export const secretFields = ['input[type=password]', 'input[autocomplete*=password]', 'input[autocomplete=one-time-code]', 'input[autocomplete^=cc-]', 'input[autocomplete*=" cc-"]'].join(',')
export const hidden = '[hidden]'

/** Removes the values of secret fields from a page snapshot, which contains them in plain text. */
export function mask(text: string, values: string[]) {
  const known = new Set(values.map((v) => v.trim()).filter(Boolean))
  if (!known.size) return text
  return text.split('\n').map((line) => {
    for (const value of known)
      for (const shown of [value, JSON.stringify(value)])
        if (line.endsWith(': ' + shown)) return line.slice(0, -shown.length) + hidden
    return line
  }).join('\n')
}
export async function secretValues(page: Page) {
  const found = await Promise.all(page.frames().map((frame) =>
    frame.locator(secretFields).evaluateAll((all) => all.map((e) => (e as HTMLInputElement).value)).catch(() => null)))
  // An unreadable frame could hold a secret, so the caller must not show the page.
  return found.some((v) => !v) ? undefined : found.flat().filter((v): v is string => !!v)
}
export const isSecret = (field: Locator) => field.evaluate((e, selector) => e.matches(selector), secretFields)
