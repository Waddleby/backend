#!/bin/sh
# Run in the build stage with the binary's GOOS, GOARCH and CGO settings.
# Use resolved modules so replacements carry their own attribution.
set -eu
dest=${1:?output directory}
mkdir -p "$dest"
cp LICENSE NOTICE "$dest/"
cp console/web/PDFJS-LICENSE.txt sandbox/*-LICENSE "$dest/"
goroot=$(go env GOROOT)
if [ ! -f "$goroot/LICENSE" ]; then goroot=$(dirname "$goroot"); fi
cp "$goroot/LICENSE" "$dest/GO-LICENSE"
go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{with .Replace}}{{.Path}}@{{.Version}} {{.Dir}}{{else}}{{.Path}}@{{.Version}} {{.Dir}}{{end}}{{end}}{{end}}' ./cmd/waddleby > "$dest/modules.tmp"
LC_ALL=C sort -u "$dest/modules.tmp" > "$dest/graph.tmp"
while read -r module dir; do
    [ -n "$module" ] || continue
    found=false
    for file in "$dir"/LICENSE "$dir"/LICENSE.* "$dir"/COPYING "$dir"/NOTICE "$dir"/NOTICE.*; do
        [ -f "$file" ] || continue
        case "$file" in */LICENSE*|*/COPYING) found=true ;; esac
        mkdir -p "$dest/modules/$module"
        cp "$file" "$dest/modules/$module/"
    done
    if [ "$found" != true ]; then
        echo "Missing license for $module" >&2
        exit 1
    fi
    echo "$module"
done < "$dest/graph.tmp" > "$dest/modules.txt"
test -s "$dest/modules.txt"
rm "$dest/modules.tmp" "$dest/graph.tmp"
