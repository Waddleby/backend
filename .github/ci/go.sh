#!/usr/bin/env bash
# The Go work of each CI job. The cache job on main compiles the same things,
# so a job finds the packages that a change did not touch.
set -euo pipefail
export GOTOOLCHAIN=local
case ${1:?lint, race or images} in
lint)
    go mod tidy -diff
    go mod verify
    archive=golangci-lint-2.16.0-linux-amd64
    curl --fail --silent --show-error --location --retry 3 "https://github.com/golangci/golangci-lint/releases/download/v2.16.0/$archive.tar.gz" -o "$RUNNER_TEMP/lint.tgz"
    echo "9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758  $RUNNER_TEMP/lint.tgz" | sha256sum --check
    tar -xzf "$RUNNER_TEMP/lint.tgz" -C "$RUNNER_TEMP" "$archive/golangci-lint"
    "$RUNNER_TEMP/$archive/golangci-lint" run ./...
    go fix -diff ./...
    go vet ./...
    ;;
race)
    # Vet runs with the linter. Skipping debug symbols makes linking faster.
    # Race reports still have function names and lines.
    go test -count=1 -race -vet=off -ldflags=-w "${@:2}" ./...
    ;;
images)
    # The files that the Dockerfile would compile. See deploy/compose/prebuilt.yaml.
    GOOS=linux GOARCH=amd64 sh deploy/build.sh bin/image/linux/amd64
    mkdir -p bin/test
    export CGO_ENABLED=0
    flags=(-trimpath)
    if [[ ${RACE:-0} == 1 ]]; then
        # The detector needs cgo, and the test image has no C library. These
        # flags match the race job, so its cache fits.
        export CGO_ENABLED=1
        flags=(-race -ldflags='-w -linkmode external -extldflags -static')
    fi
    go test -c "${flags[@]}" -o bin/test/database-test ./chat
    go test -c "${flags[@]}" -o bin/test/bus-test ./bus
    ;;
esac
