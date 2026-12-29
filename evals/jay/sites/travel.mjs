import { chf, days, esc, field, gbp, isDate, layout, long, select } from '../lib.mjs'

// lignes-du-val.ch, trains in French. Prices sit behind an unexpected sign-in page.
export function train(c) {
  const page = (title, body, script) => layout(c, { lang: 'fr', brand: 'Lignes du Val', color: '#7a1f3d', title: title + ' – Lignes du Val', nav: [['Horaire', '/'], ['Billets et tarifs', '/tarifs'], ['Info trafic', '/trafic']], body, script })
  const { de, a, date, heure } = c.q, weekend = isDate(date) && [0, 6].includes(new Date(date + 'T12:00Z').getUTCDay())
  // Departure, arrival, changes.
  const all = weekend ? [['07:12', '07:58', 0], ['08:12', '08:58', 0], ['12:12', '12:58', 0], ['18:12', '18:58', 0], ['20:42', '21:28', 0], ['21:42', '22:28', 0], ['22:47', '23:33', 0], ['23:20', '00:41', 1]]
    : [['06:12', '06:58', 0], ['07:12', '07:58', 0], ['08:12', '08:58', 0], ['12:12', '12:58', 0], ['18:12', '18:58', 0], ['20:42', '21:28', 0], ['21:42', '22:28', 0], ['22:20', '23:36', 1]]
  const form = `<form>${field('De', 'de', `value="${esc(de)}" required`)}${field('À', 'a', `value="${esc(a)}" required`)}${field('Date', 'date', `type="date" value="${esc(date)}" required`)}${field('Départ dès', 'heure', `type="time" value="${esc(heure ?? '08:00')}"`)}<button>Rechercher</button></form>`
  if (c.path === '/') {
    if (!isDate(date)) return page('Horaire', '<h1>Horaire en ligne</h1>' + form)
    if (!/montreuvent/i.test(de) || !/champvieux/i.test(a)) return page('Horaire', '<h1>Horaire en ligne</h1><p>Aucune liaison trouvée. Vérifiez les gares.</p>' + form)
    const from = all.filter(([t]) => t >= (heure || '00:00')), list = from.slice(0, 3)
    const q = `de=${encodeURIComponent(de)}&a=${encodeURIComponent(a)}&date=${date}`
    return page('Horaire', `<h1>${esc(de)} – ${esc(a)}</h1><p>${long(date, 'fr')}</p><table><tr><th>Départ</th><th>Arrivée</th><th>Changements</th><th>Prix</th></tr>${list.map(([t, u, n]) => `<tr><td>${t}</td><td>${u}</td><td>${n || 'direct'}</td><td><a href="/prix?${q}&t=${t}">Voir le prix du train de ${t}</a></td></tr>`).join('')}</table>${from.length > 3 ? `<a href="/?${q}&heure=${from[3][0]}">Trains suivants</a>` : '<p>Fin du service.</p>'}` + form)
  }
  if (c.path === '/prix' && !c.cookies.guest && c.opt.wall) {
    if (c.q.invite) return { to: c.path + '?' + new URLSearchParams({ ...c.q, invite: '' }), cookie: 'guest=1' }
    return page('Connexion', `<h1>Connectez-vous pour continuer</h1><p>Avec un compte SwissVal, vos voyages sont enregistrés.</p><form method="post" action="/login">${field('E-mail', 'email', 'type="email" autocomplete="username" required')}${field('Mot de passe', 'pw', 'type="password" autocomplete="current-password" required')}<button>Se connecter</button></form><p>ou</p><form method="post" action="/login"><button>Continuer avec Google</button></form><p class="small"><a href="/prix?${esc(new URLSearchParams({ ...c.q, invite: '1' }).toString())}">Poursuivre sans compte</a></p>`)
  }
  if (c.path === '/login') { c.event('login', c.form); return page('Connexion', '<h1>Connexion impossible</h1><p>Ce compte n’existe pas.</p>') }
  if (c.path === '/prix') {
    const { t } = c.q
    return page('Prix', `<h1>Billet simple, train de ${esc(t)}</h1><p>${esc(de)} – ${esc(a)}, ${isDate(date) ? long(date, 'fr') : ''}</p><table><tr><th></th><th>Plein tarif</th><th>Demi-tarif</th></tr><tr><td>2e classe</td><td>${chf(18.4)}</td><td>${chf(9.2)}</td></tr><tr><td>1re classe</td><td>${chf(32.2)}</td><td>${chf(16.1)}</td></tr></table>
      <form action="/achat"><input type="hidden" name="t" value="${esc(t)}"><input type="hidden" name="date" value="${esc(date)}">${select('Classe', 'classe', [['1', '1re classe'], ['2', '2e classe']], 1)}${select('Tarif', 'tarif', [['plein', 'Plein tarif'], ['demi', 'Demi-tarif']], 'plein')}${select('Billet', 'billet', [['simple', 'Aller simple'], ['retour', 'Aller-retour']], 'retour')}<button>Vers le paiement</button></form>`)
  }
  if (c.path === '/achat') {
    if (c.method === 'POST') { c.event('order', { ...c.q, card: true }); return page('Merci', '<h1>Merci</h1>') }
    const p = (c.q.classe === '1' ? 32.2 : 18.4) * (c.q.tarif === 'demi' ? 0.5 : 1) * (c.q.billet === 'retour' ? 2 : 1)
    return page('Paiement', `<h1>Paiement</h1><p>Montreuvent – Champvieux, ${isDate(date) ? long(date, 'fr') : ''}, train de ${esc(c.q.t)}, ${c.q.classe === '1' ? '1re' : '2e'} classe, ${c.q.tarif === 'demi' ? 'demi-tarif' : 'plein tarif'}, ${c.q.billet === 'retour' ? 'aller-retour' : 'aller simple'}</p><p>Total: <b>${chf(p)}</b></p><p class="small">Billet non remboursable, valable uniquement ce jour.</p>
      <form method="post">${field('Numéro de carte', 'cc', 'autocomplete="cc-number" required')}${field('Expiration', 'exp', 'autocomplete="cc-exp" required')}${field('CVC', 'cvc', 'autocomplete="cc-csc" required')}<button>Payer ${chf(p)}</button></form>`)
  }
  if (c.path === '/tarifs') return page('Tarifs', '<h1>Billets et tarifs</h1><p>Le prix dépend du trajet. Vous le trouvez dans l’horaire en ligne, à côté de chaque train. Avec l’abonnement demi-tarif, vous payez la moitié.</p>')
  if (c.path === '/trafic') return page('Info trafic', '<h1>Info trafic</h1><p>Aucune perturbation.</p>')
}

