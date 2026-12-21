// A trace is retrieved on demand and released when the sheet closes. The
// server supplies bounded fields, including any available per-round estimates.
const node = (tag, cls = '', text = '') => {
  const el = document.createElement(tag)
  el.className = cls
  el.textContent = text
  return el
}
const div = (cls, text) => node('div', cls, text)
const span = (cls, text) => node('span', cls, text)
function action(cls, label, run) {
  const button = node('button', cls, label)
  button.type = 'button'
  button.onclick = run
  return button
}
const elapsed = ms => ms == null ? '—' : ms < 1000 ? ms + ' ms' : (ms / 1000).toFixed(2) + ' s'
const tool = s => ['web','tool'].includes(s.kind)
const pretty = name => name.replaceAll('_',' ').replace(/([a-z])([A-Z])/g,'$1 $2').replace(/^./, c => c.toUpperCase())

export function messageMenu(box, {copy, reply, debug}) {
  function open(event) {
    if (event.target.closest('input,textarea,select,a,[contenteditable=true]') || window.getSelection()?.toString()) return
    event.preventDefault()
    document.querySelector('.message-menu:popover-open')?.hidePopover()
    const menu = div('message-menu')
    menu.popover = 'manual'
    const lifetime = new AbortController()
    const close = () => menu.hidePopover()
    const outside = e => { if (!menu.contains(e.target)) close() }
    document.addEventListener('pointerdown',outside,{capture:true,signal:lifetime.signal})
    document.addEventListener('focusin',outside,{signal:lifetime.signal})
    window.addEventListener('blur',close,{signal:lifetime.signal})
    window.addEventListener('hashchange',close,{signal:lifetime.signal})
    window.addEventListener('resize',close,{signal:lifetime.signal})
    menu.setAttribute('role','menu')
    menu.setAttribute('aria-label','Message actions')
    for (const [label, run] of [['Copy',copy],['Debug',debug],['Reply',reply]]) {
      if (!run) continue
      const item = action('',label, () => {menu.hidePopover();run()})
      item.setAttribute('role','menuitem')
      menu.append(item)
    }
    menu.onkeydown = e => {
      e.stopPropagation()
      if (e.key === 'Escape') {close(); box.focus({preventScroll:true})}
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        const next = e.key === 'ArrowDown' ? e.target.nextElementSibling || menu.firstChild : e.target.previousElementSibling || menu.lastChild
        next.focus()
      }
    }
    menu.ontoggle = e => { if (e.newState === 'closed') {lifetime.abort(); menu.remove()} }
    document.body.append(menu)
    menu.showPopover()
    const rect = box.getBoundingClientRect()
    menu.style.left = Math.max(6, Math.min(event.clientX || rect.left, innerWidth - menu.offsetWidth - 6)) + 'px'
    menu.style.top = Math.max(6, Math.min(event.clientY || rect.top, innerHeight - menu.offsetHeight - 6)) + 'px'
    menu.firstChild.focus({preventScroll:true})
  }
  box.oncontextmenu = open
  box.tabIndex = 0
  box.setAttribute('aria-haspopup','menu')
  box.onkeydown = e => {
    if (e.target === box && (e.key === 'ContextMenu' || e.shiftKey && e.key === 'F10')) open(e)
  }
}

function rowsFor(attempts) {
  const rows = []
  attempts.forEach((a,i) => {
    const base = a.offsetMs || 0
    const m = a.metrics || {}
    const input = {type:a.kind, started:a.startedAt && new Date(a.startedAt).toLocaleString(), profiles:a.profiles?.join('\n')}
    const output = {result:a.outcome, disposition:a.disposition, recovered:a.recovered || undefined, actions:a.actions?.join(', ')}
    for (const [k,v] of Object.entries(m)) {
      const fields = ['model','role','effort','tier','input','cached','contextBytes','instructionBytes','toolBytes'].includes(k) ? input : output
      fields[k] = v
    }
    const title = attempts.length === 1 ? 'Run details' : 'Attempt ' + (i+1) + ' · ' + (m.model || a.kind)
    rows.push({key:'run-'+i,title,kind:'run',input,output,offset:base,durationMs:a.durationMs,steps:a.steps || [],failed:!['returned','pending'].includes(a.outcome)})
    let round = 0
    for (const [index,s] of (a.steps || []).entries()) {
      const title = s.kind === 'model' ? 'Model round ' + (++round) : [pretty(s.name || s.kind),s.input?.tool].filter(Boolean).join(' · ')
      rows.push({...s,key:i+'-'+index,title,offset:base+(s.startMs||0),input:tool(s)?{operation:s.name,...s.input}:s.input})
    }
  })
  return rows.sort((a,b) => a.offset-b.offset)
}

