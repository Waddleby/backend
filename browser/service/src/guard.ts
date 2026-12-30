import type { Locator } from 'patchright-core'

// Search fields can be text areas too. A search word is never a message.
const search = ':not([type=search],[role=searchbox],[role=combobox],[name=q])'
// Contact details and messages leave only through the owner's own form. The
// standard autocomplete names come first. The rest is what sites without them use.
const personal = [
  'input[type=email]', 'input[type=tel]', `textarea${search}`, `[contenteditable=""]${search}`, `[contenteditable=true]${search}`,
  ...['name', 'given-name', 'family-name', 'additional-name', 'nickname', 'username', 'email', 'tel', 'organization', 'bday', 'street-address', 'address-line1', 'address-line2', 'postal-code']
    .map((token) => `input[autocomplete~="${token}"]`),
  'input[name=name i]', 'input[id=name i]',
  ...['mail', 'phone', 'firstname', 'lastname', 'first_name', 'last_name', 'surname'].flatMap((part) => [`input[name*="${part}" i]`, `input[id*="${part}" i]`]),
].join(',')

export const isPersonal = (field: Locator) => field.evaluate((e, selector) => e.matches(selector), personal)
const word = (words: string) => `(?<![\\p{L}\\p{N}])(?:${words})(?![\\p{L}\\p{N}])`
const searching = [
  'search|find|filter|(?:show|see|view) (?:results|offers|prices|times|dates)|check (?:prices|dates|times)|availability',
  '\\p{L}*suche|suchen|finden|filtern|anzeigen|verfügbarkeit|preise',
  'rechercher?|chercher|trouver|filtrer|afficher|disponibilités?',
  'cerca|ricerca|trova|filtra|mostra|disponibilità',
].map(word).join('|')
/** True if using this control could send something that counts. Pressing Enter in a field counts as using its form. */
export const sends = (control: Locator) => control.evaluate((e, { selector, searching }) => {
  const form = (e as HTMLInputElement).form ?? e.closest('form')
  // Searches ask for a page. Orders, bookings and sign-ins post something.
  const at = e.closest('button,input') as HTMLButtonElement | null, search = !!form?.closest('[role=search],search')
  if (form?.method === 'post' && !search && (!at || at.type !== 'button')) return true
  // A form without an address is sent by a script, which can post it anywhere.
  if (form && at && !search && !['button', 'reset'].includes(at.type) && form.getAttribute('method')?.toLowerCase() !== 'get' && /^\s*(?:#|javascript:|$)/i.test(form.getAttribute('action') ?? '')) {
    const submits = (b: Element) => ['submit', 'image'].includes((b as HTMLButtonElement).type)
    const button = submits(at) ? at : [...form.querySelectorAll<HTMLButtonElement>('button,input')].find(submits)
    const words = button ? [button.innerText, button.value, button.title, button.getAttribute('aria-label')].join(' ') : ''
    if (!button?.hasAttribute('formaction') && !form.querySelector('[type=search],[role=searchbox],[name=q]') && !RegExp(searching, 'iu').test(words)) return true
  }
  // A button outside any form can send every field on the page.
  const fields = [...(form ? form.elements : []), ...(form ?? document).querySelectorAll(selector)]
  return fields.some((f) => f.matches(selector) && !!((f as HTMLInputElement).value ?? f.textContent ?? '').trim() && !(f as HTMLInputElement).readOnly)
}, { selector: personal, searching })
/** What a person switches or picks. */
export const settings = '[role=switch],[role=checkbox],[role=radio],[role=option],[role=menuitemcheckbox],[role=menuitemradio],input[type=checkbox],input[type=radio],select'
/**
 * True for a control that can save by itself the moment it changes, as on the
 * settings page of an account: every switch, and the others outside a form.
 */
export const isSetting = (control: Locator) => control.evaluate((e, settings) => {
  const label = e.closest('a[href],button') ? null : e.closest('label')
  // A click on the words of a dropdown only selects it.
  const at = e.closest(settings) ?? [label?.control, label?.querySelector(settings)].find((c) => c?.matches(settings) && !c.matches('select'))
  return !!at && (at.matches('[role=switch],input[switch]') || !(at as HTMLInputElement).form && !at.closest('form,[role=search],search'))
}, settings)
/** Choosing a date, opening a list or following a link only changes what is shown. */
export const onlyShows = (control: Locator) => control.evaluate((e) => {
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
export const counts = (words: string) => counting.test(words) && !showing.test(words)
