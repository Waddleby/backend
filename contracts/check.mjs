import { execFileSync } from 'node:child_process'
import { join } from 'node:path'

const cwd = join(import.meta.dirname, '..')
// CI already runs go vet. Its race suite includes the cross-architecture
// dependency checks, so they run only once.
const tests = process.argv.includes('--race-all')
  ? ['-race', '-vet=off', './...']
  : ['-run', '^TestDependencyBoundary$', './contracts']
execFileSync('go', ['test', '-count=1', ...tests], { cwd, stdio: 'inherit' })
execFileSync(process.execPath, ['contracts/verify.mjs'], { cwd, stdio: 'inherit' })
