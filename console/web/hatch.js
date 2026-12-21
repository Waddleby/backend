import { companion } from './bird.js'

// Sample around the color wheel at a saturation that keeps the white face legible.
export function birdColor(answers) {
  // Stable fallback for skipped questions or unavailable inference.
  let seed = 2166136261
  for (const char of answers.join('\n').normalize('NFC')) {
    seed = Math.imul(seed ^ char.codePointAt(0), 16777619)
  }
  const h = (seed >>> 0) / 4294967296 * 6
  const channels = [0, 4, 2].map((offset) => {
    const k = (offset + h) % 6
    return Math.round(255 * (0.43 - 0.37 * Math.max(-1, Math.min(k - 3, 9 - k, 1))))
  })
  return (
    '#' +
    channels
      .map((n) => n.toString(16).padStart(2, '0'))
      .join('')
      .toUpperCase()
  )
}

const shell = `<svg viewBox="0 0 260 240" aria-hidden="true">
  <defs>
    <radialGradient id="ivory" cx=".34" cy=".24" r=".79">
      <stop stop-color="#fffef7"/><stop offset=".54" stop-color="#fff4d9"/>
      <stop offset=".86" stop-color="#ecd1a5"/><stop offset="1" stop-color="#cea677"/>
    </radialGradient>
    <clipPath id="crown"><path d="M0 0H260V123L195 123 178 115 160 135 143 114 122 129 108 108 91 127 77 113 63 121H0Z"/></clipPath>
    <clipPath id="base"><path d="M0 120L63 120 77 112 91 126 108 107 122 128 143 113 160 134 178 114 195 122H260V240H0Z"/></clipPath>
    <g id="egg-art">
      <path d="M130 31C92 31 62 97 62 143C62 187 93 212 130 212S198 187 198 143C198 97 168 31 130 31Z" fill="url(#ivory)" stroke="#d6b783" stroke-width="1.4"/>
      <g fill="#af8047" opacity=".36">
        <ellipse cx="100" cy="73" rx="4" ry="7" transform="rotate(32 100 73)"/>
        <circle cx="106" cy="57" r="2"/><circle cx="143" cy="54" r="4"/>
        <circle cx="118" cy="96" r="2.6"/><circle cx="165" cy="89" r="6"/>
        <circle cx="154" cy="98" r="2.4"/><circle cx="178" cy="111" r="2.4"/>
        <circle cx="80" cy="137" r="5"/><circle cx="91" cy="146" r="2.5"/>
        <circle cx="112" cy="170" r="7"/><circle cx="123" cy="181" r="3"/>
        <circle cx="147" cy="151" r="3"/><ellipse cx="180" cy="163" rx="5" ry="7"/>
        <circle cx="156" cy="188" r="4"/><circle cx="87" cy="171" r="3"/>
      </g>
      <path d="M89 96Q96 75 113 61" fill="none" stroke="white" stroke-linecap="round" stroke-width="7" opacity=".66"/>
    </g>
  </defs>
  <ellipse class="shade" cx="130" cy="211" rx="62" ry="7" fill="#805727" opacity=".16"/>
  <g class="wobble">
    <g class="lid"><use href="#egg-art" clip-path="url(#crown)"/></g>
    <g class="bowl"><use href="#egg-art" clip-path="url(#base)"/></g>
    <g class="fractures" fill="none" stroke="#835c35" stroke-linecap="round" stroke-linejoin="round">
      <path d="M130 86l9 14-9 13"/>
      <path d="M130 113l16 10-7 15"/>
      <path d="M130 86l-14 11 7 14-13 10"/>
      <path d="M139 138l14 9-7 14M110 121l-11 16"/>
      <path d="M130 86l7-13-10-14"/>
      <path d="M110 121l-8-11-11 16-9-9"/>
      <path d="M146 123l12-13 10 10 10-6"/>
      <path d="M99 137l10 13-5 14M153 147l13-5 7 10"/>
      <path d="M63 121L77 113 91 127 108 108 122 129 143 114 160 135 178 115 195 123"/>
    </g>
  </g>
  <g class="glints" fill="#ffba42">
    <path d="M40 78q1 12 10 13Q41 92 40 104Q39 92 30 91Q39 90 40 78M211 40q1 16 13 17Q212 58 211 74Q210 58 198 57Q210 56 211 40"/>
    <circle cx="214" cy="110" r="4"/><circle cx="68" cy="46" r="3"/>
  </g>
</svg>`

