import { randomUUID } from 'node:crypto'
import { chromium, type Browser as Connection, type BrowserContext, type CDPSession, type Page } from 'patchright-core'
import type { Person } from './protocol.ts'
import { domain } from './stay.ts'
import { Session, Window } from './window.ts'

export interface ChromeOptions { url: string; token: string; idle: number }

/** So many tabs one job can have, and all jobs together. The first tab of a job always opens. */
export const tabsPerJob = 5, tabsInAll = 8

/** Chrome draws parts of itself as pages. They are not windows. */
const internal = (page: Page) => /^(chrome|devtools|chrome-extension|chrome-untrusted):/.test(page.url())

/** The owner's own windows share their logins. */
const mine = new Session('')

/** The connection to Chrome and its windows. It connects when someone needs it. */
export class Chrome {
  readonly windows = new Map<string, Window>()
  /** Called after anything the owner sees changed. */
  changed = () => {}
  busy = () => false
  #options: ChromeOptions
  #connecting: Promise<BrowserContext> | undefined
  #connection: Connection | undefined
  #root: CDPSession | undefined
  #anchor: Page | undefined
  #expected = false
  /** Pip's private windows, one set of cookies per run. They never hold a login of the owner. */
  #runs = new Map<string, { context: BrowserContext; session: Session; cookies?: string }>()
  #holding: Promise<unknown> | undefined
  /** New tabs that are not ready yet. */
  #arriving = new Set<Promise<unknown>>()
  #opening: Promise<unknown> = Promise.resolve()
  #used = Date.now()

