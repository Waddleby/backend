import { peopleEditor } from './people.js'
import { call } from './access.js'

const titles = Object.create(null)
function providerTitle(id) {
  return titles[id] || (id === 'host' ? 'Managed MCP' : id)
}
const labels = { allow: 'Always allow', ask: 'Always ask', blocked: 'Blocked', mixed: 'Mixed' }
const pollTools = { weather: 'get_forecast', holidays: 'list_holidays', maps: 'calculate_route', sbb: 'check_journeys', tasks: 'list_tasks', drive: 'list_recent_files', gmail: 'search_threads', calendar: 'list_events', linear: 'list_issues', github: 'list_notifications', homeassistant: 'GetLiveContext' }
const reasons = {
  initial: 'First check', waiting: 'Waiting for a reply', overnight: 'Quiet hours',
  outside_work: 'Outside work hours', low_activity: 'Low activity', calendar: 'Calendar',
  work: 'Work hours', regular: 'Regular activity', catch_up: 'Catching up',
  retry: 'Retrying after an error', rate_limit: 'Provider rate limit'
}
function when(value) {
  const date = new Date(value)
  const sameDay = date.toDateString() === new Date().toDateString()
  return date.toLocaleString(undefined, { month: sameDay ? undefined : 'short', day: sameDay ? undefined : 'numeric', hour: '2-digit', minute: '2-digit' })
}
export function pollingLabel(route) {
  if (route.accessIssue === 'service_disabled') return 'Enable ' + providerTitle(route.service) + ' API in Google Cloud'
  if (route.accessIssue === 'denied') return 'Google denied access · Check permissions'
  if (route.accessIssue === 'sign_in') return 'Sign in again'
  const status = route.pollStatus
  if (!status) return 'Waiting for first check'
  const last = status.lastSuccess ? 'Last checked ' + when(status.lastSuccess) : 'No completed check'
  return status.failures || status.reason === 'catch_up' ? last + ' · ' + (a.service === 'sbb' && status.reason === 'waiting' ? 'Journey watch' : reasons[status.reason]) : last
}
const googleAPIs = {
  gmail: 'gmail', calendar: 'calendar-json', drive: 'drive', meet: 'meet', contacts: 'people', tasks: 'tasks', docs: 'docs', sheets: 'sheets', slides: 'slides',
}
const post = (data) => call('/gateway', 'POST', data)
const human = name => name.replaceAll(/[_-]/g, ' ').replace(/^./, c => c.toUpperCase())
const accountName = a => providerTitle(a.service) + ' · ' + a.name