export function hatch(root, draft, { el }, start) {
  root.className = 'nest'
  const form = el('form')
  const stage = el('div', 'hatching')
  stage.innerHTML = shell
  const title = el('h1', '', 'What will you call me?')
  const hint = el('p', '', 'With every answer, I’ll get a little closer to hatching.')
  const box = el('div', 'composer')
  const name = el('input')
  Object.assign(name, {
    name: 'name',
    placeholder: 'Pip',
    value: draft.name,
    autocomplete: 'off',
    required: true,
  })
  name.setAttribute('aria-label', 'Assistant name')
  const send = el('button', 'primary send', '↑')
  send.setAttribute('aria-label', 'Name my assistant')
  name.oninput = () => name.setCustomValidity('')
  box.append(name, send)
  const lock = el('button', 'nest-lock', 'Lock')
  lock.type = 'button'
  lock.onclick = () => document.getElementById('lock').click()
  form.append(stage, title, hint, box, lock)
  root.replaceChildren(form)
  name.focus()
  name.select()
  form.onsubmit = async (event) => {
    event.preventDefault()
    if (name.disabled) return
    const value = name.value.trim()
    if (!value || [...value].length > 48 || /[\p{Cc}\[\]<>*_`]/u.test(value)) {
      name.setCustomValidity('Use a name of up to 48 characters without formatting marks.')
      name.reportValidity()
      return
    }
    draft.name = value
    name.disabled = send.disabled = true
    const from = stage.getBoundingClientRect()
    start()
    if (reduced.matches) return
    const target = root.querySelector('.egg-visual')
    const to = target.getBoundingClientRect()
    const x = from.left + from.width / 2 - to.left - to.width / 2
    const y = from.top + from.height / 2 - to.top - to.height / 2
    target.parentNode.classList.remove('is-jiggle')
    target.animate([
      { transform: 'translate(' + x + 'px,' + y + 'px) scale(' + from.height * 0.76 / to.height + ')' },
      { transform: 'none' },
    ], {duration: 520, easing: 'cubic-bezier(.22,1,.36,1)'})
    for (const item of root.querySelectorAll('.room-scroll,.room-foot'))
      item.animate([{opacity:0}, {opacity:1}], {delay:180,duration:280,fill:'backwards'})
  }
}

const reduced = matchMedia('(prefers-reduced-motion: reduce)')
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))

export function egg(node, count, total, animate) {
  node.innerHTML = shell
  const svg = node.querySelector('svg')
  svg.setAttribute('viewBox', '51 21 158 200')
  const cracks = [...svg.querySelectorAll('.fractures path')]
  if (total < cracks.length) cracks.splice(-2, 1)[0].remove()
  for (const [i, path] of cracks.entries()) {
    if (i >= count) path.remove()
    else if (i === count - 1 && animate && !reduced.matches) {
      path.setAttribute('pathLength', '1')
      path.animate([{ strokeDasharray: 1, strokeDashoffset: 1 }, { strokeDasharray: 1, strokeDashoffset: 0 }], { duration: 460 })
    }
  }
}

export function eggHeader(el, count, total, animate) {
  const badge = el('span', 'egg-badge' + (animate ? ' is-jiggle' : ''))
  const visual = el('span', 'egg-visual')
  egg(visual, count, total, animate)
  badge.append(visual)
  return badge
}

// The header, final split and new chat all use the same saved identity.
export function hatching(root, { name, color }, { el, button }) {
  const scene = el('div', 'hatch-stage')
  const art = el('div', 'hatch-visual-area')
  const shell = el('div', 'hatch-egg-wrap')
  egg(shell, 9, 9, true)
  const bird = el('div', 'hatch-bird-wrap')

  art.append(el('div', 'hatch-glow'), bird, shell)
  const title = el('h1', 'hatch-title', name + ' is hatching…')
  title.tabIndex = -1
  const hint = el('p', 'hatch-sub', 'Just a moment while everything gets ready.')
  scene.append(art, title, hint)
  root.replaceChildren(scene)
  root.className = 'incubating'
  root.hidden = false
  window.scrollTo(0, 0)
  title.focus({ preventScroll: true })
  requestAnimationFrame(() => scene.classList.add('is-visible'))

  async function reveal(open, preparedColor = color) {
    if (!scene.isConnected) return
    const pip = companion(preparedColor)
    pip.classList.add('hatch-bird-img')
    bird.append(pip)
    title.textContent = 'Meet ' + name
    hint.textContent = ''
    scene.classList.add('is-hatched')
    if (!reduced.matches) await sleep(640)
    const from = pip.getBoundingClientRect()
    root.hidden = true
    root.replaceChildren()
    open()
    if (reduced.matches) return
    const workspace = document.querySelector('#workspace')
    workspace.animate([{opacity:0, transform:'translateY(8px)'}, {opacity:1, transform:'none'}],
      { duration: 420, easing:'ease-out' })
    // The room header arrives with the first history page.
    const start = performance.now()
    function land() {
      const portrait = workspace.querySelector('.room-title canvas.portrait')
      if (!portrait) {
        if (performance.now() - start < 650) requestAnimationFrame(land)
        return
      }
      const to = portrait.getBoundingClientRect()
      if (!to.width) return
      const x = from.left + from.width / 2 - to.left - to.width / 2
      const y = from.top + from.height / 2 - to.top - to.height / 2
      portrait.animate([{transform:'translate('+x+'px,'+y+'px) scale('+from.width/to.width+')'}, {transform:'none'}],
        {duration:540, easing:'cubic-bezier(.22,.8,.23,1)'})
    }
    requestAnimationFrame(land)
  }
  async function waitForProfile(read) {
    const start = Date.now()
    let proceed
    const skip = new Promise(resolve => { proceed = () => resolve({stage:'background'}) })
    const later = button('Continue to chat', proceed, 'primary')
    const timeout = setTimeout(() => {
      hint.textContent = 'I’m still preparing your preferences. You can start chatting while I finish.'
      scene.append(later)
    }, 30000)
    try {
      while (scene.isConnected) {
        const {stage} = await Promise.race([read().catch(() => ({stage:'offline'})), skip])
        if (['introduction','memory','apps','ready','deferred','incomplete','background'].includes(stage)) return stage
        if (stage === 'offline') hint.textContent = 'Reconnecting to check your preferences…'
        else if (Date.now()-start < 30000) hint.textContent = 'Preparing your memories and preferences…'
        await Promise.race([sleep(600), skip])
      }
    } finally {
      clearTimeout(timeout)
      later.remove()
    }
  }
  return { reveal, waitForProfile }
}
