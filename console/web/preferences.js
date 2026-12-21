import { voiceDraft, voicePanel } from './voices.js'
import { call } from './access.js'
import { http } from './wire.js'

// Keep the profile readable in USER.md and SOUL.md. Only edit a note if
// the complete text can be represented by the form without losing anything.
const account = [
  ['name', 'Full name', 'My full name is ', 'Your full name'],
  ['nickname', 'Preferred name', 'Call me ', 'First name or nickname'],
  ['occupation', 'Occupation', 'My occupation is ', 'What you do'],
  ['location', 'Home base', 'My home base is ', 'City or region'],
  [
    'details',
    'More about you',
    'More about me: ',
    'Interests, responsibilities or other useful context',
  ],
]
const levels = ['More', 'Less']
const writing = [
  [
    'tone',
    'Base style and tone',
    'Base style and tone: ',
    ['Professional', 'Friendly', 'Candid', 'Quirky', 'Efficient', 'Cynical'],
    'Set the overall voice of written replies.',
  ],
  ['warmth', 'Warmth', 'Warmth: ', levels, 'How personal and friendly replies feel.'],
  ['enthusiasm', 'Enthusiasm', 'Enthusiasm: ', levels, 'More energy or a calmer delivery.'],
  ['emoji', 'Emoji', 'Emoji: ', levels, 'How often emoji appear in replies.'],
  [
    'visuals',
    'Visual answers',
    'Visual answers: ',
    ['Simple'],
    'Choose Simple to favor plain text over visual explanations.',
  ],
  [
    'headings',
    'Headings and lists',
    'Headings and lists: ',
    levels,
    'More structure or more continuous prose.',
  ],
  [
    'lead',
    'Start replies with',
    'Start replies with: ',
    ['The answer', 'A recommendation', 'What changed', 'The trade-offs'],
    'What to put first when plans change.',
  ],
  [
    'length',
    'Level of detail',
    'Level of detail: ',
    ['Brief', 'Summary and next steps', 'Detailed'],
    'How much explanation to include.',
  ],
  [
    'guidance',
    'Custom instructions',
    'Reply instructions: ',
    'What else should I keep in mind when writing?',
  ],
]
const tones = {
  Professional: 'Polished and precise.',
  Friendly: 'Relaxed and conversational.',
  Candid: 'Honest and encouraging.',
  Quirky: 'Playful and imaginative.',
  Efficient: 'Concise and practical.',
  Cynical: 'Skeptical, with dry humor.',
}
const responses = writing
function lines(fields, values) {
  return fields.flatMap(([key, , prefix]) => {
    const v = values[key]?.trim()
    return v ? [prefix + v + (key === 'details' || key === 'guidance' ? '' : '.')] : []
  })
}
function serialize(fields, values) {
  if (fields === account) return lines(account, values).join('\n')
  const chat = lines(writing, values)
  return chat.length ? ['Written replies', ...chat].join('\n') : ''
}
function parse(fields, body) {
  const values = {}
  let rest = body
  function read(group, heading = '') {
    if (heading && !rest.startsWith(heading + '\n')) return
    if (heading) rest = rest.slice(heading.length + 1)
    for (const [key, , prefix, options] of group) {
      if (!rest.startsWith(prefix)) continue
      const multi = key === 'details' || key === 'guidance'
      const line = multi ? rest : rest.split('\n')[0]
      const value = line.slice(prefix.length, multi ? undefined : -1)
      if (Array.isArray(options) && !options.includes(value)) return
      values[key] = value
      rest = rest.slice(line.length + 1)
    }
  }
  if (fields === account) read(account)
  else {
    read(writing, 'Written replies')
  }
  if (serialize(fields, values) === body) return values
}

