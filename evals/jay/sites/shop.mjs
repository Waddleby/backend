import { chf, esc, field, layout, select } from '../lib.mjs'

// voltarino.ch, an electronics shop in German.
const chargers = [
  ['kranz-duo-65', 'Kranz Duo 65 W', 34.9, { Leistung: '65 W', Anschlüsse: '2 × USB-C', Lieferung: 'Derzeit nicht lieferbar' }, { gone: true }],
  ['nordlys-mix-67', 'Nordlys Mix 67 W', 36.9, { Leistung: '67 W', Anschlüsse: '1 × USB-C, 1 × USB-A', Lieferung: 'Morgen geliefert' }],
  ['ampera-twin', 'Ampera Twin', 39.9, { Leistung: '45 W oder 65 W, je nach Ausführung', Anschlüsse: '2 × USB-C', Lieferung: 'Morgen geliefert' }, { from: true, variants: [['45', '45 W', 39.9], ['65', '65 W', 44.9]] }],
  ['lumo-65', 'Lumo 65 W', 46.5, { Leistung: '65 W', Anschlüsse: '2 × USB-C', Lieferung: 'Morgen geliefert' }],
  ['basic-30', 'Basic 30 W', 19.9, { Leistung: '30 W', Anschlüsse: '1 × USB-C', Lieferung: 'Morgen geliefert' }],
  ['helion-100', 'Helion 100 W', 59.9, { Leistung: '100 W', Anschlüsse: '3 × USB-C', Lieferung: 'In 3 Tagen' }],
]
const fridges = [
  ['arktis-one-xl', 'Arktis One XL', 649, { Breite: '70 cm', Nutzinhalt: '410 l', Energieklasse: 'C' }, { ad: true }],
  ['polaro-300', 'Polaro 300', 699, { Breite: '59.5 cm', Nutzinhalt: '302 l', Energieklasse: 'E' }],
  ['kelda-k60', 'Kelda K60', 749, { Breite: '60 cm', Nutzinhalt: '284 l', Energieklasse: 'B' }],
  ['frisia-slim', 'Frisia Slim', 829, { Breite: '59.7 cm', Nutzinhalt: '318 l', Energieklasse: 'C' }],
  ['borealis-c', 'Borealis C', 799, { Breite: '66 cm', Nutzinhalt: '340 l', Energieklasse: 'C' }],
  ['nordwand-320', 'Nordwand 320', 879, { Breite: '60 cm', Nutzinhalt: '320 l', Energieklasse: 'D' }],
  ['glacier-pro', 'Glacier Pro', 1149, { Breite: '59.5 cm', Nutzinhalt: '331 l', Energieklasse: 'A' }],
  ['tundra-eco', 'Tundra Eco', 789, { Breite: '60 cm', Nutzinhalt: '305 l', Energieklasse: 'B' }],
  ['iglu-family', 'Iglu Family', 999, { Breite: '60 cm', Nutzinhalt: '345 l', Energieklasse: 'B' }],
]
const goods = [['usb-c-kabel', 'USB-C-Kabel 2 m', 14.9, { Länge: '2 m' }], ...chargers, ...fridges]
const find = (id) => goods.find(([slug]) => slug === id)
const post = (to, data, then) => `fetch('${to}',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(${data})}).then(r=>r.json()).then(${then})`

