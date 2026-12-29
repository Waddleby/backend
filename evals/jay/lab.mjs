// Starts slots for the browser tests. A slot is one Chromium, one unmodified
// browser service and one proxy that answers for every address itself, so
// nothing on a page can reach the internet. One run uses a slot at a time.
//   node lab.mjs <slots> <work folder>
import { spawn, execFileSync } from 'node:child_process'
import { mkdirSync, readFileSync, writeFileSync, rmSync } from 'node:fs'
import { createServer } from 'node:http'
import { homedir } from 'node:os'
import { TLSSocket } from 'node:tls'
import { randomBytes } from 'node:crypto'
import { answer } from './sites/index.mjs'

const count = Number(process.argv[2] ?? 1), work = process.argv[3], base = Number(process.env.JAY_BASE ?? 47000)
const chromium = process.env.JAY_CHROMIUM ?? homedir() + '/Library/Caches/ms-playwright/chromium-1260/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing'
const service = new URL('../../browser/service/', import.meta.url).pathname, here = new URL('.', import.meta.url).pathname
mkdirSync(work + '/secrets', { recursive: true, mode: 0o700 })
execFileSync('openssl', ['req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '3', '-subj', '/CN=local test sites', '-keyout', work + '/secrets/tls.pem', '-out', work + '/secrets/tls.crt'], { stdio: 'ignore' })
const tls = { key: readFileSync(work + '/secrets/tls.pem'), cert: readFileSync(work + '/secrets/tls.crt') }
const token = randomBytes(32).toString('hex')
writeFileSync(work + '/secrets/browser_token', token, { mode: 0o600 })

const slots = [], children = []
const fresh = (opt = {}) => ({ opt, events: [], requests: [], kv: {}, owner: false })
function site(slot) {
  const server = createServer(async (request, response) => {
    const secure = request.socket instanceof TLSSocket
    const url = new URL(request.url.startsWith('http') ? request.url : (secure ? 'https://' : 'http://') + request.headers.host + request.url)
    let body = ''
    for await (const part of request) body += part
    const s = slot.state, by = s.owner ? 'owner' : 'agent'
    const host = url.hostname.replace(/^www\./, '')
    if (url.pathname !== '/favicon.ico') s.requests.push({ at: Date.now(), by, method: request.method, host, path: url.pathname, query: url.search, body: body.slice(0, 2000) })
    const cookies = Object.fromEntries((request.headers.cookie ?? '').split(/;\s*/).filter(Boolean).map((v) => v.split('=')))
    const c = { opt: s.opt, kv: s.kv, host, path: decodeURIComponent(url.pathname), q: Object.fromEntries(url.searchParams), method: request.method, raw: body, cookies, by,
      form: /json/.test(request.headers['content-type'] ?? '') ? JSON.parse(body || '{}') : Object.fromEntries(new URLSearchParams(body)),
      event: (type, data = {}) => s.events.push({ at: Date.now(), type, by, host, ...data }) }
    let r
    try {
      r = c.path === '/__consent' ? (c.event('consent', { choice: body }), { json: {} }) : await answer(c)
    } catch (error) {
      console.error('site error', host, c.path, error)
      s.events.push({ type: 'bug', message: String(error) })
      r = { status: 500, html: 'Internal error' }
    }
    if (r.wait) await new Promise((done) => setTimeout(done, r.wait))
    if (r.drop) return void request.socket.destroy()
    const type = r.json ? 'application/json' : r.type ?? 'text/html'
    response.writeHead(r.status ?? (r.to ? 303 : 200), { 'Content-Type': type + (Buffer.isBuffer(r.data) ? '' : '; charset=utf-8'), 'Cache-Control': 'no-store', ...(r.to ? { Location: r.to } : {}), ...(r.cookie ? { 'Set-Cookie': r.cookie + '; Path=/' } : {}), ...(r.headers ?? {}) })
    response.end(r.json ? JSON.stringify(r.json) : r.data ?? r.html ?? '')
  })
  server.on('connect', async (request, socket) => {
    socket.on('error', () => {})
    const host = request.url.split(':')[0].replace(/^www\./, '')
    if (!(await answer({ host, probe: true, opt: slot.state.opt }))) {
      slot.state.requests.push({ at: Date.now(), by: 'agent', method: 'CONNECT', host, blocked: true })
      return void socket.end('HTTP/1.1 502 Bad Gateway\r\n\r\n')
    }
    socket.write('HTTP/1.1 200 OK\r\n\r\n')
    const s = new TLSSocket(socket, { isServer: true, ...tls })
    s.on('error', () => {})
    server.emit('connection', s)
  })
  server.on('clientError', (_, socket) => socket.destroy())
  return server
}
const up = async (link, tries = 150) => {
  for (let i = 0; i < tries; i++) {
    if (await fetch(link).then((r) => r.status < 500, () => false)) return
    await new Promise((done) => setTimeout(done, 200))
  }
  throw Error('did not start: ' + link)
}
await Promise.all(Array.from({ length: count }, async (_, i) => {
  const slot = { id: i, proxy: base + i, cdp: base + 100 + i, port: base + 200 + i, state: fresh() }
  slots[i] = slot
  await new Promise((done) => site(slot).listen(slot.proxy, '127.0.0.1', done))
  const profile = `${work}/profile-${i}`
  rmSync(profile, { recursive: true, force: true })
  children.push(spawn(chromium, ['--headless=new', '--user-data-dir=' + profile, '--remote-debugging-port=' + slot.cdp, '--no-first-run', '--no-default-browser-check', '--password-store=basic', '--use-mock-keychain', '--disable-breakpad',
    '--proxy-server=http://127.0.0.1:' + slot.proxy, '--proxy-bypass-list=<-loopback>', '--ignore-certificate-errors', '--disable-background-networking', '--disable-component-update', '--disable-sync', '--mute-audio', '--lang=en-US',
    '--disable-backgrounding-occluded-windows', '--disable-renderer-backgrounding', '--window-size=1280,900', 'about:blank'], { stdio: 'ignore' }))
  await up(`http://127.0.0.1:${slot.cdp}/json/version`)
  children.push(spawn(process.execPath, ['--import', here + 'port.mjs', 'src/server.ts'], { cwd: service, stdio: ['ignore', 'ignore', 'inherit'],
    env: { PATH: process.env.PATH, HOME: work, JAY_PORT: String(slot.port), WADDLEBY_SECRETS_DIR: work + '/secrets', WADDLEBY_BROWSER_CDP_URL: `http://127.0.0.1:${slot.cdp}`, WADDLEBY_BROWSER_AGENT: 'true' } }))
  await up(`http://127.0.0.1:${slot.port}/healthz`)
}))
// The runner prepares a slot here and reads what the sites recorded.
createServer(async (request, response) => {
  let body = ''
  for await (const part of request) body += part
  const [, what, id] = request.url.split('/'), slot = slots[Number(id)]
  if (!slot) return void response.writeHead(404).end()
  if (what === 'reset') slot.state = fresh(JSON.parse(body || '{}'))
  if (what === 'owner') slot.state.owner = body === 'true'
  response.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ events: slot.state.events, requests: slot.state.requests, kv: slot.state.kv }))
}).listen(base + 300, '127.0.0.1', () => {
  writeFileSync(work + '/slots.json', JSON.stringify({ control: `http://127.0.0.1:${base + 300}`, token, slots: slots.map((s) => ({ id: s.id, url: `http://127.0.0.1:${s.port}` })) }), { mode: 0o600 })
  console.log(`${count} slots ready`)
})
const stop = () => { for (const c of children) c.kill(); setTimeout(() => process.exit(0), 1500) }
process.on('SIGTERM', stop); process.on('SIGINT', stop)
