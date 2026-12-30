import { randomUUID } from 'node:crypto'
import type { Locator } from 'patchright-core'
import { page as webPage, site } from './address.ts'
import { tabsPerJob, type Chrome } from './chrome.ts'
import type { Step } from './protocol.ts'
import { check, conceal, covers, fill, prepare, unchanged, type Form, type Visit } from './form.ts'
import { counts, isField, isPersonal, isSetting, onlyShows, reached, sends, words } from './guard.ts'
import { contentFirst } from './order.ts'
import { isSecret, mask, secretValues } from './secret.ts'
import { domain } from './stay.ts'
import type { Session, Window } from './window.ts'

/** What the browsing agent may ask for. There is no way to run a script or to read a cookie. */
export interface Request {
  action: 'open' | 'read' | 'look' | 'click' | 'type' | 'choose' | 'scroll' | 'back' | 'share' | 'form' | 'visit' | 'tabs' | 'switch' | 'close' | 'status' | 'hand' | 'tidy' | 'end'
  /** Everything one run opens shares cookies, and nothing else does. */
  run: string
  window?: string
  url?: string
  /** Addresses to open side by side. */
  urls?: string[]
  /** The name of a tab, such as t2. Without it, the one that was used last. */
  tab?: string
  /** An element from the latest read of its tab, such as t2e12. */
  ref?: string
  text?: string
  submit?: boolean
  /** The fields of a form that the owner fills in. */
  fields?: string[]
  direction?: 'up' | 'down'
  /** Only the parts of a page around this text. */
  find?: string
}
export interface Reply {
  window: string; url: string; title: string
  page?: string
  clipped?: boolean
  /** What happened besides, such as a new tab. From the service, not from the page. */
  note?: string
  image?: string
  /** The page can show details of the owner. */
  private?: boolean
  /** What was done, for the owner's record, with a picture of the page at that moment. */
  step?: Step
  picture?: string
  form?: Form
  /** All tabs of the job, if it has several. A title is from the page. */
  tabs?: { tab: string; url: string; title: string; current?: boolean }[]
  /** What stands on tabs that opened together. */
  pages?: { tab?: string; url: string; title?: string; page?: string; clipped?: boolean; problem?: string }[]
  steps?: { url: string; step: Step; picture?: string }[]
}
/** `asks` is the ID of a form that waits for the owner on the page. */
export interface Status { open: boolean; window?: string; driver?: 'you' | 'pip'; asks?: string }
/** What became of a form. Only `problem` leaves it open for another try. */
export interface Sent { state: 'sent' | 'unsure' | 'changed' | 'gone' | 'problem'; message?: string; url?: string; private?: boolean; step?: Step; picture?: string }

/** A refusal in words the agent can act on. */
export class Refused extends Error {
  step?: Step
  picture?: string
  private = false
  /** The owner took the window. The run waits until it is theirs no more. */
  taken = false
}
const ownerSends = 'This could send something or change something for the owner. Use request_form with this button, so they can confirm it.'
const ownerSets = 'This can save by itself and change something for the owner. Use request_form with this element as the button. They confirm it, and they pick or type a new value themselves.'
const notField = 'This isn’t the field itself. Read the page and use the reference of the field or the dropdown.'
// Chrome draws a PDF in a viewer of its own, which has no text for Pip.
const pdf = 'This is a PDF. Its text can’t be read here, only seen. Take a screenshot, and scroll for more. Report only what you could see, and say that the rest of the PDF wasn’t read.'
const hiddenPdf = 'This is a PDF. You can’t look at it, because it may contain what the owner entered. Say so, and that they can open it themselves.'
const ownerFills = 'Only the owner fills this in. Name the field in request_form instead.'
const taken = () => Object.assign(new Refused('The owner controls this window now. Wait until they hand it back.'), { taken: true })