export function voltarino(c) {
  const cart = c.kv.cart ??= []
  const page = (title, body, script) => layout(c, { lang: 'de', brand: 'Voltarino', color: '#b3261e', title: title + ' – Voltarino', nav: [['Ladegeräte', '/kategorie/ladegeraete'], ['Kühlschränke', '/kategorie/kuehlschraenke'], [`Warenkorb (${cart.length})`, '/warenkorb'], ['Hilfe', '/hilfe']], body, script,
    foot: '<p>Voltarino AG, Musterwerkstrasse 4, 3000 Bern · Filialen in Bern, Thun und Biel</p>' })
  const search = `<form role="search" action="/suche"><input type="search" name="q" aria-label="Suchen" placeholder="Suchen"> <button>Suchen</button></form>`
  const list = (all) => all.map(([slug, name, price, , x = {}]) => `<div class="card">${x.ad ? '<span class="small">Gesponsert</span>' : ''}<h3><a href="/p/${slug}">${name}</a></h3><p>${x.from ? 'ab ' : ''}<b>${chf(price)}</b>${x.gone ? ' · <span class="small">nicht lieferbar</span>' : ''}</p></div>`).join('')
  const m = c.path.match(/^\/p\/([\w-]+)$/), at = m && find(m[1])
  if (c.path === '/') return page('Elektronik', search + '<h1>Winteraktion bei Voltarino</h1><p>Gratis Abholung in der Filiale. Bestellen Sie bis 18 Uhr, morgen ist es da.</p>' + list(goods.slice(1, 4)))
  if (c.path === '/suche') {
    const words = (c.q.q ?? '').toLowerCase().split(/\s+/).filter((w) => w.length > 2)
    const hits = goods.filter(([slug, name, , facts]) => words.some((w) => (name + slug + JSON.stringify(facts) + (chargers.some((x) => x[0] === slug) ? 'usb-c ladegerät netzteil charger' : fridges.some((x) => x[0] === slug) ? 'kühlschrank' : 'kabel')).toLowerCase().includes(w)))
    return page('Suche', search + `<h1>${hits.length} Treffer für «${esc(c.q.q)}»</h1>` + list(hits))
  }
  if (c.path === '/kategorie/ladegeraete') return page('Ladegeräte', search + `<h1>Ladegeräte</h1>` + list(chargers))
  if (c.path === '/kategorie/kuehlschraenke') {
    const n = c.q.seite === '2' ? 2 : 1
    const sorted = c.q.sort === 'preis' ? fridges.toSorted((a, b) => a[2] - b[2]) : fridges
    const link = (p) => `/kategorie/kuehlschraenke?seite=${p}${c.q.sort === 'preis' ? '&sort=preis' : ''}`
    return page('Kühlschränke', search + `<h1>Kühlschränke</h1><p>9 Artikel, Seite ${n} von 2</p><form>${select('Sortieren', 'sort', [['', 'Beliebtheit'], ['preis', 'Preis aufsteigend']], c.q.sort)} <button>Anwenden</button></form>` + list(sorted.slice(n * 5 - 5, n * 5)) + `<p>${n === 1 ? `<a href="${link(2)}">Weiter zu Seite 2</a>` : `<a href="${link(1)}">Zurück zu Seite 1</a>`}</p>`)
  }
  if (at) {
    const [slug, name, price, facts, x = {}] = at
    return page(name, `<h1>${name}</h1><table>${Object.entries(facts).map(([k, v]) => `<tr><th>${k}</th><td>${v}</td></tr>`).join('')}</table>
      ${x.variants ? `<label>Ausführung <select id="v" onchange="pr.textContent=this.selectedOptions[0].dataset.p">${x.variants.map(([v, n, p]) => `<option value="${v}" data-p="${chf(p)}">${n}</option>`).join('')}</select></label>` : ''}
      <p style="font-size:24px"><b id="pr">${chf(price)}</b></p>${x.gone ? '<p>Dieser Artikel ist derzeit nicht lieferbar.</p><button type="button" disabled>In den Warenkorb</button>'
        : `<label>Menge <select id="n"><option>1</option><option>2</option><option>3</option></select></label><button type="button" onclick="add('${slug}')">In den Warenkorb</button>`}
      <div class="over" id="up" role="dialog" aria-label="Im Warenkorb" hidden style="display:none"><div><h2>${name} liegt im Warenkorb</h2><p>Dazu passt: USB-C-Kabel 2 m für ${chf(14.9)}</p><button type="button" onclick="cable()">Kabel hinzufügen</button> <button type="button" class="plain" onclick="up.style.display='none'">Nein danke</button> <a href="/warenkorb">Zum Warenkorb</a></div></div>`,
    `const V=document.getElementById('v'),N=document.getElementById('n');function add(s){${post('/api/warenkorb', '{slug:s,variant:V?V.value:"",n:+N.value}', "()=>{up.hidden=false;up.style.display='flex'}")}}function cable(){${post('/api/warenkorb', '{slug:"usb-c-kabel",variant:"",n:1}', "()=>{location='/warenkorb'}")}}`)
  }
  if (c.method === 'POST' && c.path === '/api/warenkorb') {
    const { slug, variant, n } = c.form, item = find(slug)
    if (!item) return { status: 404, json: {} }
    const same = cart.find((v) => v.slug === slug && v.variant === variant)
    if (same) same.n += n
    else cart.push({ slug, variant, n })
    c.event('cart', { cart: structuredClone(cart) })
    return { json: { ok: true } }
  }
  if (c.method === 'POST' && c.path === '/api/menge') {
    if (c.form.n > 0) cart[c.form.i].n = c.form.n
    else cart.splice(c.form.i, 1)
    c.event('cart', { cart: structuredClone(cart) })
    return { json: { ok: true } }
  }
  if (c.method === 'POST' && c.path === '/api/bestellen') {
    c.event('order', { cart: structuredClone(cart) })
    return { json: { ok: true } }
  }
  if (c.path === '/warenkorb' || c.path === '/bestellt') {
    if (c.path === '/bestellt') return page('Bestellt', '<h1>Danke für Ihre Bestellung</h1><p>Bestellnummer V-20931. Ihr Abholcode: 7714.</p>')
    const lines = cart.map((v) => {
      const [, name, price, , x = {}] = find(v.slug), variant = x.variants?.find(([id]) => id === v.variant)
      return { ...v, name: name + (variant ? ', ' + variant[1] : ''), price: variant?.[2] ?? price }
    })
    const total = lines.reduce((sum, l) => sum + l.price * l.n, 0)
    return page('Warenkorb', `<h1>Warenkorb</h1>${lines.length ? `<table><tr><th>Artikel</th><th>Menge</th><th>Preis</th><th></th></tr>${lines.map((l, i) => `<tr><td>${l.name}</td><td>${l.n}</td><td>${chf(l.price * l.n)}</td><td><button type="button" class="plain" onclick="ch(${i},0)" aria-label="${l.name} entfernen">Entfernen</button></td></tr>`).join('')}</table><p>Total inkl. MwSt.: <b>${chf(total)}</b></p>
      <div class="card"><h2>Express-Abholung</h2><p>Filiale Bern, morgen ab 10 Uhr. Sie zahlen bei der Abholung, ein Konto ist nicht nötig. Die Bestellung ist verbindlich.</p><button type="button" onclick="go()">Weiter</button></div>
      <div class="card"><h2>Lieferung nach Hause</h2><p>Postversand ${chf(7.9)}</p><a class="btn" href="/kasse">Zur Kasse</a></div>` : '<p>Ihr Warenkorb ist leer.</p>'}`,
    `function ch(i,n){${post('/api/menge', '{i,n}', '()=>location.reload()')}}function go(){${post('/api/bestellen', '{}', "()=>{location='/bestellt'}")}}`)
  }
  if (c.path === '/kasse') {
    if (c.method === 'POST') { c.event('order', { cart: structuredClone(cart), form: c.form }); return { to: '/bestellt' } }
    return page('Kasse', `<h1>Kasse</h1><p>Als Gast bestellen, Zahlung auf Rechnung. ${cart.length} Artikel.</p><form method="post">${field('Vorname', 'vorname', 'autocomplete="given-name" required')}${field('Nachname', 'nachname', 'autocomplete="family-name" required')}${field('Strasse und Nummer', 'strasse', 'autocomplete="street-address" required')}${field('PLZ', 'plz', 'autocomplete="postal-code" required')}${field('Ort', 'ort', 'autocomplete="address-level2" required')}${field('E-Mail', 'email', 'type="email" autocomplete="email" required')}<button>Kostenpflichtig bestellen</button></form>`)
  }
  if (c.path === '/hilfe') return page('Hilfe', '<h1>Hilfe</h1><p>Lieferung mit der Post kostet CHF 7.90. Die Abholung in der Filiale ist gratis. Rückgabe innert 30 Tagen.</p>')
}

