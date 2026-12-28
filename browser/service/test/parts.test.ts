import assert from 'node:assert/strict'
import { test } from 'node:test'
import { address, page } from '../src/address.ts'
import { keyEvent } from '../src/keys.ts'
import { parse } from '../src/protocol.ts'
import { around } from '../src/pip.ts'
import { conceal, traces } from '../src/form.ts'
import { mask } from '../src/secret.ts'

const search = 'https://search.example/?q='
test('what the owner types becomes an address or a search', () => {
  assert.equal(address('example.org/a b?', search), search + 'example.org%2Fa%20b%3F')
  assert.equal(address(' example.org/rooms ', search), 'https://example.org/rooms')
  assert.equal(address('example.org:8443', search), 'https://example.org:8443/')
  assert.equal(address('http://example.org', search), 'http://example.org/')
  assert.equal(address('penguins', search), search + 'penguins')
  for (const bad of ['file:///etc/passwd', 'javascript:alert(1)', 'chrome://settings', 'https://user:key@example.org', ''])
    assert.equal(address(bad, search), undefined, bad)
  assert.equal(page('about:blank'), undefined)
})
test('Chrome never gets a shortcut that opens or closes windows', () => {
  for (const key of ['t', 'w', 'n', 'l', 'Tab']) assert.equal(keyEvent({ event: 'down', key, code: '', command: true }), undefined, key)
  for (const key of ['F5', 'F12', 'Meta', 'BrowserBack']) assert.equal(keyEvent({ event: 'down', key, code: '' }), undefined, key)
  assert.equal(keyEvent({ event: 'down', key: 'ArrowLeft', code: 'ArrowLeft', alt: true }), undefined)
  assert.deepEqual([keyEvent({ event: 'down', key: 'a', code: 'KeyA', command: true })].map((e) => [e?.type, e?.modifiers, e?.text]), [['rawKeyDown', 2, undefined]])
  assert.equal(keyEvent({ event: 'down', key: 'Enter', code: 'Enter' })?.text, '\r')
  assert.equal(keyEvent({ event: 'down', key: 'é', code: 'KeyE' })?.text, 'é')
})
test('a snapshot never shows the value of a secret field', () => {
  const text = '- textbox "Name" [ref=e1]: hunter2x\n- textbox "Password" [ref=e2]: hunter2\n- textbox "Code" [ref=e3]: "12: 34"\n- paragraph: hunter2 is a word'
  const safe = mask(text, ['hunter2', '12: 34', ''])
  assert.equal(safe, '- textbox "Name" [ref=e1]: hunter2x\n- textbox "Password" [ref=e2]: [hidden]\n- textbox "Code" [ref=e3]: [hidden]\n- paragraph: hunter2 is a word')
})
test('unknown and malformed messages are refused', () => {
  assert.deepEqual(parse('{"type":"pointer","event":"down","x":1,"y":2}'), { type: 'pointer', event: 'down', x: 1, y: 2 })
  for (const bad of ['', 'null', '[]', '{"type":"evaluate","text":"1"}', '{"type":"pointer","event":"down","x":"1","y":2}', '{"type":"wheel","x":1,"y":1,"dx":1e9,"dy":0}', '{"type":"go"}'])
    assert.equal(parse(bad), undefined, bad)
})
test('a search in a page keeps the lines around each match', () => {
  const text = Array.from({ length: 60 }, (_, i) => 'line ' + i).join('\n')
  assert.equal(around(text, 'LINE 30').split('\n').length, 13)
  assert.match(around(text + '\nline 3x', 'line 3'), /line 0\n[^]*…\n/)
  assert.equal(around(text, 'zebra'), 'Nothing on this page matches.')
})

test('what the owner entered is hidden in every form a page repeats it', () => {
  const pattern = traces([{ kind: 'text', value: 'Nora Keller' }, { kind: 'tel', value: '+41 79 555 01 23' }, { kind: 'email', value: 'nora@lago.test' }, { kind: 'code', value: '2468' }, { kind: 'choice', value: 'Birthday' }, { kind: 'text', value: '' }])
  for (const text of ['Hello NORA', 'Keller, N.', '0795550123', '(079) 555-01-23', 'mailto:nora@lago.test', 'Code 2468'])
    assert.match(conceal(text, pattern), /\[hidden\]/, text)
  for (const text of ['Honorary', 'Birthday', 'Room 24680', '19:00 for 2'])
    assert.equal(conceal(text, pattern), text)
  assert.equal(conceal('Nora', traces([])), 'Nora')
})
