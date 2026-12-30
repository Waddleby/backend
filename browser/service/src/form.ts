import { randomUUID } from 'node:crypto'
import type { Frame, Locator, Page } from 'patchright-core'
import { isField, settings } from './guard.ts'
import { hidden, secretFields } from './secret.ts'

export type FieldKind = 'text' | 'email' | 'tel' | 'number' | 'date' | 'password' | 'code' | 'area' | 'choice' | 'check'
/** One field for the owner. The label comes from the page, and a value never does. */
export interface FormField { id: string; label: string; kind: FieldKind; required: boolean; autocomplete?: string; options?: string[] }
/** What the owner confirms. The service reads all of it from the page, so the agent can't word it. */
export interface Form {
  id: string
  /** The site that gets the details. A form in a frame can belong to another site than the page. */
  site: string
  secure: boolean
  button: string
  signIn: boolean
  fields: FormField[]
  /** What the form already contains. */
  details: { label: string; value: string }[]
  /** Lines of the page with a date, time or price, next to the form. */
  summary: string[]
  /** Nothing on the page is pressed. Confirming opens the address in the details. */
  opens?: boolean
}
interface Seen {
  origin: string; button: string; pressable: boolean; disabled: boolean
  fields: (Omit<FormField, 'id'> & { single?: boolean } | null)[]
  /** All empty fields in the order of the page: the ones the agent named by number, the others by path. */
  order: (number | string)[]
  card: boolean
  details: { label: string; value: string }[]
  lines: string[]
  buttons: string[]
}
/** An address of another site that the owner may allow. It opens apart from everything before. */
export interface Visit { form: Form; to: string; turn: number }
/** `setting` is a switch, a dropdown or a field that saves by itself. No button sends it. */
export interface Prepared { form: Form; submit: Locator; fields: Locator[]; turn: number; before: Seen; stable: string[]; setting: boolean }

// Tokens a client may use for its own autofill. A site can't ask for anything else this way.
const tokens = ['name', 'given-name', 'family-name', 'email', 'tel', 'organization', 'street-address', 'address-line1', 'address-line2', 'postal-code', 'address-level2', 'username', 'bday']

