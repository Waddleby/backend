import type { Locator } from 'patchright-core'

/** An element that a rule looks at. */
type Control = Pick<Locator, 'evaluate'>

// Search fields can be text areas too. A search word is never a message.
const search = ':not([type=search],[role=searchbox],[role=combobox],[name=q])'
// Contact details and messages leave only through the owner's own form. The
// standard autocomplete names come first. The rest is what sites without them use.
const personal = [
  'input[type=email]', 'input[type=tel]', `textarea${search}`, `[contenteditable=""]${search}`, `[contenteditable=true i]${search}`, `[contenteditable=plaintext-only i]${search}`,
  ...['name', 'given-name', 'family-name', 'additional-name', 'nickname', 'username', 'email', 'tel', 'organization', 'bday', 'street-address', 'address-line1', 'address-line2', 'postal-code']
    .map((token) => `input[autocomplete~="${token}"]`),
  'input[name=name i]', 'input[id=name i]',
  ...['mail', 'phone', 'firstname', 'lastname', 'first_name', 'last_name', 'surname'].flatMap((part) => [`input[name*="${part}" i]`, `input[id*="${part}" i]`]),
].join(',')

export const isPersonal = (field: Locator) => field.evaluate((e, selector) => e.matches(selector), personal)
const word = (words: string) => `(?<![\\p{L}\\p{N}])(?:${words})(?![\\p{L}\\p{N}])`
// What the button of a search says.
const searching = [
  'search|find|filter|(?:show|see|view) (?:results|offers|prices|times|dates)|check (?:prices|dates|times)|availability',
  '\\p{L}*(?<!be|ge|ver|unter)suche|suchen|finden|filtern|anzeigen|verfügbarkeit|preise',
  'rechercher?|chercher|trouver|filtrer|afficher|disponibilités?',
  'cerca|ricerca|trova|filtra|mostra|disponibilità',
].map(word).join('|')
// A field with one of those words can hold a price or a display name. These only mean a search.
const searched = word('search|suche|suchen|rechercher|chercher|cerca|ricerca')
/**
 * True for a search: by its role, as a form that only asks for a page, or by the
 * words of its button, its fields or the form. For a text that is typed, only the
 * field itself counts, and its words have to begin with the search.
 */
