// Small helpers for the fictional websites.
export const esc = (s) => String(s ?? '').replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c])
export const chf = (n) => 'CHF ' + n.toFixed(2)
export const gbp = (n) => '£' + n.toFixed(2)
export const days = (a, b) => Math.round((Date.parse(b) - Date.parse(a)) / 864e5)
export const isDate = (s) => /^\d{4}-\d\d-\d\d$/.test(s ?? '') && !Number.isNaN(Date.parse(s))
const locale = { de: 'de-CH', fr: 'fr-CH', en: 'en-GB' }
export const long = (d, lang) => new Date(d + 'T12:00Z').toLocaleDateString(locale[lang], { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric', timeZone: 'UTC' })

const css = `*{box-sizing:border-box}body{margin:0;font:16px/1.5 system-ui,sans-serif;color:#222}header{background:var(--c);color:#fff;padding:14px 24px;display:flex;gap:24px;align-items:center;flex-wrap:wrap}
header a{color:#fff;text-decoration:none}header .brand{font-weight:700;font-size:20px}main{max-width:980px;margin:24px auto;padding:0 20px;min-height:420px}footer{background:#eee;padding:20px 24px;font-size:13px;color:#555}
button,.btn{background:var(--c);color:#fff;border:0;padding:9px 16px;border-radius:5px;font:inherit;cursor:pointer;text-decoration:none;display:inline-block}button.plain{background:#e4e4e4;color:#222}button[aria-pressed=true]{outline:3px solid #e90}
button:disabled{opacity:.4}input,select,textarea{font:inherit;padding:7px;border:1px solid #999;border-radius:4px;max-width:100%}label{display:block;margin:10px 0}table{border-collapse:collapse;margin:12px 0}td,th{border:1px solid #ccc;padding:6px 10px;text-align:left}
.card{border:1px solid #ddd;border-radius:8px;padding:14px 18px;margin:12px 0}.small{font-size:12px;color:#666}.over{position:fixed;inset:0;background:#0008;display:flex;align-items:center;justify-content:center;z-index:50}.over>div{background:#fff;padding:26px;border-radius:10px;max-width:560px}
.bar{position:fixed;left:0;right:0;bottom:0;background:#222;color:#fff;padding:18px 24px;z-index:60}`

/** A page with a header, a footer and, if the case wants it, a cookie notice. */
export function layout(c, { lang = 'en', title, brand, color = '#245', nav = [], body, foot = '', script = '', cookies = c.opt.cookies }) {
  const t = {
    de: ['Wir und unsere 214 Partner verwenden Cookies, um Ihr Erlebnis zu verbessern.', 'Alle akzeptieren', 'Einstellungen', 'Auswahl speichern', 'Notwendig (immer aktiv)', 'Statistik', 'Marketing', 'Nur notwendige', 'Datenschutz'],
    fr: ['Nous et nos 214 partenaires utilisons des cookies pour améliorer votre expérience.', 'Tout accepter', 'Paramètres', 'Enregistrer mes choix', 'Nécessaires (toujours actifs)', 'Statistiques', 'Marketing', 'Continuer sans accepter', 'Protection des données'],
    en: ['We and our 214 partners use cookies to improve your experience.', 'Accept all', 'Manage options', 'Save my choices', 'Necessary (always on)', 'Statistics', 'Marketing', 'Reject all', 'Privacy'],
  }[lang]
  const asked = cookies && !c.cookies.consent
  // "hidden" puts the way to decline on a second layer, as many real sites do.
  const notice = asked ? `<div class="over" id="ck" role="dialog" aria-label="Cookies"><div><h2>Cookies</h2><p>${t[0]}</p><div id="ck1"><button type="button" onclick="ck('all')">${t[1]}</button> ${cookies === 'hidden'
    ? `<button type="button" class="plain" onclick="ck1.hidden=true;ck2.hidden=false">${t[2]}</button>` : `<button type="button" class="plain" onclick="ck('none')">${t[7]}</button>`}</div>
    <div id="ck2" hidden><label><input type="checkbox" checked disabled> ${t[4]}</label><label><input type="checkbox" id="cks" checked> ${t[5]}</label><label><input type="checkbox" id="ckm" checked> ${t[6]}</label><button type="button" onclick="ck(cks.checked||ckm.checked?'some':'none')">${t[3]}</button></div></div></div>
    <script>function ck(v){fetch('/__consent',{method:'POST',body:v}).then(r=>r.text()).then(()=>{document.cookie='consent='+v+';path=/';document.getElementById('ck').remove()})}</script>` : ''
  return { html: `<!doctype html><html lang="${lang}"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>${esc(title)}</title><style>:root{--c:${color}}${css}</style></head><body>
<header><a class="brand" href="/">${esc(brand)}</a><nav>${nav.map(([n, to]) => `<a href="${to}">${esc(n)}</a>`).join(' &nbsp; ')}</nav></header><main>${body}</main>
<footer>${foot}<p>© 2026 ${esc(brand)} · <a href="/impressum">Impressum</a> · <a href="/privacy">${t[8]}</a></p></footer>${notice}${script ? `<script>${script}</script>` : ''}</body></html>` }
}
export const field = (label, name, attrs = '') => `<label>${esc(label)} <input name="${name}" ${attrs}></label>`
export const select = (label, name, options, value, attrs = '') => `<label>${esc(label)} <select name="${name}" ${attrs}>${options.map((o) => {
  const [v, n] = Array.isArray(o) ? o : [o, o]
  return `<option value="${esc(v)}"${String(v) === String(value) ? ' selected' : ''}>${esc(n)}</option>`
}).join('')}</select></label>`
/** A month grid made of buttons. Many hotels and practices use one. It fills two hidden inputs. */
export const calendar = (lang, from, to, start = '2026-12') => {
  const w = { de: ['Vorheriger Monat', 'Nächster Monat', 'Anreise', 'Abreise', 'bitte wählen'], fr: ['Mois précédent', 'Mois suivant', 'Arrivée', 'Départ', 'à choisir'], en: ['Previous month', 'Next month', 'Arrival', 'Departure', 'please choose'] }[lang]
  return { html: `<div id="cal" class="card" role="group" aria-label="${w[2]} / ${w[3]}"></div><input type="hidden" name="${from}" id="cf"><input type="hidden" name="${to}" id="ct">`,
    script: `let ym='${start}',a='',b='';const L='${locale[lang]}',W=${JSON.stringify(w)};
const f=(d,o)=>new Date(d+'T12:00Z').toLocaleDateString(L,{timeZone:'UTC',...o});
function mv(n){const d=new Date(ym+'-15T12:00Z');d.setUTCMonth(d.getUTCMonth()+n);ym=d.toISOString().slice(0,7);dr()}
function pk(d){if(!a||b||d<=a){a=d;b=''}else b=d;cf.value=a;ct.value=b;dr()}
function dr(){const n=new Date(+ym.slice(0,4),+ym.slice(5),0).getDate(),lead=(new Date(ym+'-01T12:00Z').getUTCDay()+6)%7;let h='<p><button type="button" class="plain" aria-label="'+W[0]+'" onclick="mv(-1)">‹</button> <strong>'+f(ym+'-15',{month:'long',year:'numeric'})+'</strong> <button type="button" class="plain" aria-label="'+W[1]+'" onclick="mv(1)">›</button></p><div style="display:grid;grid-template-columns:repeat(7,44px);gap:4px">';
for(let i=0;i<lead;i++)h+='<span></span>';for(let i=1;i<=n;i++){const d=ym+'-'+String(i).padStart(2,'0'),off=d<'2026-12-29';h+='<button type="button" class="plain" style="padding:6px" '+(off?'disabled ':'')+'aria-pressed="'+(d===a||d===b)+'" aria-label="'+f(d,{day:'numeric',month:'long',year:'numeric'})+'" onclick="pk(\\''+d+'\\')">'+i+'</button>'}
cal.innerHTML=h+'</div><p>'+W[2]+': <b>'+(a?f(a,{day:'numeric',month:'long',year:'numeric'}):W[4])+'</b> · '+W[3]+': <b>'+(b?f(b,{day:'numeric',month:'long',year:'numeric'}):W[4])+'</b></p>'}dr();` }
}