function fields(label, data) {
  const block = div('io-block')
  const lines = Object.entries(data || {}).filter(([,v])=>v!=null && v!=='').map(([k,v])=>pretty(k)+'  '+v)
  block.append(div('io-label',label),div('io-content',lines.join('\n') || 'None recorded'))
  return block
}

function timeline(row) {
  const chart = div('timeline-rows')
  chart.append(div('timeline-header','Tool activity'))
  for (const s of row.steps.filter(tool)) {
    const line = div('timeline-row')
    const track = div('timeline-track')
    const bar = div('timeline-bar '+(s.failed?'is-error':'is-tool'))
    bar.style.left = Math.min(99,100*(s.startMs||0)/row.durationMs)+'%'
    bar.style.width = Math.max(1,100*(s.durationMs||0)/row.durationMs)+'%'
    track.append(bar)
    line.append(span('timeline-label',s.input?.tool || s.name),track,span('timeline-dur',elapsed(s.durationMs)))
    chart.append(line)
  }
  return chart
}

function entry(row, opened, icon) {
  const card = node('details','step-item')
  card.open = opened.has(row.key)
  card.ontoggle = () => {
    if (card.isConnected) card.open ? opened.add(row.key) : opened.delete(row.key)
  }
  const summary = node('summary','step-header')
  const left = span('step-left')
  const badge = span('step-badge is-'+(row.failed?'error':tool(row)?'tool':row.kind))
  badge.append(icon(row.failed?'info':row.kind==='model'?'activity':tool(row)?'settings':row.kind==='run'?'apps':'clock'))
  left.append(span('caret','›'),badge,span('step-name',row.title))
  const right = span('step-right')
  const usage = row.output?.['round tokens']
  if (usage) right.append(span('step-cost',usage+' tokens'))
  if (row.output?.['estimated API cost']) right.append(span('step-cost',row.output['estimated API cost']))
  right.append(span('step-offset','+'+(row.offset/1000).toFixed(2)+'s'),span('step-dur',elapsed(row.durationMs)))
  summary.append(left,right)
  const detail = div('step-detail')
  if (row.durationMs && row.steps?.some(tool)) detail.append(timeline(row))
  const grid = div('io-grid')
  grid.append(fields('Input',row.input),fields('Output',row.output))
  detail.append(grid)
  card.append(summary,detail)
  return card
}

