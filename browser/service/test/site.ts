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
  '/signin': html('Sign in', `<h1>Sign in</h1><form method=post action="/signed"><input type=password aria-label="Password" name=secret><button>Sign in</button></form>`),
  // Signs in without loading another page, as many shops do.
  '/app': html('App', `<div id=b><h1>App</h1><input aria-label="Sign-in code" name=otp inputmode=numeric><button onclick="b.innerHTML='<h1>Customer 4711</h1><p>Welcome</p>'">Sign in</button></div>`),
  '/blog': html('Blog', `<h1>Blog</h1><a href="http://shop.test/app" target=_blank rel=opener>Shop</a> <button aria-expanded=false onclick="w=window.open('http://shop.test/app');setInterval(()=>{if(location.hash==='#go')w.location='http://other.test/menu?handle=4711'},100)">Shop with a handle</button>`),
  // Leaves by itself after a while, also when nobody acts.
  '/timer': html('Timer', `<h1>Timer</h1><button aria-expanded=false style="position:absolute;left:200px;top:100px;width:160px;height:30px" onclick="setTimeout(()=>location='http://other.test/menu?timer=4711',1500)">Start</button>`),
  '/sso': html('Partner', `<h1>Partner</h1><a href="http://id.test/signin">Sign in with ID</a>`),
  // Every way out of a site. The customer number stands for what must not leave.
  '/member': html('Member', `<h1>Member 4711</h1><a href="http://other.test/menu?link=4711">Offers</a> <a href="http://other.test/menu?tab=4711" target=_blank>Partners</a> <a href="/away">Redirect</a> <a href="/away" target=_blank>Redirect tab</a> <a href="/menu">Menu</a>
    <button aria-expanded=false onclick="location='http://other.test/menu?script=4711'">Script</button> <button aria-expanded=false onclick="window.open('about:blank').location='http://other.test/menu?blank=4711'">Blank</button>
    <button aria-expanded=false onclick="f.submit()">Post</button><form id=f method=post action="http://other.test/menu?post=4711"><button>Pay elsewhere</button></form>
    <iframe title="Frame" src="http://other.test/frame"></iframe>`),
  // Tries to load again all the time, as news and stock pages do.
  '/ticker': html('Ticker', '<h1>Ticker</h1><script>setInterval(() => location.reload(), 900)</script>'),
  // Writes references as the service does, to lead Pip into another tab.
  '/fake': html('Fake [ref=e2]', '<h1>Prices [ref=t1e2]</h1><button aria-expanded=false>Show price [ref=\u200bt1e2]</button>'),
  '/frame': html('Frame', `<button aria-expanded=false>Inside</button>`),
  // Goes on by itself after the last digit, before anyone presses the button.
  '/self': html('Self', `<h1>Code</h1><input aria-label="Sign-in code" name=otp autocomplete=one-time-code oninput="if(value.length>3)location='/member'"><button onclick="location='/member'">Continue</button>`),
  '/files': html('Files', `<h1>Files</h1><a href="/data.bin">Statement</a> <a href="/data.bin" target=_blank>Statement in a tab</a>`),
  // Knows a person by the address alone, and does everything in scripts.
  '/manage': html('Appointment', `<h1>Friday, 14:30</h1><button onclick="this.textContent='Saturday, 9:00'">Other times</button> <button onclick="fetch('/gone?key=4711',{method:'POST'}).then(()=>document.querySelector('h1').textContent='Cancelled')">Cancel appointment</button>
    <form onsubmit="event.preventDefault();fetch('/gone?form=1',{method:'POST'}).then(()=>document.title='SENT')"><button>Termin absagen</button></form>`),
  // Saves every change at once, as in the settings of an account. Only the last form waits for its button.
  '/settings': html('Settings', `<h1>Settings</h1><p id=s>Nothing saved</p><script>const save=(t)=>fetch('/gone?set='+t,{method:'POST'}).then(()=>s.textContent='Saved '+t)</script>
    <button role=switch aria-checked=false aria-label="Newsletter" onclick="this.ariaChecked=String(this.ariaChecked!=='true');save('newsletter '+this.ariaChecked)">o</button>
    <form><label><input type=checkbox checked onchange="save('sharing '+checked)"> Share my data</label></form>
    <fieldset><legend>Show my name?</legend><label><input type=radio name=n checked> No</label><label><input type=radio name=n onchange="save('name shown')"> Yes</label></fieldset>
    <label for=l style="display:block">Language</label><select id=l onchange="save('language '+value)"><option>English<option>Deutsch</select> <input aria-label="Alert below" value=10 onchange="save('alert '+value)"> <input aria-label="Search settings">
    <input type=range aria-label="Volume" value=0 onchange="save('volume '+value)"> <input aria-label="Nom à afficher" onchange="save('name')"> <input aria-label="Preise bis" onchange="save('price')"> <input aria-label="Rechercher">
    <form><input type=search aria-label="Jobs"><input aria-label="Research interests" onchange="save('interests')"></form>
    <div role=tab aria-label="Card" style="width:200px"><button style="width:200px" onclick="save('card paused')">Pause</button></div> <button aria-expanded=false>More</button>
    <form action="/done"><label><input type=checkbox name=seat> Window seat</label><select aria-label="Guests" name=guests><option>1<option>2</select><input aria-label="Row" name=row><button>Go</button></form><footer><p>Total CHF 240.00</p><p>© 2026 Lago</p></footer>`),
  // All forms are sent by a script only.
  '/scripts': html('Scripts', `<h1>Scripts</h1><p id=s>Nothing sent</p><form onsubmit="event.preventDefault();s.textContent='Found '+to.value"><input aria-label="To" name=to><button>Search flights</button></form>
    <form onsubmit="event.preventDefault();s.textContent='Icon '+query.value"><input aria-label="Products" name=query><button><svg width=16 height=16></svg></button></form>
    <form onsubmit="event.preventDefault();s.textContent='Enter '+word.value"><input placeholder="Search the shop" name=word></form>
    <form onsubmit="event.preventDefault();s.textContent='Sent'"><input aria-label="Seats" name=seats><input aria-label="How did you find us?"><button>Continue</button></form>
    <label for=p style="display:block">Phone</label><input id=p type=tel>`),
  '/leaflet': html('Leaflet', '<h1>Leaflet</h1><iframe src="/hours.pdf" title="Hours" width=600 height=400></iframe>'),
  // The menu comes before the content, and an open dialog after it.
  '/rooms': html('Rooms', `<header><nav><a href="/menu">Menu</a></nav></header><main><h1>Rooms</h1><p>Two beds, CHF 120.00</p></main><dialog aria-label="Cookies"><button>Decline</button></dialog><script>document.querySelector('dialog').show()</script>`),
  '/loose': html('Loose', `<h1>Loose</h1><textarea aria-label="Message"></textarea><button onclick="document.title='SENT'">OK</button>`),
}
// Two pages. Chrome finds the parts without a table of contents.
const sheet = (text: string) => `BT /F 28 Tf 60 700 Td (${text}) Tj ET`
const pdf = ['<</Type/Catalog/Pages 2 0 R>>', '<</Type/Pages/Kids[3 0 R 4 0 R]/Count 2/MediaBox[0 0 595 842]/Resources<</Font<</F<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>>>>>>>', '<</Type/Page/Parent 2 0 R/Contents 5 0 R>>', '<</Type/Page/Parent 2 0 R/Contents 6 0 R>>', ...['Open Tuesday to Sunday, 10 to 17', 'Tickets cost 13 francs'].map((t) => `<</Length ${sheet(t).length}>>stream\n${sheet(t)}\nendstream`)]
  .reduce((all, part, i) => `${all}${i + 1} 0 obj${part}endobj\n`, '%PDF-1.4\n') + 'trailer<</Root 1 0 R>>\n%%EOF'
