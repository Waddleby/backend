import { chatRoom, chatBubble, chatComposer } from './workspace.js'
import { voicePanel, voiceDraft, voiceName } from './voices.js'
import { call } from './access.js'
import { hatch, birdColor, eggHeader } from './hatch.js'

export function chatGPT(root, { el, button }, connected) {
  const box = el('div', 'plan-link')
  const status = el('p', '', 'Checking this server…')
  status.setAttribute('role', 'status')
  const controls = el('div')
  box.append(status, controls)
  root.append(box)
  async function check() {
    controls.replaceChildren()
    status.textContent = 'Checking this server…'
    let result
    try {
      result = (await call('/plan')).status
    } catch {
      result = 'unavailable'
    }
    if (!box.isConnected) return
    const ready = result === 'connected' || result === 'codex_connected'
    connected(ready)
    if (ready) {
      status.textContent = result === 'connected' ? 'ChatGPT is connected' : 'Connected through Codex'
      box.classList.add('connected')
      return
    }
    const retry = button('Check again', check, 'secondary')
    if (result === 'codex') {
      status.textContent =
        'This server uses Codex. Run this command on the Docker host and follow the sign-in instructions.'
      controls.append(el('code', '', 'docker compose exec agent codex login --device-auth'), retry)
    } else if (result !== 'disconnected') {
      status.textContent = 'I couldn’t reach the agent. Check that the agent is running.'
      controls.append(retry)
    } else if (location.hostname !== '127.0.0.1' || location.protocol !== 'http:') {
      status.textContent =
        'Sign in on the Docker host with the Waddleby plan login command, or open settings through the local 127.0.0.1 address.'
      controls.append(retry)
    } else {
      status.textContent = 'Open ChatGPT to authorize this installation. Return here when you’re done.'
      const signIn = button(
        'Connect ChatGPT ↗',
        async () => {
          signIn.disabled = retry.disabled = true
          const tab = window.open('about:blank', '_blank')
          if (tab) tab.opener = null
          try {
            const { url } = await call('/plan', 'POST', {})
            if (new URL(url).origin !== 'https://auth.openai.com') throw Error()
            if (tab && !tab.closed) tab.location.replace(url)
            else {
              const link = el('a', 'secondary', 'Continue to ChatGPT ↗')
              Object.assign(link, { href: url, target: '_blank', rel: 'noopener noreferrer' })
              controls.replaceChildren(link, retry)
            }
            window.addEventListener(
              'focus',
              () => {
                if (box.isConnected && signIn.isConnected) check()
              },
              { once: true },
            )
            status.textContent = 'After you finish signing in, choose Check again.'
            signIn.textContent = 'Restart sign-in ↗'
          } catch {
            if (tab && !tab.closed) tab.close()
            status.textContent = 'Couldn’t start sign-in. Please try again.'
          } finally {
            signIn.disabled = retry.disabled = false
          }
        },
        'primary',
      )
      controls.append(signIn, retry)
    }
  }
  check()
}

const approaches = {
  recommendation: {
    title: 'Your recommendation',
    example: '“I’d take the earlier train. It gives you time to get to the meeting.”',
    lead: 'A recommendation',
  },
  impact: {
    title: 'What changed and why it matters',
    example: '“The meeting moved up by 30 minutes. Your usual train would get you there late.”',
    lead: 'What changed',
  },
  options: {
    title: 'The trade-offs',
    example: '“You can leave earlier and meet in person, or keep your train and join online.”',
    lead: 'The trade-offs',
  },
}

