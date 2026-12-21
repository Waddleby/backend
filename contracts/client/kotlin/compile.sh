#!/bin/sh
set -eu
cd "$(dirname "$0")"
mkdir -p build
while read -r group name version; do
 file="$name-$version.jar"
 if [ ! -s "build/$file" ]; then
  curl -fsSL --retry 2 "https://repo.maven.apache.org/maven2/$group/$name/$version/$file" -o "build/$file.tmp"
  mv "build/$file.tmp" "build/$file"
 fi
done <artifacts
(cd build && if command -v sha256sum >/dev/null; then sha256sum -c ../SHA256SUMS; else shasum -a 256 -c ../SHA256SUMS; fi)
java -cp 'build/*' org.jetbrains.kotlin.cli.jvm.K2JVMCompiler -no-stdlib -no-reflect -jvm-target 21 -classpath 'build/kotlin-stdlib-2.1.21.jar:build/json-20250107.jar' -d build/client.jar Client.kt
