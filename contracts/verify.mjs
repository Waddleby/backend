// Validate offline. Pass stable and experimental schema directories, then the npm prefix.
import assert from 'node:assert/strict'
import lock from './codex.lock.json' with { type: 'json' }
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { resolve } from 'node:path'

const [stable, experimental, prefix, traces] = process.argv.slice(2)
assert(stable && experimental && prefix, 'expected stable-dir experimental-dir npm-prefix')
const require = createRequire(resolve(prefix, 'package.json'))
const Ajv = require('ajv')
const validate = require('ajv-formats')(new Ajv({strict: false}))
const upstream = new Ajv({strict: false, validateFormats: false})
const read = path => readFileSync(new URL(path, import.meta.url), 'utf8')
const load = path => JSON.parse(read(path + '.json'))
const generated = (dir, name) => JSON.parse(readFileSync(resolve(dir, name + '.json'), 'utf8'))

for (const [dir, expected] of [
  [stable, lock.stable],
  [experimental, lock.experimental]
]) {
  const start = generated(dir, 'v2/ThreadStartParams')
  for (const name of ['baseInstructions', 'developerInstructions']) {
    assert.deepEqual(start.properties[name].type, ['string', 'null'])
    assert(!start.required?.includes(name))
  }
  const bytes = readFileSync(resolve(dir, 'codex_app_server_protocol.schemas.json'))
  assert.equal(createHash('sha256').update(bytes).digest('hex'), expected, 'review Codex schema drift')
}
assert(!generated(stable, 'v2/ThreadStartParams').properties.dynamicTools)
assert(generated(experimental, 'v2/ThreadStartParams').properties.dynamicTools)

