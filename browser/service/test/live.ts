// Runs against a real Chrome. Start it with sh browser/service/test/live.sh.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { after, before, test } from 'node:test'
import { WebSocket } from 'ws'
import type { FromApp, FromService, Step, WindowState } from '../src/protocol.ts'

const headers = { Authorization: 'Bearer ' + readFileSync('/run/secrets/browser_token', 'utf8').trim() }
const sleep = (ms: number) => new Promise((done) => setTimeout(done, ms))
async function until<T>(what: string, check: () => T | undefined | false | Promise<T | undefined | false>, ms = 10_000): Promise<T> {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(40)) {
    const found = await check()
    if (found) return found
  }
  throw Error('Waited too long: ' + what)
}
class Owner {
  windows: WindowState[] = []
  got: FromService[] = []
  frames: { at: number; width: number; height: number; size: number }[] = []
  #ws = new WebSocket('ws://browser-control:9400/v1/live', { headers })
  slow = 0
  ready = new Promise((done, fail) => { this.#ws.once('open', done); this.#ws.once('error', fail) })
  constructor() {
    this.#ws.on('message', (data: Buffer, binary) => {
      if (binary) {
        this.frames.push({ at: Date.now(), width: data.readUInt16BE(0), height: data.readUInt16BE(2), size: data.length })
        setTimeout(() => this.send({ type: 'seen' }), this.slow)
        return
      }
      const m = JSON.parse(String(data)) as FromService
      this.got.push(m)
      if (m.type === 'state') this.windows = m.windows
    })
  }
  send(...messages: FromApp[]) { for (const m of messages) if (this.#ws.readyState === 1) this.#ws.send(JSON.stringify(m)) }
  last<K extends FromService['type']>(type: K) { return this.got.findLast((m) => m.type === type) as Extract<FromService, { type: K }> | undefined }
  window(id: string) { return this.windows.find((w) => w.id === id) }
  async open(address: string) {
    this.got = this.got.filter((m) => m.type !== 'opened' && m.type !== 'problem')
    this.send({ type: 'open', address })
    const { window } = await until('a new window', () => {
      const failed = this.last('problem')
      if (failed) throw Error(failed.message)
      return this.last('opened')
    }, 15_000)
    this.send({ type: 'watch', window })
    await until(address, () => this.window(window)?.url.startsWith(address) && !this.window(window)?.loading)
    return window
  }
  click(x: number, y: number) { this.send({ type: 'pointer', event: 'move', x, y }, { type: 'pointer', event: 'down', x, y }, { type: 'pointer', event: 'up', x, y }) }
  type(text: string) { for (const key of text) this.send({ type: 'key', event: 'down', key, code: '' }, { type: 'key', event: 'up', key, code: '' }) }
  /** A person clicks what they see, so wait until the page is there. */
  async see(id: string, title: string) {
    await until(title, () => this.window(id)?.title === title && !this.window(id)?.loading)
    await sleep(300)
  }
  close() { this.#ws.close() }
}
const run = (n: number) => `${n}1111111-1111-4111-8111-111111111111`
interface Answer { open: boolean; driver: string; asks?: string; private?: boolean; form?: any; step?: Step; picture?: string; status: number; window: string; page: string; image: string; url: string; title: string; error: string; note?: string; tabs?: { tab: string; url: string; title: string; current?: boolean }[]; pages?: { tab?: string; url: string; title?: string; page?: string; clipped?: boolean; problem?: string }[]; steps?: { url: string; step: Step; picture?: string }[] }
async function pip(body: object): Promise<Answer> {
  const r = await fetch('http://browser-control:9400/v1/agent', { method: 'POST', headers, body: JSON.stringify({ run: run(1), ...body }) })
  return { status: r.status, ...(await r.json() as Omit<Answer, 'status'>) }
}
const ref = (page: string, name: string, role = '') => page.split('\n').find((l) => l.includes(`${role}"${name}"`))?.match(/\[ref=(\w+)\]/)?.[1] ?? assert.fail('No ' + name + ' in\n' + page)
/** The words next to a field, which have a reference of their own. */
const beside = (page: string, name: string) => page.match(RegExp(`generic \\[ref=(\\w+)\\][^\\n]*: ${name}\\n`))?.[1] ?? assert.fail('No label ' + name + ' in\n' + page)

let owner: Owner
before(async () => {
  owner = new Owner()
  await owner.ready
})
after(() => owner.close())

test('the service needs its token and refuses web pages', async () => {
  for (const h of [{}, { Authorization: 'Bearer nope' }, { ...headers, Origin: 'http://lago.test' }])
    await assert.rejects(new Promise((done, fail) => new WebSocket('ws://browser-control:9400/v1/live', { headers: h }).once('open', done).once('error', fail)))
})

test('the owner browses, types and answers dialogs', async () => {
  const id = await owner.open('http://lago.test/')
  assert.equal((await until('a title', () => owner.window(id)?.title === 'Lago' && owner.window(id)))!.owner, 'you')
  await until('a picture', () => owner.frames.length)
  await until('the standard shape', () => owner.frames.at(-1)?.width === 1280 && owner.frames.at(-1)?.height === 800)
  owner.send({ type: 'go', address: 'http://lago.test/reserve' })
  await owner.see(id, 'Reserve')
  owner.click(280, 115)
  owner.type('Nora')
  owner.send({ type: 'key', event: 'down', key: 'a', code: 'KeyA', command: true }, { type: 'copy' })
  assert.equal((await until('copied text', () => owner.last('copied'))).text, 'Nora')
  // An open dropdown is not part of the page, so its choices arrive as a message.
  owner.click(280, 165)
  const choices = await until('choices', () => owner.last('choices'))
  assert.deepEqual(choices.options.map((o) => o.label), ['1', '2', '3'])
  owner.send({ type: 'choose', index: 1 })
  owner.click(280, 115)
  owner.send({ type: 'key', event: 'down', key: 'Enter', code: 'Enter' })
  await until('the result', () => owner.window(id)?.title === 'Done')
  assert.match(owner.window(id)!.url, /name=Nora&guests=2/)
  owner.send({ type: 'back' })
  await until('the form again', () => owner.window(id)?.title === 'Reserve')
  owner.send({ type: 'go', address: 'http://lago.test/' })
  await owner.see(id, 'Lago')
  // Hours is the first button. Tab to it like someone with a keyboard.
  for (let i = 0; i < 3; i++) owner.send({ type: 'key', event: 'down', key: 'Tab', code: 'Tab' }, { type: 'key', event: 'up', key: 'Tab', code: 'Tab' })
  owner.send({ type: 'key', event: 'down', key: 'Enter', code: 'Enter' }, { type: 'key', event: 'up', key: 'Enter', code: 'Enter' })
  assert.equal((await until('the dialog', () => owner.last('dialog'))).message, 'We close at ten.')
  owner.send({ type: 'answer', accept: true })
  const read = await pip({ action: 'read', window: id })
  assert.equal(read.status, 409)
  owner.send({ type: 'close' })
  await until('the window to close', () => !owner.window(id))
})

test('private addresses and local files stay closed', async () => {
  const id = await owner.open('http://lago.test/')
  owner.got = []
  owner.send({ type: 'go', address: 'file:///etc/passwd' })
  assert.match((await until('a refusal', () => owner.last('problem'))).message, /web pages/)
  owner.got = []
  owner.send({ type: 'go', address: 'https://192.168.1.1/' })
  assert.match((await until('a refusal', () => owner.last('problem'))).message, /public web/)
  assert.equal((await pip({ action: 'open', url: 'file:///etc/passwd' })).status, 409)
  owner.send({ type: 'watch', window: id }, { type: 'close' })
})

test('Pip works in view, and stops when the owner takes over', async () => {
  const opened = await pip({ action: 'open', url: 'http://lago.test/' }), id = opened.window
  assert.equal(opened.title, 'Lago')
  owner.send({ type: 'watch', window: id })
  await until('steps', () => owner.last('steps')?.window === id)
  let { page } = await pip({ action: 'read', window: id })
  await pip({ action: 'click', window: id, ref: ref(page, 'Reserve a table') })
  const clicks = owner.got.filter((m) => m.type === 'step' && m.step.kind === 'click').map((m) => (m as { step: Step }).step)
  assert.deepEqual(clicks.map((s) => [s.state, s.label]), [['doing', 'Reserve a table'], ['done', 'Reserve a table']])
  assert.ok(clicks[0]!.box!.width > 50)
  assert.equal((await pip({ action: 'click', window: id, ref: ref(page, 'Hours') })).status, 409, 'a reference from an older page')

  // The owner has a look and hands it back.
  owner.send({ type: 'take' })
  await until('control', () => owner.window(id)?.driver === 'you')
  for (const action of ['read', 'look', 'back']) assert.match((await pip({ action, window: id })).error, /owner controls/)
  assert.equal((await pip({ action: 'status' })).driver, 'you')
  owner.click(280, 115)
  owner.type('Nora')
  owner.send({ type: 'give' })
  await until('control back', () => owner.window(id)?.driver === 'pip')
  page = (await pip({ action: 'read', window: id })).page
  assert.match(page, /Name.*Nora/, 'what the owner typed before handing back')
  assert.match((await pip({ action: 'type', window: id, ref: ref(page, 'Password'), text: 'x' })).error, /Only the owner/)
  assert.ok((await pip({ action: 'look', window: id })).image.length > 5000)
  await pip({ action: 'choose', window: id, ref: ref(page, 'Guests'), text: '3' })
  assert.match((await pip({ action: 'click', window: id, ref: ref(page, 'Reserve now') })).error, /confirm/, 'the owner typed here')
  const asked = (await pip({ action: 'form', window: id, ref: ref(page, 'Reserve now'), fields: [] })).form
  assert.deepEqual(asked.details.map((d: any) => d.label + ' ' + d.value), ['Name Nora', 'Guests 3'])
  assert.equal((await form({ form: asked.id, values: {} })).state, 'sent')
  // Taking over in the middle of an action hides its result.
  page = (await pip({ action: 'open', window: id, url: 'http://lago.test/' }), await pip({ action: 'read', window: id })).page
  const late = pip({ action: 'click', window: id, ref: ref(page, 'Reserve a table') })
  await sleep(120)
  owner.send({ type: 'take' })
  assert.match((await late).error, /owner controls/)
  assert.equal(owner.window(id)!.url, 'http://lago.test/', 'the click was not sent')
  owner.send({ type: 'close' })
  await until('the window to close', () => !owner.window(id))
})

test('Pip starts signed out, and what it does stays apart from the owner', async () => {
  const mine = await owner.open('http://lago.test/in')
  owner.send({ type: 'go', address: 'http://lago.test/who' })
  await owner.see(mine, 'Who')
  const seen = await pip({ action: 'open', url: 'http://lago.test/who', run: run(2) })
  assert.match(seen.page, /Hello stranger/)
  assert.ok(seen.picture && seen.step?.kind === 'open')
  // Another run finds neither the window nor its cookies.
  await pip({ action: 'open', url: 'http://lago.test/in', run: run(2) })
  assert.equal((await pip({ action: 'read', window: seen.window, run: run(3) })).status, 409)
  assert.match((await pip({ action: 'open', url: 'http://lago.test/who', run: run(3) })).page, /Hello stranger/)
  await pip({ action: 'end', run: run(2) })
  assert.match((await pip({ action: 'open', url: 'http://lago.test/who', run: run(2) })).page, /Hello stranger/, 'forgotten after the run')
  for (const n of [2, 3]) await pip({ action: 'end', run: run(n) })
  assert.equal((await pip({ action: 'status', run: run(2) })).open, false)
  owner.send({ type: 'watch', window: mine }, { type: 'close' })
})

test('Pip waits for results that load late, but not for a request without an answer', async () => {
  const from = Date.now(), { page, step, picture } = await pip({ action: 'open', url: 'http://lago.test/shop' }), took = Date.now() - from
  assert.match(page, /Cable, 5 m/)
  assert.ok(step?.state === 'done' && picture)
  assert.ok(took > 1800 && took < 8000, `took ${took} ms`)
  assert.ok((await pip({ action: 'read' })).picture, 'a read page has a picture too')
  await pip({ action: 'end' })
})

test('Pip searches, but only the owner sends contact details', async () => {
  const go = (path: string) => pip({ action: 'open', url: 'http://lago.test' + path })
  let { page } = await go('/trip')
  await pip({ action: 'type', ref: ref(page, 'Guests'), text: '2' })
  const found = await pip({ action: 'click', ref: ref(page, 'Search trips') })
  assert.equal(found.title, 'Done', found.error)
  assert.match(found.page, /Guests: 2/)
  page = (await go('/contact')).page
  assert.match((await pip({ action: 'type', ref: ref(page, 'Email'), text: 'nora@lago.test' })).error, /Only the owner fills/)
  for (const body of [{ action: 'click', ref: ref(page, 'Go') }, { action: 'type', ref: ref(page, 'Topic'), text: 'Hi', submit: true }])
    assert.match((await pip(body)).error, /confirm|Only the owner/)
  assert.equal((await pip({ action: 'click', ref: ref(page, 'More') })).status, 200, 'opening a list is fine')
  assert.equal((await pip({ action: 'click', ref: ref(page, 'Menu') })).title, 'Menu', 'so is a link')
  page = (await go('/loose')).page
  assert.match((await pip({ action: 'type', ref: ref(page, 'Message'), text: 'Hello' })).error, /Only the owner fills/)
  assert.equal((await pip({ action: 'read' })).title, 'Loose')
  // Nothing but its words says what a button with a script does.
  page = (await go('/manage')).page
  for (const name of ['Cancel appointment', 'Termin absagen']) assert.match((await pip({ action: 'click', ref: ref(page, name) })).error, /confirm/)
  assert.match((await pip({ action: 'click', ref: ref(page, 'Other times') })).page, /Saturday, 9:00/, 'and the rest stays free')
  page = (await go('/manage')).page
  const { form: cancel } = await pip({ action: 'form', ref: ref(page, 'Cancel appointment'), fields: [] })
  assert.deepEqual([cancel.button, cancel.fields], ['Cancel appointment', []])
  assert.equal((await form({ form: cancel.id, values: {} })).state, 'sent')
  assert.match((await pip({ action: 'read' })).page, /Cancelled/)
  // The owner has just sent something in that job, so every button would ask.
  await pip({ action: 'end' })
  // A form without an address says nothing about what its script does.
  page = (await go('/scripts')).page
  await pip({ action: 'type', ref: ref(page, 'To'), text: 'Oslo' })
  assert.match((await pip({ action: 'click', ref: ref(page, 'Search flights') })).page, /Found Oslo/)
  assert.match((await pip({ action: 'type', ref: ref(page, 'To'), text: 'Rome', submit: true })).page, /Found Rome/)
  // An icon as the button, or none. Their field says that they search.
  assert.match((await pip({ action: 'type', ref: ref(page, 'Products'), text: 'Lamp', submit: true })).page, /Icon Lamp/)
  assert.match((await pip({ action: 'type', ref: ref(page, 'Search the shop'), text: 'Rug', submit: true })).page, /Enter Rug/)
  // Chrome's driver would follow the label to the field.
  assert.match((await pip({ action: 'type', ref: beside(page, 'Phone'), text: '079 555 01 23' })).error, /isn’t the field itself/)
  for (const body of [{ action: 'click', ref: ref(page, 'Continue') }, { action: 'type', ref: ref(page, 'Seats'), text: '2', submit: true }])
    assert.match((await pip(body)).error, /confirm/)
  await pip({ action: 'end' })
})

const form = async (body: { form: string; values: object; run?: string }) => (await fetch('http://browser-control:9400/v1/form', { method: 'POST', headers, body: JSON.stringify({ run: run(1), ...body }) })).json() as Promise<{ state: string; message?: string; step?: Step; picture?: string }>
const received = async () => Number((await pip({ action: 'open', url: 'http://demo.test/received', run: run(7) })).page.match(/(\d+) submissions/)?.[1])

test('the owner fills in and confirms a reservation, and Pip never sees the details', async () => {
  const go = (body: object) => pip(body)
  let { page } = await go({ action: 'open', url: 'http://demo.test/reserve' })
  await go({ action: 'type', ref: ref(page, 'Date'), text: '2031-05-09' })
  await go({ action: 'choose', ref: ref(page, 'Guests'), text: '2' })
  page = (await go({ action: 'click', ref: ref(page, '19:00') })).page
  for (const name of ['First and last name', 'Email', 'Wishes']) assert.match((await go({ action: 'type', ref: ref(page, name), text: 'Mia' })).error, /Only the owner fills/)
  assert.match((await go({ action: 'click', ref: ref(page, 'Reserve now') })).error, /confirm/, 'also without any details')
  // Pip names three of six, in the wrong order. The owner gets all of them, as on the page.
  const names = ['I accept the house rules', 'Email', 'First and last name']
  const asked = await go({ action: 'form', ref: ref(page, 'Reserve now'), fields: names.map((n) => ref(page, n)) })
  assert.equal(asked.status, 200, asked.error)
  assert.deepEqual([asked.form.site, asked.form.button, asked.form.signIn, asked.form.secure], ['demo.test', 'Reserve now', false, false])
  assert.deepEqual(asked.form.fields.map((f: any) => [f.label, f.kind, f.required]), [['First and last name', 'text', true], ['Email', 'email', true], ['Where we can reach you', 'text', true], ['Occasion', 'choice', false], ['Wishes', 'area', false], ['I accept the house rules', 'check', true]])
  assert.deepEqual(asked.form.details, [{ label: 'Date', value: '2031-05-09' }, { label: 'Guests', value: '2' }, { label: 'Time', value: '19:00' }])
  assert.deepEqual(asked.form.summary, ['Table for 2 on 2031-05-09 at 19:00. Free of charge.'], 'without the countdown')
  assert.equal((await pip({ action: 'status' })).asks, asked.form.id)
  const before = await received()
  const values = { f1: 'Nora Keller', f2: 'nora.keller@lago.test', f3: '+41 79 555 01 23', f4: 'Birthday', f5: 'A quiet corner', f6: 'yes' }
  assert.equal((await form({ form: run(9), values })).state, 'gone')
  assert.match((await form({ form: asked.form.id, values: { ...values, f2: '' } })).message!, /Email.*missing/)
  assert.match((await form({ form: asked.form.id, values: { ...values, f9: 'x' } })).message!, /isn’t the form/)
  await sleep(1500) // The countdown on the page goes on and doesn't matter.
  // Two devices confirm at the same time.
  const both = await Promise.all([form({ form: asked.form.id, values }), form({ form: asked.form.id, values })])
  assert.deepEqual(both.map((b) => b.state).sort(), ['gone', 'sent'])
  assert.ok(both.every((b) => !/Nora|Keller|555|lago\.test/.test(JSON.stringify({ ...b, picture: '' }))))
  const result = await pip({ action: 'read' })
  assert.match(result.page, /reserved/)
  assert.match(result.page, /LAGO-2041/)
  assert.doesNotMatch(result.page + result.title + result.url, /Nora|Keller|555 01 23|nora\.keller/i)
  assert.match(result.page, /\[hidden\]/)
  assert.equal(await received(), before + 1, 'sent once')
  // The site repeats everything on another page. That is hidden too, also without the spaces.
  const log = await pip({ action: 'open', url: 'http://demo.test/received' })
  assert.doesNotMatch(log.page, /Nora|Keller|555 01 23|nora\.keller|quiet corner/i)
  assert.ok(log.picture)
  if (process.env.SHOTS) (await import('node:fs')).writeFileSync(process.env.SHOTS + '/hidden.jpg', Buffer.from(log.picture!, 'base64'))
  await pip({ action: 'end', run: run(7) })
  await pip({ action: 'end' })
})

test('nothing is sent if the page changes after the owner looked', async () => {
  const { page } = await pip({ action: 'open', url: 'http://demo.test/changing?after=6' }), before = await received()
  const { form: asked, error } = await pip({ action: 'form', ref: ref(page, 'Take this table'), fields: [ref(page, 'Name')] })
  assert.ok(asked, error)
  await sleep(6000)
  assert.equal((await form({ form: asked.id, values: { f1: 'Nora' } })).state, 'changed')
  assert.equal((await form({ form: asked.id, values: { f1: 'Nora' } })).state, 'gone')
  assert.equal(await received(), before)
  // Whatever Pip does next, or a takeover, voids a form as well.
  const again = (await pip({ action: 'form', ref: ref((await pip({ action: 'read' })).page, 'Take this table'), fields: [] })).form
  assert.ok(again)
  await pip({ action: 'scroll', direction: 'down' })
  assert.equal((await form({ form: again.id, values: {} })).state, 'gone')
  for (const n of [1, 7]) await pip({ action: 'end', run: run(n) })
})

test('Pip can’t give away details on its own', async () => {
  const { page } = await pip({ action: 'open', url: 'http://demo.test/trick' })
  for (const name of ['Phone', 'Home address']) assert.match((await pip({ action: 'type', ref: ref(page, name), text: '079 555 01 23' })).error, /Only the owner fills/)
  // Leaving a field out is not for Pip to decide either.
  const { form: asked } = await pip({ action: 'form', ref: ref(page, 'Join'), fields: [] })
  assert.deepEqual(asked.fields.map((f: any) => [f.label, f.required]), [['Phone', false], ['Home address', false]])
  await pip({ action: 'end' })
})

test('several jobs work at the same time, each in a window of its own', async () => {
  const jobs = [4, 5, 6], open = async (n: number) => {
    let { page } = await pip({ action: 'open', url: 'http://demo.test/reserve', run: run(n) })
    await pip({ action: 'type', ref: ref(page, 'Date'), text: `2031-05-0${n}`, run: run(n) })
    page = (await pip({ action: 'click', ref: ref(page, '19:00'), run: run(n) })).page
    return (await pip({ action: 'form', ref: ref(page, 'Reserve now'), fields: [], run: run(n) })).form
  }
  const forms = await Promise.all(jobs.map(open))
  assert.deepEqual(forms.map((f) => f.details[0].value), jobs.map((n) => `2031-05-0${n}`))
  const values = { f1: 'Nora', f2: 'n@lago.test', f3: '1', f6: 'yes' }
  const sent = await Promise.all(jobs.map((n, i) => form({ run: run(n), form: forms[i].id, values })))
  assert.deepEqual(sent.map((s) => s.state), ['sent', 'sent', 'sent'])
  for (const n of jobs) assert.match((await pip({ action: 'read', run: run(n) })).page, RegExp(`2031-05-0${n} at 19:00`))
  await Promise.all(jobs.map((n) => pip({ action: 'end', run: run(n) })))
})

test('after a sign-in every button needs the owner, and Pip stays on that site', async () => {
  let { page } = await pip({ action: 'open', url: 'http://demo.test/account' })
  assert.match((await pip({ action: 'type', ref: ref(page, 'Password'), text: 'x' })).error, /Only the owner/)
  let login = (await pip({ action: 'form', ref: ref(page, 'Sign in', 'button '), fields: [ref(page, 'Email'), ref(page, 'Password')] })).form
  assert.match((await pip({ action: 'form', ref: ref(page, 'Sign in', 'heading '), fields: [] })).error, /must be the button/)
  assert.equal((await form({ form: login.id, values: { f1: 'a@b.test', f2: 'x' } })).state, 'gone', 'a newer request voids it')
  login = (await pip({ action: 'form', ref: ref(page, 'Sign in', 'button '), fields: [ref(page, 'Email'), ref(page, 'Password')] })).form
  assert.deepEqual([login.signIn, ...login.fields.map((f: any) => f.kind)], [true, 'email', 'password'])
  assert.equal((await form({ form: login.id, values: { f1: 'nora@lago.test', f2: 'hunter2hunter2' } })).state, 'sent')
  page = (await pip({ action: 'read' })).page
  const code = (await pip({ action: 'form', ref: ref(page, 'Continue'), fields: [ref(page, 'Digit 1'), ref(page, 'Digit 2')] })).form
  assert.deepEqual(code.fields.map((f: any) => [f.label, f.kind, f.required]), [['Code, 6 digits', 'code', true]], 'one field for six boxes')
  assert.equal((await form({ form: code.id, values: { f1: '246 810' } })).state, 'sent')
  page = (await pip({ action: 'read' })).page
  assert.match(page, /Welcome, \[hidden\]/)
  assert.match((await pip({ action: 'click', ref: ref(page, 'Cancel this reservation') })).error, /confirm/)
  assert.match((await pip({ action: 'open', url: 'http://lago.test/?q=secret' })).error, /signed in to demo\.test/)
  assert.equal((await pip({ action: 'click', ref: ref(page, 'Home') })).status, 200, 'a link is fine')
  page = (await pip({ action: 'open', url: 'http://demo.test/account' })).page
  const cancel = (await pip({ action: 'form', ref: ref(page, 'Cancel this reservation'), fields: [] })).form
  assert.deepEqual([cancel.button, cancel.fields, cancel.summary], ['Cancel this reservation', [], ['Friday, 19:00, table for 2, reference LAGO-2041']])
  assert.equal((await form({ form: cancel.id, values: {} })).state, 'sent')
  assert.match((await pip({ action: 'read' })).page, /no reservations/)
  await pip({ action: 'end' })
  // The next job knows nothing of it.
  assert.match((await pip({ action: 'open', url: 'http://demo.test/account' })).page, /Any email/)
  await pip({ action: 'end' })
})

/** Opens a site and lets the owner sign in there. Returns the first page afterwards. */
async function signIn(url: string, link = '') {
  let { page } = await pip({ action: 'open', url })
  if (link) page = (await pip({ action: 'click', ref: ref(page, link) })).page
  const field = page.includes('"Password"') ? 'Password' : 'Sign-in code', { form: login, error } = await pip({ action: 'form', ref: ref(page, 'Sign in', 'button '), fields: [ref(page, field)] })
  assert.ok(login, error)
  const { state } = await form({ form: login.id, values: { f1: 'hunter2' } })
  return { state, ...await pip({ action: 'read' }) }
}
const heard = async () => (await pip({ action: 'open', url: 'http://lago.test/heard', run: run(8) })).page.match(/Heard: ([^"]*)/)![1]!.trim()

test('after a sign-in a setting that can save by itself needs the owner', async () => {
  let { page } = await pip({ action: 'open', url: 'http://lago.test/settings' })
  assert.match((await pip({ action: 'click', ref: ref(page, 'Newsletter') })).page, /Saved newsletter true/, 'nobody is signed in')
  await pip({ action: 'end' })
  await signIn('http://lago.test/signin')
  page = (await pip({ action: 'open', url: 'http://lago.test/settings' })).page
  const ask = [['click', 'Newsletter'], ['click', 'Share my data', 'checkbox '], ['click', 'Yes', 'radio '], ['choose', 'Language', 'combobox '], ['type', 'Alert below'], ['click', 'Card'], ['click', 'Volume'], ['type', 'Research interests'], ['type', 'Nom à afficher'], ['type', 'Preise bis']]
  for (const [action, name, role] of ask) assert.match((await pip({ action, ref: ref(page, name!, role), text: 'Deutsch' })).error, /confirm/, name)
  assert.match((await pip({ action: 'choose', ref: beside(page, 'Language'), text: 'Deutsch' })).error, /isn’t the field itself/)
  assert.match((await pip({ action: 'read' })).page, /Nothing saved/)
  // A list that only opens, a search, and fields that wait for a button stay free.
  for (const [action, name, text] of [['click', 'More'], ['type', 'Search settings', 'mail'], ['type', 'Rechercher', 'mail'], ['type', 'Jobs', 'mail'], ['click', 'Window seat'], ['choose', 'Guests', '2'], ['type', 'Row', '4']])
    assert.equal((await pip({ action, ref: ref(page, name!), text })).status, 200, name)
  const confirm = async (name: string, button: string, value: string, saved: RegExp, given = '') => {
    const { form: asked, error } = await pip({ action: 'form', ref: ref(page, name), fields: [] })
    assert.ok(asked, error)
    assert.deepEqual([asked.button, asked.details], [button, [{ label: button.replace(/^.*?: /, ''), value }]])
    assert.equal(asked.fields.length, given ? 1 : 0)
    assert.ok(asked.summary.includes('Total CHF 240.00') && !asked.summary.join().includes('2026'), 'a total also counts in a footer, a copyright never')
    assert.equal((await form({ form: asked.id, values: given ? { f1: given } : {} })).state, 'sent')
    page = (await pip({ action: 'read' })).page
    assert.match(page, saved)
  }
  await confirm('Newsletter', 'Turn on: Settings · Newsletter', 'Off → On', /Saved newsletter true/)
  await confirm('Newsletter', 'Turn off: Settings · Newsletter', 'On → Off', /Saved newsletter false/)
  await confirm('Share my data', 'Turn off: Settings · Share my data', 'On → Off', /Saved sharing false/)
  await confirm('Yes', 'Choose: Show my name? · Yes', 'No → Yes', /Saved name shown/)
  await confirm('Language', 'Change: Settings · Language', 'Now: English', /Saved language Deutsch/, 'Deutsch')
  await confirm('Alert below', 'Change: Settings · Alert below', 'Now: 10', /Saved alert \[hidden\]/, '20')
  await pip({ action: 'end' })
})

test('after a sign-in nothing leads to another site, and nothing arrives there', async () => {
  await pip({ action: 'open', url: 'http://other.test/menu' })
  await heard()
  let now: { page: string; title: string } = await signIn('http://lago.test/signin')
  for (const name of ['Offers', 'Partners', 'Redirect', 'Redirect tab', 'Script', 'Blank', 'Post']) {
    const left = await pip({ action: 'click', ref: ref(now.page, name) })
    assert.equal(left.status, 409, name)
    assert.match(left.error, /other\.test.*signed in to lago\.test/, name)
    assert.deepEqual([left.step?.kind, left.step?.label], ['block', 'Blocked other.test. You’re signed in to lago.test'], name)
    now = await pip({ action: 'read' })
    assert.equal(now.title, 'Member', name + ' leaves the page as it was')
  }
  assert.match((await pip({ action: 'form', ref: ref(now.page, 'Pay elsewhere'), fields: [] })).error, /leads to other\.test/)
  assert.match((await pip({ action: 'click', ref: ref(now.page, 'Inside') })).error, /belongs to another site/)
  assert.equal((await pip({ action: 'click', ref: ref(now.page, 'Menu') })).title, 'Menu', 'a link on the site is fine')
  // The page from before the sign-in would come back without a request.
  let back = await pip({ action: 'back' })
  for (let i = 0; i < 4 && back.status === 200; i++) back = await pip({ action: 'back' })
  assert.match(back.error, /belongs to other\.test/)
  assert.equal(await heard(), 'nothing')
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('a sign-in service sends the job back to where it came from', async () => {
  await heard()
  const back = await signIn('http://partner.test/sso', 'Sign in with ID')
  assert.deepEqual([back.state, back.title, back.url], ['sent', 'Member', 'http://partner.test/member'])
  assert.match((await pip({ action: 'open', url: 'http://id.test/signin' })).error, /signed in to partner\.test/)
  await pip({ action: 'end' })
  // This one ends somewhere else. The job stays there, and can't come back with what it reads.
  const lost = await signIn('http://lost.test/signin')
  assert.equal(lost.title, 'Menu')
  assert.match((await pip({ action: 'open', url: 'http://lost.test/member' })).error, /signed in to other\.test/)
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('what Pip read after a sign-in never goes back to the page that led there', async () => {
  await heard()
  // The shop signs in with a plain code field and without loading a page. The blog waits behind it.
  let { page } = await pip({ action: 'open', url: 'http://blog.test/blog' })
  page = (await pip({ action: 'click', ref: ref(page, 'Shop') })).page
  let ask = (await pip({ action: 'form', ref: ref(page, 'Sign in'), fields: [ref(page, 'Sign-in code')] })).form
  assert.equal(ask.signIn, false, 'nothing says that this is a sign-in')
  await form({ form: ask.id, values: { f1: '1234' } })
  assert.match((await pip({ action: 'read' })).page, /4711/)
  assert.match((await pip({ action: 'back' })).error, /belongs to blog\.test.*filled in a form on shop\.test/)
  assert.match((await pip({ action: 'open', url: 'http://blog.test/search?q=4711' })).error, /stay there/)
  await pip({ action: 'end' })
  // A page that kept a handle on the tab moves it later.
  const blog = await pip({ action: 'open', url: 'http://blog.test/blog' })
  const shop = await pip({ action: 'click', ref: ref(blog.page, 'Shop with a handle') })
  ask = (await pip({ action: 'form', ref: ref(shop.page, 'Sign in'), fields: [ref(shop.page, 'Sign-in code')] })).form
  await form({ form: ask.id, values: { f1: '1234' } })
  assert.match((await pip({ action: 'read', window: shop.window })).page, /4711/)
  owner.send({ type: 'watch', window: blog.window }, { type: 'take' }, { type: 'go', address: 'http://blog.test/blog#go' })
  await sleep(1200)
  assert.equal(await heard(), 'nothing')
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
  owner.send({ type: 'watch', window: blog.window }, { type: 'close' })
  await until('the blog to close', () => !owner.window(blog.window))
})

test('a job goes on where the owner hands it back, and the lock holds from that moment', async () => {
  await heard()
  const { window: id } = await pip({ action: 'open', url: 'http://lago.test/timer' })
  const use = async () => {
    owner.send({ type: 'watch', window: id }, { type: 'take' })
    await until('control', () => owner.window(id)?.driver === 'you')
  }
  const give = async () => {
    owner.send({ type: 'give' })
    await until('Pip to have it', () => owner.window(id)?.driver === 'pip')
  }
  await use()
  await sleep(300)
  owner.click(280, 115)
  await sleep(200)
  await give()
  // The page leaves by itself before Pip does anything.
  await sleep(2000)
  assert.equal(owner.window(id)?.title, 'Timer')
  assert.equal(await heard(), 'nothing')
  assert.match((await pip({ action: 'open', url: 'http://other.test/menu' })).error, /used lago\.test themselves/)
  // The owner goes on somewhere else and hands that back.
  await use()
  owner.send({ type: 'go', address: 'http://second.test/menu' })
  await until('the other shop', () => /second/.test(owner.window(id)?.url ?? '') && !owner.window(id)?.loading)
  await give()
  assert.match((await pip({ action: 'read' })).page, /Perch/)
  assert.match((await pip({ action: 'open', url: 'http://lago.test/' })).error, /used second\.test themselves/)
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('Pip asks for another site, and the owner allows one exact address without the login', async () => {
  await heard()
  const member = await signIn('http://lago.test/signin')
  assert.match((await pip({ action: 'visit', url: 'http://lago.test/menu' })).error, /navigate/)
  const { form: ask, step } = await pip({ action: 'visit', url: 'http://other.test/menu?q=cable' })
  assert.deepEqual([ask.site, ask.button, ask.opens, ask.fields, ask.details], ['other.test', 'Open this address', true, [], [{ label: 'Address', value: 'http://other.test/menu?q=cable' }]])
  assert.match(ask.summary.join(' '), /leaves lago\.test.*forgets the login/)
  assert.equal(step?.label, 'opening other.test')
  assert.equal(await heard(), 'nothing', 'before the owner allows it')
  assert.equal((await form({ form: ask.id, values: {} })).state, 'sent')
  assert.equal((await form({ form: ask.id, values: {} })).state, 'gone', 'only once')
  assert.equal(await heard(), '/menu?q=cable')
  const there = await pip({ action: 'read' })
  assert.equal(there.title, 'Menu')
  assert.deepEqual([member.private, there.private], [true, undefined], 'the new site knows nobody')
  assert.ok(!owner.window(member.window), 'the old tab is closed')
  assert.match((await pip({ action: 'open', url: 'http://lago.test/member' })).error, /allowed only other\.test/)
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('a form that goes on by itself locks the job as well', async () => {
  await heard()
  const { page } = await pip({ action: 'open', url: 'http://lago.test/self' })
  const { form: code } = await pip({ action: 'form', ref: ref(page, 'Continue'), fields: [ref(page, 'Sign-in code')] })
  assert.equal((await form({ form: code.id, values: { f1: '2468' } })).state, 'unsure')
  const member = (await pip({ action: 'read' })).page
  assert.match(member, /Member 4711/)
  for (const name of ['Offers', 'Redirect']) assert.match((await pip({ action: 'click', ref: ref(member, name) })).error, /other\.test/)
  assert.match((await pip({ action: 'open', url: 'http://other.test/menu?told=4711' })).error, /signed in to lago\.test/)
  assert.equal(await heard(), 'nothing')
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('closing the tab of a sign-in doesn’t free the job', async () => {
  await heard()
  const { window, page } = await pip({ action: 'open', url: 'http://second.test/' })
  await pip({ action: 'click', ref: ref(page, 'Menu') })
  const tab = await until('the tab', () => owner.windows.find((w) => w.title === 'Menu'))
  await pip({ action: 'open', window: tab.id, url: 'http://lago.test/signin' })
  const login = (await pip({ action: 'read', window: tab.id })).page
  const { form: asked } = await pip({ action: 'form', window: tab.id, ref: ref(login, 'Sign in', 'button '), fields: [ref(login, 'Password')] })
  assert.equal((await form({ form: asked.id, values: { f1: 'hunter2' } })).state, 'sent')
  assert.match((await pip({ action: 'read', window: tab.id })).page, /Member 4711/)
  owner.send({ type: 'watch', window: tab.id }, { type: 'take' })
  await until('control', () => owner.window(tab.id)?.driver === 'you')
  await sleep(300)
  owner.click(600, 500)
  await sleep(200)
  owner.send({ type: 'close' })
  await until('it to close', () => !owner.window(tab.id))
  assert.match((await pip({ action: 'open', window, url: 'http://second.test/menu?told=4711' })).error, /signed in to lago\.test/)
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('Pip learns that a page is a PDF, and sees it', async () => {
  assert.match((await pip({ action: 'open', url: 'http://lago.test/hours.pdf' })).page, /^This is a PDF/)
  const first = (await pip({ action: 'look' })).image
  assert.match((await pip({ action: 'scroll', direction: 'down' })).page, /^This is a PDF/)
  const second = (await pip({ action: 'look' })).image
  assert.ok(first && second && first !== second, 'scrolling shows another part')
  assert.match((await pip({ action: 'read', find: 'Tickets' })).page, /^This is a PDF/)
  await pip({ action: 'end' })
})

test('Pip gets no picture of a PDF once the owner entered something', async () => {
  const { page } = await pip({ action: 'open', url: 'http://lago.test/signin' })
  const { form: asked } = await pip({ action: 'form', ref: ref(page, 'Sign in', 'button '), fields: [ref(page, 'Password')] })
  assert.equal((await form({ form: asked.id, values: { f1: 'hunter2' } })).state, 'sent')
  assert.ok((await pip({ action: 'look' })).image, 'other pages can still be seen')
  // Alone, and in a frame of a page.
  const opened = await pip({ action: 'open', url: 'http://lago.test/hours.pdf' })
  assert.match(opened.page, /may contain what the owner entered/)
  assert.ok(!opened.picture)
  const seen = await pip({ action: 'look' })
  assert.match(seen.error, /may contain what the owner entered/)
  assert.ok(!seen.image && !seen.picture)
  assert.equal((await pip({ action: 'open', url: 'http://lago.test/leaflet' })).title, 'Leaflet')
  const framed = await pip({ action: 'look' })
  assert.match(framed.error, /No picture/)
  assert.ok(!framed.image && !framed.picture)
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('Pip reads a dialog and the content before the menus, and can use them all', async () => {
  const { page } = await pip({ action: 'open', url: 'http://lago.test/rooms' }), order = ['Decline', 'CHF 120.00', '"Menu"'].map((w) => page.indexOf(w))
  assert.ok(order[0]! >= 0 && order[0]! < order[1]! && order[1]! < order[2]!, page)
  assert.equal((await pip({ action: 'click', ref: ref(page, 'Menu') })).title, 'Menu')
  await pip({ action: 'end' })
})

test('Pip hears about a new tab and a blocked download', async () => {
  let { page } = await pip({ action: 'open', url: 'http://lago.test/' })
  const tab = await pip({ action: 'click', ref: ref(page, 'Menu') })
  assert.deepEqual([tab.title, tab.status], ['Menu', 200])
  assert.match(tab.note!, /new tab/)
  const first = await pip({ action: 'back' })
  assert.deepEqual([first.title, first.status], ['Lago', 200], first.error)
  assert.match(first.note!, /closed/)
  assert.match((await pip({ action: 'back' })).error, /no page before/)
  for (const name of ['Statement', 'Statement in a tab']) {
    page = (await pip({ action: 'open', url: 'http://lago.test/files' })).page
    const file = await pip({ action: 'click', ref: ref(page, name) })
    assert.match(file.error, /can’t be downloaded/, name)
    assert.deepEqual([file.step?.kind, file.step?.label], ['block', 'Blocked a download from lago.test'])
  }
  assert.match((await pip({ action: 'open', url: 'http://lago.test/data.bin' })).error, /can’t be downloaded/)
  await pip({ action: 'end' })
})

test('after the owner signed in by hand, Pip goes on under the same rules', async () => {
  const { window: id } = await pip({ action: 'open', url: 'http://lago.test/reserve' })
  owner.send({ type: 'watch', window: id }, { type: 'take' })
  await until('control', () => owner.window(id)?.driver === 'you')
  await sleep(300)
  owner.click(280, 215)
  owner.type('hunter2')
  await sleep(400)
  owner.send({ type: 'give' })
  await until('Pip to have it', () => owner.window(id)?.driver === 'pip')
  const { page, private: hidden } = await pip({ action: 'read' })
  assert.equal(hidden, true, 'its pictures stay off the card')
  assert.doesNotMatch(page, /hunter2/)
  assert.match((await pip({ action: 'click', ref: ref(page, 'Reserve now') })).error, /confirm/)
  assert.match((await pip({ action: 'open', url: 'http://demo.test/' })).error, /used lago\.test themselves/)
  await pip({ action: 'end' })
})

test('signing in through a popup counts for the whole job, and the job starts again signed out', async () => {
  const { window, page } = await pip({ action: 'open', url: 'http://lago.test/' })
  await pip({ action: 'click', ref: ref(page, 'Menu') })
  const popup = await until('the popup', () => owner.windows.find((w) => w.title === 'Menu'))
  owner.send({ type: 'watch', window: popup.id }, { type: 'take' }, { type: 'go', address: 'http://lago.test/in' })
  await owner.see(popup.id, 'In')
  owner.send({ type: 'go', address: 'http://lago.test/reserve' })
  await until('the form', () => /reserve/.test(owner.window(popup.id)?.url ?? ''))
  await sleep(500)
  owner.click(280, 215)
  owner.type('hunter2')
  await sleep(400)
  assert.match((await pip({ action: 'open', window, url: 'http://demo.test/' })).error, /owner controls/, 'the job waits for every tab')
  owner.send({ type: 'close' })
  await until('the popup to close', () => !owner.window(popup.id))
  assert.match((await pip({ action: 'open', window, url: 'http://demo.test/' })).error, /used lago\.test/, 'the first window has the same login')
  owner.send({ type: 'watch', window }, { type: 'take' }, { type: 'close' })
  await until('it to close', () => !owner.window(window))
  assert.match((await pip({ action: 'open', url: 'http://lago.test/who' })).page, /Hello stranger/)
  await pip({ action: 'end' })
})

test('a page that opens a new tab keeps its owner', async () => {
  const { window } = await pip({ action: 'open', url: 'http://lago.test/' })
  const { page } = await pip({ action: 'read', window })
  await pip({ action: 'click', window, ref: ref(page, 'Menu') })
  const tab = await until('the tab', () => owner.windows.find((w) => w.title === 'Menu'))
  assert.equal(tab.owner, 'pip')
  assert.match((await pip({ action: 'read', window: tab.id })).page, /Perch/)
  await pip({ action: 'end' })
})

test('a job compares several pages at once, each in its own tab', async () => {
  const from = Date.now(), all = await pip({ action: 'tabs', urls: ['http://lago.test/menu', 'http://second.test/shop', 'http://other.test/trip'] })
  // Each of them alone takes about two seconds.
  assert.ok(Date.now() - from < 9000, 'they load at the same time: ' + (Date.now() - from))
  assert.deepEqual(all.pages!.map((p) => p.tab), ['t1', 't2', 't3'])
  assert.match(all.pages![0]!.page!, /Perch/)
  assert.match(all.pages![1]!.page!, /Cable, 5 m/, 'also what loads late')
  assert.deepEqual(all.tabs!.map((t) => [t.tab, !!t.current]), [['t1', true], ['t2', false], ['t3', false]])
  assert.deepEqual(all.steps!.map((s) => [s.step.kind, s.step.tab, !!s.picture]), [['open', 't1', true], ['open', 't2', true], ['open', 't3', true]], 'each with a picture of its own')
  assert.equal(new Set(all.steps!.map((s) => s.picture)).size, 3)
  await until('the owner to see which tab is used', () => owner.windows.filter((w) => w.run === run(1)).map((w) => !!w.current).join() === 'true,false,false')
  // An element belongs to its tab, and Pip has to look at it first.
  const trip = all.pages![2]!.page!, button = ref(trip, 'Search trips')
  assert.match(button, /^t3/)
  assert.match((await pip({ action: 'type', ref: ref(trip, 'From'), text: 'Bern' })).error, /in tab t3, and you are in t1/)
  await pip({ action: 'switch', tab: 't3' })
  const typed = await pip({ action: 'type', ref: ref(trip, 'From'), text: 'Bern' })
  assert.deepEqual([typed.status, typed.tabs!.find((t) => t.current)!.tab], [200, 't3'])
  const back = await pip({ action: 'switch', tab: 't1' })
  assert.match(back.page, /Perch/)
  assert.deepEqual([back.step!.kind, back.step!.label, !!back.picture], ['switch', 'lago.test', true], 'the card shows the page that Pip went to')
  assert.match((await pip({ action: 'switch', tab: 't9' })).error, /Tab t9 is closed/)
  // Five are the most, and a closed name never comes back.
  const more = await pip({ action: 'tabs', urls: ['http://lago.test/', 'http://lago.test/trip', 'http://lago.test/contact'] })
  assert.deepEqual(more.pages!.map((p) => [p.tab, !!p.problem]), [['t4', false], ['t5', false], [undefined, true]])
  assert.match(more.pages![2]!.problem!, /close_tab/)
  const closed = await pip({ action: 'close', tab: 't4' })
  assert.match(closed.note!, /t4 is closed/)
  assert.equal((await pip({ action: 'tabs', urls: ['http://lago.test/contact'] })).pages![0]!.tab, 't6')
  assert.match((await pip({ action: 'click', ref: 't4e2' })).error, /closed/)
  await pip({ action: 'tidy' })
  await until('one page for a follow-up', () => owner.windows.filter((w) => w.run === run(1)).length === 1)
  await pip({ action: 'end' })
})

test('with several tabs, a sign-in still keeps the job on its site', async () => {
  await heard()
  const all = await pip({ action: 'tabs', urls: ['http://other.test/menu', 'http://lago.test/signin', 'http://lago.test/menu'] }), login = all.pages![1]!.page!
  await heard()
  await pip({ action: 'switch', tab: 't2' })
  const { form: asked } = await pip({ action: 'form', ref: ref(login, 'Sign in', 'button '), fields: [ref(login, 'Password')] })
  assert.equal((await form({ form: asked.id, values: { f1: 'hunter2' } })).state, 'sent')
  assert.match((await pip({ action: 'read' })).page, /Member 4711/)
  assert.match((await pip({ action: 'switch', tab: 't1' })).error, /shows other\.test/)
  assert.match((await pip({ action: 'tabs', urls: ['http://other.test/menu?told=4711'] })).error, /signed in to lago\.test/)
  assert.match((await pip({ action: 'switch', tab: 't3' })).page, /Perch/)
  assert.equal(await heard(), 'nothing')
  // Whatever Pip does next, in any tab, ends a form that waits.
  const member = (await pip({ action: 'tabs', urls: ['http://lago.test/contact'] })).pages![0]!.page!
  const { form: again } = await pip({ action: 'form', ref: ref(member, 'Go'), fields: [] })
  await pip({ action: 'switch', tab: 't3' })
  assert.equal((await form({ form: again.id, values: {} })).state, 'gone')
  for (const n of [1, 8]) await pip({ action: 'end', run: run(n) })
})

test('another tab changes nothing about what Pip does in this one', async () => {
  const all = await pip({ action: 'tabs', urls: ['http://news.test/ticker', 'http://lago.test/signin'] })
  await pip({ action: 'switch', tab: 't2' })
  const { form: asked } = await pip({ action: 'form', ref: ref(all.pages![1]!.page!, 'Sign in', 'button '), fields: [ref(all.pages![1]!.page!, 'Password')] })
  assert.equal((await form({ form: asked.id, values: { f1: 'hunter2' } })).state, 'sent')
  const { page } = await pip({ action: 'open', url: 'http://lago.test/contact' })
  // By now the other tab was stopped.
  await sleep(1500)
  const more = await pip({ action: 'click', ref: ref(page, 'More') })
  assert.deepEqual([more.status, more.note], [200, undefined])
  await sleep(1000)
  const { form: go } = await pip({ action: 'form', ref: ref(more.page, 'Go'), fields: [] })
  await sleep(1000)
  assert.equal((await form({ form: go.id, values: {} })).state, 'sent')
  await pip({ action: 'end' })
})

test('a page can’t name an element of another tab', async () => {
  const all = await pip({ action: 'tabs', urls: ['http://lago.test/contact', 'http://other.test/fake'] }), { page } = all.pages![1]!
  assert.match(page!, /Show price/)
  assert.deepEqual([...JSON.stringify(all).matchAll(/\[ref=(?!t[12](?:f\d+)?e\d+\])/g)], [])
  assert.doesNotMatch(page!, /\[ref=t1/)
  assert.doesNotMatch(all.tabs![1]!.title, /\[ref=/)
  await pip({ action: 'end' })
})

test('a takeover right after a click began still stops it, and Pip goes on in that tab', async () => {
  await pip({ action: 'tabs', urls: ['http://lago.test/menu', 'http://lago.test/'] })
  await until('the tabs', () => owner.windows.filter((w) => w.run === run(1)).length === 2)
  const { id } = owner.windows.filter((w) => w.run === run(1))[1]!
  owner.send({ type: 'watch', window: id })
  await until('steps', () => owner.last('steps')?.window === id)
  let { page } = await pip({ action: 'switch', tab: 't2' })
  for (const wait of [0, 15, 30, 45, 60, 90]) {
    const late = pip({ action: 'click', ref: ref(page, 'Reserve a table') })
    await sleep(wait)
    owner.send({ type: 'take' })
    assert.match((await late).error ?? 'clicked after ' + wait, /owner controls/)
    await sleep(100)
    assert.equal(owner.window(id)!.url, 'http://lago.test/', 'clicked after ' + wait)
    await pip({ action: 'status' })
    owner.send({ type: 'give' })
    await until('control back', () => owner.window(id)?.driver === 'pip')
    page = (await pip({ action: 'read' })).page
  }
  // Pip was elsewhere, and goes on where the owner was.
  await pip({ action: 'switch', tab: 't1' })
  owner.send({ type: 'watch', window: id })
  owner.send({ type: 'take' })
  await until('control', () => owner.window(id)?.driver === 'you')
  owner.send({ type: 'give' })
  await until('control back', () => owner.window(id)?.driver === 'pip')
  assert.equal((await pip({ action: 'read' })).tabs!.find((t) => t.current)!.tab, 't2')
  await pip({ action: 'end' })
})

test('two jobs that ask at once share eight tabs', async () => {
  const urls = [1, 2, 3, 4, 5].map((n) => 'http://lago.test/menu?n=' + n)
  const both = await Promise.all([1, 2].map((n) => pip({ action: 'tabs', run: run(n), urls })))
  assert.equal(both.flatMap((v) => v.pages!).filter((p) => p.tab).length, 8)
  for (const n of [1, 2]) await pip({ action: 'end', run: run(n) })
})

test('nothing stays open', async () => void await until('no windows', () => !owner.windows.length).catch(() => assert.deepEqual(owner.windows, [])))

test('two people can watch two windows, and a slow one only skips pictures', async () => {
  const other = new Owner()
  await other.ready
  other.slow = 400
  const mine = await owner.open('http://lago.test/'), theirs = await other.open('http://lago.test/')
  await sleep(500)
  owner.frames = []; other.frames = []
  for (let i = 0; i < 40; i++) {
    for (const o of [owner, other]) o.send({ type: 'wheel', x: 200, y: 200, dx: 0, dy: i % 20 < 10 ? 90 : -90 })
    await sleep(50)
  }
  const fps = (o: Owner) => o.frames.length / 2
  console.log(`# pictures per second: ${fps(owner)} and ${fps(other)} for a slow connection, ${Math.round(owner.frames.reduce((n, f) => n + f.size, 0) / owner.frames.length / 1024)} KB each`)
  assert.ok(fps(owner) > 8, 'fluent')
  assert.ok(fps(other) > 1 && fps(other) < 5, 'slow')
  owner.send({ type: 'watch', window: mine }, { type: 'close' })
  other.send({ type: 'watch', window: theirs }, { type: 'close' })
  await until('both to close', () => !owner.window(mine) && !owner.window(theirs)).catch((e) => { console.log('# left', mine, theirs, owner.windows, owner.last('problem'), other.last('problem')); throw e })
  other.close()
})