export function setupChat(root, state, ui) {
  const { el, button, edit, icon, names, finish, tools } = ui
  // Refreshing after an account edit replaces the snapshot. Keep only owner choices here.
  const draft = (root.draft ??= {
    current: 'hatch',
    ownerName: '',
    name: 'Pip',
    approach: '',
    voice: state.voice?.enabled ? voiceDraft(state.voice) : null,
    personality: '',
    adaptive: true,
    attentionRev: state.attention?.rev,
    priority: '',
    guidance: '',
  })
  let voiceUI
  const current = draft.current
  const accounts = tools.accounts()
  if (current === 'hatch') return hatch(root, draft, ui, () => go('ownerName'))
  const automatic = accounts.filter(
    (a) => a.automation && (a.service !== 'gmail' || a.poll) && a.tools.some((t) => t.read && !t.locked && t.mode === 'allow'),
  )
  const last = current === 'finish'
  const services = Object.keys(state.groups).sort((a, b) => names[a].localeCompare(names[b]))
  const { room: form, header, title: peer, toolbar, scroller, content, foot } = chatRoom(el, 'form')
  const title = el('div', 'bubble')
  title.setAttribute('role', 'heading')
  title.setAttribute('aria-level', '2')
  title.tabIndex = -1
  const linked = services.flatMap((id) =>
    state.groups[id].entries.filter(e => !['pending', 'login'].includes(state.groups[id].form.authorization) || state.groups[id].ready?.[e.id] === 'connected').map((e) => names[id] + ' · ' + e.name),
  )
  const transcript = el('div', 'transcript')
  function question(text) {
    const { box, bubble } = chatBubble(el, false)
    bubble.textContent = text
    box.append(bubble)
    return box
  }
  const conversation = [
    ['ownerName', 'Hi, I’m ' + draft.name + '! What should I call you?', draft.ownerName],
    [
      'plan',
      'Nice to meet you, ' + draft.ownerName + '. Let’s connect ChatGPT so I can help you.',
      'ChatGPT connected',
    ],
    [
      'style',
      'A meeting moves up and your usual train will be too late. What should I tell you first?',
      [approaches[draft.approach]?.title, draft.personality.trim()].filter(Boolean).join(' · ') ||
        'Use your judgment',
    ],
    [
      'priority',
      'What’s one thing you don’t want to slip through the cracks?',
      draft.priority.trim() || 'I’ll tell you as we go',
    ],
    [
      'guidance',
      'When is it worth interrupting you, and what can wait?',
      draft.guidance || 'Let’s figure it out together',
    ],
    ...(draft.voice ? [['voice', 'What should I sound like?', voiceName(draft.voice)]] : []),
    ['apps', 'Which apps should we connect?', linked.join(' · ') || 'I’ll connect apps later'],
    ['finish', 'Ready to get started, ' + draft.ownerName + '?'],
  ]
  function advance() {
    const resume = draft.resume
    delete draft.resume
    const following = conversation[index + 1][0]
    go(resume && conversation.some(([id]) => id === resume) ? resume : following)
  }
  function go(key) {
    voiceUI?.stop()
    draft.current = key
    setupChat(root, state, ui)
  }
  const index = conversation.findIndex(([key]) => key === current)
  for (const [key, prompt, answer] of conversation.slice(0, index)) {
    const { box, bubble: reply } = chatBubble(el, true, 'button')
    reply.classList.add('answer')
    reply.type = 'button'
    reply.textContent = answer
    reply.onclick = () => {
      draft.resume ??= current
      go(key)
    }
    reply.title = 'Edit this reply'
    reply.setAttribute('aria-label', 'Edit reply: ' + answer)
    box.append(reply)
    transcript.append(question(prompt), box)
  }
  const progress = Math.max(draft.progress || 0, 1 + index)
  peer.append(eggHeader(el, progress, conversation.length + 1, progress > (draft.progress || 0)), draft.name)
  draft.progress = progress
  toolbar.append(button('Lock', () => document.getElementById('lock').click()))
  header.prepend(el('div'))
  const line = question(conversation[index][1])
  title.textContent = conversation[index][1]
  line.replaceChildren(title)
  const options = el('div', 'setup-options')
  content.append(transcript, line, options)
  const hint = (text) => options.append(el('p', 'hint', text))
  const next = el('button', 'primary', 'Send')
  next.type = 'submit'
  const controls = el('div', 'responses')
  const error = el('p', 'error')
  error.setAttribute('role', 'alert')
  error.hidden = true
  function field(key, label, placeholder) {
    const name = key === 'ownerName'
    const wrap = el('div', 'compose')
    const { input } = chatComposer(el, form, placeholder, next)
    Object.assign(input, {name: key, value: draft[key], required: name, autocomplete:'off'})
    input.setAttribute('aria-label', label)
    input.oninput = () => {
      draft[key] = input.value
      input.setCustomValidity('')
    }
    next.setAttribute('aria-label', 'Send reply')
    wrap.append(input, next)
    controls.append(wrap)
    return input
  }
  function connections() {
    const rows = el('div', 'services')
    const more = el('details', 'more-apps')
    more.append(el('summary', '', 'More apps'))
    const google = ['gmail', 'calendar', 'drive', 'meet', 'contacts', 'tasks', 'docs', 'sheets', 'slides']
    const rank = (id) => (state.groups[id].entries.length ? 0 : google.includes(id) ? 1 : 2)
    const ordered = services.sort((a, b) => rank(a) - rank(b))
    for (const id of ordered) {
      const group = state.groups[id]
      const target =
        group.entries.length || google.includes(id) || rows.childElementCount < 5 ? rows : more
      const card = el('div', 'app-group')
      const head = el('div', 'app-heading')
      const add = button(
        group.entries.length ? 'Add another' : ['pending', 'login'].includes(group.form.authorization) ? 'Configure' : 'Connect',
        () => edit(id),
        'service-action',
      )
      add.setAttribute('aria-label', add.textContent + ' · ' + names[id])
      add.dataset.service = id
      head.append(icon(id), el('strong', '', names[id]), add)
      card.append(head)
      for (const entry of group.entries) {
        const account = accounts.find(
          (a) => a.service === id && (a.id === entry.id || a.id === entry.id + '.' + id),
        )
        const item = el('div', 'app-account')
        const words = el('div', 'account-label', entry.name)
        if (['pending', 'login'].includes(group.form.authorization)) words.append(el('small', '', group.ready?.[entry.id] === 'connected' ? 'Connected' : group.form.authorization === 'login' ? 'Saved · Sign in required' : 'Saved · Sign-in unavailable'))
        if (account) {
          const ok = account.tools.some((t) => t.read && !t.locked && t.mode === 'allow')
          const label = account.accessIssue === 'service_disabled' ? 'Enable the API in Google Cloud' : account.accessIssue
            ? 'Check access'
            : account.automation && ok
              ? 'Background reads on'
              : ok
                ? 'Manual reads only'
                : 'No automatic access'
          words.append(el('small', '', label))
        }
        item.append(words)
        if (account) {
          const access = button(
            google.includes(id) || account.tools.length ? 'Permissions' : 'Discover tools',
            () => tools.show(account, !google.includes(id) && !account.tools.length),
            'access-link',
          )
          access.setAttribute('aria-label', access.textContent + ' · ' + names[id] + ' · ' + entry.name)
          item.append(access)
        }
        const manage = button('•••', () => edit(id, entry), 'manage-link')
        manage.title = 'Manage ' + names[id] + ' · ' + entry.name
        manage.setAttribute('aria-label', manage.title)
        item.append(manage)
        card.append(item)
      }
      target.append(card)
    }
    if (more.childElementCount > 1) rows.append(more)
    if (services.length) options.append(rows)
    else
      options.append(
        el('p', '', 'No apps are configured on this server yet. You can continue without them.'),
      )
  }
  let name
  if (current === 'ownerName') {
    hint(
      'I’ll ask a few questions to get us started. Your replies stay in this tab until you finish. Sign-in and app permissions save separately.',
    )
    name = field('ownerName', 'Your name', 'Your first name or nickname')
  } else if (current === 'plan') {
    hint(
      'This connects my replies to your ChatGPT account. You’ll choose which other apps I can use later.',
    )
    next.disabled = true
    next.textContent = 'Let’s go'
    chatGPT(options, ui, (yes) => {
      next.disabled = !yes
    })
  } else if (current === 'style') {
    hint(
      'Pick a reply or write an example. I’ll learn the style and leave out the details of this scenario.',
    )
    const replies = el('fieldset', 'approaches')
    replies.setAttribute('aria-label', 'How to lead a reply')
    for (const [id, option] of Object.entries(approaches)) {
      const tile = el('label', 'choice')
      const input = el('input')
      Object.assign(input, {
        type: 'radio',
        name: 'approach',
        value: id,
        checked: draft.approach === id,
      })
      input.onchange = () => {
        draft.approach = id
      }
      const words = el('span', '', option.title)
      words.append(el('small', '', option.example))
      tile.append(input, words)
      replies.append(tile)
    }
    options.append(replies)
    field('personality', 'Example reply', 'Or write a sample reply…')
  } else if (current === 'priority') {
    hint(
      'It could be a promise you made, a project that needs attention, or someone you’re waiting to hear from.',
    )
    field('priority', 'Current priority', 'One thing to keep an eye on…')
  } else if (current === 'guidance') {
    hint(
      'For example, “Tell me right away if a client is blocked. Save routine updates for after lunch.”',
    )
    field('guidance', 'When to interrupt', 'What would you want to hear about right away?')
  } else if (current === 'voice') {
    hint('Pick a voice for calls. You can change it later.')
    voiceUI = voicePanel(
      options,
      draft.voice,
      ui,
      () => ({ lead: approaches[draft.approach]?.lead || '', tone: draft.voice.tone }),
      next,
    )
  } else if (current === 'apps') {
    hint('Choose Permissions to allow specific tools after linking. You can also add apps later.')
    connections()
    options.append(
      el(
        'small',
        '',
        'Connections and permissions save immediately. You can change them later in Connectors.',
      ),
    )
    if (automatic.length)
      hint(
        'I’ll check accounts with background access. For Gmail, this includes up to 10 recent inbox headers when automatic checks are on. You’ll approve any changes.',
      )
    else if (accounts.length)
      hint(
        'In Permissions, allow scheduled reads for background help. For Gmail, also enable automatic checks.',
      )
    next.textContent = linked.length ? 'Done connecting' : 'Connect later'
  } else {
    hint(
      'I’ll save the preferences and notification rules you described. I’ll ask if I need your working hours. You can edit any reply above.',
    )
    const learn = el('label', 'choice learn')
    const toggle = el('input')
    Object.assign(toggle, { type: 'checkbox', checked: draft.adaptive, name: 'adaptive' })
    toggle.onchange = () => (draft.adaptive = toggle.checked)
    const words = el('span', '', 'Learn my routine')
    words.append(
      el(
        'small',
        '',
        'Learn timing and let Dreamer suggest recurring preferences every two days. Review suggestions in Memory.',
      ),
    )
    learn.append(toggle, words)
    options.append(
      learn,
      el(
        'small',
        '',
        'Your notes go to the model for your introduction. Brief schedules and permissions still require separate confirmation.',
      ),
    )
    next.textContent = 'Finish setup'
  }
  if (['style', 'priority', 'guidance'].includes(current)) {
    const skip = button(
      'Skip',
      () => {
        if (current === 'style') {
          draft.approach = ''
          draft.personality = ''
        }
        if (current === 'priority') draft.priority = ''
        if (current === 'guidance') draft.guidance = ''
        advance()
      },
      'skip',
    )
    controls.prepend(skip)
  }
  if (!next.parentNode) controls.append(next)
  foot.append(error, controls)
  form.onsubmit = async (event) => {
    event.preventDefault()
    if (next.disabled) return
    if (name) {
      const value = name.value.trim()
      draft[name.name] = value
      if (!value || [...value].length > 48 || /[\p{Cc}\[\]<>*_`]/u.test(value)) {
        name.setCustomValidity(
          'Choose a name up to 48 characters without brackets, formatting marks or control characters.',
        )
        name.reportValidity()
        return
      }
    }
    const text = [draft.priority.trim(), draft.guidance.trim()].filter(Boolean).join('\n')
    const bytes = new TextEncoder().encode(text).length
    if (['priority', 'guidance', 'finish'].includes(current) && bytes > 1024) {
      error.textContent =
        'Instructions are ' +
        (bytes - 1024) +
        ' bytes over the limit. Shorten your priority or interruption preferences.'
      error.hidden = false
      return
    }
    if (
      (current === 'style' || last) &&
      new TextEncoder().encode(draft.personality.trim()).length > 1024
    ) {
      error.textContent = 'Shorten the example reply to 1,024 bytes.'
      error.hidden = false
      return
    }
    if (voiceUI && draft.voice.generating) {
      await voiceUI.generate()
      return
    }
    if (!last) return advance()
    error.hidden = true
    for (const control of form.elements) control.disabled = true
    next.textContent = 'Saving…'
    try {
      await finish({
        name: draft.name,
        color: birdColor([draft.name, draft.ownerName, draft.approach, draft.personality,
          draft.priority, draft.guidance, draft.voice?.tone || '']),
        
        voice: draft.voice,
        setup: {
          ownerName: draft.ownerName,
          priority: draft.priority.trim(),
          guidance: draft.guidance.trim(),
          adaptive: draft.adaptive,
          personality:
            draft.voice?.tone || draft.approach
              ? [
                  'Written replies',
                  draft.voice?.tone ? 'Base style and tone: ' + draft.voice.tone + '.' : '',
                  draft.approach ? 'Start replies with: ' + approaches[draft.approach].lead + '.' : '',
                ]
                  .filter(Boolean)
                  .join('\n')
              : '',
          replyExample: draft.personality.trim(),
          attentionRev: draft.attentionRev,
        },
      })
      delete root.draft
    } catch (reason) {
      error.textContent = reason.message
      error.hidden = false
      for (const control of form.elements) control.disabled = false
      next.textContent = 'Finish setup'
      next.focus()
    }
  }
  root.className = 'setup-chat'
  root.replaceChildren(form)
  const focus = name || title
  focus.focus({ preventScroll: true })
  requestAnimationFrame(() => {
    if (!line.isConnected) return
    scroller.scrollTop = line.getBoundingClientRect().top - scroller.getBoundingClientRect().top - 16
  })
}
