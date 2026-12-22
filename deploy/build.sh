#!/bin/sh
# Compile the service binaries for GOOS and GOARCH, with their licenses, into
# an image root. The Dockerfile and the main image workflow both use this, so
# the same commit gives the same files in either place.
set -eu
dest=${1:?output directory}
export CGO_ENABLED=0
mkdir -p "$dest/bin"
sh deploy/licenses.sh "$dest/usr/share/doc/waddleby"
go build -mod=readonly -buildvcs=false -trimpath \
    -ldflags="-s -w -X waddleby.local/waddleby/contracts.Version=${VERSION:-dev} -X waddleby.local/waddleby/cmd.commit=${COMMIT:-} -X waddleby.local/waddleby/cmd.date=${BUILD_DATE:-}" \
    -o "$dest/bin/" ./cmd/waddleby ./cmd/fixture-peer ./cmd/assistant
# Unchanged files keep the same layer digest, so registries and hosts reuse it.
chmod -R u=rwX,go=rX "$dest"
find "$dest" -exec touch -h -t 197001010000.00 {} +
