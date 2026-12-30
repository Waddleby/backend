// Opens a page through the control part, as an app does: one connection, one try.
import { readFileSync } from 'node:fs'
const most = Number(process.argv[2]), start = Date.now(), log = [], say = (what) => log.push(`${((Date.now() - start) / 1000).toFixed(1)} s ${what}`)
const socket = new WebSocket(process.env.BROWSER ?? 'ws://127.0.0.1:9400/v1/live', { headers: { Authorization: 'Bearer ' + readFileSync('/run/secrets/browser_token', 'utf8').trim() } })
const end = (ok) => {
  console.log(ok ? 'opened' : `FAILED within ${most} s`, '|', log.join(' | '))
  process.exit(ok ? 0 : 1)
}
socket.onopen = () => socket.send('{"type":"open","address":"https://example.com"}')
socket.onclose = ({ code }) => { say('closed ' + code); end(false) }
socket.onmessage = ({ data }) => {
  if (typeof data !== 'string') return
  const m = JSON.parse(data)
  if (m.type === 'problem') say(m.message)
  if (m.type === 'state' && m.windows.some((w) => w.title === 'Example Domain')) { say(m.windows.at(-1).url); end(true) }
}
setTimeout(() => end(false), most * 1000)
