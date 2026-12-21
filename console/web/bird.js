// Same 100-point coordinates, poses and motion curves as Companion.swift.
const reduced = matchMedia('(prefers-reduced-motion: reduce)')
const birds = new Set()
let frame
function animate(now) {
  frame = undefined
  const still = reduced.matches || document.hidden || !document.hasFocus()
  for (const bird of birds) {
    if (!bird.isConnected) {
      birds.delete(bird)
      continue
    }
    const state = bird.dataset.state
    const rate = ['idle', 'sleeping'].includes(state) ? 12 : 24
    if (bird.pose !== state || bird.frozen !== still || (!still && now - bird.tick >= 1000 / rate)) {
      bird.pose = state
      bird.frozen = still
      bird.tick = now
      draw(bird, state, still ? 0 : now / 1000, still)
    }
  }
  if (!still && birds.size) wake()
}
function wake() {
  frame ??= requestAnimationFrame(animate)
}
for (const name of ['focus', 'blur', 'visibilitychange']) window.addEventListener(name, wake)
reduced.addEventListener('change', wake)
export function companion(color, state = 'idle') {
  const node = document.createElement('canvas')
  node.className = 'portrait'
  node.width = node.height = 192
  node.setAttribute('aria-hidden', 'true')
  node.dataset.state = state
  const palette = {
    Lake: ['#2982f0', '#052970', 'cyan'],
    Moss: ['#1fb08a', '#03423d', '#63e6be'],
    Ember: ['#fa5c38', '#850a30', 'yellow'],
  }
  const rgb = parseInt(color.slice(1), 16)
  const mix = (target, ratio) =>
    'rgb(' +
    [16, 8, 0].map((shift) => ((rgb >> shift) & 255) * (1 - ratio) + target * ratio).join(',') +
    ')'
  node.palette = palette[color] || [color, mix(0, 0.48), mix(255, 0.38)]
  birds.add(node)
  wake()
  return node
}
export function pose(root, state) {
  for (const bird of root.querySelectorAll('canvas.portrait')) bird.dataset.state = state
  wake()
}
function draw(node, state, t, still) {
  const c = node.getContext('2d'),
    [blue, ink, accent] = node.palette
  const orange = '#ff961f',
    white = '#fff'
  const breath = Math.sin(t * (state === 'sleeping' ? 1.2 : 1.85)),
    tap = Math.sin(t * 10),
    wave = tap * Math.max(0, Math.cos(t * 1.35)) ** 2,
    glance = Math.sin(t * 2.1)
  c.resetTransform()
  c.clearRect(0, 0, node.width, node.height)
  c.scale(node.width / 100, node.height / 100)
  c.translate(0, breath * 1.8)
  const fill = (p, color) => {
    c.fillStyle = color
    c.fill(p)
  }
  const oval = (x, y, w, h, color) => {
    const p = new Path2D()
    p.ellipse(x + w / 2, y + h / 2, w / 2, h / 2, 0, 0, 2 * Math.PI)
    fill(p, color)
    return p
  }
  const gradient = (a, b) => {
    const g = c.createLinearGradient(25, 12, 75, 90)
    g.addColorStop(0, a)
    g.addColorStop(1, b)
    return g
  }
  const rotate = (a) => c.rotate((a * Math.PI) / 180)
  for (const x of [33, 53]) oval(x, 83, 15, 7, orange)
  for (const side of [-1, 1]) {
    c.save()
    c.translate(50 + side * 23, 56)
    c.scale(side, 1)
    rotate(
      {
        needs: side === 1 ? -70 + wave * 20 : 18,
        working: 22 + side * tap * 9,
        thinking: side === -1 ? 20 : 5 + glance * 10,
        listening: side === -1 ? -60 + breath * 4 : 18,
        speaking: 4 + breath * 11,
      }[state] ?? 16 + breath * 3,
    )
    fill(new Path2D('M0 -7Q20 -8 21 23Q-8 20 0 -7'), ink)
    c.restore()
  }
  oval(21, 30, 58, 58, gradient(blue, ink))
  oval(28, 41, 44, 44, gradient(white, '#e6e6e6'))
  c.save()
  c.translate(
    50,
    42 +
      ({ working: 3 + 1.5 * Math.cos(t * 10), needs: -Math.abs(wave) * 3, sleeping: 6 + breath }[
        state
      ] || 0),
  )
  rotate(
    {
      thinking: -9 + glance * 5,
      listening: -13 + breath * 3,
      working: 3 * tap,
      needs: 6 + wave * 4,
      sleeping: 11 + breath * 2,
    }[state] ?? -2,
  )
  c.translate(-50, -42)
  fill(new Path2D('M39 18Q40 12 27 4Q44 1 56 15Q54 9 49 4Q66 7 65 23Z'), blue)
  oval(13, 13, 74, 56, gradient(blue, ink))
  oval(19, 30, 39, 33, white)
  oval(42, 30, 39, 33, white)
  oval(29, 43, 42, 21, white)
  const blink = !still && t % 5.3 < 0.15
  for (const x of [33, 59]) {
    if (state === 'sleeping') {
      c.lineWidth = 3
      c.lineCap = 'round'
      c.strokeStyle = ink
      c.stroke(new Path2D('M' + (x - 1) + ' 43q5 6 10 0'))
      continue
    }
    const y = state === 'thinking' ? 34 : state === 'working' ? 42 : 38.5
    const xx = x + (state === 'thinking' ? 3 + glance * 2 : state === 'working' ? tap * 2 : 0)
    oval(xx, blink ? y + 5 : y, 8, blink ? 1.7 : 11, 'black')
    if (!blink) oval(xx + 1, y + 1, 3, 3, white)
    oval(x - 4, 50, 12, 4, '#ff961f52')
  }
  oval(44, 49, 12, 7 + (state === 'speaking' ? 6 + Math.sin(t * 11) * 3 : 0), '#a45a2b')
  fill(new Path2D('M41 51Q50 40 59 51L50 57Z'), orange)
  c.restore()
  if (state === 'working') {
    for (const s of [-1, 1]) oval(41 + s * 20, 67 + s * tap * 4, 18, 13, ink)
    const lid = new Path2D()
    lid.roundRect(30, 68, 40, 23, 5)
    fill(lid, '#263652')
    c.lineWidth = 2
    c.strokeStyle = white
    c.stroke(lid)
    oval(46, 75, 8, 8, accent)
    c.fillStyle = 'gray'
    c.fillRect(25, 91, 50, 4)
  } else if (state === 'thinking') {
    for (let i = 0; i < 3; i++) {
      const lift = still ? 0 : Math.max(0, Math.sin(t * 4 - i * 0.9)),
        r = 3 + i * 0.75 + lift
      c.lineWidth = 2
      c.strokeStyle = ink
      c.stroke(oval(72 + i * 10 - r, 16 - i * 2 - lift * 5 - r, 2 * r, 2 * r, accent))
    }
  } else if (state === 'needs') {
    c.save()
    c.translate(83, 15 - Math.abs(wave) * 3)
    rotate(9 + wave * 8)
    oval(-11, -11, 22, 22, '#ffd700')
    c.fillStyle = ink
    c.fillRect(-2, -7, 4, 9)
    oval(-2, 4, 4, 4, ink)
    c.restore()
  } else if (state === 'sleeping') {
    c.lineWidth = 3
    c.strokeStyle = blue
    c.stroke(new Path2D('M71 21h7l-7 7h7M86 11h10L86 21h10'))
  }
}