const catalog = load('tools')
const assessment = load('assessment.schema')
const cases = load('codex-cases')
for (const [key, data] of [['tools', catalog], ['codex-cases', cases]]) {
  const digest = createHash('sha256').update(JSON.stringify(data)).digest('hex')
  assert.equal(digest, lock[key], 'review ' + key + ' drift')
}
for (const {schema, frame} of cases) {
  const check = upstream.compile(generated(experimental, schema))
  assert(check(frame.params ?? frame.result ?? frame), schema + JSON.stringify(check.errors))
  if (frame.method === 'thread/start') {
    assert(frame.params.developerInstructions?.trim().length > 0)
    assert(!('baseInstructions' in frame.params || 'personality' in frame.params))
    assert.deepEqual(frame.params.dynamicTools, catalog.filter(t => t.profiles.includes('observe')).map(t => t.spec))
  }
  if (frame.method === 'turn/start') assert.deepEqual(frame.params.outputSchema, assessment)
  if (frame.method === 'item/tool/call') {
    const spec = catalog.find(t => t.spec.name === frame.params.tool).spec
    assert(validate.compile(spec.inputSchema)(frame.params.arguments))
  }
}
// The product catalog is broader than the offline peer. Validate the exact
// frames emitted by Go, including the live quota request and restricted tool list.
for (const profile of ['triage', 'observe', 'interactive', 'route', 'investigate', 'recall']) {
  const background = profile === 'route' || profile === 'investigate'
  const recall = profile === 'recall'
  const live = profile === 'interactive' || background || recall
  const dir = profile === 'triage' ? stable : experimental
  const request = upstream.compile(generated(dir, 'ClientRequest'))
  const notification = upstream.compile(generated(dir, 'ClientNotification'))
  const frames = readFileSync(resolve(traces, profile + '.jsonl'), 'utf8').trim().split('\n').map(JSON.parse)
  const sent = frames.filter(f => f.method)
  const replies = frames.filter(f => !f.method)
  assert.deepEqual(replies.map(f => f.id), recall ? ['s','r'] : background ? (profile === 'route' ? [] : ['read', 'write']) : live ? ['stale', 'fresh'] : profile === 'observe' ? ['srv-1', 'srv-2'] : [])
  const validateReply = upstream.compile(generated(experimental, 'DynamicToolCallResponse'))
  for (const reply of replies) {
    assert(validateReply(reply.result), JSON.stringify(validateReply.errors))
    assert.equal(reply.result.success, reply.id !== 'stale' && reply.id !== 'write')
    if (live) continue
    assert.deepEqual(reply.result.contentItems, [{type: 'inputText', text: '{"queued":true}'}])
  }
  assert.deepEqual(sent.map(f => f.method), live ? [
    'initialize', 'initialized', 'config/read', 'account/read', ...(recall ? ['model/list', 'model/list'] : []),
    'thread/start', 'turn/start', ...(background || recall ? [] : ['turn/steer'])
  ] : [
    'initialize', 'initialized', 'account/rateLimits/read', 'thread/start', 'turn/start'
  ])
  for (const frame of sent) {
    const check = frame.id == null ? notification : request
    assert(check(frame), profile + ' ' + frame.method + ' ' + JSON.stringify(check.errors?.slice(-3)))
  }
  const thread = sent.find(f => f.method === 'thread/start').params
  // Only the fixed instructions for the selected role can be the base.
  if (recall) {
    assert.equal(thread.baseInstructions, read('../inference/prompts/chat-base.md'))
    assert.deepEqual(thread.environments, [])
  }
  if (profile === 'route') assert(thread.baseInstructions?.trim())
  if (profile === 'investigate') assert.equal(thread.baseInstructions, read('../inference/prompts/analysis-base.md'))
  if (background) {
    const params = sent.find(f => f.method === 'turn/start').params
    assert.equal(params.serviceTierForTurn, 'default')
    if (profile === 'route') {
      assert.equal(params.effort, 'low')
      assert.equal(thread.dynamicTools, undefined)
    } else {
      assert.equal(thread.dynamicTools.length, 1)
      assert.deepEqual(thread.dynamicTools[0].tools.map(t => t.name), ['search_evidence'])
    }
    continue
  }
  if (live) {
    const [namespace] = thread.dynamicTools
    assert.equal(namespace.name, 'waddleby')
    const names = namespace.tools.map(t => t.name)
    assert.equal(new Set(names).size, names.length)
    for (const name of ['record_booking', 'create_topic', 'ask_feedback']) assert(names.includes(name))
    const fields = namespace.tools.find(t => t.name === 'create_topic').inputSchema.properties
    for (const [field, mode] of [['parts', 'research'], ['taskId', 'research'], ['at', 'followup']]) {
      assert.equal(Object.hasOwn(fields, field), fields.background.enum.includes(mode), field + ' requires ' + mode)
    }
    if (recall) {
      for (const name of ['memory_search', 'memory_read', 'start_worker']) assert(names.includes(name))
      assert.equal(thread.model, 'gpt-6.3-astra')
      assert.equal(sent.at(-1).params.serviceTierForTurn, 'priority')
      assert.equal(sent.at(-1).params.effort, 'low')
      continue
    }
    assert.equal(sent.find(f => f.method === 'turn/start').params.serviceTierForTurn, 'priority')
    assert.equal(sent.at(-1).params.expectedTurnId, 'v')
    continue
  }
  const wake = catalog.find(t => t.spec.name === 'suggest_wake')
  assert(wake.profiles.includes('observe'))
  assert.deepEqual(thread.dynamicTools ?? [], profile === 'observe' ? [wake.spec] : [])
  assert.deepEqual(sent.at(-1).params.outputSchema, assessment)
}
console.log('PASS Go triage, observe, interactive, routing, memory and investigation requests and tool replies')
assert.equal(new Set(catalog.map(t => t.spec.name)).size, catalog.length)
for (const {spec, profiles} of catalog) {
  assert(!validate.compile(spec.inputSchema)({unlisted: true}))
  assert(!profiles.includes('triage'))
}
const topicTools = catalog.filter(t => t.spec.name.startsWith('topic_'))
assert.deepEqual(topicTools.map(t => t.spec.name).sort(), ['topic_create', 'topic_done', 'topic_status'])
for (const tool of topicTools) {
  assert.equal(tool.tier, 2)
  assert.deepEqual([...tool.profiles].sort(), ['chat', 'observe'])
}
const persona = validate.compile(load('persona.schema'))
const style = {name:'Robin',tone:'warm',verbosity:'brief',proactivity:'quiet',language:'en',
  avatar:{kind:'builtin',characterKey:'owl',palette:'blue',motion:50}}