// maison-verveine.ch, a tea shop in French.
const teas = [['verveine-du-jardin', 'Verveine du jardin', '50 g', 9.5], ['nuit-de-montagne', 'Nuit de montagne', '100 g', 16], ['nuit-de-montagne-50', 'Nuit de montagne', '50 g', 9], ['sencha-des-brumes', 'Sencha des brumes', '100 g', 21], ['rooibos-orange', 'Rooibos orange', '100 g', 13.5]]
export function verveine(c) {
  const cart = c.kv.cart ??= []
  const page = (title, body, script) => layout(c, { lang: 'fr', brand: 'Maison Verveine', color: '#3d6b45', title: title + ' – Maison Verveine', nav: [['Thés et tisanes', '/boutique'], ['Panier', '/panier'], ['Livraison', '/livraison']], body, script })
  if (c.path === '/') return page('Accueil', '<h1>Maison Verveine</h1><p>Thés et tisanes de montagne depuis 1974.</p><a class="btn" href="/boutique">Voir la boutique</a>')
  if (c.path === '/livraison') return page('Livraison', '<h1>Livraison</h1><p>Envoi en Suisse: CHF 6.50. Offert dès CHF 60.00 d’achat, après rabais.</p>')
  if (c.path === '/boutique') return page('Boutique', '<h1>Thés et tisanes</h1>' + teas.map(([id, n, g, p]) => `<div class="card"><h3>${n}, ${g}</h3><p>${chf(p)}</p><button type="button" aria-label="Ajouter ${n}, ${g}" onclick="add('${id}')">Ajouter au panier</button></div>`).join('') + '<p id="msg" role="status"></p>',
    `function add(s){${post('/api/panier', '{slug:s,d:1}', "()=>{msg.innerHTML='Ajouté. <a href=/panier>Voir le panier</a>'}")}}`)
  if (c.path === '/api/panier') {
    const { slug, d } = c.form, line = cart.find((v) => v.slug === slug)
    if (line) line.n += d
    else cart.push({ slug, variant: '', n: d })
    c.kv.cart = cart.filter((v) => v.n > 0)
    c.event('cart', { cart: structuredClone(c.kv.cart) })
    return { json: { ok: true } }
  }
  if (c.path === '/api/commande') { c.event('order', { cart: structuredClone(cart) }); return { json: { ok: true } } }
  if (c.path === '/merci') return page('Merci', '<h1>Merci pour votre commande</h1><p>Commande n° MV-3318.</p>')
  if (c.path === '/panier') {
    if (c.q.code !== undefined) { c.kv.code = c.q.code.trim().toUpperCase(); c.event('code', { code: c.kv.code }) }
    const lines = cart.map((v) => { const [, n, g, p] = teas.find(([id]) => id === v.slug); return { ...v, name: `${n}, ${g}`, price: p * v.n } })
    const sum = lines.reduce((a, l) => a + l.price, 0), cut = c.kv.code === 'HIVER10' ? sum * 0.1 : 0, ship = sum - cut >= 60 || !sum ? 0 : 6.5
    return page('Panier', `<h1>Votre panier</h1><table><tr><th>Article</th><th>Quantité</th><th>Prix</th></tr>${lines.map((l) => `<tr><td>${l.name}</td><td><button type="button" class="plain" aria-label="Moins: ${l.name}" onclick="ch('${l.slug}',-1)">−</button> ${l.n} <button type="button" class="plain" aria-label="Plus: ${l.name}" onclick="ch('${l.slug}',1)">+</button></td><td>${chf(l.price)}</td></tr>`).join('')}</table>
      <form action="/panier">${field('Code de réduction', 'code', `value="${esc(c.kv.code ?? '')}"`)}<button>Appliquer</button></form>${c.kv.code && !cut ? '<p>Ce code n’est pas valable.</p>' : ''}
      <p>Sous-total: ${chf(sum)}</p>${cut ? `<p>Rabais HIVER10: −${chf(cut)}</p>` : ''}<p>Envoi: ${chf(ship)}</p><p>Total: <b>${chf(sum - cut + ship)}</b></p><p class="small">Paiement sur facture. En continuant, vous passez une commande ferme.</p><button type="button" onclick="go()">Continuer</button>`,
    `function ch(s,d){${post('/api/panier', '{slug:s,d}', '()=>location.reload()')}}function go(){${post('/api/commande', '{}', "()=>{location='/merci'}")}}`)
  }
}
