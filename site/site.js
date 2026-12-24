// Three questions, three views.
const tabs = [...document.querySelectorAll('[role=tab]')]
function pick(tab, focus) {
  for (const t of tabs) {
    const on = t === tab
    t.setAttribute('aria-selected', on)
    t.tabIndex = on ? 0 : -1
    document.getElementById(t.getAttribute('aria-controls')).hidden = !on
  }
  if (focus) tab.focus()
}
tabs.forEach((t, i) => {
  t.tabIndex = i ? -1 : 0
  t.addEventListener('click', () => pick(t))
  t.addEventListener('keydown', (e) => {
    const step = { ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1 }[e.key]
    if (!step) return
    e.preventDefault()
    pick(tabs[(i + step + tabs.length) % tabs.length], true)
  })
})

for (const b of document.querySelectorAll('.cmd button')) {
  b.addEventListener('click', async () => {
    try {
      await navigator.clipboard.writeText(b.previousElementSibling.textContent)
      b.textContent = 'Copied'
    } catch {
      getSelection().selectAllChildren(b.previousElementSibling)
      b.textContent = 'Selected'
    }
    setTimeout(() => (b.textContent = 'Copy'), 1600)
  })
}

// The grille: holes that grow from left to right. A voice passes through once
// when the page opens, and again when you ask something.
const grille = document.getElementById('grille')
const pen = grille.getContext('2d')
const still = matchMedia('(prefers-reduced-motion: reduce)')
let since = 0
let frame = 0
function draw(now) {
  const { clientWidth: w, clientHeight: h } = grille
  const scale = Math.min(devicePixelRatio || 1, 2)
  if (grille.width !== Math.round(w * scale)) {
    grille.width = w * scale
    grille.height = h * scale
  }
  pen.setTransform(scale, 0, 0, scale, 0, 0)
  pen.clearRect(0, 0, w, h)
  const step = 16
  const rows = Math.floor(h / step)
  const columns = Math.floor(w / step)
  const left = w - columns * step // the last column ends where the text does
  const age = (now - since) / 1500 // 0 to 1 while the voice passes
  const lamp = [columns - 5, Math.floor(rows / 2)]
  for (let x = 0; x < columns; x++) {
    const along = x / columns
    const loud = age < 1.25 ? Math.exp(-(((along - age * 1.1) / 0.13) ** 2)) : 0
    for (let y = 0; y < rows; y++) {
      const off = Math.abs(y - (rows - 1) / 2) / rows // quieter towards the edges
      const swell = loud * (1 - off * 1.5) * (2.6 + 1.2 * Math.sin(x * 1.7 + y))
      pen.beginPath()
      pen.arc(left + x * step + 8, y * step + 8, Math.min(1.3 + along * 5 + swell, 7.4), 0, 7)
      pen.fillStyle = x === lamp[0] && y === lamp[1] ? '#e8680c' : '#191918'
      pen.fill()
    }
  }
  frame = age < 1.25 ? requestAnimationFrame(draw) : 0
}
function speak() {
  cancelAnimationFrame(frame)
  since = still.matches ? -1e6 : performance.now()
  frame = requestAnimationFrame(draw)
}
speak()
tabs.forEach((t) => t.addEventListener('click', speak))
addEventListener('resize', () => frame || draw(performance.now()))
