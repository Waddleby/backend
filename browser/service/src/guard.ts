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
/** True if using this control could send something that counts. Pressing Enter in a field counts as using its form. */
export const sends = (control: Locator) => control.evaluate((e, selector) => {
  const form = (e as HTMLInputElement).form ?? e.closest('form')
  // Searches ask for a page. Orders, bookings and sign-ins post something.
  const at = e.closest('button,input') as HTMLButtonElement | null
  if (form?.method === 'post' && !form.matches('[role=search]') && (!at || at.type !== 'button')) return true
  // A button outside any form can send every field on the page.
  const fields = [...(form ? form.elements : []), ...(form ?? document).querySelectorAll(selector)]
  return fields.some((f) => f.matches(selector) && !!((f as HTMLInputElement).value ?? f.textContent ?? '').trim() && !(f as HTMLInputElement).readOnly)
}, personal)
/** Choosing a date, opening a list or following a link only changes what is shown. */
export const onlyShows = (control: Locator) => control.evaluate((e) => {
  const at = e.closest('button,input,select,summary,label,a[href],[role]') ?? e
  if (at.matches('select,summary,label,input:not([type=submit]):not([type=image]):not([type=button]),[role=option],[role=checkbox],[role=radio],[role=tab],[role=combobox],[role=gridcell],[role=menuitemcheckbox],[role=menuitemradio],[role=switch],[role=listbox],[aria-haspopup],[aria-expanded]')) return true
  // A link that stays on the page runs a script, like a button does.
  const link = at.closest<HTMLAnchorElement>('a[href]')
  return !!link && link.getAttribute('role') !== 'button' && /^https?:$/.test(link.protocol) && link.href.split('#')[0] !== location.href.split('#')[0]
})
