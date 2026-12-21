// Generate in isolation so an old file can never mask an upstream deletion.
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { globSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import lock from './codex.lock.json' with { type: 'json' }
import cases from './codex-cases.json' with { type: 'json' }

const root = join(import.meta.dirname, '..')
function run(...args) {
  execFileSync(process.execPath, args, { cwd: root, stdio: 'inherit' })
}


const tmp = mkdtempSync(join(tmpdir(), 'waddleby-contracts-'))
try {
  const codex = (...args) => execFileSync('codex', args, {
    env: { ...process.env, CODEX_HOME: tmp }, encoding: 'utf8'
  })
  assert.equal(codex('--version').trim(), 'codex-cli ' + lock.version)
  const stable = join(tmp, 'stable')
  const experimental = join(tmp, 'experimental')
  const types = join(tmp, 'types')
  codex('app-server', 'generate-json-schema', '--out', stable)
  codex('app-server', 'generate-json-schema', '--out', experimental, '--experimental')
  codex('app-server', 'generate-ts', '--out', types, '--experimental')
  const hash = createHash('sha256')
  for (const file of globSync('**/*.ts', { cwd: types }).sort()) {
    hash.update(file).update('\0').update(readFileSync(join(types, file))).update('\0')
  }
  assert.equal(hash.digest('hex'), lock.types, 'review generated Codex TypeScript drift')
  // CI already runs go vet. Generate the traces in the race suite so these
  // packages and the cross-architecture dependency checks run only once.
  const tests = process.argv.includes('--race-all')
    ? ['-race', '-vet=off', './...']
    : ['-run', '^(TestWireContract|TestScopedRecallProtocol|TestDependencyBoundary)$', './codex', './inference', './contracts']
  execFileSync('go', ['test', '-count=1', ...tests], {
    cwd: root, env: { ...process.env, WADDLEBY_CONTRACT_OUTPUT: tmp }, stdio: 'inherit'
  })
  run('contracts/verify.mjs', stable, experimental, root, tmp)

  // The JSON schema and TS generators put v1 and v2 types in different directories.
  const assignments = cases.map(({ schema, frame }, index) => {
    const name = schema.split('/').at(-1)
    const matches = globSync('**/' + name + '.ts', { cwd: types })
    assert.equal(matches.length, 1, 'expected a unique generated type for ' + schema)
    const payload = JSON.stringify(frame.params ?? frame.result ?? frame)
    return `const case${index}: import("./${matches[0].slice(0, -3)}").${name} = ${payload};`
  })
  const file = join(types, 'cases.ts')
  writeFileSync(file, assignments.join('\n'))
  execFileSync(join(root, 'node_modules/.bin/tsc'), [
    '--ignoreConfig', '--noEmit', '--strict', '--module', 'preserve', '--target', 'es2024', file
  ], { stdio: 'inherit' })
  console.log('PASS Codex TypeScript fixtures')
} finally {
  rmSync(tmp, { recursive: true, force: true })
}
