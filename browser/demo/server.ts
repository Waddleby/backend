// Stands between Chrome and its proxy. It answers for the demo site and passes
// everything else on, so the real proxy still decides what Chrome may reach.
import { createServer, request as ask } from 'node:http'
import { connect } from 'node:net'
import { answer, host } from './site.ts'

const [name = 'browser-proxy', port = '3128'] = (process.env.UPSTREAM ?? 'browser-proxy:3128').split(':')
createServer((request, response) => {
  if (request.url === '/healthz') return response.writeHead(204).end()
  if (URL.canParse(request.url!) && new URL(request.url!).hostname === host) return void answer(request, response).catch(() => response.destroy())
  const next = ask({ host: name, port, method: request.method!, path: request.url!, headers: request.headers }, (r) => {
    response.writeHead(r.statusCode!, r.headers)
    r.pipe(response)
  })
  next.on('error', () => response.writeHead(502).end())
  request.pipe(next)
}).on('connect', (request, socket, head) => {
  const next = connect(Number(port), name, () => {
    next.write(`CONNECT ${request.url} HTTP/1.1\r\nHost: ${request.url}\r\n\r\n`)
    next.write(head)
    socket.pipe(next).pipe(socket)
  })
  for (const s of [socket, next]) s.on('error', () => { socket.destroy(); next.destroy() })
}).listen(3128)