/** A title, an address or a label of a page. No page may write a reference there that Pip could use. */
const plain = (text: string, entered?: RegExp) => conceal(text, entered).replace(/\[ref=/gi, '[ref ')

const limit = 40_000
// Enough to choose the next action after each one. The agent reads more when it needs to.
const glance = 12_000
// Several pages at once are for choosing, so each shows less.
const peek = 4_000
// One page that never answers doesn't hold up the others.
const patience = 20_000
// Long enough to see where Pip is going, and only spent while someone watches.
const notice = 300

export class Pip {
  #chrome: Chrome
  #elements = new WeakMap<Window, Map<string, string>>()
  #queue = new WeakMap<Window, Promise<unknown>>()
  /** The turn of each tab when its action began. */
  #began = new WeakMap<Window, number>()
  constructor(chrome: Chrome) { this.#chrome = chrome }

  async run(r: Request): Promise<Reply | Status> {
    if (!/^[0-9a-f-]{36}$/.test(r.run ?? '')) throw new Refused('This run is unknown.')
    const mine = [...this.#chrome.windows.values()].filter((w) => w.run === r.run && w.owner === 'pip')
    const session = mine[0]?.session, current = session?.tab()
    if (r.action === 'hand') {
      const w = current
      w?.take()
      // They may sign in without a click, such as with a phone and a QR code.
      if (w) w.touched = true
    }
    if (r.action === 'status' || r.action === 'hand') {
      const w = mine.find((v) => v.driver === 'you') ?? current
      return w ? { open: true, window: w.id, driver: w.driver, ...(w.form ? { asks: w.form.form.id } : {}) } : { open: false }
    }
    if (r.action === 'end') {
      await this.#chrome.end(r.run)
      return { open: false }
    }
    // A finished job keeps one page for a follow-up. The others make room.
    if (r.action === 'tidy') {
      await Promise.all(mine.filter((w) => w !== current && w.driver === 'pip').map((w) => w.page.close().catch(() => {})))
      return { open: !!current }
    }
    // The job waits while the owner has any of its tabs.
    if (mine.some((w) => w.driver === 'you')) throw taken()
    // One confirmation is for one moment. Whatever Pip does next, in any tab, ends it.
    for (const w of mine) w.form = undefined
    if (r.action === 'tabs') return this.#several(r, session)
    if (r.action === 'open' && !r.window) {
      const to = webPage(r.url ?? '')
      if (!to) throw new Refused('Open a complete https address.')
      const window = current ?? await this.#chrome.openRun(r.run)
      return this.#turn(window, () => this.#open(window, to))
    }
    // A window of the owner or of another run looks exactly like one that does not exist.
    const name = r.tab ?? /^(t\d+)(?:f\d+)?e/.exec(r.ref ?? '')?.[1], window = r.window ? mine.find((w) => w.id === r.window) : session?.tab(name)
    if (!window) throw new Refused(session && name ? `Tab ${name} is closed. Use one of the open tabs.` : 'No page is open. Open one first.')
    // The words of one page must not press something on another that Pip doesn't look at.
    if (r.ref && current && window !== current && !r.window) throw new Refused(`This element is in tab ${window.name}, and you are in ${current.name}. Call switch_tab first and read what is there now.`)
    return this.#turn(window, () => this.#do(window, r))
  }
  /** Opens up to five addresses at the same time, each in a tab of its own. The first one that opens is current. */
  async #several(r: Request, known: Session | undefined): Promise<Reply> {
    const urls = [...new Set((r.urls ?? []).map((u) => webPage(u)))]
    if (!urls.length || urls.length > tabsPerJob || urls.some((u) => !u)) throw new Refused(`Name one to ${tabsPerJob} complete https addresses.`)
    const session = known ?? (await this.#chrome.openRun(r.run)).session, { stay } = session
    let empty = known ? undefined : session.tab()
    // Nobody who watches has to follow each page that opens.
    session.current ??= session.tab()
    const opened: { url: string; window?: Window; reply?: Reply; problem?: string; step?: Step; picture?: string }[] = []
    for (const url of urls as string[]) {
      if (!stay.leads(url)) {
        opened.push({ url, problem: stay.forPip })
        continue
      }
      const window = empty ?? await this.#chrome.openTab(session)
      empty = undefined
      opened.push({ url, window, ...(window ? {} : { problem: `Not opened. ${session.open.size} tabs are open, and no more are free. Close one with close_tab first.` }) })
    }
    await Promise.all(opened.map(async (o) => {
      if (!o.window) return
      const late = new Promise<never>((_, no) => setTimeout(() => no(new Refused('This page didn’t load in time.')), patience).unref())
      o.reply = await Promise.race([this.#turn(o.window, () => this.#open(o.window!, o.url), false), late]).catch((error) => {
        if (!(error instanceof Refused) || error.taken) throw error
        Object.assign(o, { problem: error.message, step: error.step, picture: error.picture })
        return undefined
      })
    }))
    // Nothing useful is left in a tab that didn't open.
    await Promise.all(opened.filter((o) => o.window && !o.reply && session.open.size > 1).map((o) => o.window!.page.close().catch(() => {})))
    const first = opened.find((o) => o.reply), window = first?.reply && this.#chrome.windows.get(first.reply.window)
    if (!first?.reply || !window) throw new Refused(opened[0]!.problem ?? 'None of these pages opened.')
    this.#uses(window)
    const { url, title } = first.reply
    return {
      window: window.id, url, title, ...this.#tabs(session), ...(session.private ? { private: true } : {}),
      pages: opened.map(({ url, window, reply, problem }) => reply ? { tab: window!.name, url: reply.url, title: reply.title, page: reply.page?.slice(0, peek) ?? '', clipped: !!reply.clipped || (reply.page?.length ?? 0) > peek, ...(reply.note ? { problem: reply.note } : {}) } : { url, problem: problem! }),
      steps: opened.flatMap((o) => { const step = o.reply?.step ?? o.step, picture = o.reply?.picture ?? o.picture; return step ? [{ url: o.reply?.url ?? o.url, step, ...(picture ? { picture } : {}) }] : [] }),
    }
  }
  /** Pip goes on in this tab. Whoever watches the one before goes along. */
  #uses(window: Window) {
    const { session } = window, before = session.current
    if (before === window) return
    session.current = window
    if (before?.viewers.size) before.followed(window)
    this.#chrome.changed()
  }
  #tabs(session: Session): Pick<Reply, 'tabs'> {
    if (session.open.size < 2) return {}
    return { tabs: [...session.open].map((w) => ({ tab: w.name, url: plain(w.state.url, session.entered), title: plain(w.state.title, session.entered).slice(0, 60), ...(w === session.tab() ? { current: true } : {}) })) }
  }
  /** Fills in what the owner entered and presses the button they confirmed, once. None of it reaches the agent. */
  async send(run: string, id: string, values: unknown): Promise<Sent> {
    const window = [...this.#chrome.windows.values()].find((w) => w.run === run && w.form?.form.id === id)
    if (!window) return { state: 'gone' }
    const next = (this.#queue.get(window) ?? Promise.resolve()).then(async () => {
      // An allowed address opens without anything from before.
      const { session, form } = window, visit = !!form && 'to' in form, sent = await this.#send(window, id, values)
      return { ...sent, ...(session.private && !visit ? { private: true } : {}) }
    })
    this.#queue.set(window, next.catch(() => {}))
    return next
  }
  async #send(window: Window, id: string, values: unknown): Promise<Sent> {
    const made = window.form, { session } = window
    if (!made || made.form.id !== id || window.driver !== 'pip' || window.turn !== made.turn) return { state: 'gone' }
    if ('to' in made) return this.#visit(window, made)
    const { form, fields, submit, setting } = made, { stay } = session
    const problem = check(form, values)
    if (problem) return { state: 'problem', message: problem }
    if (!await unchanged(made)) {
      window.form = undefined
      return { state: 'changed' }
    }
    const given = values as Record<string, string>
    session.enter(form.fields.map((f) => ({ kind: f.kind, value: given[f.id] ?? '' })))
    session.acts = true
    const before = new Set(session.open)
    this.#stopped(window)
    this.#began.set(window, made.turn)
    // Until now the job was free. Where this leads is where the owner is known afterwards.
    const first = !stay.home, entered = form.signIn || !!form.fields.length
    let filled = false, pressed = false
    if (!first) stay.press(window.target)
    try {
      // A field that saves by itself is like a button. Setting it comes last, and only once.
      if (setting && fields[0]) session.private = true
      for (const [i, f] of setting ? [] : form.fields.entries()) {
        filled = session.private = true
        try {
          await fill(fields[i]!, f.kind, given[f.id] ?? '')
        } catch {
          if (await left()) break
          return { state: 'problem', message: `The page doesn’t accept “${f.label}”. Check it, or fill it in on the page.` }
        }
      }
      // Some pages go on by themselves after the last digit. Nobody can say what arrived.
      if (filled) await window.quiet(200, 3000)
      if (filled && await left()) return { state: 'unsure' }
      const disabled = (unknown: boolean) => submit.isDisabled({ timeout: 1000 }).catch(() => unknown)
      for (let i = 0; i < 20 && await disabled(false); i++) await new Promise((done) => setTimeout(done, 100))
      if (await disabled(true)) return { state: 'problem', message: 'The page doesn’t accept this yet. Check what you entered.' }
      if (window.driver !== 'pip' || window.turn !== made.turn) return { state: 'gone' }
      window.form = undefined
      pressed = true
      const result = await this.#step(window, 'send', form.button, async () => {
        if (setting && fields[0]) {
          await fill(fields[0], form.fields[0]!.kind, given[form.fields[0]!.id] ?? '')
          // Many save when the cursor leaves the field.
          await fields[0].blur({ timeout: 1000 }).catch(() => {})
        } else await submit.click({ timeout: 5000 })
        await this.#settle(window)
        if (form.signIn) await this.#goesBack(window)
      }, submit)
      // What the form contained may not have arrived. Pip looks at the page and hears why.
      window.stopped = this.#stopped(window, before)
      if (window.stopped) return { state: 'unsure', ...result, step: this.#blocked(window, `Blocked ${window.stopped}. ${stay.forOwner}`, '').step! }
      return { state: 'sent', url: plain(window.state.url, session.entered), ...result }
    } catch (error) {
      // The click may have arrived all the same, so nobody repeats it.
      return { state: 'unsure', ...(error instanceof Refused ? { step: error.step, picture: error.picture } : {}) }
    } finally {
      // Whatever ended this: from the first field on, the site can know the owner.
      if (filled && !pressed) {
        await this.#settle(window)
        if (form.signIn) await this.#goesBack(window)
      }
      stay.released()
      const at = this.#rest(window), site = at && await at.site()
      if (first && entered && (filled || pressed)) stay.fix(site || domain(made.before.origin), form.signIn ? 'signedIn' : 'filled', window.trail)
      else if (!first && site) stay.at(site, false)
      // A sign-in can take more steps. Any other button is done now.
      if (!entered) stay.settle()
    }
    /** The button is gone, so the page moved on without it. */
    async function left() {
      if (await submit.isVisible().catch(() => false)) return false
      window.form = undefined
      return true
    }
  }
  /** The tab where a job goes on if a pop-up closed by itself. */
  #rest(window: Window) {
    const { open } = window.session
    return open.has(window) ? window : window.opener && open.has(window.opener) ? window.opener : [...open].at(-1)
  }
  /** Some sign-in services show a page for a moment before they go back. */
  async #goesBack(window: Window) {
    const { page, session } = window, from = await window.site()
    if (![...window.trail].some((s) => s !== from)) return
    for (const end = Date.now() + 2000; Date.now() < end && session.open.has(window) && page.url().startsWith('http') && domain(page.url()) === from;) await new Promise((done) => setTimeout(done, 100))
    if (session.open.has(window)) await this.#settle(window)
  }
  /** Opens the address that the owner allowed, without any tab or login from before. */
  async #visit(window: Window, { to }: Visit): Promise<Sent> {
    const watching = [...window.viewers]
    const next = await this.#chrome.openRun(window.run, true)
    next.session.stay.fix(domain(to), 'allowed')
    for (const v of watching) v.tell({ type: 'opened', window: next.id })
    try {
      const result = await this.#step(next, 'open', site(to), async () => {
        await next.go(to)
        await this.#settle(next)
      })
      return { state: 'sent', url: next.state.url, ...result }
    } catch (error) {
      return { state: 'unsure', ...(error instanceof Refused ? { step: error.step, picture: error.picture } : {}) }
    }
  }
  /** One action at a time. A takeover in between also hides the result. */
  #turn(window: Window, work: () => Promise<Partial<Reply> | void>, moves = true): Promise<Reply> {
    const next = (this.#queue.get(window) ?? Promise.resolve()).then(async () => {
      if (window.driver !== 'pip') throw taken()
      const { turn } = window
      this.#began.set(window, turn)
      window.form = undefined
      // A tab that a link opened shares its place in Chrome, and one behind another isn't drawn.
      if (window.session.open.size > 1) await window.page.bringToFront().catch(() => {})
      const missed = this.#heard(window), result = await work().catch((error) => {
        const known = window.turn === turn ? error : taken()
        if (known instanceof Refused) known.private = window.session.private
        throw known
      })
      const { url, title } = window.state
      // It can end in another tab. Taking over either of them counts.
      if (result?.window ? this.#chrome.windows.get(result.window)?.driver !== 'pip' : window.turn !== turn) throw taken()
      const { session } = window, { entered } = session, refused = session.refused && `A page wanted another tab. It was closed, because ${session.open.size} are open. Close one with close_tab first.`
      session.refused = false
      const note = [missed, result?.note, refused, this.#heard(window)].filter(Boolean).join(' '), end = this.#chrome.windows.get(result?.window ?? window.id)
      if (end && moves) this.#uses(end)
      return { window: window.id, url: plain(url, entered), title: plain(title, entered), ...result, ...this.#tabs(session), ...(session.private ? { private: true } : {}), ...(note ? { note } : {}) }
    })
    this.#queue.set(window, next.catch(() => {}))
    return next
  }

  /** What was stopped on the way to another site since the last time. */
  #heard(window: Window) {
    const stopped = this.#stopped(window)
    return stopped && `The page tried to go to ${stopped}. That was blocked. ${window.session.stay.forPip}`
  }
  /** The same for this tab and those that came since. Another tab of the job can try all the time. */
  #stopped(window: Window, before?: Set<Window>) {
    const tabs = [window, ...before ? [...window.session.open].filter((w) => !before.has(w)) : []], site = tabs.find((w) => w.stopped)?.stopped
    for (const w of tabs) w.stopped = undefined
    return site
  }
  /** Pip reads and uses only the site where the owner is signed in. */
  async #here(window: Window) {
    const { stay, open } = window.session
    if (!stay.home) return
    const site = await window.site()
    const others = await Promise.all([...open].filter((w) => w !== window).map((w) => w.site()))
    if (!stay.at(site, others.includes(stay.home))) throw new Refused(`This tab shows ${site || 'a page without an address'}. ${stay.forPip}`)
  }
  /** One line for the owner's record, and the reason for Pip. */
  #blocked(window: Window, label: string, why: string) {
    const refused = new Refused(why)
    refused.step = window.record({ n: (window.steps.at(-1)?.n ?? 0) + 1, kind: 'block', state: 'done', label: plain(label, window.session.entered).slice(0, 120) })
    return refused
  }

  async #step(window: Window, kind: Step['kind'], label: string, work: () => Promise<unknown>, target?: Locator): Promise<Pick<Reply, 'step' | 'picture'>> {
    // The owner can have taken over since the action began.
    const n = (window.steps.at(-1)?.n ?? 0) + 1, turn = this.#began.get(window) ?? window.turn
    label = plain(label.replace(/\s+/g, ' ').trim(), window.session.entered).slice(0, 120)
    const box = (await target?.boundingBox({ timeout: 2000 }).catch(() => null)) ?? undefined
    const record = (state: Step['state']) => window.record({ n, kind, state, label, ...(box ? { box } : {}) })
    record('doing')
    // Shows the target before the page reacts to it.
    let picture = target ? await this.#picture(window) : undefined
    try {
      if (target && window.viewers.size) await new Promise((done) => setTimeout(done, notice))
      if (window.turn !== turn) throw taken()
      await work()
    } catch (error) {
      const refused = error instanceof Refused ? error : new Refused('That didn’t work. Read the page again before you try something else.')
      refused.step = record('failed')
      if (picture) refused.picture = picture
      throw refused
    }
    const step = record('done')
    if (!target && ['open', 'read', 'scroll', 'back', 'switch'].includes(kind) && window.turn === turn) picture = await this.#picture(window)
    return { step, ...(picture ? { picture } : {}) }
  }
  async #picture(window: Window) {
    if (!await this.#here(window).then(() => true, () => false)) return
    const { page } = window, mask = await covers(page, window.session.entered)
    // Nothing in a PDF can be covered, also in a frame.
    if (!mask || window.session.private && (await Promise.all(page.frames().map((f) => f.evaluate(() => document.contentType === 'application/pdf').catch(() => true)))).includes(true)) return
    const shot = await page.screenshot({ type: 'jpeg', quality: 55, scale: 'css', timeout: 5000, mask, maskColor: '#8b928f' }).catch(() => undefined)
    return shot && shot.length <= 384 << 10 ? shot.toString('base64') : undefined
  }
  /** An action that may change the page, followed by a look at the result. */
  async #act(window: Window, act: () => Promise<Pick<Reply, 'step' | 'picture'>>): Promise<Partial<Reply>> {
    const { session } = window, before = new Set(session.open)
    window.download = undefined
    const result = await act()
    await this.#chrome.arrived()
    const stopped = this.#stopped(window, before), file = window.download as string | undefined, opened = [...session.open].filter((w) => !before.has(w) && w.opener === window)
    if (stopped) {
      // A tab that was meant for the other site stays empty.
      await Promise.all(opened.filter((w) => w.page.url() === 'about:blank').map((w) => w.page.close().catch(() => {})))
      throw this.#blocked(window, `Blocked ${stopped}. ${session.stay.forOwner}`, `This leads to ${stopped}. It was blocked. ${session.stay.forPip}`)
    }
    if (file !== undefined) throw this.#blocked(window, 'Blocked a download' + (/^https?:/.test(file) ? ' from ' + site(file) : ''), 'This is a file, and files can’t be downloaded or opened here. Nothing was saved. Use what the pages say, or report its address: ' + plain(file.split(/[?#]/)[0]!, session.entered).slice(0, 300))
    const tab = opened.at(-1)
    if (!tab) return { ...result, ...await this.#look(window) }
    await this.#settle(tab)
    const { url, title } = tab.state
    return { ...result, window: tab.id, url: plain(url, session.entered), title: plain(title, session.entered), ...await this.#look(tab),
      note: 'This opened a new tab, and you are in it now. go_back closes it and returns to the page before.' }
  }
  async #look(window: Window) {
    const text = await this.#read(window).catch((error) => { if (error instanceof Refused) throw error; return 'The page can’t be read yet. Read it again.' })
    return { page: text.slice(0, glance), clipped: text.length > glance }
  }
  #open(window: Window, to: string) {
    const { stay } = window.session
    if (stay.home && stay.home !== domain(to)) throw new Refused(stay.forPip)
    stay.settle()
    window.trail.clear()
    return this.#act(window, () => this.#step(window, 'open', site(to), async () => {
      await window.go(to).catch((error: Error) => { throw new Refused(error.message) })
      await this.#settle(window)
    }))
  }
  async #settle(window: Window) {
    await window.page.waitForLoadState('domcontentloaded', { timeout: 10_000 }).catch(() => {})
    await window.quiet()
  }
  async #target(window: Window, named = '') {
    const [, tab, ref = named] = /^(t\d+)?((?:f\d+)?e\d+)$/.exec(named) ?? []
    if (tab && tab !== window.name) throw new Refused(`This element is in tab ${tab}. Use elements of one tab at a time.`)
    const label = this.#elements.get(window)?.get(ref)
    if (label === undefined) throw new Refused('This element is unknown. Read the page and use a reference from it.')
    await this.#here(window)
    const element = window.page.getByRef(ref)
    // A changed page must never send a click to whatever stands there now.
    await element.scrollIntoViewIfNeeded({ timeout: 3000 }).catch(() => { throw new Refused('The page changed. Read it again.') })
    return { element, label }
  }

  /** Pip is about to use an element. After a sign-in it must belong to that site, also in a frame, and lead nowhere else. */
  async #acts(window: Window, element: Locator) {
    const { stay } = window.session
    if (!stay.home) return
    const { origin, to } = await element.evaluate((e) => {
      const link = e.closest<HTMLAnchorElement>('a[href]')
      return { origin: self.origin, to: link && /^https?:$/.test(link.protocol) ? link.href : '' }
    })
    if (!/^https?:/.test(origin) || domain(origin) !== stay.home) throw new Refused('This part of the page belongs to another site. ' + stay.forPip)
    if (to && !stay.leads(to)) throw this.#blocked(window, `Blocked ${domain(to)}. ${stay.forOwner}`, `This link leads to ${domain(to)}. It was not opened. ${stay.forPip}`)
    stay.settle()
  }
  async #do(window: Window, r: Request): Promise<Partial<Reply> | void> {
    const { page } = window
    switch (r.action) {
      case 'open': {
        const to = webPage(r.url ?? '')
        if (!to) throw new Refused('Open a complete https address.')
        return this.#open(window, to)
      }
      case 'read': {
        let text = ''
        const result = await this.#step(window, 'read', site(page.url()), async () => {
          await window.quiet(300, 2000)
          text = await this.#read(window)
        })
        if (r.find && text !== pdf && text !== hiddenPdf) text = around(text, r.find)
        return { ...result, page: text.slice(0, limit), clipped: text.length > limit }
      }
      case 'look': {
        await this.#here(window)
        let image: string | undefined
        const result = await this.#step(window, 'look', site(page.url()), async () => {
          image = await this.#picture(window)
          if (!image) throw new Refused(window.session.private && await page.evaluate(() => document.contentType === 'application/pdf').catch(() => false) ? hiddenPdf : 'No picture of this page is available. Use read.')
        })
        window.session.stay.settle()
        return { ...result, image: image! }
      }
      case 'click': {
        const { element, label } = await this.#target(window, r.ref)
        await this.#acts(window, element)
        // The element can be a row with a button in its middle.
        for (const at of [element, await reached(element)]) {
          if (window.session.acts && await isSetting(at)) throw new Refused(ownerSets)
          if (!await onlyShows(at) && (window.session.acts || counts(label) || counts(await words(at)) || await sends(at))) throw new Refused(ownerSends)
        }
        return this.#act(window, () => this.#step(window, 'click', label, async () => {
          await element.click({ timeout: 5000 })
          await this.#settle(window)
        }, element))
      }
      case 'type': {
        const { element, label } = await this.#target(window, r.ref)
        if (!await isField(element, 'text')) throw new Refused(notField)
        if (await isSecret(element)) throw new Refused('Only the owner fills in passwords and codes. Name the field in request_form, or hand over for card details.')
        if (await isPersonal(element)) throw new Refused(ownerFills)
        await this.#acts(window, element)
        if (window.session.acts && await isSetting(element, true)) throw new Refused(ownerSets)
        if (r.submit && (window.session.acts || await sends(element))) throw new Refused(ownerSends)
        return this.#act(window, () => this.#step(window, 'type', label, async () => {
          await element.fill((r.text ?? '').slice(0, 10_000), { timeout: 5000 })
          if (r.submit) await element.press('Enter')
          await this.#settle(window)
        }, element))
      }
      case 'choose': {
        const { element, label } = await this.#target(window, r.ref)
        if (!await isField(element, 'list')) throw new Refused(notField)
        await this.#acts(window, element)
        if (window.session.acts && await isSetting(element, true)) throw new Refused(ownerSets)
        return this.#act(window, () => this.#step(window, 'choose', label + ' · ' + (r.text ?? ''), async () => {
          await element.selectOption({ label: r.text ?? '' }, { timeout: 5000 })
          await this.#settle(window)
        }, element))
      }
      case 'scroll':
        return this.#act(window, () => this.#step(window, 'scroll', r.direction === 'up' ? 'Up' : 'Down', async () => {
          const [width, height, isPdf] = await page.evaluate(() => [innerWidth, innerHeight, document.contentType === 'application/pdf'] as const)
          // Chromium's viewer scrolls only below the mouse, which starts over its toolbar.
          if (isPdf) await page.mouse.move(width / 2, height / 2)
          await page.mouse.wheel(0, (r.direction === 'up' ? -0.8 : 0.8) * height)
          await new Promise((done) => setTimeout(done, 300))
        }))
      case 'back': {
        const to = await window.previous(), { opener, session } = window
        if (!to && opener && session.open.has(opener) && opener.driver === 'pip') {
          session.stay.settle()
          const behind = await opener.site()
          if (session.stay.home && behind !== session.stay.home) throw new Refused(`The page behind this tab belongs to ${behind || 'another site'}. ${session.stay.forPip}`)
          const result = await this.#step(window, 'back', '', () => page.close())
          await opener.page.bringToFront().catch(() => {})
          const { url, title } = opener.state
          return { ...result, window: opener.id, url: plain(url, session.entered), title: plain(title, session.entered), ...await this.#look(opener), note: 'The new tab is closed. This is the page that opened it.' }
        }
        if (!to) throw new Refused('There is no page before this one.')
        if (session.stay.home && domain(to) !== session.stay.home) throw new Refused(`The page before this one belongs to ${domain(to)}. ${session.stay.forPip}`)
        session.stay.settle()
        return this.#act(window, () => this.#step(window, 'back', '', async () => {
          await page.goBack({ waitUntil: 'commit', timeout: 10_000 })
          await this.#settle(window)
        }))
      }
      case 'form': {
        const { element } = await this.#target(window, r.ref)
        if ((r.fields?.length ?? 0) > 20) throw new Refused('Name at most 20 fields.')
        // The owner confirms a button on this site. It must not send what they enter to another one.
        const { stay } = window.session, { origin, to } = await element.evaluate((e) => {
          const button = e as HTMLButtonElement, form = button.form ?? e.closest('form')
          const to = button.hasAttribute('formaction') ? button.formAction : form?.getAttribute('action') ?? e.closest('a[href]')?.getAttribute('href') ?? ''
          return { origin: self.origin, to: URL.canParse(to, document.baseURI) ? new URL(to, document.baseURI).href : '' }
        })
        if (stay.home && (!/^https?:/.test(origin) || !stay.asks(domain(origin)))) throw new Refused('This part of the page belongs to another site. ' + stay.forPip)
        if (/^https?:/.test(to) && !stay.leads(to) && !stay.back.includes(domain(to))) throw this.#blocked(window, `Blocked ${domain(to)}. ${stay.forOwner}`, `This button leads to ${domain(to)}. ${stay.forPip}`)
        const fields = []
        for (const ref of r.fields ?? []) fields.push((await this.#target(window, ref)).element)
        const made = await prepare(element, fields, window.turn, window.session.acts && await isSetting(element, await isField(element, 'text'))).catch(() => 'These parts don’t belong to one form. Read the page again.')
        if (typeof made === 'string') throw new Refused(made)
        // A sign-in may go back to where it came from, and the owner decides about that as well.
        const back = stay.home ? stay.back : made.form.signIn ? [...window.trail].filter((s) => s !== domain(origin)) : []
        if (back.length) made.form.summary = [...made.form.summary.slice(0, 5), 'Can go back to ' + back.slice(0, 6).join(', ')]
        const result = await this.#step(window, 'form', made.form.button, async () => {}, element)
        window.form = made
        return { ...result, form: made.form }
      }
      case 'visit': {
        const to = webPage(r.url ?? ''), { stay } = window.session
        if (!to || to.length > 2048) throw new Refused('Name a complete https address.')
        if (stay.leads(to)) throw new Refused('You can open this address yourself with navigate.')
        const { host, protocol } = new URL(to), result = await this.#step(window, 'form', 'opening ' + domain(to), async () => {})
        window.form = { to, turn: window.turn, form: {
          id: randomUUID(), site: host.replace(/^www\./, ''), secure: protocol === 'https:', button: 'Open this address', signIn: false, opens: true, fields: [], details: [{ label: 'Address', value: to }],
          summary: [`This leaves ${stay.home}. The job closes its tabs there and forgets the login.`, `What was read on ${stay.home} could be used on the new site.`],
        } }
        return { ...result, form: window.form.form }
      }
      case 'switch':
        return { ...await this.#step(window, 'switch', site(page.url()), async () => { await this.#here(window) }), ...await this.#look(window) }
      case 'close': {
        const { session } = window
        if (session.open.size < 2) throw new Refused('This is the only tab. Open another page in it instead.')
        const result = await this.#step(window, 'close', site(page.url()), () => page.close()), next = session.tab()!
        const { url, title } = next.state
        return { ...result, window: next.id, url: plain(url, session.entered), title: plain(title, session.entered), note: `Tab ${window.name} is closed. You are in ${next.name} now.` }
      }
      // The worker records here what it told the agent about the owner.
      case 'share':
        return this.#step(window, 'share', r.text ?? '', async () => {})
    }
  }
  async #read(window: Window) {
    const { page } = window
    await this.#here(window)
    if (await page.evaluate(() => document.contentType) === 'application/pdf') {
      window.session.stay.settle()
      this.#elements.set(window, new Map())
      return window.session.private ? hiddenPdf : pdf
    }
    const before = await secretValues(page)
    const text = await page.ariaSnapshot({ mode: 'ai', timeout: 10_000 })
    const after = await secretValues(page)
    // The page can have moved on meanwhile.
    await this.#here(window)
    // Pip knows what stands here from now on, so nothing moves to another site by itself.
    window.session.stay.settle()
    if (!before || !after) throw new Refused('Part of this page can’t be read safely. Try again when it has loaded.')
    // What the owner entered can stand in any field or sentence.
    const shown = contentFirst(conceal(mask(text, [...before, ...after]), window.session.entered))
    const elements = new Map<string, string>()
    for (const [, role, name, ref] of shown.matchAll(/^\s*- '?([a-z]+)(?: "((?:[^"\\]|\\.)*)")?[^\n]*?\[ref=(\w+)\]/gm))
      elements.set(ref!, name ? name.replaceAll('\\"', '"') : role!)
    this.#elements.set(window, elements)
    // Two tabs can have the same number, so each one names its tab. A page can't do that itself.
    return shown.replace(/\[ref=(?!(?:f\d+)?e\d+\])/gi, '[ref ').replace(/\[ref=((?:f\d+)?e\d+)\]/g, `[ref=${window.name}$1]`)
  }
}

/** The lines that contain the words, with their surroundings. */
export function around(text: string, words: string) {
  const lines = text.split('\n'), wanted = words.toLowerCase().trim(), keep = new Set<number>()
  lines.forEach((line, i) => {
    if (line.toLowerCase().includes(wanted)) for (let n = Math.max(0, i - 4); n <= Math.min(lines.length - 1, i + 8); n++) keep.add(n)
  })
  let before = -1
  return [...keep].sort((a, b) => a - b).map((i) => {
    const gap = before >= 0 && i > before + 1 ? '…\n' : ''
    before = i
    return gap + lines[i]
  }).join('\n') || 'Nothing on this page matches.'
}
