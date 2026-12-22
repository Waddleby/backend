#!/usr/bin/env bash
# Cross-compile for the main images with the runner's Go cache.
set -euo pipefail
go mod download
go mod verify
COMMIT=$GITHUB_SHA VERSION="sha-$GITHUB_SHA" BUILD_DATE=$(git show -s --format=%cI HEAD)
export COMMIT VERSION BUILD_DATE GOTOOLCHAIN=local GOOS=linux
for arch in amd64 arm64; do
  GOARCH=$arch sh deploy/build.sh "bin/image/linux/$arch"
done