// A free-form USER.md entry stays editable even when it cannot be mapped to
// fields losslessly. Use the same book revision as the visible form.
function editBackground(note, book, ui) {
  const { modal, editor, field, el, button, canLeave, dialog, refresh, notice, problem } = ui
  if (!canLeave()) return
  modal('About you', 'This information helps personalize Main Chat.')
  const body = field(editor, 'Personal context', 'body', note.body, 'textarea', '', true)
  body.maxLength = 1024
  const actions = el('div', 'actions')
  const save = el('button', 'primary', 'Save')
  const remove = button(
    'Remove',
    () => {
      if (confirm('Remove this detail from your profile?')) submit('forget')
    },
    'danger',
  )
  actions.append(
    remove,
    button('Cancel', () => dialog.close()),
    save,
  )
  editor.append(actions)
  async function submit(action) {
    if (save.disabled) return
    save.disabled = remove.disabled = true
    try {
      await http('/memory', {
        chatId: book.book,
        version: book.version,
        id: note.id,
        category: 'about',
        action,
        body: action === 'edit' ? body.value.trim() : '',
      })
      if (save.isConnected) dialog.close()
      notice(action === 'edit' ? 'Profile updated' : 'Profile detail removed')
      await refresh()
    } catch (e) {
      if (save.isConnected) problem(editor, e.message)
      save.disabled = remove.disabled = false
    }
  }
  editor.onsubmit = (e) => {
    e.preventDefault()
    submit('edit')
  }
}
export async function profileForm(parent, assistant, identity, ui) {
  const { el, button, notice, refresh, row } = ui
  const fields = assistant ? responses : account
  const category = assistant ? 'communication' : 'about'
  const box = el('div', 'owner-profile')
  parent.append(box)
  box.append(el('p', '', 'Loading preferences…'))
  let book
  try {
    book = (await http('?workspace=1&limit=1')).memory
  } catch (e) {
    box.textContent = e.message
    return
  }
  if (!box.isConnected) return
  box.replaceChildren()
  const entries = book.notes.filter((n) => n.profilePage === (assistant ? 'assistant' : 'account'))
  const candidates = entries.filter((n) => n.category === category && parse(fields, n.body))
  const note = candidates.length === 1 ? candidates[0] : null
  if (!assistant) {
    const extra = entries.filter((n) => n !== note)
    if (extra.length) {
      parent.append(el('h3', '', 'Personal context'))
      for (const n of extra)
        parent.append(row('', n.body, '', () => editBackground(n, book, ui), 'Edit'))
    }
  }
  if (candidates.length > 1) {
    box.append(
      el(
        'p',
        '',
        'Several entries match your preferences. Review the entries below before editing these fields.',
      ),
    )
    return
  }
  const values = note ? parse(fields, note.body) : {}
  if (assistant) {
    parent.parentElement.querySelector('[data-note="' + note?.id + '"]')?.remove()
    box.append(
      el('h3', '', 'Reply style'),
      el('p', '', 'Default lets ' + identity.name + ' adapt to your conversation.'),
    )
  } else {
    const header = el('div', 'profile-heading')
    const avatar = el('span', 'monogram')
    const names = el('div', 'grow')
    const title = el('strong')
    names.append(
      title,
      el('small', '', 'Used in Main Chat. You can change or clear these details at any time.'),
    )
    header.append(avatar, names)
    box.append(header)
    function preview(data) {
      const name = data.name?.trim() || data.nickname?.trim() || 'You'
      title.textContent = name
      avatar.textContent = name
        .split(/\s+/u)
        .slice(0, 2)
        .map((part) => [...part][0])
        .join('')
        .toLocaleUpperCase()
    }
    preview(values)
    box.oninput = () => preview(Object.fromEntries(new FormData(form)))
  }
  const form = el('form', 'preference-form')
  const advanced = el('details', 'voice-more')
  advanced.append(el('summary', '', 'Advanced reply settings'))
  const controls = []
  for (const [key, label, , options, hint] of fields) {
    const multi = key === 'guidance' || key === 'details'
    const row = el(
      'label',
      multi ? 'pref-block' : 'pref-line',
      key === 'nickname' ? 'What should ' + identity.name + ' call you?' : label,
    )
    const control = el(Array.isArray(options) ? 'select' : multi ? 'textarea' : 'input')
    if (Array.isArray(options)) {
      const description = el('small', '', hint)
      const text = el('span', '', label)
      text.append(description)
      row.replaceChildren(text)
      if (key === 'tone') {
        description.textContent = tones[values[key]] || hint
        control.onchange = () => {
          description.textContent = tones[control.value] || hint
        }
      }
      control.append(new Option('Default', ''))
      for (const option of options)
        control.append(new Option(option.charAt(0).toUpperCase() + option.slice(1), option))
    } else {
      control.placeholder = options
      control.maxLength = multi ? 1024 : 100
      control.autocomplete = 'off'
    }
    control.name = key
    control.value = values[key] || ''
    controls.push(control)
    row.append(control)
    if (assistant && !['tone', 'length', 'guidance'].includes(key)) advanced.append(row)
    else form.append(row)
  }
  if (assistant) form.append(advanced)
  const actions = el('div', 'preferences-actions')
  const cancel = button('Discard', () => {
    form.reset()
    controls.forEach((input) => {
      input.value = values[input.name] || ''
      input.dispatchEvent(new Event('change'))
    })
    form.dispatchEvent(new Event('input', { bubbles: true }))
  })
  const save = el('button', 'primary', 'Save changes')
  const error = el('p', 'error')
  error.setAttribute('role', 'alert')
  actions.append(cancel, save)
  actions.prepend(error)
  form.append(actions)
  box.append(form)
  if (assistant) {
    const target = el('div', 'voice-section')
    box.append(target)
    http('/voice')
      .then((catalog) => {
        if (!target.isConnected || !catalog.enabled) return
        target.append(
          el('h3', '', 'Voice mode'),
          el('p', '', 'Choose the shared voice for new calls on all devices.'),
        )
        voicePanel(target, voiceDraft(catalog), ui, () =>
          Object.fromEntries(
            ['tone', 'warmth', 'enthusiasm', 'lead'].map((key) => [
              key,
              form.elements[key]?.value || '',
            ]),
          ),
        )
      })
      .catch(() => {
        target.textContent = 'Couldn’t load voices. Refresh settings to retry.'
      })
  }
  const initial = note?.body || ''
  const encode = () => serialize(fields, Object.fromEntries(new FormData(form)))
  function validate() {
    const text = encode()
    error.textContent =
      new TextEncoder().encode(text).length > 1024
        ? 'Shorten these details to fit within 1,024 bytes.'
        : ''
    save.disabled = !!error.textContent || text === initial
    cancel.hidden = text === initial
    form.dataset.dirty = String(text !== initial)
  }
  form.oninput = validate
  validate()
  const id = note?.id || crypto.randomUUID()
  form.onsubmit = async (e) => {
    e.preventDefault()
    if (save.disabled) return
    if (box.querySelector('.voice-panel[data-dirty=true]')) {
      error.textContent = 'Save the voice changes first.'
      return
    }
    const body = encode()
    const action = !body ? 'forget' : note ? 'edit' : 'add'
    if (action === 'forget' && !confirm('Remove these saved preferences?')) return
    for (const field of [...controls, save, cancel]) field.disabled = true
    try {
      await http('/memory', { chatId: book.book, version: book.version, id, category, action, body })
      form.dataset.dirty = 'false'
      notice('Changes saved')
      await refresh()
    } catch (e) {
      for (const field of [...controls, save, cancel]) field.disabled = false
      error.textContent = e.message
    }
  }
}

