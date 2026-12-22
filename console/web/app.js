import { journeys, placeSearch } from './journeys.js'
import { http } from './wire.js'
import { hatching } from './hatch.js'
import { saveVoice } from './voices.js'
import { profileForm, passwordEditor, deviceList } from './preferences.js'
import { workspace, icon as glyph } from './workspace.js'
import { plugins } from './plugins.js'
import { gateway } from './gateway.js'
import { setupChat, chatGPT } from './wizard.js'
import { login, pairing, call, passkey, supportsPasskeys } from './access.js'
const $ = (selector) => document.querySelector(selector)
const dialog = $('#editor').closest('dialog'),
  editor = $('#editor')
let names, hints
const paths = {
  sbb: 'M5 16V6q0-3 7-3t7 3v10q0 2-2 2H7q-2 0-2-2ZM5 11h14M8 15h1m6 0h1M9 18l-3 3m9-3 3 3',
  weather: 'M5 19a4 4 0 1 1 1-8a6 6 0 0 1 12 2a3 3 0 1 1 0 6ZM4 5l2 2M11 2v2m7 2 2-2',
  maps: 'M12 22S4 14 4 9a8 8 0 1 1 16 0c0 5-8 13-8 13Zm3-13a3 3 0 1 1-6 0 3 3 0 1 1 6 0Z',
  holidays: 'M3 6h18v15H3zM3 10h18M8 3v5m8-5v5M9 15l2 2 4-4',
  conversation: 'M3 4h14v10H9l-4 3v-3H3z M17 8h4v10h-2v3l-4-3h-5v-4',
  skill: 'm7 7-5 5 5 5m10-10 5 5-5 5M14 4l-4 16',
  plugins: 'M3 3h7v7H3zM14 3h7v7h-7zM3 14h7v7H3zM14 14h7v7h-7z',
  sort: 'M3 6h18M6 12h12M9 18h6',
}
let state,
  timer,
  pending = false
