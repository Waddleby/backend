// A fictional website that also plays the role of the proxy, so Chrome opens
// http://lago.test without any connection to the internet.
import { createServer } from 'node:http'
import { answer, host } from '../../demo/site.ts'

const html = (title: string, body: string) => `<!doctype html><meta charset=utf-8><title>${title}</title><body style="font:18px sans-serif;margin:24px">${body}`
const pages: Record<string, string> = {
  '/': html('Lago', `<h1>Lago</h1><a href="/reserve">Reserve a table</a> <a href="/menu" target="_blank">Menu</a>
    <button onclick="alert('We close at ten.')">Hours</button><div style="height:2000px"></div><p>End of page</p>`),
  '/menu': html('Menu', '<h1>Menu</h1><p>Perch, rice, salad</p>'),
  // Fixed positions, so the test can click like a person does.
  '/reserve': html('Reserve', `<style>[style*=top]{position:absolute;left:200px;width:160px;height:30px}</style><h1>Reserve</h1><form action="/done">
    <input aria-label="Name" name=name style="top:100px"><select aria-label="Guests" name=guests style="top:150px"><option>1<option>2<option>3</select>
    <input aria-label="Password" type=password name=secret style="top:200px"><button style="top:250px">Reserve now</button></form>
    <input type=file aria-label="Attach">`),
  '/trip': html('Trip', `<h1>Trip</h1><form action="/done" method=get><input aria-label="From" name=from><input aria-label="Guests" name=guests><button>Search trips</button></form>`),
  '/contact': html('Contact', `<h1>Contact</h1><form action="/done"><input aria-label="Topic" name=topic><input type=email aria-label="Email" name=mail value="kept@lago.test"><button>Go</button></form>
    <a href="/menu">Menu</a> <button aria-expanded=false>More</button>`),
  // Shows its results late, in two steps, while a tracker never answers.
  '/shop': html('Shop', `<h1>Shop</h1><p id=r>Loading</p><script>
    fetch('/never'); fetch('/late').then((r) => r.text()).then(() => fetch('/late')).then((r) => r.text()).then((t) => { document.title = r.textContent = t })</script>`),
  '/loose': html('Loose', `<h1>Loose</h1><textarea aria-label="Message"></textarea><button onclick="document.title='SENT'">OK</button>`),
}
createServer((request, response) => {
  const url = new URL(request.url!, 'http://lago.test')
  if (url.hostname === host) return void answer(request, response)
  if (url.pathname === '/never') return
  if (url.pathname === '/late') return void setTimeout(() => response.end('Cable, 5 m'), 900)
  const body = url.pathname === '/done' ? html('Done', `<h1>Thank you</h1><p>Guests: ${Number(url.searchParams.get('guests'))}</p>`) : pages[url.pathname]
  // Signs in whoever opens /in, and says on /who whether that worked.
  const member = /member=1/.test(request.headers.cookie ?? ''), account = url.pathname === '/in' ? html('In', 'Signed in') : url.pathname === '/who' ? html('Who', member ? 'Hello Nora' : 'Hello stranger') : undefined
  response.writeHead(url.hostname.endsWith('.test') && (body ?? account) ? 200 : 404, { 'Content-Type': 'text/html', ...(url.pathname === '/in' ? { 'Set-Cookie': 'member=1; Path=/' } : {}) })
  response.end(body ?? account ?? 'Nothing here')
}).on('connect', (_, socket) => socket.on('error', () => {}).end('HTTP/1.1 403 Forbidden\r\n\r\n')).listen(3128)