  constructor(options: ChromeOptions) {
    this.#options = options
    setInterval(() => void this.#rest(), 15_000).unref()
  }
  get connected() { return !!this.#connection?.isConnected() }

  async #rest() {
    if (this.busy()) this.#used = Date.now()
    if (this.connected && Date.now() - this.#used > this.#options.idle) await this.close()
  }
  async close() {
    const connection = this.#connection
    // Chrome brings the open windows back next time. Those of Pip are done by then.
    await Promise.all([...this.#runs.values()].map((run) => run.context.close().catch(() => {})))
    this.#lost()
    await connection?.close().catch(() => {})
  }
  #lost() {
    this.#connection = this.#root = this.#anchor = this.#connecting = undefined
    for (const w of this.windows.values()) w.gone()
    this.windows.clear()
    this.#runs.clear()
    this.#holding = undefined
    this.changed()
  }

  /**
   * Asks here before any tab of a job loads a page: for a link, a form, a script,
   * a redirect and the first page of a new tab. It works on Chrome's own
   * connection, because a new tab loads before anything can listen to it.
   */
  hold() {
    return (this.#holding ??= this.#root!.send('Fetch.enable', { patterns: [{ urlPattern: '*', resourceType: 'Document', requestStage: 'Request' }, { urlPattern: '*', resourceType: 'Document', requestStage: 'Response' }] }).catch((error) => {
      this.#holding = undefined
      throw error
    }))
  }
  async #asked(root: CDPSession, e: { requestId: string; frameId: string; request: { url: string }; redirectedRequestId?: string; responseStatusCode?: number; responseErrorReason?: string }) {
    const { requestId } = e
    const allowed = !!e.responseErrorReason || await this.#may(root, e).catch(() => false)
    await root.send(allowed ? 'Fetch.continueRequest' : 'Fetch.failRequest', allowed ? { requestId } : { requestId, errorReason: 'Aborted' }).catch(() => {})
  }
  async #may(root: CDPSession, e: { frameId: string; request: { url: string }; redirectedRequestId?: string; responseStatusCode?: number }) {
    let window = [...this.windows.values()].find((w) => w.target === e.frameId), session = window?.session
    if (!window) {
      const info = await root.send('Target.getTargetInfo', { targetId: e.frameId }).then((r) => r.targetInfo, (error: Error) => {
        if (/No target with given id/.test(error.message)) return undefined
        throw error
      })
      // A frame inside a page. It has no address that the owner or Pip goes to.
      if (!info || info.type === 'iframe') return true
      session = [...this.#runs.values()].find((r) => r.cookies === info.browserContextId)?.session
      window = [...this.windows.values()].find((w) => w.target === info.openerId)
    }
    if (!session?.run || window?.driver === 'you') return true
    const { url } = e.request
    if (session.stay.allows({ url, tab: e.frameId, redirected: !!e.redirectedRequestId, status: e.responseStatusCode })) return true
    // Without a tab to blame it counts for each, so nothing passes as done that wasn't.
    for (const w of window ? [window] : session.open) w.stopped = domain(url)
    return false
  }
  /** Waits for tabs that a page has just opened. */
  async arrived() { while (this.#arriving.size) await Promise.all(this.#arriving) }

  context() {
    this.#used = Date.now()
    if (this.#connecting && this.#connection && !this.connected) this.#lost()
    return (this.#connecting ??= this.#connect().catch((error) => {
      this.#connecting = undefined
      throw error
    }))
  }
  async #connect() {
    const { url, token } = this.#options
    // The relay answers once Chrome runs. It gives up first, so its reason arrives here.
    const connection = await chromium.connectOverCDP(url, { headers: token ? { Authorization: 'Bearer ' + token } : {}, noDefaults: true, timeout: 120_000 })
    this.#connection = connection
    connection.on('disconnected', () => { if (this.#connection === connection) this.#lost() })
    const context = connection.contexts()[0]
    if (!context) throw Error('This browser has no window to use.')
    const root = this.#root = await connection.newBrowserCDPSession()
    root.on('Fetch.requestPaused', (e) => void this.#asked(root, e))
    // Chrome quits with its last window. One empty window stays and is never shown.
    const pages = context.pages().filter((p) => !internal(p))
    this.#anchor = pages.find((p) => p.url() === 'about:blank') ?? await context.newPage()
    // Windows from before belong to the owner, so Pip cannot see them.
    context.on('page', (page) => this.#arrive(page))
    await Promise.all(pages.map((page) => page === this.#anchor ? undefined : this.#returned(page)))
    return context
  }

  /** A window from before a restart. Chrome also brings back its empty ones. */
  async #returned(page: Page) {
    if (page.url() === 'about:blank') return page.close().catch(() => {})
    await this.#add(page, 'you').catch(() => {})
  }
  #arrive(page: Page, session?: Session) {
    const ready = this.#arrived(page, session).catch(() => {}).finally(() => this.#arriving.delete(ready))
    this.#arriving.add(ready)
  }
  async #arrived(page: Page, session: Session = mine) {
    if (this.#expected || internal(page)) return
    const opener = await page.opener().catch(() => null)
    if (!opener && page.url() === 'about:blank') await page.waitForURL((url) => url.href !== 'about:blank', { timeout: 3000, waitUntil: 'commit' }).catch(() => {})
    if (page.isClosed()) return
    if (!opener && !session.run && page !== this.#anchor) return this.#returned(page)
    const from = [...this.windows.values()].find((w) => w.page === opener)
    // A page could open tabs without end. While the owner has the job, they decide.
    if (session.run && from?.driver !== 'you' && this.crowded(session)) {
      session.refused = true
      return void await page.close().catch(() => {})
    }
    const added = await this.#add(page, from?.owner ?? (session.run ? 'pip' : 'you'), session, from).catch(() => undefined)
    if (from && added) {
      if (from.owner === 'pip') added.driver = from.driver
      from.followed(added)
    }
  }
  async #add(page: Page, owner: Person, session: Session = mine, opener?: Window) {
    const window = new Window(randomUUID(), page, owner, session, () => this.changed())
    window.opener = opener
    this.windows.set(window.id, window)
    page.once('close', () => {
      window.gone()
      if (this.windows.delete(window.id)) this.changed()
      // The last window of a job that is over takes its cookies with it.
      if (session.run && this.#runs.get(session.run)?.session !== session && !page.context().pages().length) void page.context().close().catch(() => {})
    })
    await window.start()
    this.changed()
    return window
  }

  /** Opens a window of the owner, separate from the others so each can be watched. */
  open(): Promise<Window> {
    return this.#one(async (context) => {
      const [page] = await Promise.all([
        context.waitForEvent('page', { timeout: 15_000, predicate: (p) => !internal(p) }),
        this.#root!.send('Target.createTarget', { url: 'about:blank', newWindow: true, width: 1280, height: 900 }),
      ])
      const window = await this.#add(page, 'you')
      await window.shape()
      return window
    })
  }
  /** Opens a window for one run of Pip. It starts signed out everywhere. */
  openRun(run: string, fresh = false): Promise<Window> {
    return this.#one(async () => {
      if (fresh || this.#runs.get(run)?.session.stay.home) await this.end(run)
      // From the first page on, because the owner can take over at any time.
      await this.hold()
      let job = this.#runs.get(run)
      if (!job) {
        // A worker that a site left behind answers for it before anything here is asked.
        const context = await this.#connection!.newContext({ viewport: null, acceptDownloads: false, serviceWorkers: 'block' })
        const session = new Session(run)
        this.#runs.set(run, job = { context, session })
        context.on('page', (page) => this.#arrive(page, session))
      }
      const window = await this.#add(await job.context.newPage(), 'pip', job.session)
      job.cookies = window.cookies
      await window.shape()
      return window
    })
  }
  /** Whether a job can't have another tab right now. */
  crowded(session: Session) {
    const jobs = [...this.windows.values()].filter((w) => w.run && w.owner === 'pip')
    return session.open.size >= tabsPerJob || jobs.length >= tabsInAll
  }
  /**
   * Opens another tab of a job, with the same cookies. It gets a window of its own
   * in Chrome, because a tab behind another one isn't drawn. Returns nothing if
   * there are too many, also when two jobs ask at once.
   */
  openTab(session: Session): Promise<Window | undefined> {
    return this.#one(async () => {
      if (this.crowded(session)) return
      const job = this.#runs.get(session.run)
      if (job?.session !== session) throw Error('This job is over.')
      await this.hold()
      const [page] = await Promise.all([
        job.context.waitForEvent('page', { timeout: 15_000, predicate: (p) => !internal(p) }),
        this.#root!.send('Target.createTarget', { url: 'about:blank', newWindow: true, width: 1280, height: 900, browserContextId: job.cookies || undefined }),
      ])
      const window = await this.#add(page, 'pip', session)
      await window.shape()
      return window
    })
  }
  /** Forgets a run with its cookies. A window that the owner took over stays theirs until they close it. */
  async end(run: string) {
    const job = this.#runs.get(run)
    if (!job) return
    // From here on nothing new can open with these cookies.
    this.#runs.delete(run)
    const windows = [...this.windows.values()].filter((w) => w.session === job.session), kept = windows.filter((w) => w.driver === 'you')
    if (!kept.length) return void await job.context.close().catch(() => {})
    for (const w of kept) w.owner = 'you'
    await Promise.all(windows.filter((w) => w.driver === 'pip').map((w) => w.page.close().catch(() => {})))
    this.changed()
  }
  #one<T extends Window | undefined>(create: (context: BrowserContext) => Promise<T>): Promise<T> {
    const next = this.#opening.then(async () => {
      const context = await this.context()
      if (this.windows.size >= 12) throw Error('Close a window first. Twelve are open.')
      this.#expected = true
      try {
        return await create(context)
      } finally {
        this.#expected = false
      }
    })
    this.#opening = next.catch(() => {})
    return next
  }
}