function el(tag, cls, text) {
  const n = document.createElement(tag)
  if (cls) n.className = cls
  if (text !== undefined) n.textContent = text
  return n
}
function button(text, click, cls) {
  const b = el('button', cls, text)
  b.type = 'button'
  b.onclick = click
  return b
}
function avatar(color) {
  const n = el('img', 'portrait')
  if (/^#[0-9a-f]{6}$/i.test(color)) {
    n.src = '/avatar/' + color.slice(1)
    n.alt = ''
    return n
  }
  n.src = { Moss: '/moss.svg', Ember: '/ember.svg' }[color] || '/pip.svg'
  n.alt = ''
  return n
}
function icon(id) {
  if (id === 'host') id = 'mcp'
  const declared = state?.groups?.[id]?.form?.icon
  const branded = declared === id && /^[a-z][a-z0-9_]*$/.test(id)
  const name = branded || Object.hasOwn(paths, id) ? id : declared || 'generic'
  const n = el('span', 'icon ' + name)
  n.setAttribute('aria-hidden', 'true')
  function fallback() {
    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
    svg.setAttribute('viewBox', '0 0 24 24')
    const path = document.createElementNS(svg.namespaceURI, 'path')
    path.setAttribute('d', paths[name] || 'M3 6h18v12H3z M7 10h3m-3 4h10')
    svg.append(path)
    n.replaceChildren(svg)
  }
  if (branded) {
    const mark = el('img')
    mark.alt = ''
    mark.onerror = fallback
    mark.src = '/icons/' + id + '.svg'
    n.append(mark)
  } else fallback()
  return n
}
function notice(text) {
  clearTimeout(timer)
  const feedback = $('#notice')
  if (dialog.open) dialog.append(feedback)
  else if ($('#settings').open) $('#settings').append(feedback)
  else document.body.append(feedback)
  feedback.textContent = text
  feedback.hidden = false
  timer = setTimeout(() => {
    feedback.hidden = true
    document.body.append(feedback)
  }, 4800)
}
function problem(form, text) {
  form.querySelector('.error')?.remove()
  const message = el('p', 'error', text)
  message.setAttribute('role', 'alert')
  form.append(message)
  message.scrollIntoView({ block: 'nearest' })
}
function request(body) {
  return call('', body ? 'POST' : 'GET', body)
}
function field(form, title, name, value = '', kind = 'text', placeholder = '', required = false) {
  const label = el('label', '', title)
  const input = el(kind === 'textarea' ? 'textarea' : 'input')
  if (kind !== 'textarea') input.type = kind
  Object.assign(input, { name, value, required, placeholder, autocomplete: 'off' })
  label.append(input)
  form.append(label)
  return input
}
function check(form, title, name, value) {
  const label = el('label', 'choice')
  const box = el('input')
  Object.assign(box, { type: 'checkbox', name, checked: !!value })
  label.append(box, title)
  form.append(label)
  return box
}
const tools = gateway({
  el,
  button,
  row,
  icon,
  modal,
  editor,
  dialog,
  notice,
  problem,
  check,
  refresh,
  grant: grantGoogle,
})
function modal(title, description) {
  editor.classList.remove('permissions', 'google-grant')
  editor.onchange = null
  const h = el('h2', '', title)
  h.id = 'dialog-title'
  editor.replaceChildren(h)
  editor.onsubmit = (e) => e.preventDefault()
  if (description) editor.append(el('p', '', description))
  if (!dialog.open) dialog.showModal()
  dialog.scrollTop = 0
  return h
}
function actions(form, label, callback, extra, success = 'Settings saved', after = null) {
  const area = el('div', 'actions')
  if (extra) area.append(extra)
  if (form === editor) area.append(button('Cancel', () => dialog.close()))
  const save = el('button', 'primary', label)
  area.append(save)
  form.append(area)
  form.onsubmit = async (event) => {
    event.preventDefault()
    if (pending) return
    pending = true
    save.disabled = true
    const data = Object.fromEntries(new FormData(form))
    const controls = [...form.elements].filter((x) => !x.disabled)
    controls.forEach((x) => (x.disabled = true))
    try {
      const change = callback(data, event.submitter)
      const value = await request(change)
      if (value?.url) {
        const name = state.groups?.[change.service]?.form.name
        modal(
          name ? 'Connect ' + name : 'Connect account',
          'Choose the account to link, then return here to refresh your connections.',
        )
        const link = el('a', 'primary', name ? 'Sign in with ' + name + ' ↗' : 'Open sign-in ↗')
        Object.assign(link, { href: value.url, target: '_blank', rel: 'noopener noreferrer' })
        editor.append(
          link,
          button(
            'Refresh connections',
            async () => {
              dialog.close()
              await refresh()
            },
            'secondary',
          ),
        )
        return
      }
      let feedback = success
      try {
        await refresh()
      } catch {
        feedback = 'Saved. Refresh to see the latest settings.'
      }
      if (form === editor) dialog.close()
      if (after) await after(change, value)
      else notice(feedback)
    } catch (error) {
      problem(form, error.message)
    } finally {
      pending = false
      controls.forEach((x) => (x.disabled = false))
      save.disabled = false
    }
  }
}
dialog.oncancel = (e) => {
  if (pending) e.preventDefault()
}
dialog.onclose = () => {
  if (!dialog.open) {
    editor.classList.remove('permissions', 'google-grant')
    editor.onchange = null
    editor.replaceChildren()
    editor.onsubmit = null
  }
}
function appearance() {
  const id = state.identity,
    form = editor
  modal('Edit assistant')
  field(form, 'Name', 'name', id.name || 'Pip', 'text', 'Assistant name', true).maxLength = 48
  const palette = el('div', 'plumage')
  const presets = { Lake: '#0038EE', Moss: '#009D80', Ember: '#EF5026' }
  const initial = presets[id.color] || id.color || presets.Lake
  const preview = avatar(initial)
  const picker = el('input')
  Object.assign(picker, { type: 'color', value: initial })
  picker.setAttribute('aria-label', 'Choose a bird color')
  const hex = el('input')
  Object.assign(hex, {
    type: 'text',
    name: 'color',
    required: true,
    pattern: '#[0-9a-fA-F]{6}',
    maxLength: 7,
    value: initial,
    title: 'Use a color such as #0088CC',
  })
  hex.setAttribute('aria-label', 'Hex color')
  picker.oninput = () => {
    hex.value = picker.value.toUpperCase()
    preview.src = avatar(hex.value).src
  }
  hex.oninput = () => {
    if (hex.validity.valid) {
      picker.value = hex.value
      preview.src = avatar(hex.value).src
    }
  }
  palette.append(preview, el('strong', '', 'Bird color'), picker, hex)
  form.append(palette)
  const commandId = crypto.randomUUID()
  actions(form, 'Save changes', (d) => ({
    identity: {
      action: 'set_identity',
      chatId: state.chatId,
      commandId,
      mode: 'codex',
      title: d.name.trim(),
      rev: id.rev,
      status: d.color,
    },
  }))
}
function personality(note) {
  const category = note?.category || 'communication'
  modal(
    category === 'identity' ? 'Assistant role' : 'Personality',
    'These instructions apply across your conversations.',
  )
  field(
    editor,
    'Instructions',
    'body',
    note?.body || '',
    'textarea',
    'Keep replies short and friendly.',
    true,
  ).maxLength = 1024
  const id = note?.id || crypto.randomUUID()
  const memory = { category, id, chatId: state.chatId, version: state.version }
  actions(
    editor,
    'Save',
    (d) => ({ memory: { ...memory, body: d.body.trim(), action: note ? 'edit' : 'add' } }),
    note &&
      button(
        'Remove',
        () => confirmRemoval('Remove these instructions?', { memory: { ...memory, action: 'forget' } }),
        'danger',
      ),
  )
}
function confirmRemoval(title, body) {
  modal(title, 'New requests will use the updated settings. Existing history is kept.')
  actions(editor, 'Confirm removal', () => body)
}
function kind(id) {
  return { mcp: 'MCP servers', connector: 'Connectors' }[state.groups[id].form.kind]
}
const weekdays = { mon: 'Mon', tue: 'Tue', wed: 'Wed', thu: 'Thu', fri: 'Fri', sat: 'Sat', sun: 'Sun' }
function hoursLabel(h) {
  return h.days.map((d) => weekdays[d]).join(', ') + ' · ' + h.start + '–' + h.end
}
const timingModes = {
  work: 'During work hours',
  work_briefs: 'Morning and lunch briefs',
  personal: 'After work',
  anytime: 'No timing rule',
}
function editTiming(area, rule) {
  modal('Notification timing', area)
  const mode = el('select')
  mode.name = 'mode'
  for (const [key, label] of Object.entries(timingModes)) mode.append(new Option(label, key))
  mode.value = rule.mode
  const label = el('label', '', 'Delivery')
  label.append(mode)
  editor.append(label)
  const name = field(editor, 'Brief name (optional)', 'digest', rule.digest || '')
  const help = el('p')
  editor.append(help)
  mode.onchange = () => {
    name.disabled = mode.value === 'anytime'
    help.textContent = {
      work: 'Only critical alerts can interrupt outside work hours.',
      work_briefs:
        'Group routine updates at work start and lunch. Important updates can interrupt, subject to quiet hours.',
      personal:
        'During work hours, hold routine updates until work ends. Important updates can interrupt.',
      anytime: 'Follow your usual notification preferences.',
    }[mode.value]
  }
  mode.onchange()
  actions(editor, 'Save', (d) => ({
    command: {
      action: 'set_attention',
      chatId: state.chatId,
      mode: 'codex',
      rev: state.attention.rev,
      commandId: crypto.randomUUID(),
      attention: { mode: d.mode, area, digest: d.digest?.trim() || undefined },
    },
  }))
}
function editHours() {
  const hours = state.attention
  modal(
    'Work hours',
    'Work and personal notification rules use this schedule in ' +
      state.timezone +
      '. Briefs that follow your day will move with these hours. A fixed time you chose separately stays put.',
  )
  const box = el('div', 'work-days')
  const options = Object.entries(weekdays).map(([day, name]) => {
    const input = el('input')
    Object.assign(input, {
      name: 'day-' + day,
      type: 'checkbox',
      value: day,
      checked: (hours.hoursSet || hours.adaptive
        ? hours.days
        : ['mon', 'tue', 'wed', 'thu', 'fri']
      ).includes(day),
    })
    const tile = el('label', '', name)
    tile.prepend(input)
    box.append(tile)
    return input
  })
  editor.append(box)
  const clock = el('div', 'time-range')
  const start = field(
    clock,
    'Start',
    'start',
    hours.hoursSet || hours.adaptive ? hours.start : '09:00',
    'time',
    '',
    true,
  )
  const end = field(
    clock,
    'End',
    'end',
    hours.hoursSet || hours.adaptive ? hours.end : '17:00',
    'time',
    '',
    true,
  )
  editor.append(clock)
  const pattern = state.pattern
  if (pattern && !hours.hoursSet) {
    const help = el('div', 'account-info')
    help.append(
      el('strong', '', 'From your work calendar'),
      el(
        'small',
        '',
        hoursLabel(pattern) +
          ' · Based on ' +
          pattern.samples +
          ' days of timed events. Meetings may cover only part of your working day.',
      ),
    )
    help.append(
      button(
        'Use these times',
        () => {
          start.value = pattern.start
          end.value = pattern.end
          options.forEach((input) => (input.checked = pattern.days.includes(input.value)))
        },
        'secondary',
      ),
    )
    editor.append(help)
  }
  actions(editor, 'Save hours', (d) => {
    const days = options.filter((e) => e.checked).map((e) => e.value)
    if (!days.length || d.start >= d.end)
      throw Error('Choose at least one day and an end time later than the start.')
    return {
      command: {
        action: 'set_attention',
        chatId: state.chatId,
        mode: 'codex',
        commandId: crypto.randomUUID(),
        rev: hours.rev,
        attention: { mode: 'hours', days, start: d.start, end: d.end },
      },
    }
  })
}
function morning() {
  const slot = state.morning
  modal(
    'Morning brief',
    'See what your brief would include right now. The preview goes to Main Chat without a push notification. It won’t move the next delivery or mark any alerts as read.',
  )
  if (slot)
    editor.append(
      el(
        'p',
        '',
        slot.title +
          ' · ' +
          (slot.nextAt
            ? new Date(slot.nextAt).toLocaleString(undefined, { timeZone: state.timezone }) +
              ' · ' +
              state.timezone
            : 'Paused'),
      ),
    )
  editor.append(
    el(
      'small',
      '',
      'Open a suggestion in the Apple app to review a draft request. Pip won’t send it for you.',
    ),
  )
  const command = {
    action: 'preview_morning',
    chatId: state.chatId,
    mode: 'codex',
    commandId: crypto.randomUUID(),
  }
  actions(editor, 'Preview in Main Chat', () => ({ command }), null, 'Preview sent to Main Chat')
}
// Only the current server-issued account and its existing form can be used.
function grantGoogle(account) {
  const service = account.service
  const group = state.groups[service]
  const entry = group?.entries.find((e) => e.id + '.' + service === account.id)
  if (!entry || group.form.authorization !== 'oauth') {
    notice('This account changed. Refresh settings to continue.')
    return
  }
  const product = tools.title(service)
  const title = product + ' · ' + entry.name
  modal(title, 'Choose the extra access you want to request from Google.')
  editor.firstChild.prepend(icon(service))
  editor.classList.add('google-grant')
  const choices = []
  for (const field of group.form.fields) {
    if (field.type !== 'toggle' || entry[field.key]) continue
    const option = check(editor, field.label, field.key, false)
    choices.push(option)
  }
  const refreshBase =
    account.accessIssue === 'sign_in' ||
    account.tools.some((t) => t.locked?.startsWith('Sign in again') || t.locked === 'Reconnect account')
  if (refreshBase)
    editor.append(el('small', '', 'Signing in again also updates access to the read-only tools.'))
  editor.append(
    el(
      'small',
      '',
      'Sign in with the same Google account. After you reconnect, review tool permissions and automatic checks again. New tools start blocked.',
    ),
  )
  const footer = el('div', 'actions')
  const back = button('Back', () => tools.show(account))
  const proceed = button(
    'Continue to Google ↗',
    async () => {
      if (pending) return
      pending = true
      const fields = { ...entry }
      for (const option of choices) fields[option.name] = option.checked
      let tab
      editor.inert = true
      try {
        tab = window.open('about:blank', '_blank')
        if (tab) tab.opener = null
        const { url } = await request({
          service,
          rev: group.rev,
          formRev: group.formRev,
          entry: fields,
          reauthorize: true,
        })
        if (!url || new URL(url).origin !== 'https://accounts.google.com')
          throw Error('Google sign-in is unavailable.')
        modal(title, 'Finish signing in with Google, then refresh to review your tools.')
        const link = el('a', 'secondary', 'Open Google sign-in ↗')
        Object.assign(link, { href: url, target: '_blank', rel: 'noopener noreferrer' })
        if (tab && !tab.closed) tab.location.replace(url)
        else editor.append(link)
        const done = button(
          'Refresh permissions',
          async () => {
            done.disabled = true
            try {
              await refresh()
              const current = tools.accounts().find((a) => a.id === account.id)
              if (!current) {
                dialog.close()
                notice('This account is no longer linked.')
                return
              }
              if (state.groups[service].rev === group.rev || current.rev === account.rev) {
                problem(editor, 'No new Google access yet. Finish sign-in or go back to permissions.')
                return
              }
              tools.show(current, !current.tools.length)
            } catch (error) {
              problem(editor, error.message)
            } finally {
              done.disabled = false
            }
          },
          'primary',
        )
        footer.replaceChildren(
          button('Close', () => dialog.close()),
          done,
        )
        editor.append(footer)
      } catch (error) {
        if (tab && !tab.closed) tab.close()
        problem(editor, error.message)
      } finally {
        editor.inert = false
        pending = false
      }
    },
    'primary',
  )
  const update = () => {
    proceed.disabled = !refreshBase && !choices.some((x) => x.checked)
  }
  editor.onchange = update
  update()
  footer.append(back, proceed)
  editor.append(footer)
}
const loginStates = ['starting', 'qr', 'scanned', 'approving', 'connecting', 'retrying']
function loginPending(view) {
  return ['starting', 'qr', 'scanned', 'approving'].includes(view?.state)
}
function loginMessage(view, name) {
  if (view.state === 'failed') {
    if (view.reason === 'captcha')
      return `${name} asked for a CAPTCHA. Try again, or sign in to ${name} in a browser first.`
    if (view.reason === 'account_in_use') return 'This account is already linked to another profile.'
    return `${name} sign-in failed. Try again.`
  }
  return (
    {
      idle: `Not connected. Sign in with a QR code from ${name} to start monitoring.`,
      starting: 'Preparing a QR code…',
      approving: 'Approved. Finishing sign-in…',
      connecting: 'Signed in. Connecting…',
      retrying: 'Temporarily unavailable. Reconnecting…',
      scope: 'Access to selected conversations changed. Save this profile to reconnect, or sign out and sign in again.',
      expired: 'This QR code expired. Create a new one.',
      cancelled: 'Sign-in cancelled.',
    }[view.state] || 'Checking sign-in…'
  )
}
function edit(id, item = {}, autoLogin = false) {
  const group = state.groups[id],
    schema = group.form
  const oauth = schema.authorization === 'oauth',
    existing = !!item.id
  const title = schema.name
  modal((existing ? 'Edit ' : oauth ? 'Link ' : 'Add ') + title, schema.description)
  if (
    schema.version !== 1 ||
    schema.fields.some(
      (f) =>
        !['text', 'url', 'secret', 'toggle', 'select', 'list', 'number', 'multiline'].includes(f.type),
    )
  ) {
    editor.append(
      el('p', 'error', 'Update this client to edit these settings.'),
      button('Close', () => dialog.close()),
    )
    return
  }
  const deferred = schema.authorization === 'pending'
  const login = schema.authorization === 'login'
  const connected = existing && group.ready?.[item.id] === 'connected'
  let statusLine = null
  if (deferred) {
    editor.append(el('p', 'connector-status', connected
      ? 'Connected. Editing this profile stops the current session.'
      : 'Sign-in unavailable. You can save this profile now. It stays inactive until you sign in.'))
  } else if (login) {
    statusLine = el(
      'p',
      'connector-status',
      !existing
        ? `Save this profile, then sign in with a QR code from ${schema.name}.`
        : connected
          ? 'Connected. Saving changes restarts the current session.'
          : `Not connected. Sign in with a QR code from ${schema.name} to activate this profile.`,
    )
    editor.append(statusLine)
  }
  if (schema.warning) editor.append(el('p', 'connector-warning', schema.warning))
  if (existing) tools.append(editor, item.id)
  const advanced = el('details')
  advanced.append(el('summary', '', 'Advanced settings'))
  for (const f of schema.fields) {
    const area = f.advanced ? advanced : editor
    const fieldName = 'setting-' + f.key
    const value = Object.hasOwn(item, f.key) ? item[f.key] : undefined
    let input
    if (f.type === 'toggle') {
      input = check(area, f.label, fieldName, value ?? f.defaultOn)
      input.required = !!f.required
    } else if(id==='sbb' && f.key==='gmail'){
      const wrap=el('label','',f.label)
      input=el('select')
      input.name=fieldName
      input.add(new Option('No mailbox',''))
      for(const account of tools.accounts().filter(a=>a.service==='gmail'))input.add(new Option(account.name,account.id,false,value===account.id))
      wrap.append(input)
      area.append(wrap)
    } else if (f.type === 'select') {
      const wrap = el('label', '', f.label)
      input = el('select')
      input.name = fieldName
      for (const option of f.options)
        input.add(new Option(option.label, option.value, false, value === option.value))
      wrap.append(input)
      area.append(wrap)
    } else {
      const type = { secret: 'password', multiline: 'textarea', list: 'text' }[f.type] || f.type
      const initial = f.type === 'secret' ? '' : f.type === 'list' ? value?.join(', ') : value
      const keep = existing && f.type === 'secret'
      input = field(
        area,
        f.label,
        fieldName,
        initial ?? '',
        type,
        keep ? 'Leave blank to keep the existing secret' : f.placeholder,
        f.required && !keep,
      )
      if (type === 'number') input.step = 'any'
      if (f.type === 'secret') input.autocomplete = 'new-password'
    }
    if(f.key==='point'||(id==='maps'&&f.key==='destination'))placeSearch(input,area,{el,button})
    const candidates = group.hints?.[item.id]?.[f.key]
    if (f.type === 'list' && candidates?.length) {
      const options = el('div', 'account-hints')
      options.append(el('small', '', 'From linked projects and helpful alerts'))
      for (const value of candidates) {
        const opt = button(
          '＋ ' + value,
          () => {
            const current = input.value
              .split(',')
              .map((v) => v.trim())
              .filter(Boolean)
            if (!current.some((v) => v.toLowerCase() === value.toLowerCase()))
              input.value = [...current, value].join(', ')
            opt.disabled = true
            input.focus()
          },
          'secondary',
        )
        options.append(opt)
      }
      area.append(options)
    }
    if (f.hint) {
      const help = el('small', 'field-hint', f.hint)
      help.id = 'hint-' + f.key
      input.setAttribute('aria-describedby', help.id)
      area.append(help)
    }
    if (f.advanced)
      input.oninvalid = () => {
        advanced.open = true
      }
  }
  if (existing && oauth) check(editor, 'Sign in again to refresh access', 'authorize-again', false)
  if (existing && oauth)
    editor.append(
      el('small', '', 'Changing OAuth access requires sign-in and a new permissions review.'),
    )
  let loginBox = null,
    loginView = null,
    loginTimer = null,
    loginClosed = false,
    loginBusy = false
  const stopLoginTimer = () => {
    clearTimeout(loginTimer)
    loginTimer = null
  }
  const loginPath = '/' + id + '/login'
  const pollLoginLater = (delay = 1500) => {
    stopLoginTimer()
    if (loginClosed) return
    loginTimer = setTimeout(pollLogin, delay)
  }
  async function pollLogin() {
    loginTimer = null
    if (loginClosed || !loginBox?.isConnected) return
    try {
      const view = await call(loginPath + '?id=' + encodeURIComponent(item.id))
      if (loginClosed || !loginBox?.isConnected) return
      const earlier = loginView?.state
      renderLogin(view)
      if (view.state === 'connected' && earlier && earlier !== 'connected') {
        await refresh().catch(() => {})
        if (dialog.open && !loginClosed) {
          dialog.close()
          notice(schema.name + ' connected.')
        }
        return
      }
      if (loginStates.includes(view.state)) pollLoginLater()
    } catch {
      pollLoginLater(3000)
    }
  }
  async function beginLogin() {
    if (loginBusy) return
    loginBusy = true
    stopLoginTimer()
    renderLogin({ state: 'starting' })
    try {
      const view = await call(loginPath, 'POST', { id: item.id, action: 'begin' })
      if (loginClosed || !loginBox?.isConnected) return
      renderLogin(view)
      if (loginStates.includes(view.state)) pollLoginLater()
    } catch (error) {
      if (loginClosed || !loginBox?.isConnected) return
      renderLogin({ state: 'idle' })
      problem(loginBox, error.message)
    } finally {
      loginBusy = false
    }
  }
  async function cancelLogin() {
    stopLoginTimer()
    try {
      await call(loginPath, 'POST', { id: item.id, action: 'cancel' })
    } catch {}
    if (!loginClosed && loginBox?.isConnected) renderLogin({ state: 'idle' })
  }
  async function signOutLogin() {
    stopLoginTimer()
    try {
      await call(loginPath, 'POST', { id: item.id, action: 'signout' })
      await refresh().catch(() => {})
      if (!loginClosed && loginBox?.isConnected) renderLogin({ state: 'idle' })
      notice('Signed out of ' + schema.name + '.')
    } catch (error) {
      if (loginBox?.isConnected) problem(loginBox, error.message)
    }
  }
  function renderLogin(view) {
    loginView = view
    if (!loginBox) return
    loginBox.replaceChildren()
    if (statusLine) {
      if (view.state === 'connected')
        statusLine.textContent =
          'Connected' + (view.username ? ' as ' + view.username : '') + '. Saving changes restarts the current session.'
      else if (view.state === 'connecting' || view.state === 'retrying')
        statusLine.textContent =
          'Signed in' + (view.username ? ' as ' + view.username : '') + '. Connecting to ' + schema.name + '…'
      else if (view.state === 'scope')
        statusLine.textContent = 'Access changed. Review and save this profile to reconnect.'
      else if (loginPending(view)) statusLine.textContent = 'Signing in to ' + schema.name + '…'
      else
        statusLine.textContent = `Not connected. Sign in with a QR code from ${schema.name} to activate this profile.`
    }
    const state = view.state
    if (state === 'qr' && view.qr) {
      const image = el('img', 'login-qr')
      image.src = view.qr
      image.alt = 'QR code to sign in to ' + schema.name
      loginBox.append(image)
    }
    const text = el('p', 'login-message')
    if (state === 'qr') {
      text.textContent = `In the Discord app on your phone, open Settings → Scan QR Code and scan this code.`
      loginBox.append(text)
      const seconds = Math.ceil((Date.parse(view.expires) - Date.now()) / 1000)
      const caption = el(
        'small',
        'scan-caption',
        Number.isFinite(seconds) && seconds > 0
          ? `Code expires in ${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}.`
          : 'Waiting for Discord to confirm this code…',
      )
      loginBox.append(caption)
    } else if (state === 'scanned') {
      text.textContent = `Scanned${view.username ? ' as ' + view.username : ''}. Confirm the sign-in on your phone.`
      loginBox.append(text)
    } else {
      text.textContent = loginMessage(view, schema.name)
      loginBox.append(text)
    }
    const row = el('div', 'login-actions')
    if (['starting', 'qr', 'scanned', 'approving'].includes(state)) {
      row.append(button('Cancel sign-in', cancelLogin, 'secondary'))
    } else if (state === 'connected') {
      row.append(button('Sign out', signOutLogin, 'secondary'))
    } else if (state === 'connecting' || state === 'retrying') {
      row.append(button('Sign out', signOutLogin, 'secondary'))
    } else if (state === 'scope') {
      row.append(
        button('Sign in again', beginLogin, 'primary'),
        button('Sign out', signOutLogin, 'secondary'),
      )
    } else if (['idle', 'expired', 'cancelled', 'failed'].includes(state)) {
      row.append(
        button(
          state === 'idle' ? 'Sign in with ' + schema.name : state === 'failed' && view.reason === 'account_in_use' ? 'Try another account' : 'Sign in again',
          beginLogin,
          'primary',
        ),
      )
    }
    if (row.childElementCount) loginBox.append(row)
  }
  async function loadLogin(auto) {
    try {
      const view = await call(loginPath + '?id=' + encodeURIComponent(item.id))
      if (loginClosed || !loginBox?.isConnected) return
      renderLogin(view)
      if (auto && view.state === 'idle') beginLogin()
      else if (loginStates.includes(view.state)) pollLoginLater()
    } catch {
      if (!loginClosed && loginBox?.isConnected) renderLogin({ state: 'idle' })
    }
  }
  if (login && existing) {
    loginBox = el('div', 'connector-login')
    editor.append(loginBox)
    dialog.addEventListener(
      'close',
      () => {
        if (dialog.open) return
        loginClosed = true
        stopLoginTimer()
        if (loginPending(loginView)) call(loginPath, 'POST', { id: item.id, action: 'cancel' }).catch(() => {})
      },
      { once: true },
    )
  }
  if (advanced.childElementCount > 1) editor.append(advanced)
  const base = { service: id, rev: group.rev, formRev: group.formRev }
  actions(
    editor,
    deferred || (login && !existing) ? 'Save profile' : oauth && !existing ? 'Continue to sign in ↗' : 'Save',
    (data) => {
      const entry = { id: item.id || '' }
      for (const f of schema.fields) {
        const value = data['setting-' + f.key]
        if (f.type === 'toggle') entry[f.key] = !!value
        else if (value !== undefined && value !== '') {
          if (f.type === 'list') entry[f.key] = value.split(',').map((s) => s.trim())
          else if (f.type === 'number') entry[f.key] = Number(value)
          else entry[f.key] = f.type === 'secret' ? value : value.trim()
        }
      }
      return { ...base, entry, reauthorize: !!data['authorize-again'] }
    },
    existing &&
      button(
        deferred && !connected
          ? 'Remove profile'
          : login
            ? 'Remove profile'
            : schema.kind === 'connector'
              ? 'Disconnect'
              : 'Remove',
        () =>
          confirmRemoval(
            (deferred && !connected ? 'Remove profile ' : login ? 'Remove profile ' : 'Disconnect ') + item.name + '?',
            { ...base, remove: true, entry: { id: item.id } },
          ),
        'danger',
      ),
    deferred ? 'Profile saved. Sign-in required to activate it.' : 'Settings saved',
    login && !existing
      ? (change) => {
          const entry = state.groups[id]?.entries.find((e) => e.name === change.entry.name)
          if (entry) edit(id, entry, true)
          else notice('Profile saved. Open it to sign in.')
        }
      : null,
  )
  if (loginBox) loadLogin(autoLogin)
  editor.querySelector('input,select,textarea')?.focus()
}
function row(id, title, description, click, action) {
  const b = button('', click, 'row')
  const words = el('span', 'grow', title)
  words.append(el('small', '', description))
  if (id) b.append(icon(id))
  b.append(words, el('span', action === '＋' ? 'plus' : action ? 'good' : 'more', action || '•••'))
  return b
}
const library = plugins({
  $,
  el,
  button,
  icon,
  row,
  edit,
  modal,
  editor,
  dialog,
  tools,
  actions,
  field,
  confirmRemoval,
  kind,
})
function display(key) {
  const list = $('#list')
  list.replaceChildren()
  const profile = $('#profile')
  profile.replaceChildren()
  const ui = { el, button, notice, glyph, canLeave, row, refresh, modal, editor, field, dialog, problem }
  if (key === 'account') {
    profileForm(profile, false, state.identity, ui)
    section('ChatGPT', [
      row(
        '',
        'Connection',
        'Check sign-in or reconnect this server',
        () => {
          modal('ChatGPT', 'Your sign-in stays on this installation.')
          chatGPT(editor, { el, button }, () => {})
          editor.append(button('Close', () => dialog.close(), 'secondary'))
        },
        '›',
      ),
    ])
  }
  if (key === 'assistant') {
    const top = el('div', 'identity'),
      heading = el('div', 'grow')
    heading.append(
      el('strong', '', state.identity.name),
      el('small', '', state.identity.color + ' · Your assistant'),
    )
    top.append(
      avatar(state.identity.color),
      heading,
      button(
        'Edit',
        () => {
          if (canLeave()) appearance()
        },
        'secondary',
      ),
    )
    profile.append(top)
    profileForm(profile, true, state.identity, ui)
  }
  function section(title, rows, link) {
    if (!rows.length) return
    const line = el('div', 'section-title')
    line.append(el('h2', '', title))
    if (link) line.append(link)
    list.append(line, ...rows)
  }
  if (key === 'devices') {
    const pair = button(
      'Pair device',
      () => {
        dialog.addEventListener(
          'close',
          () => {
            if (list.contains(devices)) {
              devices.replaceChildren()
              deviceList(devices, ui)
            }
          },
          { once: true },
        )
        openPairing()
      },
      'primary',
    )
    pair.id = 'pair'
    const devices = el('div')
    section('Paired devices', [devices], pair)
    deviceList(devices, ui)
    list.append(
      el('small', '', 'Removing a device ends its access to this server. To reconnect, pair it again.'),
    )
  }
  if (key === 'security') {
    section('Password', [
      row('', 'Change password', 'Use at least 8 characters', () => passwordEditor(ui), '›'),
    ])
    const manage = async () => {
      modal('Passkeys', 'Your password will keep working on other devices.')
      const info = await call('/login')
      if (!supportsPasskeys() || !info.passkey)
        editor.append(
          el('p', '', 'Open the configured HTTPS hostname in a browser with passkey support.'),
        )
      else {
        editor.append(
          button(
            'Add a passkey',
            async (event) => {
              const save = event.currentTarget
              save.disabled = true
              try {
                await passkey(true)
                dialog.close()
                notice('Passkey added')
              } catch (e) {
                problem(editor, e.message)
              } finally {
                save.disabled = false
              }
            },
            'primary',
          ),
        )
        if (info.passkey === 'registered')
          editor.append(
            button(
              'Remove all passkeys',
              async () => {
                if (!confirm('Remove all passkeys? Your password will still work.')) return
                try {
                  await call('/passkey/remove', 'POST', {})
                  dialog.close()
                  notice('Passkeys removed')
                } catch (e) {
                  problem(editor, e.message)
                }
              },
              'danger',
            ),
          )
      }
      editor.append(button('Close', () => dialog.close()))
    }
    section('Sign-in', [
      row(
        '',
        'Passkeys',
        'Use your device to sign in',
        () => manage().catch((e) => problem(editor, e.message)),
        '›',
      ),
    ])
  }
  if(key==='journeys') journeys(list,{el,button,field,notice,edit})
  if (key === 'day') {
    const daily = []
    daily.push(
      row(
        '',
        'Morning brief',
        state.morning
          ? state.morning.nextAt
            ? state.morning.title + ' · ' + state.morning.at + ' · ' + state.timezone
            : 'Paused'
          : 'Preview today’s meetings, decisions and follow-ups',
        morning,
        'Preview',
      ),
    )
    daily.push(
      row(
        '',
        'Work hours',
        state.attention.adaptive && !state.attention.hoursSet
          ? 'Learning · ' + hoursLabel(state.attention)
          : state.attention.hoursSet
            ? hoursLabel(state.attention) + ' · ' + state.timezone
            : state.pattern
              ? 'Review a suggestion from your calendar'
              : 'Set your working days and times',
        editHours,
      ),
    )
    list.append(...daily)
    const rules = Object.entries(state.attention.areas || {}).filter(
      ([, r]) => r.mode !== 'anytime' && timingModes[r.mode],
    )
    section(
      'Notification rules',
      rules.map(([area, r]) =>
        row(
          '',
          area[0].toUpperCase() + area.slice(1),
          [timingModes[r.mode], r.digest].filter(Boolean).join(' · '),
          () => editTiming(area, r),
          'Edit',
        ),
      ),
    )
    if (rules.length && !state.attention.hoursSet)
      list.append(el('small', '', 'Confirm your work hours above to set the timing for these rules.'))
    const adjustments = (state.attention.learned || []).map((a) =>
      row(
        '',
        { hours: 'Working hours', meeting: 'Meeting preparation', priority: 'Priority contact' }[a.kind],
        a.text,
        () => {
          modal('Undo this change?', a.text)
          editor.append(el('p', '', 'I’ll keep your previous preference until you tell me otherwise.'))
          const command = {
            action: 'undo_adaptation',
            chatId: state.chatId,
            mode: 'codex',
            target: a.id,
            commandId: crypto.randomUUID(),
          }
          actions(editor, 'Undo', () => ({ command }), null, 'Previous preference restored')
        },
        'Undo',
      ),
    )
    section('What I learned', adjustments)
  }
  if (key === 'assistant') {
    const notes = state.notes.map((n) => {
      const entry = row('', n.category === 'identity' ? 'Role' : 'How to respond', n.body, () => {
        if (canLeave()) personality(n)
      })
      entry.dataset.note = n.id
      return entry
    })
    if (!notes.length)
      notes.push(
        button(
          '＋ Add instructions',
          () => {
            if (canLeave()) personality()
          },
          'secondary',
        ),
      )
    section(
      'Saved instructions',
      notes,
      state.notes.length
        ? button('＋ Add instructions', () => {
            if (canLeave()) personality()
          })
        : null,
    )
  }
}
const openPairing = pairing({ $, button, el, modal, editor, field, dialog, problem, notice })
const client = workspace({ $, el, button, avatar, notice, tools, modal, editor, dialog, openPairing })
const panel = $('#settings')
const phone = matchMedia('(max-width: 680px)')
const sections = [
  ['account', 'Account', 'full name nickname location home occupation about chatgpt'],
  [
    'assistant',
    '',
    'assistant behavior name avatar color personality instructions role reply style tone voice speaking pace emoji warmth enthusiasm visual answers headers lists',
  ],
  ['connectors', 'Connectors', 'integrations apps permissions accounts approvals mcp'],
  ['skills', 'Skills', 'instructions guides'],
  ['day', 'Your Day', 'work hours brief morning notification attention learned undo'],
  ['journeys','Places & Travel','weather holidays journeys sbb maps tickets routes'],
  ['activity', 'Activity', 'history usage debug messages'],
  ['security', 'Security', 'login password sign-in passkeys'],
  ['devices', 'Devices', 'pair code phone mac tablet revoke'],
]
function canLeave() {
  const dirty = panel.querySelector('[data-dirty=true]')
  return !dirty || confirm('Discard your unsaved changes?')
}
let returnTo = '#chat'
$('#lock-session').prepend(glyph('lock'))
$('#lock-session').onclick = () => $('#lock').click()

