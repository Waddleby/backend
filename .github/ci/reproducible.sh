#!/usr/bin/env bash
# Release binaries depend only on the commit and its stamps. Build twice in
# different directories, without a shared compiler cache.
set -euo pipefail
BUILD_DATE=$(git show -s --format=%cI HEAD)
export BUILD_DATE GOTOOLCHAIN=local VERSION="$GITHUB_SHA" COMMIT="$GITHUB_SHA"
go mod download
for i in 1 2; do
    src="$RUNNER_TEMP/source-$i"
    mkdir "$src"
    git archive HEAD | tar -x -C "$src"
    (cd "$src" && GOCACHE="$RUNNER_TEMP/cache-$i" sh deploy/build.sh "$RUNNER_TEMP/build-$i")
done
diff -r "$RUNNER_TEMP/build-1" "$RUNNER_TEMP/build-2"