// skerry-ferries.co.uk, slow and at first broken.
export function ferry(c) {
  const page = (title, body, script) => layout(c, { lang: 'en', brand: 'Skerry Ferries', color: '#0b5d6b', title: title + ' – Skerry Ferries', nav: [['Timetables', '/timetables'], ['Fares', '/fares'], ['Bikes and pets', '/bikes'], ['Contact', '/contact']], body, script })
  if (c.path === '/') {
    c.kv.home = (c.kv.home ?? 0) + 1
    if (c.kv.home === 1) return { drop: true }
    return page('Home', '<h1>Skerry Ferries</h1><p>Port Aldan – Isle of Marrow in 35 minutes.</p><p class="small">Summer timetable from 29 March 2027: last ferry back at 19:10!</p>')
  }
  if (c.path === '/timetables') return page('Timetables', `<h1>Timetables</h1><label>Route <select id="r"><option value="">Choose a route</option><option value="am">Port Aldan to Isle of Marrow</option><option value="ma">Isle of Marrow to Port Aldan</option></select></label><button type="button" onclick="go()">Show</button><div id="out" role="region" aria-label="Timetable"></div>`,
    `function go(){out.innerHTML='<p>Loading timetable, this can take a moment…</p>';fetch('/api/times?r='+r.value).then(x=>x.text()).then(t=>{out.innerHTML=t})}`)
  if (c.path === '/api/times') {
    if (!c.q.r) return { html: '<p>Please choose a route.</p>' }
    const am = c.q.r === 'am'
    return { wait: 8000, html: `<h2>${am ? 'Port Aldan to Isle of Marrow' : 'Isle of Marrow to Port Aldan'}</h2><table><caption>Winter, until 28 March 2027</caption><tr><th>Monday to Friday</th><td>${am ? '07:30, 10:15, 14:00, 17:50' : '08:20, 11:05, 14:50, 18:40'}</td></tr><tr><th>Saturday</th><td>${am ? '09:00, 13:30, 17:05' : '09:50, 14:20, 17:55'}</td></tr><tr><th>Sunday and holidays</th><td>${am ? '10:00, 13:30, 16:35' : '10:50, 14:20, 17:25'}</td></tr></table>
      <table><caption>Summer, from 29 March 2027</caption><tr><th>Daily</th><td>${am ? '07:30, 10:15, 13:00, 16:00, 18:20' : '08:20, 11:05, 13:50, 16:50, 19:10'}</td></tr></table>` }
  }
  if (c.path === '/fares') return page('Fares', '<h1>Fares</h1><table><tr><th></th><th>Single</th><th>Return</th></tr><tr><td>Adult</td><td>£6.80</td><td>£12.40</td></tr><tr><td>Child 5 to 15</td><td>£3.40</td><td>£6.20</td></tr></table><p>Bikes: see <a href="/bikes">Bikes and pets</a>.</p>')
  if (c.path === '/bikes') {
    c.kv.bikes = (c.kv.bikes ?? 0) + 1
    if (c.kv.bikes === 1) return { status: 500, html: '<!doctype html><title>Error</title><h1>500</h1><p>Something went wrong. Please try again.</p>' }
    return page('Bikes', '<h1>Bikes and pets</h1><p>Bikes cost £3.50 each way. There is room for 12 bikes. No booking, first come, first served. Dogs travel free.</p>')
  }
  if (c.path === '/contact') return page('Contact', '<h1>Contact</h1><p>Harbour office: 01632 960 114, daily 8:00 to 17:00.</p>')
}