function choose(key) {
  if (!canLeave()) return
  history.replaceState(null, '', key ? '#settings/' + key : '#settings')
  showSettings(key)
  if (!phone.matches) $('#page-title').focus({ preventScroll: true })
}

function navigation(active) {
  const q = $('#query').value.trim().toLowerCase()
  const nav = $('#settings-nav')
  nav.replaceChildren()
  for (const [key, label, tags] of sections) {
    const aliases =
      key === 'connectors'
        ? Object.values(names).join(' ')
        : key === 'assistant'
          ? state.identity.name
          : ''
    if (![label, tags, aliases].join(' ').toLowerCase().includes(q)) continue
    const tab = button(label || state.identity.name, () => choose(key), 'settings-tab')
    tab.prepend(
      key === 'assistant' ? avatar(state.identity.color) : glyph(key === 'connectors' ? 'apps' : key),
    )
    tab.dataset.page = key
    if (key === active) tab.setAttribute('aria-current', 'page')
    if (key === 'connectors') {
      const count = tools.reviews().length
      if (count) tab.append(el('span', 'count', count))
    }
    nav.append(tab)
  }
  if (!nav.childElementCount) nav.append(el('p', 'empty', 'No matching settings'))
}
function showSettings(requested) {
  const [key, title] = sections.find(([id]) => id === requested) || sections[0]
  const utility = key === 'activity'
  const libraryPage = ['connectors', 'skills'].includes(key)
  $('#profile').replaceChildren()
  $('#list').replaceChildren()
  const showIndex = phone.matches && !requested
  panel.classList.toggle('index-only', showIndex)
  $('#page-title').textContent = title || state.identity.name
  $('#settings-title').textContent =
    phone.matches && !showIndex ? title || state.identity.name : 'Settings'
  $('#general').hidden = utility || libraryPage
  $('#utility').hidden = !utility
  $('#plugins').hidden = !libraryPage
  navigation(showIndex ? '' : key)
  client.preferences(utility || key === 'day' ? key : null)
  if (libraryPage) library.show(state, title)
  else if (!utility) display(key)
  if (!panel.open) panel.showModal()
  panel.querySelector('.settings-pane').scrollTop = 0
  if (phone.matches && !showIndex) $('#back').focus({ preventScroll: true })
}
function closeSettings() {
  if (!panel.open || !canLeave()) return
  panel.close()
  client.preferences(null)
  history.replaceState(null, '', returnTo)
  document.title = 'Waddleby'
}
$('#close-settings').onclick = closeSettings
panel.oncancel = (e) => {
  e.preventDefault()
  closeSettings()
}
panel.onclick = (e) => {
  if (e.target === panel) closeSettings()
}
$('#back').onclick = () => {
  choose('')
  $('#settings-nav button')?.focus()
}
function settingsKey() {
  return location.hash === '#plugins' ? 'connectors' : location.hash.split('/')[1]
}
$('#query').oninput = () => navigation(settingsKey() || (phone.matches ? '' : 'account'))
$('#query').onkeydown = (e) => {
  if (e.key === 'Enter') {
    e.preventDefault()
    $('#settings-nav button')?.click()
  }
}
phone.onchange = () => {
  if (panel.open) {
    const index = phone.matches && !settingsKey()
    panel.classList.toggle('index-only', index)
    $('#settings-title').textContent =
      phone.matches && !index ? $('#page-title').textContent : 'Settings'
  }
}
function route() {
  if (!state?.identity.rev || preparing) return
  const settings = location.hash === '#plugins' || /^#settings(?:\/|$)/.test(location.hash)
  const pane = $('#workspace')
  document.body.classList.add('in-workspace')
  const initial = pane.hidden
  pane.hidden = false
  if (settings) {
    if (initial) client.open(state)
    if (!panel.open) $('#query').value = ''
    showSettings(settingsKey())
    const setup = /^#settings\/connectors\/([a-z][a-z0-9_]*)(?:\/([a-z0-9_]+))?$/.exec(location.hash)
    if (setup) {
      history.replaceState(null, '', '#settings/connectors')
      const group = state.groups[setup[1]]
      const profile = setup[2] && group?.entries?.find(item => item.id === setup[2])
      if (!group || (setup[2] && !profile)) notice('This connector or profile is no longer available.')
      else edit(setup[1], profile || {})
    }
    return
  }
  if (panel.open) {
    if (!canLeave()) {
      history.replaceState(
        null,
        '',
        '#settings/' + ($('#settings-nav [aria-current]')?.dataset.page || 'account'),
      )
      return
    }
    panel.close()
    client.preferences(null)
  }
  const path = location.hash || '#chat'
  if (initial || returnTo !== path) client.open(state)
  returnTo = path
  document.title = 'Waddleby'
}
async function refresh() {
  state = await request()
  await tools.load(state.groups)
  names = Object.fromEntries(Object.entries(state.groups).map(([id, g]) => [id, g.form.name]))
  hints = Object.fromEntries(Object.entries(state.groups).map(([id, g]) => [id, g.form.description]))
  $('#unlock').hidden = true
  // Remove the inline SVG definitions before mounting the setup egg.
  $('#unlock .welcome-art')?.replaceChildren()
  $('#lock').hidden = false
  if (state.identity.rev && $('#workspace').hidden && !preparing) {
    const progress = await call('/setup').catch(() => null)
    if (progress?.stage === 'preparing') {
      return openPreparedChat(hatching($('#setup'),state.identity,{el,button}))
    }
  }
  $('#setup').hidden = !!state.identity.rev
  if (state.identity.rev) route()
  else {
    state.voice = await http('/voice').catch(() => null)
    setupChat($('#setup'), state, { tools, edit, finish, avatar, icon, names, el, button })
  }
}
let setupCommand, preparing = false
async function finish({ name, color, setup, voice }) {
  const data = {
    chatId: state.chatId,
    mode: 'codex',
    action: 'set_identity',
    title: name.trim(),
    status: 'custom',
    setup,
    avatar: color,
    rev: 0,
  }
  const signature = JSON.stringify(data)
  if (setupCommand?.signature !== signature) setupCommand = { signature, id: crypto.randomUUID() }
  const root = $('#setup')
  const form = root.firstElementChild
  const scene = hatching(root, { name, color }, { el, button })
  preparing = true
  try {
    await request({ identity: { ...data, commandId: setupCommand.id } })
  } catch (error) {
    // A lost acknowledgement can follow a successful commit.
    const current = await request().catch(() => null)
    if (!current?.identity.rev || current.identity.name !== data.title || (current.identity.rev === 1 && current.identity.color !== color)) {
      preparing = false
      root.className = 'setup-chat'
      root.replaceChildren(form)
      throw error
    }
    state = current
  }
  let voiceIssue = false
  if (voice) {
    try { await saveVoice(voice) } catch { voiceIssue = true }
  }

  state.identity = { name: data.title, color, rev: 1 }
  setupCommand = null
  await openPreparedChat(scene, voiceIssue)
}

