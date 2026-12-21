// Offline check of the proposed contract. No credentials or running service.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import Ajv from 'ajv/dist/2020.js'
import formats from 'ajv-formats'

const read = name => JSON.parse(readFileSync(new URL(name, import.meta.url), 'utf8'))
const api = read('openapi.json')
const vectors = read('vectors.json')
const root = 'https://contract.invalid/v1/'
const ajv = new Ajv({ inlineRefs: false, strictTypes: false, strictRequired: false })
formats(ajv)

const docs = new Map()
for (const group of ['requests', 'responses', 'websocket']) {
  const filename = group + '.schema.json'
  const schema = read(filename)
  docs.set(group, schema.$defs)
  ajv.addSchema(schema, root + filename)
}

function compile(ref) {
  const validate = ajv.getSchema(root + ref)
  assert.ok(validate, 'Unresolved contract reference ' + ref)
  return validate
}
function validator(key) {
  const [group, name] = key.split('.')
  return compile(group + '.schema.json#/$defs/' + name)
}
for (const [group, defs] of docs) {
  for (const name of Object.keys(defs)) validator(group + '.' + name)
}

// There is one operation table. A socket reply has no method field. Its
// projection follows from the outstanding request with the matching ID.
const methods = new Map()
const operations = new Set()
for (const [path, pathItem] of Object.entries(api.paths)) {
  for (const [verb, operation] of Object.entries(pathItem)) {
    const name = operation.operationId
    assert(!operations.has(name), 'Duplicate operation ' + name)
    operations.add(name)
    const pathArgs = new Set(Array.from(path.matchAll(/\{(\w+)\}/g), m => m[1]))
    for (const param of operation.parameters ?? []) {
      if (param.in === 'path') assert(param.required && pathArgs.delete(param.name))
      if (param.schema.$ref) compile(param.schema.$ref)
    }
    assert.equal(pathArgs.size, 0, 'Unbound path parameters on ' + path)
    const result = operation.responses['200']?.content['application/json'].schema.$ref
    const body = operation.requestBody?.content['application/json'].schema.$ref
    if (body) compile(body)
    if (result) compile(result)
    const method = operation['x-websocket-method']
    if (!method) continue
    assert(!methods.has(method) && result, method)
    methods.set(method, { verb, body, result: compile(result), parameters: operation.parameters ?? [] })
  }
}
const sockets = docs.get('websocket')
const mapped = new Set()
for (const { $ref } of sockets.ClientFrame.oneOf) {
  const { method, params } = sockets[$ref.split('/').at(-1)].properties
  const op = methods.get(method.const)
  assert(op && !mapped.has(method.const), method.const)
  mapped.add(method.const)
  if (op.verb === 'post' && method.const !== 'chat.send') assert.equal(params.$ref, op.body)
  if (op.verb === 'get') {
    const shape = docs.get('requests')[params.$ref.split('/').at(-1)]
    const keys = (shape.oneOf ?? [shape]).flatMap(v => Object.keys(v.properties))
    assert.deepEqual(new Set(keys), new Set(op.parameters.map(p => p.name)), method.const)
  }
}
assert.deepEqual(mapped, new Set(methods.keys()))
const calls = new Map()
const examples = new Map()
for (const { name, schema, value, valid } of vectors) {
  const check = validator(schema)
  const accepted = check(value)
  assert.equal(accepted, valid, name + ' ' + (accepted ? 'unexpectedly accepted' : ajv.errorsText(check.errors).slice(-260)))
  if (!valid) continue
  assert(!examples.has(name), 'Duplicate fixture ' + name)
  examples.set(name, value)
  if (schema === 'websocket.ClientFrame') {
    assert(!calls.has(value.id), 'Request ID reused')
    calls.set(value.id, value.method)
  }
  if (schema === 'websocket.ServerFrame' && value.result) {
    assert(methods.get(calls.get(value.id))?.result(value.result), 'Wrong response projection for ' + name)
  }
}
assert.deepEqual(new Set(calls.values()), mapped, 'Each socket operation needs an example')
const { chatId, mode, ...send } = examples.get('chat.send').params
assert.deepEqual(send, examples.get('send after disconnect'))
const tag = methods.get('chat.send').parameters.find(p => p.name === 'If-Match')
assert(tag.required && ajv.compile(tag.schema)('"' + chatId + ':' + mode + '"'))
assert.deepEqual(examples.get('work.change').params, examples.get('snooze retry after disconnect'))

// JSON Schema validates individual frames. Verify the request-scoped
// option IDs, answer and human-readable fallback across the exchange.
const support = examples.get('workspace handshake')
assert.equal(support.contract, api.info.version)
const pending = examples.get('pending question')
assert.equal(support.presentations[pending.presentation.kind], pending.presentation.version)
assert(support.feedbackModes.includes(pending.presentation.mode))
assert(support.decisionActions.includes(examples.get('answer with note').action))
const submission = examples.get('answer with note')
const saved = examples.get('multiple answered')
assert.equal(submission.target, pending.id)
assert.equal(saved.id, pending.id)
assert.equal(saved.messageId, pending.messageId)
assert.equal(saved.topicId, pending.topicId)
assert.deepEqual(saved.presentation.options, pending.presentation.options)
assert.deepEqual(saved.presentation.selected, submission.selections)
assert.equal(saved.presentation.comment, submission.answer)
const labels = pending.presentation.options.filter(option => submission.selections.includes(option.id))
assert.deepEqual(labels.map(option => option.id), submission.selections)
assert.equal(saved.answer, labels.map(option => option.label).join(', ') + '\n' + submission.answer)
assert.equal(pending.proposal.detail, [pending.presentation.prompt,
  ...pending.presentation.options.map(option => option.id + '. ' + option.label)].join('\n'))

// A full records page advances by record ID, even with an empty messages array.
const records = read('records-more.json')
assert(methods.get('records.list').result(records))
assert(!methods.get('decisions.list').result(records))
assert.equal(records.more, true)
assert.equal(records.messages.length, 0)
assert.equal(new Set(records.records.items.map(row => row.id)).size, 20)
const variants = docs.get('requests').WorkChange.oneOf
const actions = variants.map(({ $ref }) => docs.get('requests')[$ref.split('/').at(-1)].properties.action.const)
assert.equal(new Set(actions).size, actions.length, 'Repeated work action')
console.log('PASS', operations.size, 'HTTP operations,', mapped.size, 'socket methods,', actions.length,
  'work actions,', vectors.length, 'vectors and the full records page')