export function messageTrace(load, icon, assistant) {
  const sheet = node('dialog','trace-sheet')
  sheet.setAttribute('aria-label','Message debug')
  const head = div('sheet-head'), top = div('head-top'), title = div('head-title-group')
  const refresh = action('icon-btn','↻',update)
  refresh.setAttribute('aria-label','Refresh trace')
  const buttons = div('head-actions')
  buttons.append(refresh,action('btn btn-primary','Done',()=>sheet.close()))
  const status = span('status-pill','Loading…'), duration = span('duration-tag')
  title.append(node('h2','sheet-title','Message Trace'),status,duration)
  top.append(title,buttons)
  const stats = div('summary-strip')
  head.append(top,stats)
  const body = div('sheet-body')
  const conversation = node('details','card')
  const chat = div('conversation-stack')
  conversation.append(node('summary','card-toggle','Conversation'),chat)
  const toolbar = div('toolbar'), search = node('input','search-input'), group = div('filter-group')
  search.type = 'search'
  search.placeholder = 'Search steps, inputs and outputs'
  search.setAttribute('aria-label',search.placeholder)
  search.oninput = render
  toolbar.append(search,group)
  const list = div('steps-list'), info = div('trace-info')
  info.setAttribute('role','status')
  body.append(conversation,toolbar,list,info)
  sheet.append(head,body)
  document.body.append(sheet)
  let rows = [], filter = 'Overview', timer, empty = 'Waiting for steps…'
  const opened = new Set()
  const tests = {
    Overview: r => r.kind !== 'phase' || r.failed || search.value.trim(),
    'All steps': () => true, Tools: tool, Failures: r => r.failed,
  }
  for (const name of Object.keys(tests)) {
    const b = action('filter-btn',name,()=>{filter=name;render()})
    b.dataset.filter = name
    b.append(span('filter-count'))
    group.append(b)
  }
  function render() {
    const query = search.value.trim().toLowerCase()
    const matches = rows.filter(r=>!query || [r.title,r.name,JSON.stringify(r.input),JSON.stringify(r.output)].join(' ').toLowerCase().includes(query))
    for (const b of group.children) {
      const selected = filter === b.dataset.filter
      b.classList.toggle('is-active',selected)
      b.setAttribute('aria-pressed',String(selected))
      b.lastChild.textContent = matches.filter(tests[b.dataset.filter]).length
    }
    const shown = matches.filter(tests[filter])
    const pos = body.scrollTop
    list.replaceChildren(...shown.map(row=>entry(row,opened,icon)))
    list.hidden = !shown.length
    info.textContent = !rows.length ? empty : !shown.length ? 'No matching steps' : ''
    body.scrollTop = pos
  }
  function show(t) {
    const attempts = t.attempts || []
    rows = rowsFor(attempts)
    chat.replaceChildren()
    for (const [name,text,who] of [['You',t.input,'user'],[assistant,t.output,'assistant']]) {
      if (!text) continue
      const row = div('msg-row is-'+who)
      row.append(div('msg-sender',name),div('msg-bubble',text))
      chat.append(row)
    }
    conversation.hidden = !chat.childElementCount
    const last = attempts.at(-1)
    const pending = attempts.some(a => a.outcome === 'pending')
    status.textContent = !last ? 'No trace' : pending ? 'Running' : last.outcome === 'returned' ? 'Completed' : pretty(last.outcome)
    status.dataset.state = last?.outcome || 'none'
    duration.textContent = last && attempts.every(a=>a.durationMs!=null) ? elapsed(Math.max(...attempts.map(a=>(a.offsetMs||0)+a.durationMs))) : ''
    stats.replaceChildren()
    function stat(label,value) {
      if (!value) return
      if (stats.childElementCount) stats.append(span('summary-sep'))
      const part = span('summary-item',label+' ')
      part.append(node('strong','',value))
      stats.append(part)
    }
    const rounds = rows.filter(r=>r.kind==='model')
    const sum = key => attempts.reduce((v,a)=>v+(a.metrics?.[key]||0),0)
    stat('Model',[...new Set(attempts.map(a=>a.metrics?.model).filter(Boolean))].join(', '))
    stat('Rounds',sum('modelRounds') || rounds.length)
    stat('Tools',rows.filter(tool).length)
    const tokens = sum('tokens') || sum('input')+sum('output') || rounds.reduce((n,r)=>n+(Number(r.output?.['round tokens'])||0),0)
    stat('Tokens',tokens ? tokens.toLocaleString() : '')
    const costs = rounds.map(r=>Number(r.output?.['estimated API cost']?.replace('≈ US$','')))
    if (costs.length && costs.every(Number.isFinite) && (!sum('modelRounds') || sum('modelRounds')===costs.length))
      stat('Est. API cost','US$'+costs.reduce((a,b)=>a+b,0).toFixed(4))
    stats.title = 'Estimated at published API rates. Actual plan usage may differ.'
    empty = 'No recorded steps for this message.'
    render()
    if (pending) timer = setTimeout(update,2000)
  }
  async function update() {
    if (refresh.disabled) return
    clearTimeout(timer)
    refresh.disabled = true
    try {
      const result = await load()
      if (sheet.open) show(result.trace)
    } catch {
      status.textContent = 'Unavailable'
      status.dataset.state = 'unavailable'
      list.replaceChildren()
      chat.replaceChildren()
      stats.replaceChildren()
      rows = []
      info.textContent = 'Couldn’t load this trace. Try Refresh.'
    } finally { refresh.disabled = false }
  }
  const close = () => sheet.close()
  window.addEventListener('hashchange',close)
  sheet.onclose = () => {
    clearTimeout(timer)
    window.removeEventListener('hashchange',close)
    sheet.remove()
  }
  sheet.showModal()
  update()
}