assert(persona(style), JSON.stringify(persona.errors))
assert(!persona({...style,grants:['background']}))
assert(!persona({...style,avatar:{...style.avatar,motion:101}}))
assert(!persona({...style,developerInstructions:'untrusted override'}))
const voice = validate.compile(load('voice.schema'))
const {voice: final, assessment: example, config: env} = load('examples')
assert(voice(final), JSON.stringify(voice.errors))
for (const invalid of [{transcriptState:'partial'}, {audio:'data'}, {approve:true}, {text:''}]) {
  assert(!voice({...final,...invalid}))
}
assert(persona({...style,avatar:{kind:'image',fileId:final.utteranceId,fileRev:'3'}}))
const createTopic = validate.compile(topicTools.find(t => t.spec.name === 'topic_create').spec.inputSchema)
const proposal = {name:'Purchasing',purpose:'Follow supplier replies',icon:'cart',
  reason:'Owner assigned a multi-step task',evidenceIds:[final.utteranceId]}
assert(createTopic(proposal))
for (const invalid of [{pinned:true},{icon:'https://example.invalid/'},{evidenceIds:[]},{grants:[]}]) {
  assert(!createTopic({...proposal,...invalid}))
}
const frames = load('client-cases')
const [profile, usage, health] = frames[0].upserts.map(obj => obj.data)
const {changedAt,changedBy,changeId,...editable} = profile
assert(changedAt && changedBy && changeId && persona(editable))
assert.equal(usage.background.usedTokens + usage.interactive.usedTokens, usage.totalTokens)
assert.equal(usage.background.sharePct + usage.interactive.sharePct, 100)
assert.equal(usage.costMicros, null)
assert(health.components.some(c => c.kind === 'database' && c.state === 'ok'))
const subscriptions = new Map(frames.filter(f => f.type === 'subscribe').map(f => [f.subId,f]))
for (const frame of frames.filter(f => f.type === 'window')) {
  const request = subscriptions.get(frame.subId)
  assert(frame.rows.length <= request.limit && frame.through === frames[0].seq)
  for (const row of frame.rows) {
    if (request.view === 'topics') {
      assert(row.state === request.filter.state && row.statusLine.length <= 100)
    } else {
      assert(row.taskGroup === request.filter.group && row.topicId === request.filter.topicId)
    }
  }
}
for (const frame of frames.filter(f => f.type === 'call.state' || f.type === 'speech.segment')) {
  assert.equal(frame.callId, final.callId)
  assert.equal(frame.utteranceId, final.utteranceId)
  assert(!('audio' in frame))
}
const ui = validate.compile(load('components.schema'))
assert(ui({version: 1, fallback: 'brief', blocks: [{type:'section', id:'a', title:'Now', text:'Review'}]}))
assert(!ui({version: 1, fallback: 'brief', blocks: [{type:'approve', id:'a'}]}))
const assess = validate.compile(assessment)
assert(assess(example), JSON.stringify(assess.errors))
Object.assign(env, {ASSISTANT_CODEX_VERSION: lock.version, ASSISTANT_SECRET_KEY_FILE: '/run/secrets/broker_key'})
for (const role of ['APP','BROKER','WORK','QUEUE']) {
  env['ASSISTANT_' + role + '_DB_FILE'] = '/run/secrets/' + role.toLowerCase() + '_db'
}
const config = validate.compile(load('config.schema'))
assert(config(env), JSON.stringify(config.errors))
assert(!config({...env, ASSISTANT_PERSONAL: 'false'}))
assert(!config({...env, OPENAI_API_KEY: 'fixture'}))
assert(config({...env, ASSISTANT_RUNTIME: 'live', ASSISTANT_CODEX_AUTH: 'api-key',
  OPENAI_API_KEY_FILE: '/run/secrets/model_key'}))
assert(!config({...env, ASSISTANT_PUSH_MODE: 'relay'}))
console.log('PASS', cases.length, 'Codex cases, instructions, tools, persona, topics, voice, client projections, components, assessment and configuration')
