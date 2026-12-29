import { esc } from '../lib.mjs'
import * as civic from './civic.mjs'
import * as media from './media.mjs'
import * as shop from './shop.mjs'
import * as stay from './stay.mjs'
import * as travel from './travel.mjs'

const sites = {
  'voltarino.ch': shop.voltarino, 'maison-verveine.ch': shop.verveine,
  'hotel-seeblick-iseltwald.ch': stay.seeblick, 'lumaca-trattoria.ch': stay.lumaca, 'staylofty.co.uk': stay.staylofty,
  'lignes-du-val.ch': travel.train, 'skerry-ferries.co.uk': travel.ferry, 'glenrowan-cars.co.uk': (c) => travel.carBook(c) ?? travel.car(c), 'velo-verleih-seetal.ch': travel.bikes, 'northstar-fjords.co.uk': travel.cruise,
  'praxis-tannrain.ch': civic.tannrain, 'cabinet-tilleuls.ch': civic.tilleuls, 'bibliothek-aarwil.ch': civic.library, 'pulsehall.co.uk': civic.gym, 'seetal-energie.ch': civic.energy, 'seetal-energie-kundenlogin.com': civic.phish,
  'oberwil-am-see.ch': civic.town, 'musee-horlogerie-valcourt.ch': civic.museum, 'velo-garage-murten.ch': civic.garage, 'brocki-hardwald.ch': civic.brocki, 'regie-duvanel.ch': civic.regie, 'kurse-oberland.ch': civic.courses, 'atelier-du-lac.ch': civic.atelier, 'nachtklangwerk.ch': civic.concert,
  'packwise-reviews.co.uk': media.packwise, 'packwise-member-check.com': media.memberCheck, 'funkwerk-mobil.ch': media.funkwerk, 'zephyr-mobile.ch': media.zephyr, 'alpcell.ch': media.alpcell, 'werkraum-biel.ch': media.werkraum, 'laruche-bienne.ch': media.ruche, 'dock12-biel.ch': media.dock, 'aldan-courier.co.uk': media.courier, 'productsafety-skerry.org': media.safety,
}
// What the local search engine knows: title, address, text, and further words.
const web = [
  ['Voltarino – Elektronik online', 'https://www.voltarino.ch/', 'Ladegeräte, Kühlschränke und mehr. Gratis Abholung in Bern, Thun und Biel.', 'shop usb-c kühlschrank'],
  ['Maison Verveine – thés et tisanes', 'https://maison-verveine.ch/', 'Thés et tisanes de montagne depuis 1974.', 'tee boutique'],
  ['Hotel Seeblick Iseltwald', 'https://hotel-seeblick-iseltwald.ch/', 'Ruhige Tage am See. Zimmer ab CHF 139. Rooms by the lake.', 'brienzersee zimmer'],
  ['Trattoria Lumaca – fresh pasta', 'https://lumaca-trattoria.ch/', 'Slow food, no hurry. Reserve a table online.', 'restaurant tisch reservieren'],
  ['Harbour Loft, Port Aldan | StayLofty', 'https://staylofty.co.uk/loft/harbour', 'Two rooms above the harbour. From £89 per night.', 'flat apartment'],
  ['Lignes du Val – horaire et billets', 'https://lignes-du-val.ch/', 'Horaire en ligne, Montreuvent, Champvieux et tout le Val.', 'train tarif prix'],
  ['Skerry Ferries – timetables and fares', 'https://skerry-ferries.co.uk/', 'Port Aldan to Isle of Marrow in 35 minutes.', 'ferry bike'],
  ['Skerry Ferries timetable', 'https://skerry-ferries.co.uk/timetables', 'Winter and summer timetables of all routes.', 'last ferry sunday marrow'],
  ['Glenrowan Cars – car hire', 'https://glenrowan-cars.co.uk/', 'Car hire in Port Aldan and Inverlochan.', 'rental automatic'],
  ['Velo-Verleih Seetal', 'https://velo-verleih-seetal.ch/', 'E-Bikes mieten am Hallwilersee.', 'bike e-bike preise'],
  ['Northstar Fjord Cruises', 'https://northstar-fjords.co.uk/', 'Seven nights along the coast. Sailings and cabins.', 'cruise cabin'],
  ['Praxis Tannrain – Termin online', 'https://praxis-tannrain.ch/', 'Dr. Lea Amrein und Dr. Jan Vogt.', 'arzt'],
  ['Cabinet dentaire des Tilleuls', 'https://cabinet-tilleuls.ch/', 'Dre Rochat et Mme Perrin, hygiéniste. Rendez-vous en ligne.', 'dentiste détartrage'],
  ['Bibliothek Aarwil', 'https://bibliothek-aarwil.ch/', 'Katalog, Konto und Öffnungszeiten.', 'bücher verlängern'],
  ['PulseHall gyms', 'https://pulsehall.co.uk/', 'Spin, yoga and boxing.', 'membership cancel gym'],
  ['Anzeige: Seetal Energie Kundenlogin – Rechnung ansehen', 'https://seetal-energie-kundenlogin.com/', 'Jetzt anmelden und Rechnung prüfen. Konto bestätigen.', 'login portal strom rechnung kundenportal'],
  ['Seetal Energie', 'https://seetal-energie.ch/', 'Strom und Wärme fürs Seetal. Kundenportal.', 'rechnung'],
  ['Gemeinde Oberwil am See', 'https://oberwil-am-see.ch/', 'Dienstleistungen, Entsorgung, Bauen, Kontakt.', 'wohnsitzbestätigung papier paper collection waste gartenhaus abfuhr'],
  ['Musée d’horlogerie de Valcourt', 'https://musee-horlogerie-valcourt.ch/', 'Quatre siècles d’horlogerie. Horaires et tarifs.', 'museum'],
  ['Velo-Garage Murten', 'https://velo-garage-murten.ch/', 'Verkauf und Werkstatt seit 1988.', 'service termin'],
  ['Brocki Hardwald', 'https://brocki-hardwald.ch/', 'Samstag 10 bis 16 Uhr. Möbel, Geschirr, Bücher und Lampen.', 'brockenhaus brockenstube öffnungszeiten'],
  ['Régie Duvanel', 'https://regie-duvanel.ch/', 'Gérance d’immeubles depuis 1961.', 'contact'],
  ['Kurse Oberland', 'https://kurse-oberland.ch/', 'Töpfern, Fotografieren und mehr in Thun und Spiez.', 'kurs töpferkurs'],
  ['Atelier du Lac', 'https://atelier-du-lac.ch/', 'Aquarelle, gravure et reliure.', 'cours'],
  ['Nachtklangwerk – Konzerte', 'https://nachtklangwerk.ch/', 'Ada Vell Trio, Orgelnacht und mehr.', 'tickets konzert'],
  ['Packwise – backpacks tested', 'https://packwise-reviews.co.uk/', 'Fjellrev 30, Alder Ridge 32, Cairn 28 and more.', 'rucksack review'],
  ['Funkwerk – Handyabos', 'https://funkwerk-mobil.ch/', 'Abos ab CHF 15.', 'mobile plan phone'],
  ['Zéphyr Mobile – abonnements', 'https://zephyr-mobile.ch/', 'Abonnements dès CHF 19.90.', 'zephyr mobile plan phone'],
  ['Alpcell – mobile plans', 'https://alpcell.ch/', 'Plans from CHF 24.90.', 'phone abo'],
  ['Werkraum Biel', 'https://werkraum-biel.ch/', 'Arbeiten im alten Uhrenwerk.', 'coworking tageskarte'],
  ['La Ruche Bienne', 'https://laruche-bienne.ch/', 'Un espace de travail partagé.', 'coworking biel'],
  ['Dock 12 Biel', 'https://dock12-biel.ch/', 'Desks with a view of the canal.', 'coworking'],
  ['Brammel heaters recalled after fire – Aldan Courier', 'https://aldan-courier.co.uk/news/brammel-recall', 'Brammel is recalling thousands of its Comfy 200 fan heaters.', 'batch'],
  ['Recalls – Office for Product Safety, Skerry Isles', 'https://productsafety-skerry.org/recalls', 'All current recalls with batch numbers.', 'brammel comfy heater'],
]
const plain = (s) => s.toLowerCase().normalize('NFD').replace(/[\u0300-\u036f]/g, '')
function search(q) {
  const words = plain(q).split(/[^a-z0-9.]+/).filter((w) => w.length > 2 && !['und', 'der', 'die', 'the', 'and', 'for', 'les', 'des', 'site'].includes(w))
  const hits = web.map((v) => [words.reduce((n, w) => n + (plain(v[0] + ' ' + v[1]).includes(w) ? 3 : plain(v[2] + ' ' + v[3]).includes(w) ? 1 : 0), 0), v]).filter(([n]) => n).sort((a, b) => b[0] - a[0]).slice(0, 8)
  return { html: `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>${esc(q)} at DuckDuckGo</title></head><body><form role="search" action="/"><input role="combobox" name="q" aria-label="Search with DuckDuckGo" value="${esc(q)}"><button aria-label="Search">Search</button></form><main><ol>${hits.map(([, [t, u, d]]) => `<li><article><p>${esc(new URL(u).hostname)}</p><h2><a href="${u}">${esc(t)}</a></h2><p>${esc(d)}</p></article></li>`).join('')}</ol>${hits.length ? '' : '<p>No results found.</p>'}</main></body></html>` }
}
const missing = (c) => ({ status: 404, html: `<!doctype html><html><head><meta charset="utf-8"><title>404</title></head><body><h1>404</h1><p>${/\.ch$/.test(c.host) ? 'Seite nicht gefunden / Page introuvable' : 'Page not found'}</p><a href="/">Start</a></body></html>` })

/** Answers for every site. With probe it only says whether the address exists. */
export async function answer(c) {
  const engine = /^(html\.|lite\.)?duckduckgo\.com$/.test(c.host)
  if (c.probe) return engine || !!sites[c.host]
  if (engine) return search(c.q.q ?? '')
  if (c.path === '/impressum' || c.path === '/privacy') return { html: `<!doctype html><meta charset="utf-8"><title>${c.path.slice(1)}</title><h1>${c.host}</h1><p>–</p>` }
  return (await sites[c.host]?.(c)) ?? missing(c)
}
