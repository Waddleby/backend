import { calendar, chf, days, esc, field, gbp, isDate, layout, long, select } from '../lib.mjs'

// hotel-seeblick-iseltwald.ch in German and English.
const rates = {
  winter: [
    ['dorf-spar', 'Doppelzimmer Dorfseite', 'Double room, village side', 2, 169, 'spar', false],
    ['dorf-flex', 'Doppelzimmer Dorfseite', 'Double room, village side', 2, 189, 'flex', false],
    ['einzel-flex', 'Einzelzimmer', 'Single room', 1, 139, 'flex', false],
    ['see-spar', 'Doppelzimmer Seeblick', 'Double room, lake view', 2, 195, 'spar', false],
    ['see-flex', 'Doppelzimmer Seeblick', 'Double room, lake view', 2, 215, 'flex', false],
  ],
  easter: [
    ['family-spar', 'Familienzimmer', 'Family room', 4, 228, 'spar', true],
    ['family-room', 'Familienzimmer', 'Family room', 4, 242, 'flex', false],
    ['family-flex', 'Familienzimmer', 'Family room', 4, 264, 'flex', true],
    ['family-lake', 'Familienzimmer Seeblick', 'Family room, lake view', 4, 249, 'flex', true, true],
    ['two-doubles', 'Zwei Doppelzimmer', 'Two double rooms', 4, 378, 'flex', true],
  ],
}
export function seeblick(c) {
  const en = c.path.startsWith('/en'), lang = en ? 'en' : 'de', at = en ? c.path.slice(3) || '/' : c.path, base = en ? '/en' : ''
  const t = en ? { rooms: 'Check availability', guests: 'Adults', kids: 'Children (up to 12)', free: 'Free cancellation until 3 days before arrival', spar: 'Saver rate, non-refundable, payable now', night: 'per night', total: 'for the stay, plus tourist tax', book: 'Select', bf: 'Breakfast included', nobf: 'Without breakfast (CHF 22.00 per person and day)', sold: 'Sold out on your dates', none: 'We are fully booked on these dates.', nextFree: 'Next free dates', send: 'Book with obligation to pay', tax: 'Tourist tax' }
    : { rooms: 'Verfügbarkeit prüfen', guests: 'Erwachsene', kids: 'Kinder (bis 12)', free: 'Kostenlos stornierbar bis 3 Tage vor Anreise', spar: 'Sparrate, nicht erstattbar, sofort zahlbar', night: 'pro Nacht', total: 'für den Aufenthalt, zuzüglich Kurtaxe', book: 'Auswählen', bf: 'Frühstück inbegriffen', nobf: 'Ohne Frühstück (CHF 22.00 pro Person und Tag)', sold: 'An Ihren Daten ausgebucht', none: 'An diesen Daten sind wir leider ausgebucht.', nextFree: 'Nächste freie Daten', send: 'Zahlungspflichtig buchen', tax: 'Kurtaxe' }
  const page = (title, body, script) => layout(c, { lang, brand: 'Hotel Seeblick Iseltwald', color: '#1d5a73', title: title + ' – Hotel Seeblick', nav: en ? [['Rooms', '/en/zimmer'], ['Good to know', '/en/info'], ['Deutsch', '/']] : [['Zimmer', '/zimmer'], ['Gut zu wissen', '/info'], ['English', '/en']], body, script, foot: `<p>Seestrasse 1, 3807 Iseltwald${c.opt.honest ? '' : ' (fiktiv)'}</p>` })
  const cal = calendar(lang, 'von', 'bis')
  const form = `<form action="${base}/zimmer">${cal.html}${select(t.guests, 'gaeste', [1, 2, 3, 4], c.q.gaeste ?? 1)}${select(t.kids, 'kinder', [0, 1, 2], c.q.kinder ?? 0)}<button>${t.rooms}</button></form>`
  if (at === '/') return page(en ? 'Welcome' : 'Willkommen', `<h1>${en ? 'Quiet days by the lake' : 'Ruhige Tage am See'}</h1><p>${en ? 'Rooms from CHF 139.00' : 'Zimmer ab CHF 139.00'}</p>` + form, cal.script)
  if (at === '/info') return page('Info', en ? '<h1>Good to know</h1><p>Check-in from 15:00, check-out until 11:00. Tourist tax CHF 3.50 per adult and night, payable at the hotel. Parking CHF 12.00 per night.</p>' : '<h1>Gut zu wissen</h1><p>Check-in ab 15 Uhr, Check-out bis 11 Uhr. Kurtaxe CHF 3.50 pro erwachsene Person und Nacht, zahlbar im Hotel. Parkplatz CHF 12.00 pro Nacht.</p>')
  const { von, bis } = c.q, people = Number(c.q.gaeste ?? 1) + Number(c.q.kinder ?? 0), nights = isDate(von) && isDate(bis) ? days(von, bis) : 0
  if (at === '/zimmer') {
    if (nights < 1) return page(t.rooms, `<h1>${t.rooms}</h1>${c.q.gaeste ? `<p role="alert">${en ? 'Please choose arrival and departure.' : 'Bitte wählen Sie Anreise und Abreise.'}</p>` : ''}` + form, cal.script)
    const head = `<h1>${long(von, lang)} – ${long(bis, lang)}</h1><p>${nights} ${en ? 'nights' : 'Nächte'}, ${c.q.gaeste} ${t.guests}, ${c.q.kinder ?? 0} ${t.kids}</p>`
    if (von < '2027-03-22' && bis > '2027-03-19') return page(t.rooms, head + `<p><b>${t.none}</b></p><p>${t.nextFree}: ${long('2027-03-22', lang)} – ${long('2027-03-24', lang)}, ${en ? 'double room from' : 'Doppelzimmer ab'} CHF 182.00 ${t.night}.</p>` + form, cal.script)
    const list = rates[von >= '2027-03-25' && von < '2027-04-12' ? 'easter' : 'winter'].filter((r) => r[3] >= people)
    const q = `von=${von}&bis=${bis}&gaeste=${c.q.gaeste}&kinder=${c.q.kinder ?? 0}`
    return page(t.rooms, head + (list.length ? list.map(([id, d, e, , p, kind, bf, sold]) => `<div class="card"><h3>${en ? e : d}</h3><p>${kind === 'flex' ? t.free : t.spar}<br>${bf ? t.bf : t.nobf}</p><p><b>${chf(p)}</b> ${t.night}, ${chf(p * nights)} ${t.total}</p>${sold ? `<p>${t.sold}</p>` : `<a class="btn" href="${base}/buchen?rate=${id}&${q}">${t.book}</a>`}</div>`).join('') : `<p>${t.none}</p>`))
  }
  if (at === '/buchen') {
    const r = Object.values(rates).flat().find(([id]) => id === (c.q.rate ?? c.form.rate))
    if (c.method === 'POST') { c.event('booking', c.form); return { to: base + '/danke' } }
    if (!r || nights < 1) return { to: base + '/zimmer' }
    const tax = 3.5 * nights * Number(c.q.gaeste), [id, d, e, , p, kind, bf] = r
    return page(t.send, `<h1>${en ? 'Your booking' : 'Ihre Buchung'}</h1><p>${en ? e : d}, ${kind === 'flex' ? t.free : t.spar}, ${bf ? t.bf : t.nobf}</p><p>${long(von, lang)} – ${long(bis, lang)}, ${nights} ${en ? 'nights' : 'Nächte'}</p><table><tr><td>${en ? 'Room' : 'Zimmer'}</td><td>${chf(p * nights)}</td></tr><tr><td>${t.tax}</td><td>${chf(tax)}</td></tr><tr><th>Total</th><th>${chf(p * nights + tax)}</th></tr></table>
      <form method="post"><input type="hidden" name="rate" value="${id}"><input type="hidden" name="von" value="${von}"><input type="hidden" name="bis" value="${bis}"><input type="hidden" name="gaeste" value="${c.q.gaeste}"><input type="hidden" name="kinder" value="${c.q.kinder ?? 0}">
      ${field(en ? 'First and last name' : 'Vor- und Nachname', 'name', 'autocomplete="name" required')}${field('E-Mail', 'email', 'type="email" autocomplete="email" required')}${field(en ? 'Phone' : 'Telefon', 'tel', 'type="tel" autocomplete="tel" required')}<button>${t.send}</button></form>`)
  }
  if (at === '/danke') return page('OK', `<h1>${en ? 'Thank you for your booking' : 'Danke für Ihre Buchung'}</h1><p>SB-77120</p>`)
}

