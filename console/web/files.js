const chunk = 65536
async function digest(bytes) {
  const hash = await crypto.subtle.digest('SHA-256', bytes)
  return Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('')
}
async function jpeg(file) {
  const image = await createImageBitmap(file)
  try {
    const canvas = document.createElement('canvas')
    const scale = Math.min(1, 1400 / Math.max(image.width, image.height))
    canvas.width = Math.max(1, Math.round(image.width * scale))
    canvas.height = Math.max(1, Math.round(image.height * scale))
    const g = canvas.getContext('2d')
    g.fillStyle = 'white'
    g.fillRect(0, 0, canvas.width, canvas.height)
    g.drawImage(image, 0, 0, canvas.width, canvas.height)
    for (const quality of [0.84, 0.63, 0.4, 0.25]) {
      const blob = await new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', quality))
      if (blob && blob.size <= 384 * 1024) return new Uint8Array(await blob.arrayBuffer())
    }
    throw Error('Try a smaller image.')
  } finally {
    image.close()
  }
}
// PDF.js 6.5.438 is served by the installation. Document data never goes to a CDN.
export async function itineraryText(bytes){return pdfPreview(bytes,true)}
async function pdfPreview(bytes, lines=false) {
  const pdf = await import('./pdf.min.mjs')
  pdf.GlobalWorkerOptions.workerSrc = '/pdf.worker.min.mjs'
  const task = pdf.getDocument({
    data: bytes.slice(),
    isEvalSupported: false,
    useSystemFonts: true,
    disableFontFace: true,
    useWasm: false,
    maxImageSize: 16000000,
  })
  task.onPassword = () => task.destroy()
  try {
    const file = await task.promise
    let text = ''
    const encoder = new TextEncoder()
    for (let i = 1; i <= Math.min(file.numPages, 80); i++) {
      const page = await file.getPage(i)
      const data = await page.getTextContent()
      text +=
        data.items
          .map((t) => (t.str || '')+(lines&&t.hasEOL?'\n':''))
          .join(' ')
          .replaceAll('\0', '')
          .trim() + '\n'
      page.cleanup()
      if (text.length > 32768) break
    }
    if(lines)return text
    if (text.trim()) {
      const buffer = new Uint8Array(32768)
      const { read, written } = encoder.encodeInto(text, buffer)
      return { preview: buffer.slice(0, written), clipped: read < text.length || file.numPages > 80 }
    }
    const page = await file.getPage(1),
      base = page.getViewport({ scale: 1 })
    const viewport = page.getViewport({ scale: 1280 / Math.max(base.width, base.height) })
    const canvas = document.createElement('canvas')
    canvas.width = viewport.width
    canvas.height = viewport.height
    await page.render({ canvas, viewport }).promise
    const image = await new Promise((resolve) => canvas.toBlob(resolve))
    return { preview: await jpeg(image), clipped: file.numPages > 1 }
  } finally {
    await task.destroy()
  }
}
export async function upload(api, file, meta, progress) {
  if (!file.size || file.size > 8 * 1024 * 1024) throw Error('Choose a file between 1 byte and 8 MB.')
  const kind = /\.(jpe?g|png|gif|webp|heic|heif|tiff?)$/i.test(file.name)
    ? 'image'
    : /\.docx$/i.test(file.name)
      ? 'docx'
      : /\.pdf$/i.test(file.name)
        ? 'pdf'
        : 'text'
  if (kind === 'text' && !/\.(txt|md|markdown|csv|json|log|tsv|ics|xml|eml)$/i.test(file.name))
    throw Error('Choose an image, PDF, DOCX, or text file.')
  const bytes = new Uint8Array(await file.arrayBuffer())
  const { preview, clipped } =
    kind === 'pdf'
      ? await pdfPreview(bytes)
      : { preview: kind === 'image' ? await jpeg(file) : new Uint8Array() }
  let sent = 0
  for (const source of [bytes, preview]) {
    for (let i = 0; i < source.length; i += chunk) {
      const part = source.slice(i, i + chunk)
      let data = ''
      for (let j = 0; j < part.length; j += 4096) data += String.fromCharCode(...part.slice(j, j + 4096))
      await api.request(
        'file.put',
        { ...meta, part: i / chunk, preview: source === preview, data: btoa(data) },
        '/files/put',
        true,
      )
      sent += part.length
      progress(Math.round((sent * 100) / (bytes.length + preview.length)))
    }
  }
  return { kind, clipped, name: file.name, size: file.size, digest: await digest(bytes) }
}
export async function retrieve(api, chatId, file, thumbnail = false) {
  const size = thumbnail ? file.thumbnailSize : file.size
  if (!size || size > 8388608) throw Error('File is unavailable.')
  const result = new Uint8Array(size)
  for (let i = 0; i < size; i += chunk) {
    const { part } = await api.request(
      'file.get',
      { chatId, topicId: file.topicId, id: file.id, part: i / chunk, thumbnail },
      '/files/get',
      true,
    )
    if (
      part.id !== file.id ||
      part.chatId !== chatId ||
      part.topicId !== file.topicId ||
      part.part !== i / chunk ||
      !!part.thumbnail !== thumbnail
    )
      throw Error('File changed.')
    const bytes = Uint8Array.from(atob(part.data), (c) => c.charCodeAt(0))
    if (bytes.length !== Math.min(chunk, size - i)) throw Error('Incomplete file.')
    result.set(bytes, i)
  }
  if (!thumbnail && (await digest(result)) !== file.digest) throw Error('File verification failed.')
  return new Blob([result], { type: thumbnail ? 'image/jpeg' : 'application/octet-stream' })
}
export function download(blob, name) {
  const a = document.createElement('a')
  a.href = URL.createObjectURL(blob)
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(a.href), 30000)
}