export function passwordEditor({ modal, editor, field, button, el, dialog, problem, notice }) {
  modal(
    'Change password',
    'Changing your password signs out other browsers and cancels unused pairing codes. Paired devices stay connected.',
  )
  const current = field(editor, 'Current password', 'current', '', 'password', '', true)
  current.autocomplete = 'current-password'
  const next = field(editor, 'New password', 'password', '', 'password', 'At least 8 characters', true)
  const again = field(editor, 'Confirm new password', 'confirm', '', 'password', '', true)
  for (const f of [next, again]) {
    f.autocomplete = 'new-password'
    f.minLength = 8
  }
  const actions = el('div', 'actions')
  const save = el('button', 'primary', 'Change password')
  actions.append(
    button('Cancel', () => dialog.close()),
    save,
  )
  editor.append(actions)
  editor.onsubmit = async (e) => {
    e.preventDefault()
    if (save.disabled) return
    if (next.value !== again.value) return problem(editor, 'The new passwords don’t match.')
    if (next.value === current.value) return problem(editor, 'Choose a different password.')
    save.disabled = true
    try {
      await call('/password', 'POST', { current: current.value, password: next.value })
      if (save.isConnected) dialog.close()
      notice('Password changed')
    } catch (e) {
      if (save.isConnected) problem(editor, e.message)
    } finally {
      save.disabled = false
    }
  }
}
export async function deviceList(parent, { button, el, notice, glyph }) {
  const list = el('div', 'devices-list')
  parent.append(list)
  async function update() {
    list.replaceChildren(el('p', '', 'Loading devices…'))
    try {
      const devices = await call('/devices')
      list.replaceChildren()
      if (!devices.length) list.append(el('p', '', 'No devices paired yet.'))
      for (const device of devices) {
        const line = el('div', 'device-line')
        const label = el('div', 'grow', device.platform)
        const when = new Date(device.created).toLocaleString()
        label.append(el('small', '', 'Paired ' + when))
        const remove = button(
          'Remove',
          async () => {
            if (
              !confirm(
                'Remove the ' +
                  device.platform +
                  ' paired ' +
                  when +
                  '? It will lose access immediately and need a new code to reconnect.',
              )
            )
              return
            remove.disabled = true
            try {
              await call('/devices', 'POST', { action: 'revoke', id: device.id })
              notice('Device removed')
              await update()
            } catch (e) {
              remove.disabled = false
              notice(e.message)
            }
          },
          'danger',
        )
        remove.setAttribute('aria-label', 'Remove ' + device.platform + ' paired ' + when)
        line.append(glyph('pair'), label, remove)
        list.append(line)
      }
    } catch (e) {
      list.replaceChildren(el('p', 'error', e.message), button('Try again', update))
    }
  }
  await update()
}