/** Reads the form around a button, together with the fields the agent named. */
async function look(submit: Locator, fields: Locator[], setting: boolean): Promise<Seen> {
  const handles = await Promise.all(fields.map((f) => f.elementHandle({ timeout: 3000 })))
  return submit.evaluate((button, given): Seen => {
    // The types of nested elements are too deep for the compiler.
    const { handles, secrets, tokens, settings } = given as unknown as { handles: Element[]; secrets: string; tokens: string[]; settings: string }
    const clean = (s: string | null | undefined, n: number) => (s ?? '').replace(/[\s\p{Cc}]+/gu, ' ').trim().slice(0, n)
    const label = (e: Element) => {
      const by = e.getAttribute('aria-labelledby')?.split(/\s+/).map((id) => document.getElementById(id)?.textContent).join(' ')
      const own = [...((e as HTMLInputElement).labels ?? [])].map((l) => {
        const copy = l.cloneNode(true) as Element
        copy.querySelectorAll('input,select,textarea,button').forEach((c) => c.remove())
        return copy.textContent
      }).join(' ')
      return clean(e.getAttribute('aria-label'), 120) || clean(by, 120) || clean(own, 120) || clean((e as HTMLInputElement).placeholder, 120) || clean((e as HTMLInputElement).name, 60)
    }
    const text = (e: Element) => clean(e.getAttribute('aria-label') || (e as HTMLElement).innerText || (e as HTMLInputElement).value || e.getAttribute('title'), 120)
    const describe = (e: Element | null) => {
      if (!e || e.ownerDocument !== document) return null
      const input = e as HTMLInputElement, token = (input.autocomplete || '').split(' ').at(-1)!
      const known = tokens.includes(token) ? { autocomplete: token } : {}
      const base = { label: label(e), required: input.required || e.getAttribute('aria-required') === 'true', ...known }
      if (/cc-/.test(input.autocomplete || '')) return null
      if (e instanceof HTMLSelectElement) return { ...base, kind: 'choice' as const, options: [...e.options].filter((o) => !o.disabled && o.value).slice(0, 200).map((o) => clean(o.label, 120)) }
      if (e instanceof HTMLTextAreaElement) return { ...base, kind: 'area' as const }
      if (!(e instanceof HTMLInputElement)) return null
      const single = e.maxLength === 1 ? { single: true } : {}
      if (e.matches(secrets)) return { ...base, ...(e.autocomplete === 'one-time-code' ? { kind: 'code' as const, ...single } : { kind: 'password' as const }) }
      const kind = ({ text: 'text', '': 'text', email: 'email', tel: 'tel', number: 'number', date: 'date', checkbox: 'check' } as const)[e.type]
      return kind ? { ...base, kind } : null
    }
    // The owner reads what will happen to a setting, not only its name.
    const change = () => {
      const near = button.closest('label'), at = button.closest(settings) ?? near?.control ?? near?.querySelector(settings) ?? button, name = label(at) || text(at)
      // “Yes” alone says nothing. The question stands on the group, the row or the heading above.
      const of = (e: Element | null | undefined) => clean((e as HTMLElement | null | undefined)?.innerText, 120)
      const group = at.closest('fieldset,[role=radiogroup],[role=group],[role=listbox],[role=menu]')
      const above = [...document.querySelectorAll('h1,h2,h3,h4,h5,h6,[role=heading]')].filter((h) => h.checkVisibility() && h.compareDocumentPosition(at) & Node.DOCUMENT_POSITION_FOLLOWING).at(-1)
      const question = of(group?.querySelector('legend')) || group && group.localName !== 'fieldset' && label(group) || of(at.closest('tr,[role=row]')?.querySelector('th,[role=rowheader]')) || of(above)
      const full = question && question !== name ? clean(`${question} · ${name}`, 160) : name
      const said = (verb: string, value: string) => ({ button: name && `${verb}: ${full}`, details: name ? [{ label: full, value }] : [] })
      if (at instanceof HTMLSelectElement) return said('Change', `Now: ${clean(at.selectedOptions[0]?.label, 120) || 'nothing'}`)
      if (!at.matches(settings)) return said('Change', `Now: ${at.matches(secrets) ? '••••' : clean((at as HTMLInputElement).value ?? at.textContent, 120) || 'nothing'}`)
      const on = (e: Element) => (e as HTMLInputElement).checked ?? ({ true: true, false: false } as Record<string, boolean>)[(e.matches('[role=option]') ? e.ariaSelected : e.ariaChecked) ?? '']
      if (at.matches('[role=radio],[role=option],[role=menuitemradio],[type=radio]') && !at.closest('[aria-multiselectable=true]')) {
        const all = at instanceof HTMLInputElement && at.name ? [...(at.form ?? document).querySelectorAll<HTMLInputElement>('input[type=radio]')].filter((r) => r.name === at.name) : [...(group ?? at).querySelectorAll(settings)]
        const now = all.find(on)
        return said('Choose', `${now ? label(now) || text(now) : 'Nothing'} → ${name}`)
      }
      // Some switches don't say how they are set.
      return on(at) === undefined ? said('Switch', 'The page doesn’t say if it is on') : on(at) ? said('Turn off', 'On → Off') : said('Turn on', 'Off → On')
    }
    const changes = settings ? change() : undefined
    const mine = new Set(handles)
    const form = (button as HTMLButtonElement).form ?? button.closest('form')
    const path = (e: Element) => {
      const parts: string[] = []
      for (let at: Element | null = e; at?.parentElement; at = at.parentElement) parts.unshift(`${CSS.escape(at.localName)}:nth-child(${[...at.parentElement.children].indexOf(at) + 1})`)
      return [':root', ...parts].join('>')
    }
    // The owner decides about every field, not only about those the agent found worth a mention.
    const left = [...(!settings && form?.elements || [])].filter((e) => {
      const input = e as HTMLInputElement
      if (mine.has(e) || !(e as HTMLElement).checkVisibility?.() || input.disabled || input.readOnly || e.getRootNode() !== document || e.matches('[type=search],[type=radio],[role=combobox],[role=searchbox]')) return false
      return input.type === 'checkbox' ? !input.checked : !input.value
    })
    const card = left.some((e) => /cc-/.test((e as HTMLInputElement).autocomplete || ''))
    const extra = left.filter((e) => describe(e))
    const order = [...handles.map((e, i) => [e, i] as const), ...extra.map((e) => [e, path(e)] as const)]
      .sort(([a], [b]) => a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1).map(([, at]) => at)
    const around = form ?? button.closest('[role=dialog],dialog,main') ?? document.body
    // The other settings of a page have nothing to do with this one.
    const details = changes?.details ?? [...(form ? form.elements : around.querySelectorAll('input,select,textarea'))].flatMap((e) => {
      const input = e as HTMLInputElement
      if (mine.has(e) || extra.includes(e) || !input.checkVisibility?.() || input.matches('button,fieldset,output,object,[type=hidden],[type=submit],[type=button],[type=image],[type=reset]')) return []
      if (input.matches('[type=checkbox],[type=radio]')) return input.checked ? [{ label: label(e), value: 'Yes' }] : []
      const value = e instanceof HTMLSelectElement ? e.selectedOptions[0]?.label : input.value
      if (!value?.trim()) return []
      return [{ label: label(e), value: e.matches(secrets) ? '••••' : clean(value, 200) }]
    })
    // Many pages use buttons for a time or a size.
    if (!settings) for (const e of around.querySelectorAll('[aria-pressed=true],[role=radio][aria-checked=true],[role=option][aria-selected=true]')) {
      const group = e.closest('[role=group],[role=radiogroup],[role=listbox],fieldset'), legend = group?.querySelector('legend')
      if (e.checkVisibility() && text(e)) details.push({ label: (group && label(group)) || clean(legend?.textContent, 120) || 'Selected', value: text(e) })
    }
    details.splice(20)
    // A button to cancel or delete often stands alone. What it is about stands next to it.
    const choices = (e: Element) => [...e.querySelectorAll('button,option,label,a')].map((b) => clean(b.textContent, 300))
    const lines = (e: Element) => (e as HTMLElement).innerText.split('\n').map((l) => clean(l, 300))
    // The footer of a page has a year, but nothing to decide about.
    const foot = [...document.querySelectorAll('footer,[role=contentinfo]')].filter((f) => !f.contains(button) && !f.parentElement?.closest('main,article,section,form,dialog,[role=dialog]')).flatMap(lines)
    const facts = (e: Element) => [...new Set(lines(e).filter((l) => /\d/.test(l) && !foot.includes(l)))].slice(0, 200)
    let near: Element = around
    while (near !== document.body && near.parentElement && !facts(near).some((l) => !choices(near).includes(l))) near = near.parentElement
    return {
      order, card,
      buttons: choices(near),
      origin: self.origin, button: changes ? changes.button : text(button), pressable: !!settings || button.matches('button,input[type=submit],input[type=button],input[type=image],[role=button],a[href]'), disabled: (button as HTMLButtonElement).disabled, fields: handles.map(describe), details,
      // Prices, dates and times. The rest of a page may change without any meaning.
      lines: facts(near),
    }
  }, { handles, secrets: secretFields, tokens, settings: setting ? settings : '' } as unknown as string)
}

