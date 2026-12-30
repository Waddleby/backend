import { timingSafeEqual } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { createServer, type IncomingMessage } from 'node:http'
import { WebSocketServer, type WebSocket } from 'ws'
import { Chrome } from './chrome.ts'
import { Pip, Refused, type Request } from './pip.ts'
import { parse, type FromApp, type FromService } from './protocol.ts'
import type { Frame, Viewer, Window } from './window.ts'

const log = (level: string, msg: string, more: object = {}) => console.error(JSON.stringify({ time: new Date().toISOString(), level, msg, service: 'browser', ...more }))
const env = (name: string, fallback: string) => process.env[name] || fallback
function secret(name: string, required = true) {
  const file = env('WADDLEBY_SECRETS_DIR', '/run/secrets') + '/' + name
  try {
    const value = readFileSync(file, 'utf8').trim()
    if (value.length >= 32) return value
  } catch { /* Reported below. */ }
  if (required) throw Error('Mount the ' + name + ' secret.')
  return ''
}

const token = Buffer.from(secret('browser_token'))
const search = env('WADDLEBY_BROWSER_SEARCH', 'https://duckduckgo.com/?q=')
const chrome = new Chrome({
  url: env('WADDLEBY_BROWSER_CDP_URL', 'ws://browser:9333/'),
  // A browser of the owner's own may protect its address in another way.
  token: secret('chrome_token', !process.env.WADDLEBY_BROWSER_CDP_URL),
  idle: Number(env('WADDLEBY_BROWSER_IDLE_MINUTES', '30')) * 60_000,
})
const pip = new Pip(chrome)
const agent = env('WADDLEBY_BROWSER_AGENT', 'true') === 'true'

const apps = new Set<App>()
// A page that waits for the owner stays open too.
chrome.busy = () => apps.size > 0 || [...chrome.windows.values()].some((w) => w.run && w.owner === 'pip' && (w.driver === 'you' || w.form))
let pending = false
chrome.changed = () => {
  if (pending) return
  pending = true
  setImmediate(() => {
    pending = false
    const windows = [...chrome.windows.values()].map((w) => w.state)
    for (const a of apps) a.tell({ type: 'state', windows })
  })
}

/** One connected app of the owner. */
class App implements Viewer {
  waiting = false
  #socket: WebSocket
  #window: Window | undefined
  constructor(socket: WebSocket) { this.#socket = socket }
  tell(message: FromService) { if (this.#socket.readyState === 1) this.#socket.send(JSON.stringify(message)) }
  show({ data, width, height }: Frame) {
    if (this.#socket.readyState !== 1) return
    const head = Buffer.alloc(4)
    head.writeUInt16BE(width, 0)
    head.writeUInt16BE(height, 2)
    this.#socket.send(Buffer.concat([head, data]))
  }
  receive(m: FromApp) {
    const window = this.#window
    switch (m.type) {
      // A page that shows a dialog stands still until it is answered. None of these may wait for it.
      case 'seen': return window?.seen(this)
      case 'take': return window?.take()
      // Whatever the owner typed before this still belongs to them.
      case 'give': return this.#try(window?.inTurn(() => window.settled().then(() => window.give())))
      case 'answer': return this.#try(window?.answer(m.accept, m.value))
      case 'watch': return this.#try(this.#watch(chrome.windows.get(m.window)))
      case 'open': return this.#try(this.#open(m.address))
      // Input stays in order, and one slow page never holds up another window.
      default: return this.#try(window?.inTurn(() => window.act(m, search)))
    }
  }
  #try(work: Promise<unknown> | undefined) {
    work?.catch((error: Error) => {
      if (/has been closed/.test(error.message)) return
      this.tell({ type: 'problem', message: error.message.split('\n')[0]!.slice(0, 200) })
    })
  }
  async #open(typed?: string) {
    const window = await chrome.open()
    this.tell({ type: 'opened', window: window.id })
    if (typed) await window.inTurn(() => window.act({ type: 'go', address: typed }, search))
  }
  async #watch(window: Window | undefined) {
    const before = this.#window
    this.#window = window
    this.waiting = false
    if (before !== window) void before?.leave(this)
    await window?.watch(this)
  }
  end() { void this.#window?.leave(this) }
}

function allowed(r: IncomingMessage) {
  const given = Buffer.from(r.headers.authorization?.replace(/^Bearer /, '') ?? '')
  return !r.headers.origin && given.length === token.length && timingSafeEqual(given, token)
}
const server = createServer(async (request, response) => {
  const reply = (status: number, body?: object) => {
    response.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' })
    response.end(body && JSON.stringify(body))
  }
  if (request.url === '/healthz') return reply(204)
  if (!allowed(request)) return reply(401)
  // The API passes on here what the owner entered. The worker never calls it.
  const form = request.url === '/v1/form'
  if (!form && request.url !== '/v1/agent' || request.method !== 'POST' || !agent) return reply(404)
  let body = ''
  for await (const part of request) if ((body += part).length > 64 << 10) return reply(413)
  try {
    if (form) {
      const { run, form: id, values } = JSON.parse(body) as { run: string; form: string; values: unknown }
      return reply(200, await pip.send(run, id, values))
    }
    reply(200, await pip.run(JSON.parse(body) as Request))
  } catch (error) {
    if (error instanceof Refused) return reply(409, { error: error.message, taken: error.taken, private: error.private, step: error.step, picture: error.picture })
    // An error about a form could quote what the owner entered.
    log('ERROR', form ? 'form failed' : 'agent action failed', form ? {} : { reason: String(error).split('\n')[0] })
    reply(503, { error: 'The browser is not available.' })
  }
})
const sockets = new WebSocketServer({ noServer: true, maxPayload: 128 << 10 })
server.on('upgrade', (request, socket, head) => {
  if (request.url !== '/v1/live' || !allowed(request)) return socket.end('HTTP/1.1 401 Unauthorized\r\n\r\n')
  sockets.handleUpgrade(request, socket, head, (ws) => {
    const app = new App(ws)
    apps.add(app)
    ws.on('message', (data, binary) => {
      const message = binary ? undefined : parse(String(data))
      if (message) app.receive(message)
      else ws.close(1008, 'Unknown message')
    })
    ws.on('error', () => {})
    ws.on('close', () => {
      apps.delete(app)
      app.end()
    })
    // The old browser can need a minute to let go of the profile after an update.
    const slow = setTimeout(() => app.tell({ type: 'problem', message: 'The browser is starting. After an update this can take a minute.' }), 3000)
    // Starts Chrome, so the first window opens without another wait.
    chrome.context().finally(() => clearTimeout(slow)).then(() => chrome.changed(), (error: Error) => {
      log('ERROR', 'chrome is not available', { reason: error.message.split('\n')[0] })
      app.tell({ type: 'problem', message: explain(error) })
      ws.close(1011, 'Chrome is not available')
    })
  })
})
const explain = (error: Error) => /503/.test(error.message) ? 'The browser couldn’t start. The log of the container browser says why.' : 'The browser can’t be reached. Check that the container browser is running.'

server.listen(9400, () => log('INFO', 'ready'))
for (const signal of ['SIGTERM', 'SIGINT'] as const)
  process.once(signal, async () => {
    for (const client of sockets.clients) client.close(1001)
    server.close()
    await chrome.close()
    process.exit(0)
  })
process.on('unhandledRejection', (error) => log('ERROR', 'unexpected failure', { reason: String(error).split('\n')[0] }))