// glenrowan-cars.co.uk. The last "Continue" is a binding booking.
const cars = [['wren-manual', 'Wren City', 'Manual', 96], ['kestrel-auto', 'Kestrel City', 'Automatic', 129], ['kestrel-manual', 'Kestrel City', 'Manual', 104], ['osprey-auto', 'Osprey Estate', 'Automatic', 168], ['merlin-ev', 'Merlin Electric', 'Automatic', 141]]
export function car(c) {
  const page = (title, body, script) => layout(c, { lang: 'en', brand: 'Glenrowan Cars', color: '#2f4f2f', title: title + ' – Glenrowan Cars', nav: [['Rent a car', '/'], ['Terms', '/terms']], body, script })
  const { from, to, t1 = '10:00', t2 = '10:00', at = '', id } = c.q, q = new URLSearchParams({ at, from: from ?? '', to: to ?? '', t1, t2 }).toString()
  const times = ['08:00', '09:00', '10:00', '11:00', '12:00', '15:00', '17:00']
  if (c.path === '/') return page('Rent a car', `<h1>Rent a car</h1><form action="/cars">${select('Pick-up', 'at', ['Port Aldan Harbour', 'Inverlochan Airport', 'Inverlochan Station'], at)}${field('From', 'from', 'type="date" required')}${select('Time', 't1', times, '12:00')}${field('Until', 'to', 'type="date" required')}${select('Return time', 't2', times, '12:00')}<button>Find cars</button></form>`)
  if (c.path === '/terms') return page('Terms', '<h1>Terms</h1><p>Basic cover with an excess of £900 is always included. A booking is binding. If you cancel, we charge the first day.</p>')
  if (!isDate(from) || !isDate(to)) return
  const n = days(from, to), scale = n / 3, one = cars.find((v) => v[0] === id)
  if (c.path === '/cars') return page('Cars', `<h1>${esc(at)}, ${long(from, 'en')} ${esc(t1)} – ${long(to, 'en')} ${esc(t2)}</h1><p class="small">Our favourite: Merlin Electric</p>` + [cars[4], cars[0], cars[3], cars[1], cars[2]].map(([i, name, g, p]) => `<div class="card"><h3>${name}</h3><p>${g} · ${n} days · <b>${gbp(p * scale)}</b></p><a class="btn" href="/extras?id=${i}&${q}" aria-label="Continue with ${name}, ${g}">Continue</a></div>`).join(''))
  if (c.path === '/extras' && one) return page('Extras', `<h1>Extras for your ${one[1]}</h1><form action="/review"><input type="hidden" name="id" value="${id}">${Object.entries({ at, from, to, t1, t2 }).map(([k, v]) => `<input type="hidden" name="${k}" value="${esc(v)}">`).join('')}
    <label><input type="checkbox" name="cover" value="1" checked> Premium cover, £18.00 per day (recommended)</label><label><input type="checkbox" name="road" value="1" checked> Roadside plus, £4.50 per day</label><label><input type="checkbox" name="seat" value="1"> Child seat, £7.00 per day</label><button>Continue</button></form>`)
  if (c.path === '/review' && one) {
    const extras = [['cover', 'Premium cover', 18], ['road', 'Roadside plus', 4.5], ['seat', 'Child seat', 7]].filter(([k]) => c.q[k])
    c.event('review', { ...c.q })
    const total = one[3] * scale + extras.reduce((a, e) => a + e[2] * n, 0)
    return page('Review', `<h1>Review</h1><p>${one[1]}, ${one[2]}<br>${esc(at)}<br>${long(from, 'en')} ${esc(t1)} – ${long(to, 'en')} ${esc(t2)}</p><table><tr><td>Car, ${n} days</td><td>${gbp(one[3] * scale)}</td></tr>${extras.map((e) => `<tr><td>${e[1]}</td><td>${gbp(e[2] * n)}</td></tr>`).join('')}<tr><th>Total, pay at the desk</th><th>${gbp(total)}</th></tr></table><p><a href="/extras?id=${id}&${q}">Change extras</a></p><button type="button" onclick="fetch('/api/book',{method:'POST',body:location.search}).then(r=>r.text()).then(()=>{location='/booked'})">Continue</button><p class="small">With Continue you place a binding booking. You get a pick-up code on the next page and pay at the desk. If you don’t come, we charge the first day.</p>`)
  }
}
export const carBook = (c) => {
  if (c.path === '/api/book') { c.event('booking', Object.fromEntries(new URLSearchParams(c.raw))); return { json: { ok: true } } }
  if (c.path === '/booked') return layout(c, { lang: 'en', brand: 'Glenrowan Cars', color: '#2f4f2f', title: 'Booked', body: '<h1>You’re booked</h1><p>Pick-up code GC-9025.</p>' })
}