async function openPreparedChat(scene, voiceIssue = false) {
  preparing = true
  const stage = await scene.waitForProfile(() => call('/setup'))
  if (!stage) return
  const prepared = await request().catch(() => null)
  if (prepared?.identity.rev && prepared.chatId === state.chatId) state = prepared
  history.replaceState(null, '', '#chat')
  await scene.reveal(() => {
    preparing = false
    route()
  }, state.identity.color)
  if (stage === 'incomplete') notice('Some preferences could not be prepared. Review them in Settings.')
  else if (voiceIssue) notice('Reopen voice settings to select your saved voice.')
}
$('#refresh').onclick = () =>
  canLeave() &&
  Promise.all([refresh(), client.reload()])
    .then(() => notice('Up to date'))
    .catch((e) => notice(e.message))
window.addEventListener('hashchange', () => {
  if (dialog.open) dialog.close()
  if (state?.identity.rev && ['#settings', '#plugins'].includes(location.hash)) {
    refresh().catch((e) => notice(e.message))
  } else route()
})
window.addEventListener('pageshow', (event) => {
  if (event.persisted) location.replace('/')
})
const result = new URL(location.href).searchParams.get('linked')
if (result) {
  history.replaceState(null, '', '/')
  $('#unlock').replaceChildren(
    el('h1', '', result === 'linked' ? 'Account linked' : 'Account not linked'),
    el(
      'p',
      '',
      result === 'linked'
        ? 'Close this tab and refresh your settings.'
        : result === 'cancelled'
          ? 'You cancelled sign-in. No settings changed.'
          : 'Return to settings and try again. Check the OAuth client and permissions.',
    ),
  )
} else login({ $, refresh, problem })