/** False for a row of buttons or a list of choices, which say nothing about this one. */
const says = (line: string, buttons: string[]) => !buttons.includes(line) && /\d/.test(buttons.reduce((rest, b) => b.length > 2 ? rest.replaceAll(b, ' ') : rest, line))

/** Undefined, with a reason, if the owner can't use this form through a prompt. */
export async function prepare(submit: Locator, named: Locator[], turn: number, setting = false): Promise<Prepared | string> {
  // It is asked about alone. The owner picks the entry or types the value themselves.
  if (setting) {
    if (await submit.evaluate((e) => e.matches('select[multiple]'))) return 'This list takes several entries. Hand over instead.'
    named = await isField(submit, 'list') || await isField(submit, 'text') ? [submit] : []
  }
  const start = await look(submit, named, setting), frame = await (await submit.elementHandle({ timeout: 3000 }))?.ownerFrame()
  if (start.card) return 'This form asks for a card. Hand over instead.'
  let fields = start.order.slice(0, 30).map((at) => typeof at === 'number' ? named[at]! : frame!.locator(at))
  let first = await look(submit, fields, setting)
  // One box for each digit is one code for a person.
  const single = first.fields.map((f) => !!f?.single), boxes = single.filter(Boolean).length
  if (boxes > 1) {
    fields = fields.filter((_, i) => !single[i] || i === single.indexOf(true))
    first = await look(submit, fields, setting)
  }
  if (!/^https?:\/\//.test(first.origin)) return 'This form belongs to no website. Hand over instead.'
  if (!first.pressable) return 'The first reference must be the button that sends the form.'
  if (!first.button) return 'This button has no text that the owner could confirm. Hand over instead.'
  if (first.fields.some((f) => !f)) return 'One of these fields can’t be filled in for the owner, such as a card number or a list made by the page. Hand over instead.'
  if (first.disabled && !fields.length) return 'This button is disabled. Fill in the rest of the form first.'
  // A countdown or a ticker changes by itself. It must not void what the owner confirmed.
  await new Promise((done) => setTimeout(done, 1200))
  const before = await look(submit, fields, setting), stable = before.lines.filter((l) => first.lines.includes(l))
  const url = new URL(before.origin), kinds = before.fields.map((f) => f!.kind)
  return {
    submit, fields, turn, before, stable, setting,
    form: {
      id: randomUUID(), site: url.host.replace(/^www\./, ''), secure: url.protocol === 'https:', button: before.button,
      signIn: kinds.includes('password') || kinds.includes('code'), details: before.details,
      summary: stable.filter((l) => l.length <= 200 && says(l, before.buttons)).slice(0, 6),
      fields: before.fields.map((f, i) => {
        const { single, ...field } = f!
        return { id: 'f' + (i + 1), ...field, ...(single ? { label: boxes > 1 ? `Code, ${boxes} digits` : 'Code', required: true } : {}), ...(setting ? { required: true } : {}) }
      }),
    },
  }
}
/** The page as it is now still says what the owner confirmed. */
export async function unchanged({ submit, fields, before, stable, setting }: Prepared) {
  const now = await look(submit, fields, setting).catch(() => undefined)
  if (!now) return false
  const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
  return now.origin === before.origin && now.button === before.button && same(now.details, before.details) && same(now.fields, before.fields) && same(now.order, before.order) && stable.every((l) => now.lines.includes(l))
}

/** Undefined if the values fit the form, else what is wrong, for the owner. */
export function check(form: Form, values: unknown): string | undefined {
  if (!values || typeof values !== 'object' || Array.isArray(values)) return 'Fill in the form.'
  const given = values as Record<string, unknown>
  if (Object.keys(given).some((id) => !form.fields.some((f) => f.id === id))) return 'This isn’t the form that is open.'
  for (const f of form.fields) {
    const value = given[f.id] ?? ''
    if (typeof value !== 'string' || value.length > 4000) return `“${f.label}” is too long.`
    if (f.required && !value.trim()) return `“${f.label}” is missing.`
    if (f.kind === 'choice' && value && !f.options!.includes(value)) return `Choose an entry for “${f.label}”.`
  }
}
export async function fill(field: Locator, kind: FieldKind, value: string) {
  if (kind === 'check') return field.setChecked(value === 'yes', { timeout: 5000 })
  if (kind === 'choice') return void (value && await field.selectOption({ label: value }, { timeout: 5000 }))
  // Codes often have one box for each digit, and typing moves on by itself.
  if (kind === 'code' && await field.getAttribute('maxlength', { timeout: 5000 }) === '1') {
    await field.focus({ timeout: 5000 })
    return field.page().keyboard.type(value.replace(/\s/g, ''), { delay: 30 })
  }
  await field.fill(value, { timeout: 5000 })
  // Some fields format what is typed and drop what is set. A page can also be gone after the last digit.
  if (value && !await field.inputValue({ timeout: 1000 })) await field.pressSequentially(value, { delay: 20, timeout: 10_000 })
}

// What the owner entered stays out of everything the agent gets.

const escape = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
/** A pattern for what the owner entered, in the forms a page may repeat it. */
export function traces(values: Iterable<{ kind: FieldKind; value: string }>): RegExp | undefined {
  const parts = new Set<string>()
  const whole = (s: string) => `(?<![\\p{L}\\p{N}])${escape(s)}(?![\\p{L}\\p{N}])`
  for (const { kind, value } of values) {
    const text = value.trim()
    if (!text || kind === 'check' || kind === 'choice') continue
    parts.add(text.length < 5 ? whole(text) : escape(text))
    if (kind === 'text') for (const word of text.split(/\s+/)) if (word.length > 2) parts.add(whole(word))
    // Phone numbers come back with other spaces, and without the country.
    const digits = text.replace(/\D/g, '')
    if (digits.length > 5 && kind !== 'area' && kind !== 'date') parts.add([...digits.slice(-9)].join('[\\s()./-]*'))
  }
  return parts.size ? RegExp([...parts].sort((a, b) => b.length - a.length).join('|'), 'giu') : undefined
}
export const conceal = (text: string, pattern?: RegExp) => pattern ? text.replace(pattern, hidden) : text

/** What a picture must cover. Undefined if a frame can't be checked. */
export async function covers(page: Page, pattern?: RegExp): Promise<Locator[] | undefined> {
  const all = page.frames().map((f) => f.locator(secretFields))
  if (!pattern) return all
  const found = await Promise.all(page.frames().map(async (frame: Frame) => {
    const paths = await frame.evaluate(({ source, flags }) => {
      const pattern = new RegExp(source, flags.replace('g', '')), found = new Set<Element>()
      const path = (e: Element): string => {
        const root = e.getRootNode()
        if (root instanceof ShadowRoot) return path(root.host)
        const parts: string[] = []
        for (let at: Element | null = e; at?.parentElement; at = at.parentElement) parts.unshift(`${CSS.escape(at.localName)}:nth-child(${[...at.parentElement.children].indexOf(at) + 1})`)
        return [':root', ...parts].join('>')
      }
      const visit = (root: Document | ShadowRoot) => {
        for (const e of root.querySelectorAll('*')) {
          if (e.shadowRoot) visit(e.shadowRoot)
          const own = [...e.childNodes].filter((n) => n.nodeType === 3).map((n) => n.textContent).join('')
          if (pattern.test(own) || typeof (e as HTMLInputElement).value === 'string' && pattern.test((e as HTMLInputElement).value)) found.add(e)
        }
      }
      visit(document)
      return [...found].slice(0, 200).map(path)
    }, { source: pattern.source, flags: pattern.flags }).catch(() => null)
    return paths?.map((p) => frame.locator(p))
  }))
  return found.every((f) => f) ? [...all, ...found.flat() as Locator[]] : undefined
}
