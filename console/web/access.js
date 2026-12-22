import { egg } from './hatch.js'

// A dashboard session lives only in this tab. Apple pairing exchanges a
// short-lived code directly with the server for a separate device key.
let session = '',
  timeout
export function ownerSession() {
  return session
}
export async function call(path, method = 'GET', data) {
  const res = await fetch('/v1/settings' + path, {
    method,
    headers: {
      'Content-Type': 'application/json',
      ...(session ? { Authorization: 'Bearer ' + session } : {}),
    },
    body: data && JSON.stringify(data),
    cache: 'no-store',
  })
  if (res.status === 401 && session) {
    location.replace('/')
    throw Error('Unlock settings again.')
  }
  if (!res.ok && path === '/password') {
    throw Error(
      {
        403: 'Check your current password.',
        422: 'Use a different password of 8 characters or more, up to 512 bytes.',
        429: 'Wait a minute before trying again.',
      }[res.status] || 'Couldn’t change your password. Try again.',
    )
  }
  if(!res.ok && path==='/journeys')throw Error(({403:'Allow this read in connector permissions.',409:'This profile changed. Reopen Places & Travel.',422:'Check the journey time and automatic permissions, or choose a supported ticket.',502:'Check the provider, account permissions and search details.'})[res.status]||'Unable to load this journey.')
  if (!res.ok && path === '/gateway') {
    throw Error(
      {
        403: 'The provider denied discovery. Check the service and your organization’s access policy.',
        409: 'Permissions changed. Refresh settings and try again.',
        422: 'These permission changes could not be saved. Check the allowed tools and polling options.',
        424: 'Your sign-in has expired. Reconnect this account and try again.',
        429: 'The provider is limiting requests. Try again later.',
        502: 'Couldn’t load tools from this server. Check that it’s available and try again.',
      }[res.status] || 'Couldn’t reach the gateway. Please try again.',
    )
  }
  if (!res.ok)
    throw Error(
      {
        401: 'Check your password and setup details.',
        404: 'This service is no longer available. Refresh settings.',
        409: 'Settings changed or the device limit was reached. Refresh and try again.',
        421: 'Open settings at the web address configured for this connector’s sign-in.',
        422:
          path === '/login'
            ? 'Use at least 8 characters, up to 512 bytes.'
            : 'Check the fields and permissions. Names and credentials must be unique.',
        429: 'Too many sign-in attempts. Wait a minute before trying again.',
      }[res.status] || 'Could not load or save settings. Check the server and retry.',
    )
  if (session) resetTimer()
  return res.status === 204 ? null : res.json()
}
function resetTimer() {
  clearTimeout(timeout)
  timeout = setTimeout(() => location.replace('/'), 30 * 60 * 1000)
}
export async function login({ $, refresh, problem }) {
  const form = $('#login')
  try {
    const { create, hatched, passkey: status } = await call('/login')
    const art = $('#unlock .welcome-art')
    if (hatched) {
      $('body > header').hidden = false
      art.innerHTML = '<img src="/pip.svg" width="94" height="94" alt="" />'
    } else {
      egg(art, 0, 9, false)
    }
    $('#bootstrap').hidden = !create
    form.bootstrap.required = create
    form.bootstrap.disabled = !create
    $('#again').hidden = !create
    form.repeat.required = create
    form.repeat.disabled = !create
    form.password.autocomplete = create ? 'new-password' : 'current-password'
    $('#unlock h1').textContent = hatched ? 'Welcome back' : 'Welcome to Waddleby'
    $('#unlock p').textContent = create
      ? 'Use the one-time password in the server console to create your own password.'
      : hatched ? 'Enter your password to open your workspace.' : 'Sign in to set up your assistant.'
    $('#login button').textContent = create ? 'Create password' : 'Sign in'
    form.hidden = false
    // Never extend a session for socket heartbeats or AI updates.
    let lastActivity = Date.now()
    const renew = () => {
      if (!session || Date.now() - lastActivity < 120000) return
      lastActivity = Date.now()
      call('/devices').catch(() => {})
    }
    for (const event of ['keydown', 'pointerdown']) document.addEventListener(event, renew)
    if (!create && status === 'registered' && supportsPasskeys()) {
      const use = document.createElement('button')
      use.type = 'button'
      use.className = 'secondary'
      use.textContent = 'Sign in with a passkey'
      use.onclick = async () => {
        use.disabled = true
        try {
          await passkey(false)
          await refresh()
        } catch (e) {
          problem(form, e.message)
        } finally {
          use.disabled = false
        }
      }
      form.append(use)
    }
    form.onsubmit = async (event) => {
      event.preventDefault()
      if (!isSecureContext) {
        problem(form, 'Open settings over HTTPS or localhost.')
        return
      }
      if (create && form.password.value !== form.repeat.value) {
        problem(form, 'Passwords don’t match.')
        return
      }
      const save = $('#login button')
      save.disabled = true
      try {
        const result = await call('/login', 'POST', {
          password: form.password.value,
          bootstrap: create ? form.bootstrap.value.trim() : '',
        })
        session = result.session
        form.reset()
        resetTimer()
        await refresh()
        if (create && status && supportsPasskeys()) {
          const dialog = $('#editor').closest('dialog'),
            editor = $('#editor')
          const h = document.createElement('h2'),
            note = document.createElement('p'),
            skip = document.createElement('button'),
            add = document.createElement('button')
          h.textContent = 'Add a passkey?'
          note.textContent = 'Use your device to sign in next time. Your password will still work.'
          skip.type = add.type = 'button'
          skip.textContent = 'Later'
          add.textContent = 'Add passkey'
          add.className = 'primary'
          skip.onclick = () => dialog.close()
          add.onclick = async () => {
            add.disabled = true
            try {
              await passkey(true)
              dialog.close()
            } catch (e) {
              problem(editor, e.message)
            } finally {
              add.disabled = false
            }
          }
          editor.replaceChildren(h, note, add, skip)
          dialog.showModal()
        }
      } catch (error) {
        if (session) location.replace('/')
        else problem(form, error.message)
      } finally {
        save.disabled = false
      }
    }
  } catch {
    $('#unlock p').textContent = 'Settings are unavailable. Check your connection and reload.'
  }
  $('#lock').onclick = async () => {
    try {
      await call('/devices', 'DELETE')
    } finally {
      location.replace('/')
    }
  }
}
export function pairing({ $, button, el, modal, editor, field, dialog, problem, notice }) {
  const local = ['127.0.0.1', 'localhost', '[::1]']
  let interval
  dialog.addEventListener('close', () => clearInterval(interval))
  async function open() {
    clearInterval(interval)
    modal('Pair a device', 'Scan a QR code or paste a setup code into Waddleby.')
    const server = field(
      editor,
      'Server address',
      'server',
      location.origin,
      'url',
      'https://waddleby.example.org',
      true,
    )
    server.spellcheck = false
    const help = el('small')
    server.oninput = () => {
      let host
      try {
        host = new URL(server.value).hostname
      } catch {}
      help.textContent = local.includes(host)
        ? 'This address works on this Mac only. For a mobile QR code, enter an HTTPS address your phone can reach.'
        : 'Use an HTTPS address you control that reaches this same server.'
    }
    server.oninput()
    const area = el('div', 'transfer')
    const issue = el('button', 'primary', 'Create setup code')
    editor.append(help, issue, area)
    editor.onsubmit = async (e) => {
      e.preventDefault()
      let url
      try {
        url = new URL(server.value)
      } catch {}
      if (
        !url ||
        url.pathname !== '/' ||
        url.search ||
        url.hash ||
        url.username ||
        url.password ||
        url.origin.length > 512 ||
        !(url.protocol === 'https:' || (url.protocol === 'http:' && local.includes(url.hostname)))
      ) {
        problem(editor, 'Use HTTPS or a local address without a path.')
        return
      }
      editor.querySelector('.error')?.remove()
      issue.disabled = true
      try {
        const { code, expires, qr } = await call('/devices', 'POST', {
          action: 'issue',
          origin: url.origin,
        })
        if (!dialog.open || !area.isConnected) return
        server.disabled = true
        issue.hidden = true
        const line = el('div', 'code-line')
        const input = el('input')
        input.readOnly = true
        input.value = 'WB1|' + url.origin + '|' + code
        input.setAttribute('aria-label', 'One-time setup code')
        input.onclick = () => input.select()
        const copy = button(
          'Copy',
          async () => {
            try {
              await navigator.clipboard.writeText(input.value)
              copy.textContent = 'Copied'
            } catch {
              input.select()
              copy.textContent = 'Select and copy'
            }
          },
          'primary',
        )
        line.append(input, copy)
        const status = el('small')
        const cancel = button('Cancel code', async () => {
          try {
            await call('/devices', 'POST', { action: 'cancel', id: code })
            await open()
          } catch (e) {
            problem(editor, e.message)
          }
        })
        const image = el('img', 'pair-qr')
        image.src = 'data:image/png;base64,' + qr
        image.alt = 'Pairing QR code for ' + url.host
        if (!local.includes(url.hostname))
          area.append(
            image,
            el('small', 'scan-caption', 'Open Waddleby on your phone or iPad and tap Scan QR Code.'),
          )
        area.append(line, status, cancel)
        function tick() {
          const seconds = Math.ceil((Date.parse(expires) - Date.now()) / 1000)
          if (seconds <= 0) {
            clearInterval(interval)
            area.replaceChildren(el('small', '', 'Code expired. Create a new one.'))
            issue.hidden = false
            server.disabled = false
            return
          }
          status.textContent =
            'Single use · Expires in ' +
            Math.floor(seconds / 60) +
            ':' +
            String(seconds % 60).padStart(2, '0') +
            ' · Keep this code private.'
        }
        interval = setInterval(tick, 1000)
        tick()
      } catch (error) {
        problem(editor, error.message)
      } finally {
        issue.disabled = false
      }
    }
    editor.append(button('Done', () => dialog.close(), 'secondary'))
  }
  return open
}

export async function passkey(register) {
  const start = await call('/passkey/' + (register ? 'register' : 'login'), 'POST', {})
  const json = start.options.publicKey
  const credential = register
    ? await navigator.credentials.create({
        publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(json),
      })
    : await navigator.credentials.get({
        publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(json),
      })
  if (!credential) throw Error('No passkey selected.')
  const response = await fetch('/v1/settings/passkey/' + (register ? 'create' : 'verify'), {
    method: 'POST',
    cache: 'no-store',
    headers: {
      'Content-Type': 'application/json',
      'X-Waddleby-Challenge': start.id,
      ...(register ? { Authorization: 'Bearer ' + session } : {}),
    },
    body: JSON.stringify(credential.toJSON()),
  })
  if (!response.ok) throw Error('Couldn’t verify this passkey. Try again or use your password.')
  if (!register) session = (await response.json()).session
  resetTimer()
}
export function supportsPasskeys() {
  return (
    location.protocol === 'https:' &&
    !!window.PublicKeyCredential?.parseCreationOptionsFromJSON &&
    !!window.PublicKeyCredential?.prototype.toJSON
  )
}