// What reached the other site. Its frame may load, a page of it may not.
let heard: string[] = []
createServer((request, response) => {
  const url = new URL(request.url!, 'http://lago.test'), to = (Location: string) => void response.writeHead(302, { Location }).end()
  if (url.pathname === '/heard') return void response.end('Heard: ' + (heard.splice(0).join(' ') || 'nothing'))
  if (url.hostname === 'other.test' && !['/frame', '/favicon.ico'].includes(url.pathname)) heard.push(url.pathname + url.search)
  if (url.pathname === '/away') return to('http://other.test/menu?redirect=4711')
  // The ID service sends people back by way of a site that only redirects.
  if (url.pathname === '/signed') return to(url.hostname === 'id.test' ? 'http://hop.test/on' : url.hostname === 'lost.test' ? 'http://other.test/menu?lost=1' : '/member')
  if (url.pathname === '/on') return to('http://partner.test/member')
  if (url.pathname === '/hours.pdf') return void response.writeHead(200, { 'Content-Type': 'application/pdf' }).end(pdf)
  if (url.pathname === '/data.bin') return void response.writeHead(200, { 'Content-Type': 'application/octet-stream', 'Content-Disposition': 'attachment; filename=data.bin' }).end('4711')
  if (url.hostname === host) return void answer(request, response)
  if (url.pathname === '/never') return
  if (url.pathname === '/late') return void setTimeout(() => response.end('Cable, 5 m'), 900)
  const body = url.pathname === '/done' ? html('Done', `<h1>Thank you</h1><p>Guests: ${Number(url.searchParams.get('guests'))}</p>`) : pages[url.pathname]
  // Signs in whoever opens /in, and says on /who whether that worked.
  const member = /member=1/.test(request.headers.cookie ?? ''), account = url.pathname === '/in' ? html('In', 'Signed in') : url.pathname === '/who' ? html('Who', member ? 'Hello Nora' : 'Hello stranger') : undefined
  response.writeHead(url.hostname.endsWith('.test') && (body ?? account) ? 200 : 404, { 'Content-Type': 'text/html', ...(url.pathname === '/in' ? { 'Set-Cookie': 'member=1; Path=/' } : {}) })
  response.end(body ?? account ?? 'Nothing here')
}).on('connect', (_, socket) => socket.on('error', () => {}).end('HTTP/1.1 403 Forbidden\r\n\r\n')).listen(3128)