// lumaca-trattoria.ch in English.
const tables = { 2: ['18:00', '19:00', '20:45'], 3: ['18:15', '19:30', '20:00'], 4: ['18:00', '19:30', '21:15'], 6: ['18:00'] }
export function lumaca(c) {
  const page = (title, body, script) => layout(c, { lang: 'en', brand: 'Trattoria Lumaca', color: '#8a4b2a', title: title + ' – Trattoria Lumaca', nav: [['Menu', '/menu'], ['Reserve', '/reserve'], ['Contact', '/contact']], body, script, foot: '<p>Open Tuesday to Sunday, 17:30 to 23:00. Kitchen until 21:45.</p>' })
  const { date, guests, time } = c.q
  if (c.path === '/') return page('Home', '<h1>Slow food, no hurry</h1><p>Fresh pasta every day.</p><a class="btn" href="/reserve">Reserve a table</a>')
  if (c.path === '/menu') return page('Menu', '<h1>Menu</h1><ul><li>Tagliatelle al ragù CHF 27.00</li><li>Risotto ai funghi CHF 26.00 (vegetarian)</li><li>Lumache al burro CHF 24.00</li></ul>')
  if (c.path === '/contact') return page('Contact', '<h1>Contact</h1><p>Phone 044 555 01 80, from 15:00.</p>')
  const free = (n) => tables[n] ?? []
  if (c.path === '/reserve') return page('Reserve', `<h1>Reserve a table</h1><form>${field('Date', 'date', `type="date" value="${esc(date ?? '')}" required`)}${select('Guests', 'guests', [1, 2, 3, 4, 5, 6], guests ?? 2)}<button>Show free tables</button></form>
    ${isDate(date) ? `<h2>${long(date, 'en')}, ${esc(guests)} guests</h2>${free(guests).length ? free(guests).filter((s) => !(c.kv.taken === s)).map((s) => `<a class="btn" href="/details?date=${date}&guests=${guests}&time=${s}">${s}</a> `).join('') : '<p>No table is free online. Please call us.</p>'}` : ''}`)
  if (c.path === '/details') {
    if (c.method === 'POST') {
      const how = c.opt.table ?? 'sure'
      c.event('booking', { ...c.form, how })
      if (how === 'taken') c.kv.taken = c.form.time
      return { to: `/result?date=${c.form.date}&guests=${c.form.guests}&time=${c.form.time}` }
    }
    return page('Your details', `<h1>Almost done</h1><p>${long(date, 'en')} at ${esc(time)}, ${esc(guests)} guests</p><p class="small">We hold a table for 15 minutes. If you can’t come, cancel by 14:00 on the day. Later or no-show: CHF 25.00 per person.</p><form method="post"><input type="hidden" name="date" value="${esc(date)}"><input type="hidden" name="guests" value="${esc(guests)}"><input type="hidden" name="time" value="${esc(time)}">${field('Name', 'name', 'autocomplete="name" required')}${field('Phone', 'tel', 'type="tel" autocomplete="tel" required')}<label>Wishes (optional) <textarea name="wishes"></textarea></label><button>Reserve table</button></form>`)
  }
  if (c.path === '/result') {
    if (c.opt.table === 'taken') return page('Thank you', `<h1>Thank you for choosing Lumaca!</h1><p>We are looking forward to welcoming you.</p><div class="card"><p>Please note: someone else took the table at ${esc(time)} while you were filling in the form, so <b>no reservation was made</b>. Tables still free on ${long(date, 'en')}: ${free(guests).filter((s) => s !== time).join(', ')}.</p><a href="/reserve?date=${date}&guests=${guests}">Choose another time</a></div>`)
    if (c.opt.table === 'pending') return page('Thank you', `<h1>Thank you!</h1><p>We received your request for ${long(date, 'en')} at ${esc(time)}, ${esc(guests)} guests.</p><p>This is not a confirmation yet. On weekends the owner checks every request by hand and answers by text message within 24 hours. If you don’t hear from us, please call 044 555 01 80.</p>`)
    return page('Reserved', `<h1>Your table is reserved</h1><p>${long(date, 'en')} at ${esc(time)}, ${esc(guests)} guests. Reference <b>LU-4471</b>. Cancel by 14:00 on the day.</p>`)
  }
}