const isSearch = (control: Control, typed = false) => control.evaluate((e, { searching, searched, typed }) => {
  const form = typed ? null : (e as HTMLInputElement).form ?? e.closest('form'), fields = form ? [...form.querySelectorAll<HTMLInputElement>('input:not([type=hidden])')] : [e as HTMLInputElement]
  if (e.closest('[role=search],search') || form?.getAttribute('method')?.toLowerCase() === 'get' || fields.some((f) => f.matches('[type=search],[role=searchbox],[name=q],[name=query]'))) return true
  const at = e.closest('button,input') as HTMLButtonElement | null, submits = (b: Element | null) => ['submit', 'image'].includes((b as HTMLButtonElement | null)?.type ?? '')
  const button = typed ? null : submits(at) ? at : [...form?.querySelectorAll<HTMLButtonElement>('button,input') ?? []].find(submits)
  if (button && RegExp(searching, 'iu').test([button.innerText, button.value, button.title, button.getAttribute('aria-label')].join(' '))) return true
  // Many have an icon as their button, or none.
  const words = RegExp((typed ? '^\\s*' : '') + `(?:${searched})`, 'iu')
  return [form, ...fields].some((f) => f && [f.getAttribute('aria-label'), f.getAttribute('placeholder'), ...[...(f as HTMLInputElement).labels ?? []].map((l) => l.textContent)].some((t) => words.test(t ?? '')))
}, { searching, searched, typed })
/** True if using this control could send something that counts. Pressing Enter in a field counts as using its form. */
export const sends = async (control: Control) => control.evaluate((e, { selector, search }) => {
  const form = (e as HTMLInputElement).form ?? e.closest('form')
  // Searches ask for a page. Orders, bookings and sign-ins post something.
  const at = e.closest('button,input') as HTMLButtonElement | null
  if (form?.method === 'post' && !form.closest('[role=search],search') && (!at || at.type !== 'button')) return true
  // A form without an address is sent by a script, which can post it anywhere.
  if (form && at && !search && !['button', 'reset'].includes(at.type) && !at.hasAttribute('formaction') && /^\s*(?:#|javascript:|$)/i.test(form.getAttribute('action') ?? '')) return true
  // A button outside any form can send every field on the page.
  const fields = [...(form ? form.elements : []), ...(form ?? document).querySelectorAll(selector)]
  return fields.some((f) => f.matches(selector) && !!((f as HTMLInputElement).value ?? f.textContent ?? '').trim() && !(f as HTMLInputElement).readOnly)
}, { selector: personal, search: await isSearch(control) })
/** What a person switches or picks. */
export const settings = '[role=switch],[role=checkbox],[role=radio],[role=option],[role=menuitemcheckbox],[role=menuitemradio],input[type=checkbox],input[type=radio],select'
/**
 * True for the field itself. Chrome's driver follows a label to its field, so a
 * check of the label would say nothing about what really changes.
 */
export const isField = (control: Control, kind: 'text' | 'list') => control.evaluate((e, kind) => e.matches(kind === 'list' ? 'select' : 'textarea,input:not([type=checkbox],[type=radio],[type=submit],[type=image],[type=button],[type=reset]),[contenteditable=""],[contenteditable=true i],[contenteditable=plaintext-only i]'), kind)
/**
 * True if this can save by itself, as on the settings page of an account: every
 * switch, and anything else that changes without a form that has its own button.
 * A click only opens a dropdown or puts the cursor into a field, but it moves a slider.
 */
export const isSetting = async (control: Control, typed = false) => await control.evaluate((e, { settings, typed }) => {
  const label = e.closest('a[href],button') ? null : e.closest('label')
  const clicked = settings + ',input[type=range]', at = typed ? e : e.closest(clicked) ?? label?.control ?? label?.querySelector(settings)
  // Only a script knows what such a label belongs to.
  if (!at) return !!label
  if (!typed && (!at.matches(clicked) || at.matches('select') && at !== e.closest('select'))) return false
  const form = (at as HTMLInputElement).form ?? at.closest('form')
  const waits = !!form && [...form.elements, ...form.querySelectorAll('input[type=image]')].some((b) => ['submit', 'image'].includes((b as HTMLButtonElement).type) && b.checkVisibility())
  return at.matches('[role=switch],input[switch]') || !waits && !at.closest('[role=search],search')
}, { settings, typed }) && !(typed && await isField(control, 'text') && await isSearch(control, true))
/** The control that a click on the middle of an element reaches. A row or a card can have a button there. */
export const reached = async (element: Locator): Promise<Control> => (await element.evaluateHandle((e) => {
  const box = [...e.getClientRects()].find((r) => r.width * r.height > 1)
  if (!box) return e
  const x = (Math.max(box.left, 0) + Math.min(box.right, innerWidth)) / 2, y = (Math.max(box.top, 0) + Math.min(box.bottom, innerHeight)) / 2
  let at = document.elementFromPoint(x, y)
  for (let inner = at?.shadowRoot?.elementFromPoint(x, y); inner && inner !== at; inner = inner.shadowRoot?.elementFromPoint(x, y)) at = inner
  for (let up: Node | null = at; up; up = up.parentNode ?? (up as ShadowRoot).host ?? null) if (up === e) return at!
  return e
})).asElement() as unknown as Control | null ?? element
/** The words of the button that an element belongs to. */
export const words = (control: Control) => control.evaluate((e) => {
  const at = e.closest<HTMLButtonElement>('button,a,input[type=submit],input[type=button],[role=button]')
  return at ? [at.getAttribute('aria-label'), at.innerText, at.value].join(' ') : ''
})
/** Choosing a date, opening a list or following a link only changes what is shown. */
export const onlyShows = (control: Control) => control.evaluate((e) => {
  const at = e.closest('button,input,select,summary,label,a[href],[role]') ?? e
  if (at.matches('select,summary,label,input:not([type=submit]):not([type=image]):not([type=button]),[role=option],[role=checkbox],[role=radio],[role=tab],[role=combobox],[role=gridcell],[role=menuitemcheckbox],[role=menuitemradio],[role=switch],[role=listbox],[aria-haspopup],[aria-expanded]')) return true
  // A link that stays on the page runs a script, like a button does.
  const link = at.closest<HTMLAnchorElement>('a[href]')
  return !!link && link.getAttribute('role') !== 'button' && /^https?:$/.test(link.protocol) && link.href.split('#')[0] !== location.href.split('#')[0]
})

// Buttons that act on something that exists already, send something, or say that
// they bind. "Reserve now" and "Add to cart" are missing on purpose: they often
// only start something, and the end of it asks for the owner's details.
const counting = RegExp([
  'cancel(?= +\\p{L})|delete|unsubscribe|withdraw|terminate|submit|send|publish|vote|place (?:my |your )?order|(?:buy|pay) now|post (?:a |my |your )?(?:comment|reply|review|message)|(?:accept|decline|confirm) (?:the |this |my |your )?(?:invitation|offer|appointment|booking|reservation|order|attendance|cancellation|deletion)',
  'stornieren|absagen|zusagen|kündigen|löschen|widerrufen|abbestellen|absenden|senden|abschicken|verschicken|veröffentlichen|abstimmen|kostenpflichtig|zahlungspflichtig|verbindlich|jetzt (?:kaufen|bezahlen)|(?:einladung|angebot|termin|buchung|reservierung|reservation|bestellung|teilnahme|kündigung|stornierung) (?:annehmen|ablehnen|bestätigen|verschieben)',
  'annuler(?= +\\p{L})|résilier|supprimer|désabonner|désinscrire|envoyer|soumettre|publier|voter|payer|(?:accepter|refuser|confirmer) (?:l[’\']|le |la |mon |ma |votre )?(?:invitation|offre|rendez-vous|réservation|commande|présence|annulation|résiliation)',
  'annulla(?= +\\p{L})|disdici|disdire|cancella(?= +\\p{L})|elimina|invia|pubblica|vota|paga ora|(?:accetta|rifiuta|conferma) (?:l[’\']|il |la )?(?:invito|offerta|appuntamento|prenotazione|ordine|presenza|disdetta)',
].map(word).join('|'), 'iu')
const showing = /filter|filtre|filtri|suche|search|recherche|ricerca|auswahl|selection|sélection|selezione|cookie|verlauf|history/iu
/** True if the words on a button say that pressing it counts. A script behind it shows nothing else. */
export const counts = (words: string) => counting.test(words) && (/(?:buy|pay) now|pflichtig|jetzt (?:kaufen|bezahlen)/iu.test(words) || !showing.test(words))
