#!/bin/sh
# Tests the browser service against a real Chromium, without internet access.
# BROWSER=chrome uses Google Chrome instead. BROWSER_IMAGE and CONTROL_IMAGE test
# finished images without a build.
# Disposable containers with their own names. Set KEEP=1 to look at the logs.
# Needs the packages: pnpm install --frozen-lockfile --ignore-scripts
set -eu
cd "$(dirname "$0")/../../.."
name="wbbrowser$$"
tmp="$(mktemp -d)"
cleanup() {
    test -n "${KEEP:-}" || docker rm -f "$name-chrome" "$name-browser" "$name-site" >/dev/null 2>&1 || true
    test -n "${KEEP:-}" || docker network rm "$name" >/dev/null 2>&1 || true
    rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
finished() { docker pull -q "$1" >/dev/null && docker tag "$1" "$2"; }
if [ -n "${BROWSER_IMAGE:-}" ]; then finished "$BROWSER_IMAGE" waddleby-browser:local
else docker build -q -f browser/chrome/Dockerfile --build-arg BROWSER="${BROWSER:-chromium}" -t waddleby-browser:local . >/dev/null & fi
if [ -n "${CONTROL_IMAGE:-}" ]; then finished "$CONTROL_IMAGE" waddleby-browser-control:local
else docker build -q -f browser/service/Dockerfile -t waddleby-browser-control:local . >/dev/null & fi
wait
for key in browser_token chrome_token; do openssl rand -hex 32 >"$tmp/$key"; done
chmod 755 "$tmp"; chmod 444 "$tmp"/*
docker network create --internal "$name" >/dev/null
common="--network $name --read-only --cap-drop ALL --security-opt no-new-privileges:true -v $tmp:/run/secrets:ro"
docker run -d --name "$name-site" --network "$name" --network-alias browser-proxy -v "$PWD/browser/service/test:/test:ro" -v "$PWD/browser/demo:/demo:ro" node:26-trixie-slim node /test/site.ts >/dev/null
docker run -d --name "$name-chrome" $common --network-alias browser --security-opt seccomp=deploy/browser/seccomp.json \
    --memory 2g --cpus 2 --shm-size 1g --tmpfs /tmp:rw,mode=1777 --tmpfs /profile:rw,uid=10001,gid=10001 waddleby-browser:local >/dev/null
docker run -d --name "$name-browser" $common --network-alias browser-control --tmpfs /tmp:rw,mode=1777 --memory 512m -e WADDLEBY_BROWSER_AGENT=true waddleby-browser-control:local >/dev/null
for _ in $(seq 1 50); do docker exec "$name-browser" node -e "fetch('http://127.0.0.1:9400/healthz').then(()=>process.exit(0),()=>process.exit(1))" && break; sleep 0.2; done
docker exec "$name-site" node -e "const go=n=>fetch('http://127.0.0.1:3128/').catch(()=>n&&setTimeout(go,200,n-1));go(50)"
status=0
# One test after the other takes over two minutes on a GitHub runner.
timeout 300 docker run --rm $common -v "$PWD/browser/service:/app:ro" -w /app node:26-trixie-slim node --test --test-force-exit --test-timeout=30000 ${ONLY:+--test-name-pattern="$ONLY"} test/live.ts || status=$?
if [ "$status" != 0 ]; then docker logs "$name-browser" 2>&1 | tail -20; docker logs "$name-chrome" 2>&1 | tail -20; docker logs "$name-site" 2>&1 | tail -20; fi
exit "$status"
