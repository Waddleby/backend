#!/bin/sh
# Everything that the merge queue checks. Go and Docker run side by side.
# Needs Docker, Go and Node. Uses only disposable Compose projects.
set -eu
cd "$(dirname "$0")/.."
logs=$(mktemp -d)
step() {
    name=$1
    shift
    if "$@" >"$logs/$name" 2>&1; then echo "PASS $name"; else
        tail -n 60 "$logs/$name" >&2
        echo "FAIL $name, see $logs/$name" >&2
        return 1
    fi
}
contracts() {
    npx --yes "$(node -p "require('./package.json').packageManager")" install --frozen-lockfile --ignore-scripts &&
        node contracts/client/v1/check.mjs && node contracts/verify.mjs
}
code() {
    step tidy go mod tidy -diff &&
        step lint go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run ./... &&
        step fix go fix -diff ./... &&
        step vet go vet ./... &&
        step race go test -count=1 -race -vet=off ./... &&
        step contracts contracts && step browser bash .github/ci/browser.sh
}
containers() {
    step database ./deploy/chat-test.sh && step restore ./deploy/smoke.sh && step install python3 deploy/install-test.py
}
containers &
other=$!
failed=0
code || failed=1
wait "$other" || failed=1
exit "$failed"
