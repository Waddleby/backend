import type { CDPSession, Dialog, ElementHandle, Page } from 'patchright-core'
import { address, page as webPage } from './address.ts'
import { traces, type FieldKind, type Prepared, type Visit } from './form.ts'
import { keyEvent } from './keys.ts'
import { secretFields } from './secret.ts'
import { domain, Stay } from './stay.ts'
import type { Box, FromApp, FromService, Person, Step, WindowState } from './protocol.ts'

/** Someone looking at a window. */
export interface Viewer {
  tell(message: FromService): void
  /** Sends a picture. The viewer reports back once it was shown. */
  show(frame: Frame): void
  /** A picture is on its way to this viewer. */
  waiting: boolean
}
export interface Frame { data: Buffer; width: number; height: number; n: number }

/** What windows with the same cookies have in common. */
export class Session {
  /** The job of Pip it belongs to. Empty for the owner's own. */
  readonly run: string
  readonly open = new Set<Window>()
  /** The owner signed in, sent something or typed here. From then on a button could act in their name. */
  acts = false
  /** The owner had a tab of this job or filled in a form. From then on its pages can show their details. */
  private = false
  /** Keeps Pip on the site where the owner is signed in. */
  readonly stay = new Stay()
  /** The tab that Pip works in. */
  current: Window | undefined
  /** A page wanted another tab, and there were too many. */
  refused = false
  #tabs = 0
  #entered: { kind: FieldKind; value: string }[] = []
  #pattern: RegExp | undefined
  constructor(run: string) { this.run = run }
  /** A name is never used again in a job, so an old one can't mean another page. */
  name() { return this.run ? 't' + ++this.#tabs : '' }
  /** The tab with this name, or the one Pip works in. */
  tab(name = '') { return name ? [...this.open].find((w) => w.name === name) : this.current ?? [...this.open].at(-1) }
  /** Remembers what the owner entered, only to hide it from Pip. */
  enter(values: { kind: FieldKind; value: string }[]) {
    this.#entered.push(...values)
    this.#pattern = traces(this.#entered)
  }
  get entered() { return this.#pattern }
}

const fastest = 1000 / 25

export class Window {
  readonly id: string
  /** Such as t2 in a job. */
  readonly name: string
  readonly page: Page
  owner: Person
  driver: Person
  readonly session: Session
  readonly steps: Step[] = []
  readonly viewers = new Set<Viewer>()
  /** Grows when control changes, which cancels whatever Pip was doing. */
  turn = 0
  /** A form that waits for the owner. Any other action voids it. */
  form: Prepared | Visit | undefined
  /** Chrome's names for this tab and for the cookies it uses. */
  target = ''
  cookies = ''
  /** The tab with the link that opened this one. */
  opener: Window | undefined
  /** The sites that led here since Pip last opened an address. */
  readonly trail = new Set<string>()
  /** The owner clicked or typed here, or Pip gave them this tab for a step of their own. */
  touched = false
  /** The other site that this tab wanted, since Pip last heard about it. */
  stopped: string | undefined
  /** The address of a file that the page wanted to save. */
  download: string | undefined
  #title = ''
  #loading = false
  #closed = false
  #changed: () => void
  #cdp: CDPSession | undefined
  #frame: Frame | undefined
  #casting = false
  #run = 0
  #confirm: (() => void) | undefined
  #shown = 0
  #dialog: Dialog | undefined
  #select: ElementHandle<Element> | undefined

  constructor(id: string, page: Page, owner: Person, session: Session, changed: () => void) {
    this.id = id
    this.session = session
    this.name = session.name()
    session.open.add(this)
    this.page = page
    this.owner = this.driver = owner
    this.#changed = changed
  }
  get run() { return this.session.run }
  get state(): WindowState {
    const url = this.page.url()
    return { id: this.id, title: this.#title.slice(0, 200), url: webPage(url) ?? '', owner: this.owner, driver: this.driver, loading: this.#loading, ...(this.run ? { run: this.run, ...(this.session.tab() === this ? { current: true } : {}) } : {}) }
  }

  // What the page still waits for. Pictures, ads and open streams don't count.
  #pending = new Set<unknown>()
  #active = Date.now()
  /** Waits until the page has the data it asked for. A page that never rests ends the wait. */
  async quiet(rest = 500, most = 5000) {
    const from = Date.now()
    this.#active = from
    while (!this.#closed && Date.now() - from < most && (this.#pending.size || Date.now() - this.#active < rest)) await new Promise((done) => setTimeout(done, 50))
  }

  async start() {
    const { page } = this
    page.on('request', (r) => {
      if (!['document', 'script', 'stylesheet', 'xhr', 'fetch'].includes(r.resourceType())) return
      this.#pending.add(r)
      this.#active = Date.now()
      // One slow request, such as a tracker, must not hold up everything.
      setTimeout(() => this.#pending.delete(r), 4000).unref()
    })
    const ended = (r: unknown) => { if (this.#pending.delete(r)) this.#active = Date.now() }
    page.on('requestfinished', ended)
    page.on('requestfailed', ended)
    page.on('request', (r) => {
      if (!r.isNavigationRequest() || r.frame() !== page.mainFrame()) return
      this.#load(true)
      this.#passed(r.url())
    })
    page.on('download', (d) => { this.download = d.url() })
    page.on('domcontentloaded', () => this.#load(false))
    page.on('requestfailed', (r) => { if (r.isNavigationRequest() && r.frame() === page.mainFrame()) this.#load(false) })
    page.on('framenavigated', (f) => {
      if (f !== page.mainFrame()) return
      this.#load(this.#loading)
      // Another site can mean another process, and the stream doesn't always follow.
      if (this.#casting) void this.#cast()
    })
    page.on('load', () => this.#load(false))
    page.on('dialog', (d) => this.#ask(d))
    // Listening keeps Chrome from opening a file dialog that nobody can see.
    page.on('filechooser', () => this.tell({ type: 'problem', message: 'Uploading files doesn’t work yet.' }))
    this.#cdp = await page.context().newCDPSession(page)
    const { targetInfo } = await this.#cdp.send('Target.getTargetInfo')
    this.target = targetInfo.targetId
    this.cookies = targetInfo.browserContextId ?? ''
    for (const site of this.opener?.trail ?? []) this.trail.add(site)
    this.#passed(this.opener?.page.url() ?? '')
    this.#passed(page.url())
    await this.#cdp.send('Emulation.setFocusEmulationEnabled', { enabled: true })
    this.#cdp.on('Page.screencastFrame', (f) => this.#arrived(f))
    this.#title = await page.title().catch(() => '')
  }
  /** Only until a sign-in. Afterwards a page could add a site by trying to go there. */
  #passed(url: string) { if (!this.session.stay.home && /^https?:/.test(url)) this.trail.add(domain(url)) }
  /** Where Chrome would go back to. */
  async previous() {
    const { currentIndex, entries } = await this.#cdp!.send('Page.getNavigationHistory')
    const url = entries[currentIndex - 1]?.url
    return url === 'about:blank' ? undefined : url
  }
  /** The site of this tab. A page without an address of its own belongs to the page that wrote it. */
  async site() {
    const url = this.page.url()
    if (/^https?:/.test(url)) return domain(url)
    const origin = await this.page.evaluate(() => self.origin).catch(() => '')
    return /^https?:/.test(origin) ? domain(origin) : ''
  }
  /**
   * The owner is done with this tab. What they did can be a sign-in, also without
   * a password, so the job stays on the site where they leave it.
   */
  #left(closed: boolean) {
    const { session } = this, url = this.page.url(), here = /^https?:/.test(url) ? domain(url) : ''
    if (!this.run || this.driver !== 'you') return
    if (!this.touched && (closed || !session.stay.home || !here || here === session.stay.home)) return
    // The page behind a closed tab is not where the owner was. The site that knows them stays.
    if (closed && session.stay.home) {
      this.touched = false
      return
    }
    // A pop-up for a sign-in closes by itself. The page behind it is where that counts.
    const next = closed ? [this.opener, ...session.open].find((w) => w && w !== this && session.open.has(w)) : undefined
    if (next?.driver === 'you') next.touched = true
    else {
      const to = next?.page.url() ?? url
      if (!/^https?:/.test(to)) return
      session.stay.fix(domain(to), 'used')
    }
    this.touched = false
  }
  #load(loading: boolean) {
    this.#loading = loading
    this.#changed()
    void this.page.title().then((title) => {
      if (title === this.#title) return
      this.#title = title
      this.#changed()
    }, () => {})
  }
  tell(message: FromService) { for (const v of this.viewers) v.tell(message) }
  followed(next: Window) { this.tell({ type: 'opened', window: next.id }) }
  gone() {
    this.#left(true)
    this.#closed = true
    this.session.open.delete(this)
    if (this.session.current === this) this.session.current = this.opener && this.session.open.has(this.opener) ? this.opener : undefined
    this.form = undefined
    this.turn++
    this.viewers.clear()
    this.#confirm?.()
  }

  // Watching

  async watch(viewer: Viewer) {
    this.viewers.add(viewer)
    viewer.tell({ type: 'steps', window: this.id, steps: this.steps })
    // A tab behind another one is not drawn.
    await this.page.bringToFront().catch(() => {})
    if (this.#casting) {
      if (this.#frame && !viewer.waiting) this.#send(viewer)
      return
    }
    this.#casting = true
    await this.#cast()
  }
  /** Starts the stream, and again if a picture doesn't come. Chrome sends one at once, even of a still page. */
  async #cast() {
    const run = ++this.#run, before = this.#frame?.n
    for (let i = 0; i < 5 && this.#casting && run === this.#run && !this.#closed; i++) {
      this.#confirm = undefined
      await this.#cdp!.send('Page.stopScreencast').catch(() => {})
      await this.#cdp!.send('Page.startScreencast', { format: 'jpeg', quality: 72, maxWidth: 1920, maxHeight: 1920, everyNthFrame: 1 }).catch(() => {})
      for (let wait = 0; wait < 10 && this.#frame?.n === before; wait++) await new Promise((done) => setTimeout(done, 100))
      if (this.#frame?.n !== before) return
    }
  }
  async leave(viewer: Viewer) {
    if (!this.viewers.delete(viewer) || this.viewers.size || this.#closed) return
    this.#casting = false
    this.#confirm?.()
    await this.#cdp?.send('Page.stopScreencast').catch(() => {})
  }
  #arrived({ data, sessionId, metadata }: { data: string; sessionId: number; metadata: { deviceWidth: number; deviceHeight: number } }) {
    this.#frame = { data: Buffer.from(data, 'base64'), width: metadata.deviceWidth, height: metadata.deviceHeight, n: (this.#frame?.n ?? 0) + 1 }
    // Chrome sends the next picture after this. A slow connection skips pictures instead of falling behind.
    const confirm = () => {
      this.#confirm = undefined
      const wait = fastest - (Date.now() - this.#shown)
      setTimeout(() => {
        this.#shown = Date.now()
        this.#cdp?.send('Page.screencastFrameAck', { sessionId }).catch(() => {})
      }, Math.max(0, wait))
    }
    this.#confirm = confirm
    for (const v of this.viewers) if (!v.waiting) this.#send(v)
    if (!this.#casting) confirm()
  }
  #send(viewer: Viewer) {
    viewer.waiting = true
    ;(viewer as Viewer & { n?: number }).n = this.#frame!.n
    viewer.show(this.#frame!)
  }
  seen(viewer: Viewer) {
    viewer.waiting = false
    if (this.#frame && (viewer as Viewer & { n?: number }).n !== this.#frame.n) this.#send(viewer)
    this.#confirm?.()
  }

  // Control

  take() {
    if (this.driver === 'you') return
    this.driver = 'you'
    this.session.private = true
    this.form = undefined
    this.turn++
    this.#changed()
  }
  /** Hands a window back to Pip. Windows of the owner hold their logins and are never handed over. */
  give() {
    if (this.driver === 'pip' || this.owner !== 'pip') return
    this.#left(false)
    this.driver = 'pip'
    // Pip goes on where the owner was.
    this.session.current = this
    this.turn++
    this.#changed()
  }
  record(step: Omit<Step, 'window' | 'at'>) {
    const full: Step = { ...step, window: this.id, ...(this.name ? { tab: this.name } : {}), at: new Date().toISOString() }
    const last = this.steps.findIndex((s) => s.n === step.n)
    if (last < 0) this.steps.push(full)
    else this.steps[last] = full
    if (this.steps.length > 200) this.steps.shift()
    this.tell({ type: 'step', step: full })
    return full
  }

  #ask(dialog: Dialog) {
    const kind = dialog.type() as 'alert' | 'confirm' | 'prompt' | 'beforeunload'
    if (kind === 'beforeunload' || this.driver !== 'you' || !this.viewers.size) {
      void (kind === 'beforeunload' ? dialog.accept() : dialog.dismiss()).catch(() => {})
      return
    }
    this.#dialog = dialog
    dialog.page()?.once('close', () => { this.#dialog = undefined })
    this.tell({ type: 'dialog', window: this.id, kind, message: dialog.message().slice(0, 2000), value: dialog.defaultValue().slice(0, 2000) })
  }

  #turns: Promise<unknown> = Promise.resolve()
  inTurn(work: () => Promise<void>) {
    const next = this.#turns.then(work)
    this.#turns = next.catch(() => {})
    return next
  }
  async answer(accept: boolean, value?: string) {
    const dialog = this.#dialog
    this.#dialog = undefined
    await (accept ? dialog?.accept(value) : dialog?.dismiss())
  }
  /** Chrome handles input in the order it gets it. A dialog can hold up the reply, so nothing waits for that. */
  #input(method: 'Input.dispatchMouseEvent' | 'Input.dispatchKeyEvent' | 'Input.insertText', params: object) {
    this.#sent = this.#cdp!.send(method, params as never).catch(() => {})
  }
  #sent: Promise<unknown> = Promise.resolve()
  /** Lets Chrome finish what the owner typed and clicked. A dialog ends the wait. */
  async settled() {
    await Promise.race([this.#sent, new Promise((done) => setTimeout(done, 1000).unref())])
  }

  #noticeTyping() {
    if (!this.run) return
    this.session.acts = this.touched = true
  }

  /** Does what the owner asked. Messages for a window that Pip controls are dropped. */
  async act(m: FromApp, search: string) {
    if (this.driver !== 'you' || this.#dialog) return
    const { page } = this
    if (!['pointer', 'wheel', 'key', 'text'].includes(m.type)) await this.settled()
    switch (m.type) {
      case 'go': {
        const to = address(m.address, search)
        if (!to) return this.tell({ type: 'problem', message: 'Only web pages can be opened here.' })
        return this.go(to)
      }
      case 'back': return void await page.goBack({ waitUntil: 'commit' }).catch(() => {})
      case 'forward': return void await page.goForward({ waitUntil: 'commit' }).catch(() => {})
      case 'reload': return void await page.reload({ waitUntil: 'commit' }).catch(() => {})
      case 'close': return void await page.close()
      case 'pointer': {
        if (m.event === 'down') this.touched = true
        if (m.event === 'down' && await this.#dropdown(m.x, m.y)) return
        const held = m.event !== 'move'
        return this.#input('Input.dispatchMouseEvent', {
          type: m.event === 'down' ? 'mousePressed' : m.event === 'up' ? 'mouseReleased' : 'mouseMoved',
          x: m.x, y: m.y, button: held ? 'left' : 'none', clickCount: held ? Math.min(3, Math.max(1, m.clicks ?? 1)) : 0,
        })
      }
      case 'wheel': return this.#input('Input.dispatchMouseEvent', { type: 'mouseWheel', x: m.x, y: m.y, deltaX: m.dx, deltaY: m.dy })
      case 'key': {
        const event = keyEvent(m)
        if (event) this.#input('Input.dispatchKeyEvent', event)
        if (event && m.event === 'down') this.#noticeTyping()
        return
      }
      case 'text':
        this.#noticeTyping()
        return this.#input('Input.insertText', { text: m.text })
      case 'copy': {
        const text = await page.evaluate(() => {
          const e = document.activeElement
          if (e instanceof HTMLTextAreaElement || e instanceof HTMLInputElement && e.type !== 'password') return e.value.slice(e.selectionStart ?? 0, e.selectionEnd ?? 0)
          return String(getSelection() ?? '')
        }).catch(() => '')
        return void (text && this.tell({ type: 'copied', text: text.slice(0, 100_000) }))
      }
      case 'choose': {
        const select = this.#select
        this.#select = undefined
        return void await select?.selectOption({ index: m.index }).catch(() => {})
      }
    }
  }
  async go(to: string) {
    await this.page.goto(to, { waitUntil: 'commit', timeout: 30_000 }).catch((error: Error) => {
      this.#load(false)
      // A page that redirects or downloads stops the first request on purpose.
      if (/ERR_ABORTED|interrupted by another|Download is starting/.test(error.message)) return
      throw Error(/ERR_TUNNEL_CONNECTION_FAILED|ERR_NAME_NOT_RESOLVED/.test(error.message) ? 'This address isn’t on the public web, or it can’t be reached.' : 'The page didn’t open.')
    })
  }
  /** Every window has the shape of an ordinary screen, so a page looks the same to the owner and to Pip. */
  async shape(width = 1280, height = 800) {
    const cdp = this.#cdp!
    // Chrome's own toolbar takes part of the window. Its height is what the page doesn't get.
    const toolbar = () => this.page.evaluate(() => [outerWidth - innerWidth, outerHeight - innerHeight] as const)
    // A page that is just loading can't answer yet.
    let frame = await toolbar().catch(() => undefined)
    for (let i = 0; !frame && i < 20 && !this.#closed; i++) {
      await new Promise((done) => setTimeout(done, 150))
      frame = await toolbar().catch(() => undefined)
    }
    if (!frame) return
    const { windowId } = await cdp.send('Browser.getWindowForTarget')
    await cdp.send('Browser.setWindowBounds', { windowId, bounds: { width: width + frame[0], height: height + frame[1] } })
  }
  /** Chrome draws an open dropdown outside the page, so the app shows its choices instead. */
  async #dropdown(x: number, y: number) {
    const found = await this.page.evaluateHandle(([x, y]) => {
      let at: Element | null = document.elementFromPoint(x!, y!)
      while (at?.shadowRoot) {
        const inner: Element | null = at.shadowRoot.elementFromPoint(x!, y!)
        if (!inner || inner === at) break
        at = inner
      }
      return at instanceof HTMLSelectElement && !at.disabled && !at.multiple && at.size < 2 ? at : null
    }, [x, y]).catch(() => undefined)
    const select = found?.asElement() as ElementHandle<Element> | null | undefined
    if (!select) return false
    this.#select = select
    const [box, options] = await Promise.all([
      select.boundingBox(),
      select.evaluate((e) => [...(e as HTMLSelectElement).options].slice(0, 500).map((o) => ({ label: o.label.slice(0, 200), disabled: o.disabled, selected: o.selected }))),
    ])
    this.tell({ type: 'choices', window: this.id, box: (box ?? { x, y, width: 0, height: 0 }) as Box, options })
    return true
  }
}
