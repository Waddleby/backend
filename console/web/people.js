import {call} from './access.js'

// The browser can suggest an exact address the owner has already seen. Only
// the settings endpoint may persist a link, fenced by both account revisions.
export function suggestions(contacts, targets, links) {
  const matches = []
  for (const route of targets) {
    if (!['gmail', 'calendar'].includes(route.service)) continue
    for (const key of route.seen || []) {
      if (links.some(l => !l.inactive && l.account === route.id && l.key === key)) continue
      const possible = contacts.filter(c => c.emails.includes(key))
      if (possible.length === 1) matches.push({contact: possible[0], route, key})
    }
  }
  return matches
}

export function peopleEditor({el,button,modal,editor,dialog,title}, book) {
  modal('People · ' + book.name, 'Link a saved contact to an address or account ID. Pip uses confirmed links in chat when you read from that account.')
  const root = el('div','people-editor')
  const done = button('Done', () => dialog.close(), 'secondary')
  editor.append(root, done)
  const send = (action, data = {}) => call('/people','POST',{action,book:book.id,...data})
  const status = el('small')
  status.setAttribute('role','status')
  const main = el('div','people-editor')
  root.append(status,main)
  let busy = false
  let query = ''
  const routeName = r => title(r.service) + ' · ' + r.label
  async function update(action='list',data={}) {
    if (busy) return
    busy = true
    main.inert = true
    status.textContent = action === 'search' ? 'Searching Google Contacts…' : 'Loading…'
    try {
      const result = await send(action,data) || await send('list')
      if (!root.isConnected) return
      status.textContent = action === 'link' ? 'Linked. You can unlink below.' : action === 'remove' ? 'Link removed.' : ''
      render(result)
    } catch (e) {
      status.textContent = e.message + ' Reopen People to refresh.'
    } finally { main.inert = false; busy = false }
  }

  function render({contacts=[],targets=[],links=[],rev,enabled}) {
    main.replaceChildren()
    const row = (label, detail, action) => {
      const item = el('div','person-row')
      const text = el('div')
      text.append(el('strong','',label),el('small','',detail))
      item.append(text,action)
      main.append(item)
    }
    const link = (contact, route, key) => update('link',{rev,contact:contact.contactId,account:route.id,key})
    if (enabled) {
      const search = el('input')
      search.placeholder = 'Name or email in Google Contacts'
      search.setAttribute('aria-label',search.placeholder)
      search.value = query
      const find = () => {
        query = search.value.trim()
        if (query) update('search',{query})
      }
      const bar = el('div','person-row')
      bar.append(search,button('Search',find,'secondary'))
      search.onkeydown = e => { if (e.key === 'Enter') { e.preventDefault(); find() } }
      main.append(bar)
      const candidates = suggestions(contacts,targets,links)
      if (candidates.length) {
        main.append(el('h3','','Suggested links'),el('small','','The same address appeared in a recent chat lookup. Check each match before linking.'))
        for (const {contact,route,key} of candidates) {
          row(contact.name,routeName(route) + ' · ' + key,button('Confirm link',()=>link(contact,route,key),'secondary'))
        }
      }
      if (!contacts.length && query) main.append(el('small','','No matching saved contacts.'))
      if (!targets.length) main.append(el('small','','Connect Gmail, Calendar, Slack, GitHub or Linear to link people.'))
      if (targets.length && contacts.length) {
        main.append(el('h3','','Link manually'))
        const person = el('select'), target = el('select'), id = el('input')
        const values = el('datalist')
        values.id = 'person-identifiers'
        id.setAttribute('list',values.id)
        person.setAttribute('aria-label','Saved contact')
        target.setAttribute('aria-label','Connected account')
        person.append(new Option('Choose a contact',''))
        target.append(new Option('Choose an account',''))
        for (const c of contacts) person.append(new Option([c.name,c.emails.join(', '),c.organization].filter(Boolean).join(' · '),c.contactId))
        for (const t of targets) target.append(new Option(routeName(t),t.id))
        const choice = () => contacts.find(c=>c.contactId===person.value)
        const route = () => targets.find(t=>t.id===target.value)
        const save = button('Confirm link',()=>link(choice(),route(),id.value.trim()),'primary')
        const sync = () => { save.disabled = !choice() || !route() || !id.value.trim() }
        function change() {
          const r = route()
          id.value = ''
          id.placeholder = ({slack:'Slack member ID',github:'GitHub username',linear:'Linear user ID'})[r?.service] || 'Email address'
          id.setAttribute('aria-label',id.placeholder)
          const emails = ['calendar','gmail'].includes(r?.service) ? choice()?.emails || [] : []
          values.replaceChildren(...[...new Set([...emails,...(r?.seen || [])])].map(s=>new Option(s,s)))
          sync()
        }
        target.onchange = person.onchange = change
        id.oninput = sync
        change()
        main.append(person,target,id,values,save)
      }
    } else main.append(el('small','','Set Search contacts to Always allow to find and recognize people.'))
    main.append(el('h3','','Confirmed links'))
    if (!links.length) main.append(el('small','','No links yet.'))
    for (const l of links) {
      row(l.name,l.label + ' · ' + l.key + (l.inactive ? ' · Inactive' : ''),button('Unlink',()=>update('remove',{rev,id:l.id}),'secondary'))
    }
  }
  update()
}