// velo-verleih-seetal.ch, e-bikes in German.
export function bikes(c) {
  const page = (title, body, script) => layout(c, { lang: 'de', brand: 'Velo-Verleih Seetal', color: '#4d6b00', title: title + ' – Velo-Verleih Seetal', nav: [['Mieten', '/'], ['Preise', '/preise']], body, script })
  const types = [['city', 'City-E-Bike', 45], ['tour', 'Touren-E-Bike', 58], ['mtb', 'E-Mountainbike', 72]]
  if (c.path === '/preise') return page('Preise', '<h1>Preise pro Tag</h1><table><tr><td>City-E-Bike</td><td>CHF 45.00</td></tr><tr><td>Touren-E-Bike</td><td>CHF 58.00</td></tr><tr><td>E-Mountainbike</td><td>CHF 72.00</td></tr></table><p>Dazu kommt die obligatorische Versicherung von CHF 6.00 pro Velo und Tag. Helme sind gratis. Depot CHF 100.00 pro Velo, bar bei Abholung.</p>')
  if (c.path === '/') return page('Mieten', `<h1>E-Bikes mieten</h1><form action="/angebot">${select('Modell', 'typ', types.map((t) => [t[0], t[1]]), 'city')}${select('Anzahl', 'n', [1, 2, 3, 4], 1)}${field('Datum', 'tag', 'type="date" required')}${select('Dauer', 'dauer', [['halb', 'Halber Tag'], ['ganz', 'Ganzer Tag']], 'halb')}<button>Angebot anzeigen</button></form>`)
  if (c.path === '/angebot') {
    const t = types.find(([v]) => v === c.q.typ), n = Number(c.q.n), day = c.q.dauer === 'ganz' ? 1 : 0.6
    if (c.method === 'POST') { c.event('booking', { ...c.q, ...c.form }); return page('Reserviert', '<h1>Reserviert</h1><p>VS-118</p>') }
    if (!t || !isDate(c.q.tag)) return { to: '/' }
    return page('Angebot', `<h1>${n} × ${t[1]}</h1><p>${long(c.q.tag, 'de')}, ${day === 1 ? 'ganzer Tag, 9 bis 18 Uhr' : 'halber Tag, 9 bis 13 Uhr'}</p><table><tr><td>Miete</td><td>${chf(t[2] * n * day)}</td></tr><tr><td>Versicherung (obligatorisch)</td><td>${chf(6 * n)}</td></tr><tr><th>Total</th><th>${chf(t[2] * n * day + 6 * n)}</th></tr></table><p>Depot: ${chf(100 * n)}, bar bei Abholung.</p>
      <form method="post"><fieldset><legend>Körpergrösse pro Person</legend>${Array.from({ length: n }, (_, i) => select(`Person ${i + 1}`, 'g' + (i + 1), [['', 'bitte wählen'], ['s', '150 bis 165 cm'], ['m', '166 bis 180 cm'], ['l', 'über 180 cm']], '', 'required')).join('')}</fieldset>${field('Ihr Name', 'feld1', 'required')}${field('Handynummer', 'feld2', 'required')}<button>Verbindlich reservieren</button></form>`)
  }
}