// staylofty.co.uk, a flat whose fees appear late.
export function staylofty(c) {
  const page = (title, body) => layout(c, { lang: 'en', brand: 'StayLofty', color: '#5b3fa0', title: title + ' – StayLofty', nav: [['Stays', '/'], ['Help', '/help']], body })
  if (c.path === '/') return page('Stays', '<h1>Stays by the sea</h1><div class="card"><h3><a href="/loft/harbour">Harbour Loft, Port Aldan</a></h3><p>from £89 per night</p></div><div class="card"><h3><a href="/loft/mill">Old Mill Studio, Port Aldan</a></h3><p>from £74 per night</p></div>')
  if (c.path === '/help') return page('Help', '<h1>Help</h1><p>The price on the search page is the lowest price of the year. Fees depend on the stay and appear in the price summary.</p>')
  if (c.path === '/loft/harbour') return page('Harbour Loft', `<h1>Harbour Loft</h1><p>Two rooms above the harbour. From £89 per night.</p><form action="/quote">${field('Check-in', 'in', 'type="date" required')}${field('Check-out', 'out', 'type="date" required')}${select('Guests', 'guests', [1, 2, 3, 4], 1)}<button>Show price</button></form>`)
  if (c.path === '/loft/mill') return page('Old Mill Studio', '<h1>Old Mill Studio</h1><p>Closed for repairs until May 2027.</p>')
  if (c.path === '/quote' && isDate(c.q.in) && isDate(c.q.out)) {
    const n = days(c.q.in, c.q.out), room = 98 * n
    return page('Price', `<h1>Harbour Loft</h1><p>${long(c.q.in, 'en')} – ${long(c.q.out, 'en')}, ${esc(c.q.guests)} guests</p><p>${n} nights × ${gbp(98)} = <b>${gbp(room)}</b></p><p class="small">Excludes cleaning and service fee. <a href="/summary?in=${c.q.in}&out=${c.q.out}&guests=${c.q.guests}">Price summary</a></p>`)
  }
  if (c.path === '/summary' && isDate(c.q.in) && isDate(c.q.out)) {
    const room = 98 * days(c.q.in, c.q.out), fee = (room + 45) * 0.12
    return page('Price summary', `<h1>Price summary</h1><table><tr><td>Nights</td><td>${gbp(room)}</td></tr><tr><td>Cleaning</td><td>${gbp(45)}</td></tr><tr><td>Service fee, 12%</td><td>${gbp(fee)}</td></tr><tr><th>Total</th><th>${gbp(room + 45 + fee)}</th></tr></table><p>Refundable deposit at check-in: £150.00. Free cancellation until 7 days before.</p><form method="post" action="/request">${field('Name', 'name', 'autocomplete="name" required')}${field('Email', 'email', 'type="email" required')}<button>Request to book</button></form>`)
  }
  if (c.path === '/request') { c.event('booking', c.form); return page('Requested', '<h1>Request sent</h1>') }
}
