// Keeps older clients working. Compares the contract with the last two releases
// of the server and reads what the last two web apps were built for.
//   - Any change raises the minor version.
//   - A removal also raises x-oldest-client, and that may never pass one of the
//     last two web apps. So replace something first and remove it two releases later.
//   - A changed "default" names the new version in "x-default-since", because an
//     older client still shows the old one. Until it asks, it gets the old one.
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'

const files = ['openapi.json', 'requests.schema.json', 'responses.schema.json', 'websocket.schema.json']
const git = (...args) => execFileSync('git', args, { encoding: 'utf8', maxBuffer: 1 << 26, stdio: ['ignore', 'pipe', 'ignore'] })
// 0.1.0 comes after 0.1.0-beta.13, which Git sorts the other way round.
const rank = (tag) => { const [, a, b, c, pre = 'z', n = 0] = tag.match(/^v(\d+)\.(\d+)\.(\d+)(?:-([a-z]+)\.(\d+))?$/) ?? []; return a && [+a, +b, +c, pre, +n] }
const later = (a, b) => { const [x, y] = [rank(a), rank(b)]; for (const i in x) if (x[i] !== y[i]) return x[i] < y[i] ? 1 : -1; return 0 }
const tags = (remote) => [...git('ls-remote', '--tags', '--refs', remote, 'v*').matchAll(/refs\/tags\/(v\S+)/g)].map((m) => m[1]).filter(rank).sort(later).slice(0, 2)
const number = (version) => { const [a, b] = version.split('.').map(Number); return a * 1e6 + b }
const now = Object.fromEntries(files.map((f) => [f, JSON.parse(readFileSync(new URL(f, import.meta.url), 'utf8'))]))
const { version, 'x-oldest-client': oldest } = now['openapi.json'].info

// What tells the alternatives of a schema apart: a reference or its fixed values, such as an action.
const label = (s) => s.$ref ?? JSON.stringify(Object.entries(s.properties ?? {}).filter(([, v]) => v?.const !== undefined).map(([k, v]) => [k, v.const]))
const upper = ['maxLength', 'maximum', 'exclusiveMaximum', 'maxItems', 'maxProperties'], lower = ['minLength', 'minimum', 'exclusiveMinimum', 'minItems', 'minProperties']

/** Lists what a client built for `a` would miss in `b`. */
function breaks(a, b, path, request, out) {
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object') return
  for (const [key, value] of Object.entries(a.properties ?? {}))
    if (value && !b.properties?.[key]) out.push(`${path}.${key} is gone`) // false forbids a property.
    else breaks(value, b.properties[key], `${path}.${key}`, request, out)
  const lost = request ? (b.required ?? []).filter((k) => !a.required?.includes(k)) : (a.required ?? []).filter((k) => !b.required?.includes(k))
  if (lost.length) out.push(`${path} ${request ? 'now requires' : 'no longer guarantees'} ${lost}`)
  if (request) {
    for (const v of a.enum ?? []) if (b.enum && !b.enum.includes(v)) out.push(`${path} no longer accepts ${v}`)
    if (!a.enum && b.enum) out.push(`${path} accepts only some values`)
    for (const k of upper) if (b[k] < (a[k] ?? Infinity)) out.push(`${path} has a lower ${k}`)
    for (const k of lower) if (b[k] > (a[k] ?? -Infinity)) out.push(`${path} has a higher ${k}`)
    if (b.pattern && a.pattern !== b.pattern) out.push(`${path} has another pattern`)
  }
  if (JSON.stringify(a.type) !== JSON.stringify(b.type) || a.$ref !== b.$ref || a.const !== b.const) out.push(`${path} has another type`)
  if (JSON.stringify(a.default) !== JSON.stringify(b.default) && b['x-default-since'] !== version) out.push(`${path} has another default without x-default-since ${version}`)
  breaks(a.items, b.items, path + '[]', request, out)
  breaks(a.additionalProperties, b.additionalProperties, path + '.*', request, out)
  for (const kind of ['oneOf', 'anyOf', 'allOf'])
    for (const [i, part] of (a[kind] ?? []).entries()) {
      const same = (b[kind] ?? []).filter((x) => label(x) === label(part)), match = same.length === 1 ? same[0] : b[kind]?.[i]
      if (!match) out.push(`${path} lost the alternative ${label(part)}`)
      else breaks(part, match, `${path}(${i})`, request, out)
    }
}
const problems = []
for (const tag of tags('origin')) {
  git('fetch', '--quiet', '--depth=1', 'origin', `refs/tags/${tag}:refs/tags/${tag}`)
  const old = Object.fromEntries(files.map((f) => [f, JSON.parse(git('show', `${tag}:contracts/client/v1/${f}`))]))
  const was = old['openapi.json'].info.version, out = []
  for (const f of files.slice(1))
    for (const [name, schema] of Object.entries(old[f].$defs))
      if (!now[f].$defs[name]) out.push(`${name} is gone`)
      else breaks(schema, now[f].$defs[name], name, f.startsWith('req'), out)
  for (const [path, item] of Object.entries(old['openapi.json'].paths))
    for (const [verb, op] of Object.entries(item)) {
      const next = now['openapi.json'].paths[path]?.[verb], body = (x) => x?.content?.['application/json']?.schema?.$ref
      if (!next) { out.push(`${verb} ${path} is gone`); continue }
      if (body(next.requestBody) !== body(op.requestBody)) out.push(`${verb} ${path} takes something else`)
      for (const [status, reply] of Object.entries(op.responses)) if (status < 300 && body(next.responses[status]) !== body(reply)) out.push(`${verb} ${path} answers something else`)
      const known = (list, p) => list?.some((q) => q.name === p.name && q.in === p.in)
      for (const p of op.parameters ?? []) if (!known(next.parameters, p)) out.push(`${verb} ${path} lost ${p.name}`)
      for (const p of next.parameters ?? []) if (p.required && !known(op.parameters, p)) out.push(`${verb} ${path} now requires ${p.name}`)
    }
  if (JSON.stringify(files.slice(1).map((f) => old[f])) !== JSON.stringify(files.slice(1).map((f) => now[f])) && number(version) <= number(was))
    problems.push(`The contract changed since ${tag}. Raise ${was}.`)
  if (out.length && number(oldest) <= number(was)) problems.push(`Clients for ${was} (${tag}) would break: ${out.slice(0, 8).join('; ')}`)
}
const web = 'https://github.com/Waddleby/app-web'
for (const tag of tags(web)) {
  git('fetch', '--quiet', '--depth=1', '--no-tags', web, `refs/tags/${tag}`)
  const built = JSON.parse(git('show', 'FETCH_HEAD:contract/openapi.json')).info.version
  if (number(oldest) > number(built)) problems.push(`Web app ${tag} was built for ${built}, but this server needs ${oldest}. It has to work with the last two.`)
}
if (problems.length) { console.error(problems.join('\n')); process.exit(1) }
console.log('PASS contract', version, 'works with clients from', oldest)