export function gateway({ el, button, row, icon, modal, editor, dialog, notice, problem, check, refresh, grant }) {
  let accounts = [], reviews = []
  const forItem = id => accounts.filter(a => a.id === id || a.id.startsWith(id + '.'))
  const people = book => peopleEditor({el,button,modal,editor,dialog,title:providerTitle},book)
  function show(a, discover = false) {
    modal(accountName(a))
    editor.classList.add('permissions')
    const title = editor.firstChild
    title.prepend(icon(a.service))
    const close = button('×', () => dialog.close(), 'close')
    close.setAttribute('aria-label', 'Close permissions')
    title.append(close)
    editor.append(el('p', '', 'Permissions apply to this account only. Review changes here or on a paired device.'))
    if (a.service === 'contacts') editor.append(button('Review people and links…', () => people(a), 'secondary'))
    if (Object.hasOwn(googleAPIs, a.service)) {
      const denied = a.accessIssue === 'denied'
      const setup = el('details', 'google-setup')
      const disabled = a.accessIssue === 'service_disabled'
      setup.open = denied || disabled
      setup.append(el('summary', '', disabled ? pollingLabel(a) : denied ? 'Google denied the last request' : 'Google Cloud setup'))
      setup.append(el('small', '', 'Enable this API in the OAuth client’s project and check your Workspace access policy.'))
      const links = el('div')
      const link = el('a', '', providerTitle(a.service) + ' API ↗')
      Object.assign(link, {href: 'https://console.cloud.google.com/apis/library/' + googleAPIs[a.service] + '.googleapis.com', target: '_blank', rel: 'noopener noreferrer'})
      links.append(link)
      setup.append(links)
      editor.append(setup)
    }
    const controls = el('div', 'permission-controls')
    const search = el('input')
    search.type = 'search'
    search.placeholder = 'Find a tool'
    search.setAttribute('aria-label', search.placeholder)
    const refreshTools = button(a.tools.length ? 'Refresh tools' : 'Discover tools', () => submit(true), 'secondary')
    if (a.tools.length) controls.append(search)
    if (!a.fixed) controls.append(refreshTools)
    editor.append(controls)
    const locked = a.tools.filter(t => t.locked)
    const expired = Object.hasOwn(googleAPIs, a.service) && a.accessIssue === 'sign_in'
    const access = button(expired ? 'Reconnect Google account' : 'Grant additional Google permissions', () => grant(a), 'secondary')
    const accessBox = el('div', 'google-access')
    if (locked.length) {
      const details = el('details')
      const label = locked.length === 1 ? '1 more tool' : locked.length + ' more tools'
      const summary = el('summary', '', label + ' need' + (locked.length === 1 ? 's' : '') + ' Google access')
      details.append(summary)
      const groups = new Map()
      for (const tool of locked) {
        if (!groups.has(tool.locked)) groups.set(tool.locked, [])
        groups.get(tool.locked).push(human(tool.name))
      }
      for (const [reason, names] of groups) {
        const group = el('div')
        group.append(el('strong', '', reason), el('small', '', names.join(' · ')))
        details.append(group)
      }
      accessBox.append(details, access)
      editor.append(accessBox)
    } else if (expired) {
      accessBox.append(el('span', '', 'Sign in again to use this account.'), access)
      editor.append(accessBox)
    }
    let notes, events, hook, secret, syncHook
    const selections = new Map()
    let busy = false
    const save = button('Save permissions', () => submit(false), 'primary')
    const cancel = button('Cancel', () => dialog.close())
    const error = el('p', 'error')
    error.role = 'alert'
    error.hidden = true
    function update() {
      const dirty = (events && events.checked !== !!a.meetEvents) || (hook && (hook.checked !== !!a.hook || (hook.checked && !!secret.value))) ||
        a.tools.some(t => !t.locked && selections.get(t.name).value !== t.mode) ||
        (notes && notes.value !== (a.notes || '')) || auto.checked !== a.automation || !!poll?.checked !== a.poll || !!fast?.checked !== wasFast
      access.disabled = dirty || busy
      access.title = dirty ? 'Save your permission changes first.' : ''
      refreshTools.disabled = dirty || busy
      save.disabled = !dirty || busy
    }
    async function submit(discover) {
      if (busy) return
      busy = true
      editor.inert = true
      editor.setAttribute('aria-busy', 'true')
      const b = discover ? refreshTools : save
      const before = b.textContent
      b.textContent = discover ? 'Finding tools…' : 'Saving…'
      error.hidden = true
      try {
        const body = { id: a.id, rev: a.rev, action: discover ? 'discover' : 'save' }
        if (!discover) {
          body.modes = Object.fromEntries(a.tools.map(t => [t.name, t.locked ? 'blocked' : selections.get(t.name).value]))
          body.automation = auto.checked
          if (hook) {
            if (hook.checked && secret.value && (secret.value.length < 16 || /[^!-~]/.test(secret.value))) {
              throw Error('Use a unique signing secret with 16–256 printable characters and no spaces.')
            }
            body.webhook = hook.checked
            if (hook.checked && secret.value) body.secret = secret.value
          }
          if (notes?.value) body.notes = notes.value
          if (events?.checked) body.meetEvents = true
          body.poll = !!poll?.checked
          if (fast && fast.checked !== wasFast) body.fast = fast.checked
        }
        await post(body)
        await refresh()
        if (discover || (hook?.checked && !a.hook)) {
          const current = accounts.find(x => x.id === a.id)
          if (current && dialog.open) show(current)
        } else {
          dialog.close()
          notice('Permissions saved for ' + a.name)
        }
      } catch (e) {
        error.textContent = e.message
        error.scrollIntoView({ block: 'nearest' })
        error.hidden = false
        error.scrollIntoView({ block: 'nearest' })
      } finally {
        busy = false
        editor.inert = false
        editor.removeAttribute('aria-busy')
        b.textContent = before
      }
    }
    if (!a.tools.length) {
      editor.append(el('p', 'blank', Object.hasOwn(googleAPIs, a.service)
        ? 'Couldn’t load permissions. Refresh settings and try again.'
        : 'Discover available tools to choose permissions. New and changed tools start blocked.'), error, cancel)
      if (discover && !a.fixed) submit(true)
      return
    }
    function picker(label, read, group) {
      const input = el('select')
      input.setAttribute('aria-label', label)
      for (const [mode, text] of Object.entries(labels)) {
        if ((!read && mode === 'allow') || (!group && mode === 'mixed')) continue
        const option = new Option(text, mode)
        option.disabled = mode === 'mixed'
        input.add(option)
      }
      return input
    }
    const filters = []
    for (const read of [true, false]) {
      const tools = a.tools.filter(t => !t.locked && t.read === read)
      if (!tools.length) continue
      const name = read ? 'Read-only tools' : 'Changes and unverified tools'
      const section = el('section', 'permission-group')
      const head = el('div', 'permission-head')
      const fold = button(name, () => {
        body.hidden = !body.hidden
        fold.setAttribute('aria-expanded', String(!body.hidden))
      })
      fold.setAttribute('aria-expanded', 'true')
      const all = picker('All ' + name, read, true)
      const body = el('div', 'permission-list')
      const inputs = []
      function sync() {
        if (!inputs.length) { all.disabled = true; all.value = 'blocked'; return }
        all.value = inputs.every(x => x.value === inputs[0].value) ? inputs[0].value : 'mixed'
      }
      all.onchange = () => {
        inputs.forEach(x => x.value = all.value)
        constrain()
      }
      for (const tool of tools) {
        const entry = el('div', 'permission-row')
        const info = el('details')
        const summary = el('summary', '', human(tool.name))
        info.append(summary, el('code', '', tool.name), el('small', '', tool.description || 'No additional description.'))
        const select = picker(tool.name, tool.read, false)
        select.value = tool.mode
        select.onchange = () => { sync(); update() }
        selections.set(tool.name, select)
        inputs.push(select)
        entry.append(info, select)
        body.append(entry)
      }
      sync()
      filters.push(q => {
        all.disabled = !!q || !inputs.length
        for (const entry of body.children) entry.hidden = !entry.firstChild.textContent.toLowerCase().includes(q)
        section.hidden = [...body.children].every(x => x.hidden)
        if (q) { body.hidden = false; fold.setAttribute('aria-expanded', 'true') }
      })
      head.append(fold, all)
      section.append(head, body)
      editor.append(section)
    }
    const empty = el('p', 'blank', 'No matching tools')
    empty.hidden = true
    editor.append(empty)
    search.oninput = () => {
      const q = search.value.trim().toLowerCase()
      filters.forEach(f => f(q))
      const found = locked.some(t => [t.name, human(t.name), t.description].join(' ').toLowerCase().includes(q))
      accessBox.hidden = !found && !expired
      if (locked.length) accessBox.firstChild.open = !!q && found
      empty.hidden = found || !!editor.querySelector('.permission-group:not([hidden])')
    }
    const automation = el('div', 'automation')
    const auto = check(automation, 'Let scheduled tasks use allowed reads', 'automation', a.automation)
    const tool = pollTools[a.service]
    const poll = selections.has(tool) && check(automation, 'Check for changes automatically', 'poll', a.poll)
    if (poll && a.service === 'calendar') {
      automation.append(el('small', '', 'Automatic checks use Google Calendar’s API to read the next 48 hours on your primary calendar. Meeting recaps also look back four hours.'))
    }
    if (poll && a.service === 'gmail') {
      automation.append(el('small', '', 'Automatic checks use Gmail’s history API with your existing sign-in. Setup checks up to 10 inbox headers from the last 48 hours. After that, Pip checks the sender and subject of new inbox messages. Message bodies and attachments stay out of these checks.'))
    }
    const interval = {
      weather:'Forecasts update every 30 minutes.',
      holidays:'Holiday calendars update every six hours.',
      maps:'Hourly route checks need a destination and an openrouteservice key.',
      sbb:'Checks run every 15 minutes and every minute from one hour before a watched departure until scheduled arrival.',
    }[a.service]
    const wasFast = !!(a.poll && Date.parse(a.fastUntil) > Date.now())
    const fast = poll && check(automation, wasFast ? 'Check every minute until ' + when(a.fastUntil) : 'Check every minute for one hour', 'fast', wasFast)
    const timing = el('div', 'poll-timing')
    const hint = el('small')
    if (poll) {
      const status = a.pollStatus
      if (a.poll && status) {
        timing.append(el('span', '', pollingLabel(a)))
        const next = Date.parse(status.nextCheck) <= Date.now() ? 'Check due' : 'Next check ' + when(status.nextCheck)
        timing.append(el('small', '', next + (status.failures || status.reason === 'catch_up' ? '' : ' · ' + (a.service === 'sbb' && status.reason === 'waiting' ? 'Journey watch' : reasons[status.reason]))))
      } else if (a.poll) timing.append(el('span', '', 'Waiting for first check'))
      automation.append(timing, hint)
    }
    if (a.service === 'calendar' && poll) {
      const group = el('label','','After meetings')
      notes = el('select')
      notes.append(new Option('No automatic recaps', ''))
      for (const drive of accounts.filter(d => d.service === 'drive' && d.automation &&
        ['read_file_content', 'search_files'].every(name => d.tools.some(t => t.name === name && t.mode === 'allow' && !t.locked)))) {
        notes.append(new Option('Use Drive · ' + drive.name, drive.id))
      }
      for (const meet of accounts.filter(m => m.service === 'meet' && m.automation &&
        m.tools.some(t => t.name === 'read_meet_transcript' && t.mode === 'allow' && !t.locked))) {
        notes.append(new Option('Use Google Meet · ' + meet.name, meet.id))
      }
      notes.value = a.notes || ''
      if (notes.selectedIndex < 0) notes.selectedIndex = 0
      group.append(notes,el('small','', notes.options.length === 1
        ? 'Allow scheduled reads for Read Meet transcript in Google Meet, or Search files and Read file content in Drive.'
        : 'About 20 minutes after each meeting, I’ll check the selected account for a transcript or notes. Meet uses the call code and time. Drive searches by title. Follow-ups stay unsent.'))
      automation.append(group)
      if (a.eventsAvailable) {
        events = check(automation, 'Check as soon as Google finishes a transcript', 'meetEvents', !!a.meetEvents)
        const detail = el('span')
        detail.append(events.nextSibling, el('small','','Waddleby subscribes to transcript events for upcoming Meet calls. The scheduled check stays on as a backup.'))
        events.parentElement.append(detail)
      }
    }
    function constrain() {
      if (poll) {
        poll.disabled = !auto.checked || selections.get(tool).value !== 'allow'
        if (poll.disabled) poll.checked = false
        if (notes) {
          notes.disabled = !poll.checked
          if (notes.disabled) notes.value = ''
          if (events) {
            events.disabled = !notes.value.endsWith('.meet')
            if (events.disabled) events.checked = false
            events.parentElement.hidden = events.disabled
          }
        }
        fast.parentElement.hidden = !poll.checked || !!interval
        if (!poll.checked) fast.checked = false
        timing.hidden = !poll.checked || !a.poll || fast.checked !== wasFast
        hint.textContent = poll.disabled
          ? 'Set ' + human(tool) + ' to Always allow and enable scheduled reads.'
          : poll.checked
            ? interval || 'Checks adapt to activity and work hours, slowing to every 30 minutes during quiet hours. Faster checks leave notification rules unchanged.'
            : 'The first check sets a baseline. No alerts for existing items.' 
      }
      syncHook?.()
      update()
    }
    if (['github', 'linear', 'notion'].includes(a.service)) {
      const node = document.querySelector('#hook-template').content.firstElementChild.cloneNode(true)
      const get = id => node.querySelector('#' + id)
      const trigger = get('webhookTrigger'), panel = get('webhookPanel')
      const path = get('callbackPath'), copy = get('copyPathBtn'), pill = get('webhookStatusPill')
      const hint = node.querySelector('.webhook-hint'), toggle = get('toggleSecretBtn')
      const notion = a.service === 'notion'
      hook = get('enableWebhook')
      secret = get('signingSecret')
      hook.checked = !!a.hook
      path.value = a.hook ? '/v1/hooks/' + a.id + '/' + a.hook : ''
      path.placeholder = 'Save to get the callback path'
      if (a.signed) secret.placeholder = 'Saved · Leave blank to keep'
      const expand = on => {
        trigger.setAttribute('aria-expanded', String(on))
        panel.hidden = !on
      }
      expand(!!a.hook && !a.signed)
      trigger.onclick = () => expand(panel.hidden)
      copy.onclick = async () => {
        try {
          await navigator.clipboard.writeText(path.value)
          get('copyLabel').textContent = 'Copied'
          setTimeout(() => { get('copyLabel').textContent = 'Copy' }, 1600)
        } catch { path.select(); notice('Copy the selected callback path.') }
      }
      toggle.onclick = () => {
        const reveal = secret.type === 'password'
        secret.type = reveal ? 'text' : 'password'
        toggle.setAttribute('aria-pressed', String(reveal))
        toggle.title = reveal ? 'Hide signing secret' : 'Show signing secret'
        toggle.setAttribute('aria-label', toggle.title)
      }
      secret.oninput = update
      if (notion && a.hook && !a.signed) {
        const verify = button('Get verification token', async () => {
          try {
            const value = await post({ action: 'verification', id: a.id, rev: a.rev })
            secret.value = value.verificationToken
            if (secret.type === 'password') toggle.click()
            secret.select()
            update()
          } catch { notice('Request a new verification token from Notion, then try again.') }
        })
        panel.append(verify)
      }
      syncHook = () => {
        const allowed = auto.checked && (notion ? selections.get('notion-fetch')?.value === 'allow' : poll?.checked)
        hook.disabled = !allowed
        if (!allowed) hook.checked = false
        pill.textContent = !hook.checked ? 'Off' : a.signed ? 'Enabled' : 'Setup'
        pill.classList.toggle('is-on', hook.checked && !!a.signed)
        get('webhookFields').classList.toggle('is-disabled', !hook.checked)
        copy.disabled = !hook.checked || !a.hook
        path.disabled = !hook.checked
        secret.disabled = toggle.disabled = !hook.checked || (notion && (!a.hook || a.signed))
        if (!hook.checked) secret.value = ''
        hint.textContent = !allowed
          ? notion ? 'Enable scheduled reads and allow Notion Fetch.' : 'Allow scheduled reads and turn on automatic checks first.'
          : !a.hook ? 'Save to create a callback path. Expose only that path over public HTTPS.'
          : !a.signed ? notion ? 'Register the URL in Notion. Get the token here, verify it in Notion, then save permissions.' : 'Register the URL with ' + providerTitle(a.service) + ' and save its unique signing secret here (at least 16 characters).'
          : notion ? 'Receives signed change notices. Turn off and save to reset verification.' : 'Uses signed notifications to refresh allowed reads.'
      }
      automation.append(node)
    }
    if (!poll) automation.append(el('small', '', 'Background tasks skip blocked tools and tools that require approval.'))
    editor.onchange = constrain
    const footer = el('div', 'actions')
    footer.append(cancel, save)
    editor.append(automation, error, footer)
    constrain()
    if (discover && !a.fixed) submit(true)
  }
  const safe = s => String(s).replace(/[\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, ch => '\\u' + ch.charCodeAt(0).toString(16))
  let shown
  async function openReview(id) {
    try {
      const info = await call('/gateway')
      reviews = info.reviews || []
      const item = reviews.find(entry => entry.id === id)
      if (!item) return notice('This request was already handled or has expired.')
      review(item)
    } catch (err) { notice(err.message) }
  }
  function review(item) {
    const batch = item.originId ? reviews.filter(r => r.originId === item.originId) : [item]
    const multiple = batch.length > 1
    const card = item.card?.version === 1 ? item.card : null
    const same = batch.every(row => row.service === item.service && row.label === item.label)
    const title = modal(multiple ? 'Review ' + batch.length + ' actions' : safe(card?.title || human(item.query.tool)))
    const header = el('div', 'review-heading')
    const identity = el('div', 'review-account')
    identity.append(title, el('span', '', same ? safe((item.provider || providerTitle(item.service)) + ' · ' + item.label) : 'Check each destination before approving.'))
    const dismiss = button('×', () => dialog.close(), 'review-close')
    dismiss.setAttribute('aria-label', 'Close without deciding')
    header.append(icon(same ? item.service : 'plugins'), identity, dismiss)
    const panel = el('div','action-review')
    const expiry = new Date(Math.min(...batch.map(r=>Date.parse(r.expires))))
    const note = el('small', 'review-expiry', (item.workflow ? 'Workflow step' : 'One-time approval') + ' · Expires at ' + expiry.toLocaleTimeString())
    note.setAttribute('role','status')
    const footer = el('div','actions review-actions')
    const choices = batch.map(row => {
      const info = row.card?.version === 1 ? row.card : null
      const box = multiple ? el('div','review-choice') : panel
      const check = el('input')
      check.type = 'checkbox'
      check.checked = true
      if (multiple) {
        const label = el('label','choice review-select')
        label.append(check,el('strong','',safe(info?.title || human(row.query.tool))))
        check.onchange = update
        box.append(label)
        if (!same) box.append(el('small','',safe([row.provider,row.label].join(' · '))))
        panel.append(box)
      }
      const choice = {row, check, info}
      if (info?.fields?.length) {
        const fields = el('dl','review-fields')
        for (const field of info.fields) {
          const line = el('div')
          const value = el('dd','',safe(field.value))
          if (field.label === 'Message' && row.editField && field.value === safe(field.value)) {
            const input = el('textarea')
            input.rows = 4
            input.value = field.value
            input.setAttribute('aria-label','Message for ' + safe(row.label))
            input.oninput = update
            value.replaceChildren(input)
            Object.assign(choice,{input, original:field.value})
          }
          line.append(el('dt','',field.label),value)
          fields.append(line)
        }
        box.append(fields)
      }
      if (info?.effect) box.append(el('p','review-effect',safe(info.effect)))
      const details = el('details','review-details')
      details.open = !info || info.kind === 'tool'
      details.append(el('summary','',row.editField ? 'Original request' : 'Technical details'),el('pre','review-args',
        safe(row.query.account + '\n' + row.query.tool + '\n\n' + row.query.arguments)))
      box.append(details)
      return choice
    })
    const close = button('Close',()=>dialog.close(),'secondary')
    let submitting = false, stale = false
    function disable(text) {
      if (!panel.isConnected || submitting) return
      stale = true
      note.textContent = text
      footer.replaceChildren(close)
    }
    const timer = setTimeout(()=>disable('This request has expired.'),Math.max(0,expiry.getTime()-Date.now()))
    shown = {ids:batch.map(r=>r.id),disable}
    dialog.addEventListener('close',()=>{
      clearTimeout(timer)
      if (shown?.ids.includes(item.id)) shown = null
    },{once:true})
    async function decide(action) {
      if (stale || submitting || !panel.isConnected || !dialog.open) return
      if (expiry <= new Date()) return disable('This request has expired.')
      const decisions = choices.map(({row,check,input,original})=>{
        const approve = action === 'approve' && check.checked
        return {id:row.id,action:approve?'approve':'deny',...(approve && input && input.value !== original ? {text:input.value} : {})}
      })
      const body = multiple || decisions[0].text !== undefined ? {action:'decide',id:item.id,decisions} : {action,id:item.id}
      submitting = true
      clearTimeout(timer)
      panel.inert = footer.inert = true
      note.textContent = 'Submitting your decision…'
      let result
      try { result = await post(body) }
      catch (err) {
        submitting = false
        footer.inert = false
        disable('Couldn’t confirm the outcome. Check the connected app before trying again.')
        return
      }
      if (panel.isConnected) dialog.close()
      const receipt = {completed:'Completed', denied:'Not approved', changed:'The item changed. Ask for a new review.'}
      if (multiple && result.outcomes) {
        const count = state => result.outcomes.filter(r=>r.state===state).length
        notice(count('completed')+' completed · '+count('denied')+' skipped · '+(batch.length-count('completed')-count('denied'))+' to check')
      } else notice(receipt[result.outcomes?.[0]?.state || result.state] || 'Outcome unconfirmed. Check the app before trying again.')
      await refresh().catch(()=>notice('Decision submitted. Refresh to check the result.'))
    }
    const approve = button(card?.confirm || 'Approve once',()=>decide('approve'),'primary')
    function update() {
      const selected = choices.filter(c=>c.check.checked)
      if (multiple) approve.textContent = 'Approve ' + selected.length + (selected.length < choices.length ? ' · Skip ' + (choices.length-selected.length) : '')
      approve.disabled = !selected.length || selected.some(c=>c.input && (!c.input.value.trim() || safe(c.input.value)!==c.input.value))
      approve.className = selected.some(c=>c.info?.destructive) ? 'primary review-danger' : 'primary'
    }
    update()
    footer.append(button(multiple?'Skip all':card?.reject || 'Deny request',()=>decide('deny'),'secondary'),approve)
    editor.replaceChildren(header, panel, note, footer)
    dismiss.focus({preventScroll:true})
  }

  function syncReviews(items) {
    if (!items) return
    const current = items.filter(item=>item.state === 'pending')
    if (shown && shown.ids.some(id=>!current.some(item=>item.id===id))) shown.disable('This request is no longer pending.')
    reviews = current
  }
  function reviewRow(item) {
    const count = item.originId ? reviews.filter(r=>r.originId===item.originId).length : 1
    const title = count > 1 ? "Review " + count + " actions" : item.title || item.card?.title || human(item.query.tool)
    const first = item.card?.fields?.[0]
    const detail = item.detail || (['Meeting','To','Title','Channel','File'].includes(first?.label) ? first.value : '')
    const service = item.provider || providerTitle(item.service)
    const name = [detail,service,item.label].filter(Boolean).join(' · ')
    const brand = Object.keys(titles).find(id => titles[id] === item.service) || item.service
    const result = row(brand, safe(title), safe(name),()=>openReview(item.id),'Review')
    result.classList.add('tool-review')
    return result
  }
  return {
    syncReviews, reviewRow,
    async load(groups) {
      if (groups) {
        for (const key of Object.keys(titles)) delete titles[key]
        for (const [id, group] of Object.entries(groups)) titles[id] = group.form.name
      }
      const info = await call('/gateway')
      accounts = info.accounts || []
      reviews = info.reviews || []
    },
    reviews() {
      return reviews.filter((v,i)=>!v.originId || reviews.findIndex(x=>x.originId===v.originId)===i).map(reviewRow)
    },
    accounts: () => accounts,
    title: service => providerTitle(service),
    show, people,
    append(box, id) {
      for (const a of forItem(id)) box.append(row(a.service,
        providerTitle(a.service) + ' permissions', a.tools.length ? a.tools.filter(t => t.mode !== 'blocked').length + ' of ' + a.tools.length + ' enabled' + (a.poll ? ' · Polling on' : '') : 'Discover tools and choose access', () => show(a), '›'))
    }
  }
}
