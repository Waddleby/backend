#!/usr/bin/env bash
# The service that operates Chrome. Its own tests need no browser. They cover
# what hides passwords and private fields from the agent.
set -euo pipefail
cd "$(dirname "$0")/../../browser/service"
npx --yes "$(node -p "require('./package.json').packageManager")" install --frozen-lockfile --ignore-scripts
if [[ ${1:-} == install ]]; then exit; fi
node_modules/.bin/tsc
node --test test/*.test.ts
