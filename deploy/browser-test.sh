#!/usr/bin/env bash
# Opens a public page in an installed browser, on a disposable Linux host with
# Docker, kind and Helm. Builds the images, or takes those of a published release:
#   RELEASE=v0.1.0-beta.18 deploy/browser-test.sh switch|blocked|kube
# switch: a browser that was built from source with Google Chrome, then this one.
# blocked: a host that blocks Chrome's sandbox still runs everything else.
# kube: the chart with a network plugin that enforces its rules.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$PWD work=$(mktemp -d) new=$PWD
mkdir "$work/old" "$work/new"
images=(browser browser-control browser-proxy)
export COMPOSE_PROJECT_NAME=wbtest COMPOSE_FILE=compose.yaml:deploy/compose/browser.yaml
if [[ -n ${RELEASE:-} ]]; then
    gh release download "$RELEASE" --repo Waddleby/backend --dir "$work" --pattern "waddleby-$RELEASE.tar.gz" --pattern "waddleby-${RELEASE#v}.tgz"
    tar xzf "$work/waddleby-$RELEASE.tar.gz" -C "$work/new" --strip-components 1
    new=$work/new chart=$work/waddleby-${RELEASE#v}.tgz
fi
prepare() { (cd "$1" && python3 deploy/prepare.py >/dev/null); }
# within SECONDS COMMAND: runs COMMAND with the client that opens a page like an app does.
within() { "${@:2}" node --input-type=module - "$1" < "$repo/deploy/browser-test.mjs"; }

switch() {
    local before=v0.1.0-beta.16
    git fetch -q --depth 1 origin tag "$before"
    git archive "$before" | tar x -C "$work/old"
    prepare "$work/old"
    cp -Rp "$work/old/private" "$new/"
    # From source both use the same image names, so each start builds, mostly from the cache.
    local build=--build
    [[ -z ${RELEASE:-} ]] || build=--no-build
    old() { (cd "$work/old" && docker compose up -d --build --wait --no-deps browser-proxy chrome browser >/dev/null 2>&1 && within 30 docker compose exec -T browser); }
    start() { docker compose up -d "$build" --wait --no-deps "$@" "${images[@]}" >"$work/up.log" 2>&1 || { tail -5 "$work/up.log"; docker compose logs --tail 5; return 1; }; }
    cd "$new"
    echo '== after the old browser was stopped'
    old; docker compose stop >/dev/null 2>&1
    start --remove-orphans; within 20 docker compose exec -T browser-control
    echo '== while the old browser still runs'
    docker compose down >/dev/null 2>&1
    old; start; within 100 docker compose exec -T browser-control | tee "$work/said"
    grep -q 'is starting' "$work/said"
    for _ in 1 2 3; do
        echo '== after a browser that was killed'
        docker compose kill browser >/dev/null 2>&1
        start --force-recreate --remove-orphans; within 20 docker compose exec -T browser-control
    done
}

blocked() {
    local build=--build most
    [[ -z ${RELEASE:-} ]] || build=--no-build
    cd "$new"
    prepare "$new"
    most=$(sysctl -n user.max_user_namespaces)
    sudo sysctl -qw user.max_user_namespaces=0
    echo '== the browser is not healthy, and says why'
    if docker compose up -d "$build" --wait chat worker "${images[@]}" >"$work/up.log" 2>&1; then echo 'The browser is healthy although it cannot start.'; return 1; fi
    docker compose logs --no-log-prefix browser | grep -m1 'could not start its sandbox'
    echo '== everything else is healthy'
    # Compose stops waiting at the first container that failed.
    for _ in $(seq 40); do [[ $(docker compose ps --format '{{.Service}} {{.Health}}' | grep -cE '^(chat|worker) healthy$') == 2 ]] && break; sleep 2; done
    docker compose ps -a --format '{{.Service}} {{.Status}}'
    [[ $(docker compose ps --format '{{.Service}} {{.Health}}' | grep -cE '^(chat|worker) healthy$') == 2 ]]
    echo '== the host is fixed, nothing is restarted'
    sudo sysctl -qw "user.max_user_namespaces=$most"
    within 30 docker compose exec -T browser-control
    for _ in $(seq 20); do [[ $(docker compose ps browser --format '{{.Health}}') == healthy ]] && return; sleep 2; done
    return 1
}

kube() {
    local protection=kernel.apparmor_restrict_unprivileged_userns image values=()
    k() { kubectl -n wb "$@"; }
    printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nnetworking: {disableDefaultCNI: true, kubeProxyMode: none}\n' > "$work/kind.yaml"
    kind create cluster -q --config "$work/kind.yaml"
    if [[ -z ${RELEASE:-} ]]; then
        docker compose build -q "${images[@]}"
        kind load docker-image -q "${images[@]/#/wbtest-}"
        chart=deploy/helm/waddleby
        values=(--set images.pullPolicy=Never,images.chat=wbtest-browser-proxy,images.agent=none,images.web=none
            --set images.browser=wbtest-browser,images.browser-control=wbtest-browser-control)
    fi
    helm install cilium cilium --repo https://helm.cilium.io --version 1.20.6 -n kube-system \
        --set kubeProxyReplacement=true,k8sServiceHost=kind-control-plane,k8sServicePort=6443,ipam.mode=kubernetes,operator.replicas=1 >/dev/null
    kubectl wait --for=condition=Ready node --all --timeout=120s >/dev/null
    docker exec kind-control-plane mkdir -p /var/lib/kubelet/seccomp/profiles
    docker cp -q "$new/deploy/browser/seccomp.json" kind-control-plane:/var/lib/kubelet/seccomp/profiles/waddleby-chrome.json
    prepare "$new"
    kubectl create ns wb >/dev/null
    k create secret generic keys --from-file="$new/private" >/dev/null
    # Containers in kind have no AppArmor profile. Ubuntu then blocks Chrome's sandbox.
    sudo sysctl -qw $protection=1
    helm template wb "$chart" -n wb --set existingSecret=keys,browser.enabled=true,browser.storage.size=1Gi "${values[@]}" |
        python3 -c 'import sys,yaml; print(yaml.safe_dump_all(d for d in yaml.safe_load_all(sys.stdin) if d and ("browser" in d["metadata"]["name"] or d["kind"] in ("ServiceAccount", "NetworkPolicy"))))' | k apply -f - >/dev/null
    # The API, as the network rules see it.
    image=$(k get deploy -o jsonpath='{.items[*].spec.template.spec.containers[?(@.name=="browser-control")].image}')
    k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: Pod
metadata: {name: api, labels: {app.kubernetes.io/name: waddleby, app.kubernetes.io/instance: wb, app.kubernetes.io/component: api}}
spec:
  automountServiceAccountToken: false
  containers: [{name: api, image: "$image", imagePullPolicy: IfNotPresent, command: [sleep, "3600"], volumeMounts: [{name: keys, mountPath: /run/secrets}]}]
  volumes: [{name: keys, secret: {secretName: keys, items: [{key: browser_token, path: browser_token}]}}]
YAML
    local pods=(-l app.kubernetes.io/component=browser) control
    control=$(k get svc -o name | sed -n 's|service/\(.*-control\)$|\1|p')
    from_api() { within "$1" k exec -i api -- env "BROWSER=ws://$control:9400/v1/live"; }
    k wait pod/api --for=condition=Ready --timeout=120s >/dev/null
    k wait deploy -l 'app.kubernetes.io/component in (browser-control,browser-proxy)' --for=condition=Available --timeout=120s >/dev/null
    blocked() {
        echo "== a host that blocks the sandbox says so: $1"
        k delete pod "${pods[@]}" --force --grace-period=0 >/dev/null 2>&1
        for _ in $(seq 40); do k logs "${pods[@]}" --tail 5 2>/dev/null | grep -q 'could not start its sandbox' && break; sleep 2; done
        k logs "${pods[@]}" --tail 1 | grep 'could not start its sandbox'
        if k wait pod "${pods[@]}" --for=condition=Ready --timeout=15s >/dev/null 2>&1; then echo 'The pod is ready although its browser cannot start.'; return 1; fi
    }
    blocked "$protection=1"
    sudo sysctl -qw $protection=0
    # What Talos sets, and what the guide says instead.
    sudo sysctl -qw user.max_user_namespaces=0
    blocked user.max_user_namespaces=0
    sudo sysctl -qw user.max_user_namespaces=11255
    echo '== a host that allows it'
    for _ in 1 2 3; do
        # As after a node that failed: the old pod had no time to clean up.
        k delete pod "${pods[@]}" --force --grace-period=0 >/dev/null 2>&1
        k wait pod "${pods[@]}" --for=condition=Ready --timeout=120s >/dev/null
        # The cluster needs a moment to send traffic to the new pod.
        for _ in $(seq 30); do k exec "deploy/$control" -- node -e "fetch('http://${control%-control}:9333/healthz').then((r) => process.exit(r.ok ? 0 : 1), () => process.exit(1))" && break; sleep 1; done
        from_api 20
    done
    echo '== the proxy is the only way out'
    if k exec "$(k get pod "${pods[@]}" -o name)" -- curl -s -m 5 -o /dev/null http://1.1.1.1; then echo 'The browser has a way out beside its proxy.'; return 1; fi
}

part=$1
why() {
    kubectl -n wb get deploy,pods
    kubectl -n wb get events --sort-by=.lastTimestamp | tail -15
}
trap '[[ $? == 0 || $part != kube ]] || why || true' EXIT
"$part"
echo "PASS $part"
