import { http } from './wire.js'

// Creation adds to the library. Only an explicit save (or Finish setup)
// changes the shared selection, so auditioning a voice never replaces it.
export function voiceDraft(catalog) {
  return {
    catalog,
    options: { ...catalog.options },
    generating: false,
    gender: 'Female',
    tone: '',
    busy: false,
  }
}

export function voiceName(draft) {
  return draft.catalog.voices.find((v) => v.id === draft.options.voice)?.name || 'Marin'
}

function sameSettings(a, b) {
  return (
    Object.keys(a).length === Object.keys(b).length && Object.keys(a).every((key) => a[key] === b[key])
  )
}

export async function saveVoice(draft) {
  if (sameSettings(draft.catalog.options, draft.options)) return
  draft.catalog = await http('/voice/settings', {
    action: 'save',
    revision: draft.catalog.revision,
    options: draft.options,
  })
}

export function voicePanel(parent, draft, ui, traits, next) {
  const { el, button } = ui
  const onboarding = !!next
  const included = id => draft.catalog.samples?.includes(id) === true
  const samples = new Map()
  const panel = el('div', 'voice-panel voice-card')
  parent.append(panel)
  const message = el('small', 'voice-message')
  message.setAttribute('role', 'status')
  let clipURL
  const audio = el('audio')
  audio.controls = true
  audio.hidden = true
  const advanced = el('details', 'voice-more')
  advanced.append(el('summary', '', 'Advanced voice settings'))
  const controls = el('fieldset', 'voice-controls')
  const shortlist = el('div', 'voice-list')
  const more = el('div', 'voice-custom-panel')
  const toggle = button('Customize voice', () => {
    if (!more.hidden && draft.generating) {
      draft.generating = false
      picker.value = draft.options.voice
      sync()
    }
    more.hidden = !more.hidden
    toggle.setAttribute('aria-expanded', String(!more.hidden))
  }, 'voice-custom-toggle')
  toggle.insertAdjacentHTML('afterbegin', '<svg viewBox="0 0 24 24" aria-hidden="true"><polyline points="9 18 15 12 9 6"/></svg>')
  more.hidden = !draft.generating
  toggle.setAttribute('aria-expanded', String(!more.hidden))
  const select = (label, name, items, value, change, target = more) => {
    const line = el('label', 'pref-line', label)
    const input = el('select')
    input.name = name
    for (const [id, title] of items) input.append(new Option(title, id))
    input.value = value
    input.onchange = () => {
      stop()
      change(input.value)
      message.textContent = ''
      sync()
    }
    line.append(input)
    target.append(line)
    return input
  }
  const picker = select(
    'All voices',
    'voice',
    [['new', 'Generate a custom voice']],
    draft.generating ? 'new' : draft.options.voice,
    (id) => {
      draft.generating = id === 'new'
      if (!draft.generating) {
        draft.options.voice = id
        showChoices()
      }
    },
  )
  function voices() {
    picker.length = 1
    let group
    for (const v of draft.catalog.voices) {
      if (group?.label !== v.group) {
        group = el('optgroup')
        group.label = v.group
        picker.append(group)
      }
      group.append(new Option(v.name, v.id))
    }
    picker.value = draft.generating ? 'new' : draft.options.voice
    showChoices()
  }

  function showChoices() {
    const ids = [...new Set([draft.options.voice, 'marin', 'cedar', 'coral'])].slice(0, 3)
    shortlist.replaceChildren()
    for (const id of ids) {
      const voice = draft.catalog.voices.find(v => v.id === id)
      if (!voice) continue
      const row = el('div', 'voice-option')
      row.dataset.id = id
      const choose = () => {
        stop()
        draft.generating = false
        draft.options.voice = id
        picker.value = id
        message.textContent = ''
        sync()
      }
      const left = button('', choose, 'voice-option-left')
      const info = el('span', 'voice-info')
      info.append(el('span', 'voice-name', voice.name), el('span', 'voice-desc', voice.group))
      left.append(el('span', 'voice-radio'))
      if (!onboarding) {
        const profiles = {
          marin: ['Warm and clear · Balanced conversational tone for everyday sessions', 'M2 10v3M6 6v11M10 3v18M14 8v7M18 5v13M22 10v3'],
          cedar: ['Calm and grounded · Steady, low-key delivery for focused work', 'M2 11v2M6 8v8M10 5v14M14 9v6M18 7v10M22 11v2'],
          coral: ['Bright and expressive · Upbeat, natural cadence for quick back-and-forth', 'M2 10v4M6 5v14M10 8v8M14 4v16M18 7v10M22 10v4'],
        }
        const [description, path] = profiles[id] || [voice.group, profiles.marin[1]]
        const badge = el('span', 'voice-badge')
        badge.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true" stroke="currentColor" stroke-width="1.75" stroke-linecap="round"><path d="' + path + '"/></svg>'
        left.append(badge)
        info.lastChild.textContent = description
        info.firstChild.after(el('span', 'voice-selected', 'Selected'))
      }
      left.append(info)
      const play = button('', () => {
        if (draft.busy) return
        if (id === draft.options.voice && !audio.paused) return stop()
        choose()
        preview()
      }, 'preview-btn')
      play.setAttribute('aria-label', 'Preview ' + voice.name)
      play.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><path fill="currentColor" d="M8 5v14l11-7z"/></svg> Preview'
      row.append(left, play)
      shortlist.append(row)
    }
  }
  function playback() {
    for (const row of shortlist.children) {
      const playing = !audio.paused && draft.options.voice === row.dataset.id
      const play = row.lastChild
      play.classList.toggle('is-playing', playing)
      play.setAttribute('aria-pressed', String(playing))
      play.lastChild.textContent = playing ? ' Stop' : included(row.dataset.id) ? ' Preview' : ' Preview · paid'
      play.setAttribute('aria-label', (playing ? 'Stop ' : 'Preview ') + row.querySelector('.voice-name').textContent +
        (playing || included(row.dataset.id) ? '' : ' using API credits'))
    }
  }
  audio.onplay = audio.onpause = playback
  const custom = el('div', 'voice-design')
  if (onboarding)
    select(
      'Personality',
      'voiceTone',
      [
        ['', 'Match my answers'],
        ...['Friendly', 'Professional', 'Candid', 'Quirky', 'Efficient', 'Cynical'].map((v) => [v, v]),
      ],
      draft.tone,
      (v) => {
        draft.tone = v
      },
    )
  select(
    'Voice type',
    'voiceGender',
    [
      ['Female', 'Female'],
      ['Male', 'Male'],
    ],
    draft.gender,
    (v) => {
      draft.gender = v
    },
    custom,
  )
  custom.append(
    el(
      'small',
      '',
      'OpenAI saves a new adult AI voice using your choice, personality and delivery settings. Your setup examples and chat history stay out of the description.',
    ),
  )
  more.append(custom)
  const bar = el('div', 'voice-buttons')
  const create = button('Generate voice', () => generate(), 'secondary')
  async function preview(live = !included(draft.options.voice)) {
    if (draft.busy) return
    stop()
    setBusy(true, 'Preparing sample…')
    try {
      const id = draft.options.voice
      const clip = live
        ? await http('/voice/preview', { live: true, options: draft.options, traits: traits() })
        : samples.get(id) || await http('/voice/preview', { live: false, options: { voice: id } })
      if (!live) samples.set(id, clip)
      if (!panel.isConnected || !panel.getClientRects().length) return
      const bytes = Uint8Array.from(atob(clip.audio), (char) => char.charCodeAt(0))
      clipURL = URL.createObjectURL(new Blob([bytes], { type: 'audio/wav' }))
      audio.src = clipURL
      audio.hidden = false
      message.textContent = ''
      try {
        await audio.play()
      } catch {
        message.textContent = 'Select Play to hear the sample.'
      }
    } catch (e) {
      message.textContent = e.message
    } finally {
      setBusy(false)
    }
  }
  const recover = button('Check saved voice', () => generate('recover'), 'secondary')
  const dismiss = button('Dismiss request', () => {
    if (confirm('Stop looking for this voice? OpenAI may still have saved it.')) generate('dismiss')
  })
  bar.append(create, recover, dismiss)
  const cost = el('small', 'voice-cost')
  const tailored = button('Preview with settings · uses API credits', () => preview(true), 'secondary')
  advanced.append(tailored)
  controls.append(shortlist, cost, audio, toggle, more, bar)
  for (const field of draft.catalog.fields) {
    const key = field.key
    select(
      field.label,
      key,
      [['', 'Default'], ...field.choices.map((v) => [v, v])],
      draft.options[key] || '',
      (v) => {
        if (v) draft.options[key] = v
        else delete draft.options[key]
      },
      ['language', 'pace'].includes(key) ? more : advanced,
    )
  }
  const label = el('label', 'pref-block', 'Voice-only instructions')
  const text = el('textarea')
  text.name = 'instructions'
  text.maxLength = 500
  text.placeholder = 'Pause between steps and pronounce dates in full.'
  text.value = draft.options.instructions || ''
  text.oninput = () => {
    draft.options.instructions = text.value
    sync()
  }
  label.append(text, el('small', '', 'Sent to OpenAI for calls. Leave out private details.'))
  advanced.append(label)
  more.append(advanced)
  panel.append(controls)
  bar.after(message)
  const save = button(
    'Save voice',
    async () => {
      setBusy(true, 'Saving…')
      try {
        await saveVoice(draft)
        message.textContent = 'Saved for new calls.'
      } catch (e) {
        message.textContent = e.message
      } finally {
        setBusy(false)
      }
    },
    'primary',
  )
  if (!onboarding) {
    const area = el('div', 'preferences-actions')
    const discard = button('Discard', () => {
      stop()
      draft.generating = false
      draft.options = { ...draft.catalog.options }
      for (const control of controls.querySelectorAll('select,textarea')) {
        if (control.name !== 'voiceGender') control.value = draft.options[control.name] || ''
      }
      message.textContent = ''
      voices()
      sync()
    })
    discard.className = 'discard-voice'
    area.append(discard, save)
    panel.append(area)
  }
  function stop() {
    audio.pause()
    audio.removeAttribute('src')
    if (clipURL) URL.revokeObjectURL(clipURL)
    clipURL = undefined
    audio.hidden = true
  }
  function sync() {
    custom.hidden = !draft.generating
    tailored.hidden = draft.generating || !included(draft.options.voice)
    cost.textContent = [...shortlist.children].every(row => included(row.dataset.id))
      ? 'Included AI samples in English. No API credits used.'
      : 'AI samples in English are included. Paid previews use API credits.'
    create.hidden = onboarding || !draft.generating || draft.catalog.pending
    picker.options[0].disabled = draft.catalog.pending
    for (const row of shortlist.children) {
      const selected = !draft.generating && row.dataset.id === draft.options.voice
      row.classList.toggle('is-selected', selected)
      row.firstChild.setAttribute('aria-pressed', String(selected))
    }
    playback()
    bar.hidden = create.hidden && !draft.catalog.pending
    recover.hidden = dismiss.hidden = !draft.catalog.pending
    const dirty = !sameSettings(draft.catalog.options, draft.options)
    panel.dataset.dirty = String(!onboarding && (dirty || draft.busy))
    const discard = panel.querySelector('.discard-voice')
    if (discard) discard.hidden = draft.busy || !dirty
    save.disabled = draft.busy || draft.generating || !dirty
    if (next) {
      next.disabled = draft.busy
      next.textContent = draft.busy ? 'Please wait…' : draft.generating ? 'Generate voice' : 'Continue'
    }
  }
  function setBusy(value, status) {
    draft.busy = value
    if (status) {
      message.textContent = status
      message.scrollIntoView({ block: 'nearest' })
    }
    controls.disabled = value
    if (onboarding)
      for (const b of parent.closest('form').querySelectorAll('button.answer,button.skip')) b.disabled = value
    sync()
  }
  async function generate(action = 'create') {
    if (draft.busy) return false
    stop()
    setBusy(
      true,
      action === 'create' ? 'Creating your voice. This may take a minute…' : 'Checking saved voices…',
    )
    try {
      draft.catalog = await http('/voice/settings', {
        action,
        revision: draft.catalog.revision,
        gender: draft.gender,
        traits: traits(),
        options: draft.options,
      })
      if (draft.catalog.created) {
        draft.options.voice = draft.catalog.created
        draft.generating = false
        message.textContent = onboarding
          ? 'Voice ready. You can preview it now.'
          : 'Voice ready. Preview it and save to use it for calls.'
      } else message.textContent = 'Request dismissed.'
      voices()
      message.scrollIntoView({ block: 'center' })
      return true
    } catch (e) {
      const latest = await http('/voice').catch(() => null)
      if (latest?.enabled && sameSettings(latest.options, draft.catalog.options)) {
        draft.catalog = latest
        voices()
      }
      draft.generating = false
      picker.value = draft.options.voice
      message.textContent = draft.catalog.pending
        ? 'The request may still be processing. Check saved voices before generating another. You can also use a built-in voice.'
        : e.message + ' You can keep the current voice.'
      return false
    } finally {
      setBusy(false)
    }
  }
  voices()
  sync()
  if (draft.catalog.pending)
    message.textContent = 'A previous request may still be processing. Check for the saved voice.'
  if (!onboarding) {
    const dialog = panel.closest('dialog')
    const release = () => {
      stop()
      watch.disconnect()
      dialog?.removeEventListener('close', release)
    }
    const watch = new MutationObserver(() => {
      if (!panel.isConnected) release()
    })
    if (dialog) {
      watch.observe(dialog, { childList: true, subtree: true })
      dialog.addEventListener('close', release)
    }
  }
  return { generate, stop }
}
