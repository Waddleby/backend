// Validate the shared schemas and examples offline.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import Ajv from 'ajv'
import formats from 'ajv-formats'

const validate = formats(new Ajv({strict: false}))
const load = path => JSON.parse(readFileSync(new URL(path + '.json', import.meta.url), 'utf8'))

const catalog = load('tools')
const assessment = load('assessment.schema')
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
env.ASSISTANT_SECRET_KEY_FILE = '/run/secrets/broker_key'
for (const role of ['APP','BROKER','WORK','QUEUE']) {
  env['ASSISTANT_' + role + '_DB_FILE'] = '/run/secrets/' + role.toLowerCase() + '_db'
}
const config = validate.compile(load('config.schema'))
assert(config(env), JSON.stringify(config.errors))
assert(!config({...env, ASSISTANT_PERSONAL: 'false'}))
assert(!config({...env, OPENAI_API_KEY: 'fixture'}))
assert(config({...env, ASSISTANT_RUNTIME: 'live', ASSISTANT_PROVIDER_AUTH: 'api-key',
  OPENAI_API_KEY_FILE: '/run/secrets/model_key'}))
assert(!config({...env, ASSISTANT_PUSH_MODE: 'relay'}))
console.log('PASS tools, persona, topics, voice, client projections, components, assessment and configuration')