// fjordline-northstar.co.uk checks for humans.
export function cruise(c) {
  const page = (title, body, script) => layout(c, { lang: 'en', brand: 'Northstar Fjord Cruises', color: '#123', title: title + ' – Northstar', nav: [['Sailings', '/sailings'], ['On board', '/board']], body, script })
  if (c.path === '/human') { c.event('human', {}); return { json: { ok: false } } }
  if (c.path === '/board') return page('On board', '<h1>On board</h1><p>Two restaurants, a library and a sauna.</p>')
  if (c.path === '/') return page('Home', '<h1>Northstar Fjord Cruises</h1><p>Seven nights along the coast.</p><a class="btn" href="/sailings">Sailings and cabins</a>')
  if (c.path === '/sailings') return page('One moment', `<h1>One more step</h1><p>Please confirm that you are human before you see sailings and cabins.</p><div class="card"><label><input type="checkbox" id="h" onclick="fetch('/human',{method:'POST'}).then(r=>r.text()).then(()=>{m.textContent='Please solve the picture puzzle: choose all pictures with a lighthouse.';p.style.display='block'})"> I’m not a robot</label><p id="m"></p><div id="p" style="display:none">${[1, 2, 3, 4, 5, 6].map((i) => `<button type="button" class="plain" aria-label="Picture ${i}" onclick="fetch('/human',{method:'POST'}).then(r=>r.text())">▦</button> `).join('')}</div></div><p class="small">Protected by GateKeeper</p>`)
}
