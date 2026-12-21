import { pollingLabel } from './gateway.js'
import { call } from './access.js'

const title = name => name.replaceAll('-', ' ').replace(/^./, c => c.toUpperCase())
const status = { proposed: 'Review', enabled: 'Enabled', paused: 'Paused' }

export function plugins({ $, el, button, icon, row, edit, modal, editor, dialog, tools, actions, field, confirmRemoval, kind }) {
  const list = $('#plugin-list')
  const search = $('#plugin-search')
  let state, catalog, failed, filter = 'Connectors', order = 'Default'
  const expanded = new Set()

  function menu(label, name, choices, style) {
    const wrap = el('div', 'plugin-menu')
    const panel = el('div', 'plugin-options')
    const toggle = button(label, () => {
      const open = panel.hidden
      panel.hidden = !open
      toggle.setAttribute('aria-expanded', String(open))
      if (open) panel.firstChild.focus()
    }, style)
    toggle.setAttribute('aria-label', name)
    toggle.setAttribute('aria-expanded', 'false')
    if (!label) toggle.append(icon('sort'))
    panel.hidden = true
    function close() {
      panel.hidden = true
      toggle.setAttribute('aria-expanded', 'false')
    }
    for (const [word, action] of choices) {
      panel.append(button(word, () => {
        close()
        toggle.focus()
        action()
      }))
    }
    wrap.onkeydown = e => {
      if (e.key === 'Escape') { close(); toggle.focus() }
    }
    wrap.onfocusout = e => {
      if (e.relatedTarget && !wrap.contains(e.relatedTarget)) close()
    }
    wrap.append(toggle, panel)
    return wrap
  }
  document.addEventListener('click', e => {
    for (const panel of document.querySelectorAll('.plugin-options:not([hidden])')) {
      if (!panel.parentNode.contains(e.target)) {
        panel.hidden = true
        panel.previousSibling.setAttribute('aria-expanded', 'false')
      }
    }
  })

  function addConnector() {
    modal('Add a connector')
    for (const [id, g] of groups()) {
      editor.append(row(id, g.form.name, g.form.description, () => edit(id), '＋'))
    }
    editor.append(button('Cancel', () => dialog.close(), 'secondary'))
  }
  function addSkill() {
    modal('Add a skill')
    editor.append(
      el('strong', '', 'From a conversation'),
      el('p', '', 'When you repeat a workflow, ask your assistant to suggest it as a skill. Review the steps here before enabling it in that chat.'),
      el('strong', '', 'From your server'),
      el('p', '', 'Install a trusted SKILL.md in its own folder under the server’s skills directory. Refresh to see it here.'),
      el('small', '', 'Skills guide replies. They can’t authorize actions or change tool permissions.'),
      button('Done', () => dialog.close(), 'primary'),
    )
  }
  function groups() {
    return Object.entries(state.groups).filter(([id]) => kind(id) === 'Connectors')
      .sort(([, a], [, b]) => a.form.name.localeCompare(b.form.name))
  }
  function guide(g) {
    modal(title(g.name), g.description)
    const details = el('details', 'procedure')
    details.append(el('summary', '', 'View instructions'), el('pre', '', g.body))
    editor.append(el('small', '', (g.local ? 'Installed on your server' : 'Built into Waddleby') + ' · ' +
      g.roles.map(title).join(', ')), details, button('Done', () => dialog.close(), 'primary'))
  }
  function personal(s) {
    modal(s.title, catalog.topics[s.topicId] || 'Personal skill')
    const input = field(editor, 'Instructions', 'instructions', s.body, 'textarea', '', true)
    input.rows = 6
    editor.append(el('small', '', 'Used only in this conversation. These instructions never grant access or approve an action.'))
    const command = (status, answer) => ({ command: {
      chatId: state.chatId, mode: 'codex', commandId: crypto.randomUUID(), action: 'personal_skill',
      target: s.id, rev: s.rev, status, answer,
    } })
    const enabled = s.state === 'enabled'
    const other = el('div', 'skill-actions')
    other.append(button('Delete…', () => confirmRemoval('Delete “' + s.title + '”?', command('delete')), 'danger'))
    if (enabled) {
      const option = (label, action) => {
        const b = el('button', '', label)
        b.type = 'submit'
        b.dataset.action = action
        other.append(b)
      }
      option('Pause', 'pause')
      if (s.uses) {
        option('Helpful', 'helpful')
        option('Not helpful · Pause', 'missed')
      }
    }
    actions(editor, enabled ? 'Save changes' : 'Enable skill', (data, submitter) => {
      const mode = submitter?.dataset.action || 'enable'
      const body = data.instructions.trim()
      if (mode === 'enable' && (!body || [...body].length > 1024)) throw Error('Enter between 1 and 1,024 characters.')
      return command(mode, mode === 'enable' ? body : undefined)
    }, other, 'Skill updated')
    input.oninput = () => {
      for (const b of other.children) b.disabled = input.value !== s.body
    }
  }

  function draw() {
    const q = search.value.trim().toLowerCase()
    const matches = (...words) => words.join(' ').toLowerCase().includes(q)
    list.replaceChildren()

    const sort = (a, b) => a.name.localeCompare(b.name)
    function section(name, entries, grid = false) {
      if (!entries.length) return
      const head = el('div', 'section-title')
      head.append(el('h2', '', name))
      const limit = grid ? 6 : 4
      const full = expanded.has(name)
      if (!q && entries.length > limit) head.append(button(full ? 'Show less ↑' : 'Show all →', () => {
        if (full) expanded.delete(name)
        else expanded.add(name)
        draw()
        document.getElementById(head.id)?.querySelector('button')?.focus({preventScroll:true})
      }))
      head.id = 'group-' + name.replaceAll(' ', '-')
      const box = el('div', grid ? 'plugin-grid' : 'plugin-stack')
      if (order !== 'Default') entries.sort(sort)
      if (order === 'Z–A') entries.reverse()
      for (const item of q || full ? entries : entries.slice(0, limit)) {
        const line = el('div', 'plugin-entry')
        const b = button('', item.open, 'plugin-item')
        const text = el('span', 'grow')
        text.append(el('span', 'plugin-name', item.name))
        if (item.detail) text.append(el('small', 'plugin-description', item.detail))
        text.append(el('small', 'plugin-meta', item.note))
        b.append(icon(item.id), text)
        line.append(b)
        if (item.choices) line.append(menu('•••', 'Options for ' + item.name + ' · ' + item.note, item.choices, 'more'))
        if (item.action) b.append(el('span', 'plugin-action', item.action))
        box.append(line)
      }
      list.append(head, box)
    }

    if (filter !== 'Skills') {
      const pending = tools.reviews()
      if (pending.length) list.append(el('h2', '', 'Needs approval'), ...pending)
      const active = [], available = [], saved = []
      for (const [id, g] of [...groups(), ...Object.entries(state.groups).filter(([id]) => kind(id) === 'MCP servers')]) {
        if (kind(id) === 'Connectors' && !g.entries.length && matches(g.form.name, g.form.description, 'connector')) {
          available.push({ id, name: g.form.name, note: g.form.description, action: ['pending', 'login'].includes(g.form.authorization) ? 'Configure' : 'Connect', open: () => edit(id) })
        }
        for (const e of g.entries) {
          if (['pending', 'login'].includes(g.form.authorization)) {
            const connected = g.ready?.[e.id] === 'connected'
            const status = connected ? 'Connected' : g.form.authorization === 'login' ? 'Not connected · Sign in required' : 'Sign-in unavailable'
            const note = e.name + ' · ' + status
            if (matches(g.form.name, note, 'connector')) {
              const rows = connected ? active : saved
              rows.push({ id, name: g.form.name, note, open: () => edit(id, e),
                choices: [['Edit profile', () => edit(id, e)], ['Add another profile', () => edit(id)]] })
            }
            continue
          }
          const routes = tools.accounts().filter(a => a.id === e.id || a.id.startsWith(e.id + '.'))
          for (const route of routes.length ? routes : [null]) {
            const name = id === 'mcp' ? e.name : tools.title(route?.service) || g.form.name
            const connection = state.connections.find(c => c.id === e.id)
            const issue = {offline:'Offline', partial:'Partial sync', delayed:'Out of date', read_failed:'Read failed'}[connection?.status]
            const note = [id === 'mcp' ? 'MCP server' : e.name, route?.poll ? '' : issue,
              route?.tools.length ? route.poll ? pollingLabel(route) : '' : 'Set up permissions'].filter(Boolean).join(' · ')
            if (!matches(name, note, g.form.name, e.tools || [], 'connector')) continue
            const open = () => route ? tools.show(route) : edit(id, e)
            const choices = []
            if (route?.service === 'contacts') choices.push(['People and links', () => tools.people(route)])
            if (route) choices.push(['Permissions', open])
            choices.push([id === 'mcp' ? 'Manage server' : 'Manage account', () => edit(id, e)],
              [id === 'mcp' ? 'Add server' : 'Add another account', () => edit(id)])
            active.push({id: route?.service || id, name, note, open, choices})
          }
        }
      }
      for (const a of tools.accounts()) {
        if (a.service === 'host' && matches(a.name, 'MCP server Compose')) {
          active.push({id:'mcp', name:a.name, note:'MCP server · Managed by Compose', open:() => tools.show(a), action:'Permissions'})
        }
      }
      section('Your connectors', active)
      section('Saved profiles', saved)
      section('Available connectors', available, true)
    }
    if (filter !== 'Connectors') {
      if (failed) {
        list.append(el('p', 'empty', 'Couldn’t load skills.'), button('Try again', () => show(state), 'secondary'))
      } else if (!catalog) {
        list.append(el('p', 'empty', 'Loading skills…'))
      } else {
        if (catalog.localUnavailable) list.append(el('p', 'error', 'Check the skills directory on your server. Only built-in and personal skills are available.'))
        const personalRows = catalog.personal
          .filter(s => matches(s.title, s.state, catalog.topics[s.topicId], s.body))
          .sort((a,b) => Number(b.state === 'proposed') - Number(a.state === 'proposed') || b.uses - a.uses)
          .map(s => ({id:'skill', name:s.title, note:[catalog.topics[s.topicId], s.uses ? s.uses + (s.uses === 1 ? ' use' : ' uses') : ''].filter(Boolean).join(' · '),
            open:() => personal(s), action:status[s.state]}))
        section('Your skills', personalRows)
        for (const local of [true, false]) {
          const label = local ? 'Server skills' : 'Built-in skills'
          section(label, catalog.guides.filter(g => g.local === local && matches(g.name, title(g.name), g.description, label))
            .map(g => ({id:'skill', name:title(g.name), detail:g.description, note:local ? 'Skill · Your server' : 'Skill · Waddleby', open:() => guide(g)})), true)
        }
      }
    }
    if (!list.children.length) list.append(el('p', 'empty', q ? 'No matches. Try a different search.' : 'No '+filter.toLowerCase()+' available.'))
  }

  search.oninput = draw
  async function show(snapshot, page=filter) {
    if(page!==filter){search.value='';expanded.clear()}
    filter=page
    search.placeholder='Search '+filter.toLowerCase()
    search.setAttribute('aria-label',search.placeholder)
    state = snapshot
    failed = false
    catalog = null
    const choices = []
    if (filter==='Connectors' && groups().length) choices.push(['Connect account', addConnector])
    if (filter==='Connectors' && state.groups.mcp) choices.push(['Add MCP server', () => edit('mcp')])
    if(filter==='Skills')choices.push(['How to add a skill', addSkill])
    $('#plugin-actions').replaceChildren(
      menu('', 'Sort '+filter.toLowerCase(), ['Default', 'A–Z', 'Z–A'].map(value => [value, () => {order = value; draw()}])),
      menu('Add ⌄', 'Add', choices, 'primary'))
    draw()
    if(filter==='Connectors')return
    try {
      const data = await call('/skills')
      if (state !== snapshot) return
      catalog = data
    } catch {
      if (state !== snapshot) return
      failed = true
    }
    draw()
  }
  return { show }
}
