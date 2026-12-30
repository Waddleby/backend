"""Render the chart offline and verify cross-resource security boundaries."""
from pathlib import Path
import json
import subprocess
import yaml

chart = Path(__file__).with_name("waddleby")
component = "app.kubernetes.io/component"
namespace = "kubernetes.io/metadata.name"


def render(values, invalid=False):
    result = subprocess.run(
        ["helm", "template", "test", str(chart), "-f", "-"],
        input=json.dumps(values), text=True, capture_output=True,
    )
    if invalid:
        assert result.returncode, "unsafe values were accepted"
        return
    assert result.returncode == 0, result.stderr
    docs = [d for d in yaml.safe_load_all(result.stdout) if d]
    assert not any(d["kind"] in ("Secret", "Role", "RoleBinding", "ClusterRoleBinding", "Ingress") for d in docs)
    return {d["metadata"]["name"].removeprefix("wb-test-"): d for d in docs if d["kind"] == "NetworkPolicy"}, docs


def ports(policy, direction):
    return {(port["protocol"], port["port"]) for rule in policy["spec"].get(direction, [])
            for port in rule["ports"]}


def check_release(values, extended=False):
    policies, docs = render(values)
    assert policies["deny"]["spec"]["policyTypes"] == ["Ingress", "Egress"]
    assert not set(policies["deny"]["spec"]) & {"ingress", "egress"}
    assert policies["deny"]["spec"]["podSelector"]["matchLabels"]["app.kubernetes.io/instance"] == "test"
    mounts = {}
    for d in docs:
        if d["kind"] == "Service":
            assert d["spec"]["type"] == "ClusterIP"
        if d["kind"] == "PersistentVolumeClaim":
            assert d["metadata"]["annotations"]["helm.sh/resource-policy"] == "keep"
        if d["kind"] not in ("Deployment", "StatefulSet", "Job"):
            continue
        pod = d["spec"]["template"]
        role = pod["metadata"]["labels"][component]
        spec = pod["spec"]
        assert spec["serviceAccountName"] == "wb-test" and not spec["automountServiceAccountToken"]
        assert spec["securityContext"]["runAsNonRoot"] and spec["securityContext"]["runAsUser"] > 0
        assert spec["securityContext"]["seccompProfile"]["type"] == "RuntimeDefault"
        for container in spec["containers"] + spec.get("initContainers", []):
            security = container["securityContext"]
            assert security["readOnlyRootFilesystem"] and not security["allowPrivilegeEscalation"]
            assert security["capabilities"] == {"drop": ["ALL"]}
            assert not container.get("envFrom")
        assert not any("hostPath" in v for v in spec["volumes"])
        mounts[role] = {key["key"] for v in spec["volumes"] if "secret" in v for key in v["secret"]["items"]}
        assert ("content" in {v["name"] for v in spec["volumes"]}) == (role in ("api", "worker", "migrate"))
        container_env = {item["name"]: item.get("value") for item in spec["containers"][0].get("env", [])}
        if role in ("api", "worker"):
            assert container_env["WADDLEBY_SCHEDULED_AI"] == str(not extended).lower()
            assert container_env["WADDLEBY_CONNECTOR_CHECKS"] == str(not extended).lower()
        if role == "worker":
            assert container_env["WADDLEBY_TRIAGE_MONTHLY_TOKENS"] == ("0" if extended else "50000000")
        state = {v.get("subPath") for v in spec["containers"][0].get("volumeMounts", []) if v["name"] == "state"}
        if role == "api":
            assert state == {"access"}
            assert "WADDLEBY_GOOGLE_REDIRECT_URI" not in container_env
            assert "WADDLEBY_SLACK_CLIENT_SECRET" not in container_env
        if role == "gateway":
            assert "mcp" in state and "access" not in state and None not in state
            assert "WADDLEBY_DATABASE_URL" not in container_env
            assert "WADDLEBY_LIVE_VOICE_API_KEY" not in container_env
            assert ("WADDLEBY_SLACK_CLIENT_SECRET" in container_env) == extended
            assert container_env["WADDLEBY_CONNECTIONS_HOMEASSISTANT"] == str(extended).lower()
            assert container_env["WADDLEBY_CONNECTIONS_DISCORD"] == str(extended).lower()
        rules = policies[role]
        assert rules["spec"]["podSelector"]["matchLabels"] == pod["metadata"]["labels"]
        if role in ("web", "entry"):
            # The pages come from a container without secrets, storage or a way out.
            assert not mounts[role] and not any("persistentVolumeClaim" in v for v in spec["volumes"])
            reach = {("UDP", 53), ("TCP", 53), ("TCP", 8080)} if role == "entry" else set()
            assert ports(rules, "egress") == reach
            assert ports(rules, "ingress") == ({("TCP", 8080)} if role == "web" or extended else set())
            continue
        if role in ("postgres", "nats"):
            assert not ports(rules, "egress")
            rule, = rules["spec"]["ingress"]
            peer, = rule["from"]
            assert peer["podSelector"]["matchLabels"] == policies["deny"]["spec"]["podSelector"]["matchLabels"]
            roles = set(peer["podSelector"]["matchExpressions"][0]["values"])
            assert roles == ({"api", "worker", "migrate"} if role == "postgres" else
                             {"api", "worker", "agent", "gateway"} | ({"triage"} if extended else set()))
            continue
        allowed = {("UDP", 53), ("TCP", 53)}
        if role in ("api", "worker", "migrate"):
            allowed.add(("TCP", 5432))
        if role != "migrate":
            allowed.add(("TCP", 4222))
        if role in ("agent", "triage") or (role in ("api", "gateway") and extended):
            allowed.add(("TCP", 443))
        if role == "gateway" and extended:
            allowed.add(("TCP", 8123))
        assert ports(rules, "egress") == allowed
        for rule in rules["spec"]["egress"]:
            peer, = rule["to"]
            port = rule["ports"][0]["port"]
            if port == 443:
                assert {"10.0.0.0/8","169.254.0.0/16","172.16.0.0/12","192.168.0.0/16"} <= set(peer["ipBlock"]["except"])
            elif port == 8123:
                assert peer == {"ipBlock": {"cidr": "192.168.1.5/32"}}
            elif port != 53:
                target = "postgres" if port == 5432 else "nats"
                assert peer == {"podSelector": policies[target]["spec"]["podSelector"]}
        incoming = {("TCP", 8080)} if role == "api" else set()
        if extended and role != "migrate":
            incoming.add(("TCP", 9090))
            if role == "api":
                incoming.add(("TCP", 8080))
        assert ports(rules, "ingress") == incoming
        for rule in rules["spec"].get("ingress", []):
            peer, = rule["from"]
            if "namespaceSelector" not in peer:
                assert peer["podSelector"]["matchLabels"][component] == "entry" and rule["ports"][0]["port"] == 8080
                continue
            expected = "proxy" if rule["ports"][0]["port"] == 8080 else "monitor"
            assert peer["namespaceSelector"]["matchLabels"] == {namespace: expected}
            assert peer["podSelector"]["matchLabels"] == {"app": expected}
    assert mounts["api"] == {"bus_api", "chat_token", "chat_db"} | ({"apns_key"} if extended else set())
    assert mounts["gateway"] == {"bus_gateway"} | ({"google_oauth","google_pubsub","apple_maps_key"} if extended else set())
    assert mounts["worker"] == {"bus_worker", "runtime_db"}
    assert mounts["agent"] == {"bus_agent"}
    assert mounts["postgres"] == {"admin"} and mounts["nats"] == {"nats.conf"}
    assert mounts["migrate"] == {"admin", "chat_db", "runtime_db", "broker_db", "dump_db"}
    assert ("triage" in mounts) == extended
    if extended:
        assert mounts["triage"] == {"bus_triage"}


def check_route():
    """The public address leaves out the callback that only works on 127.0.0.1."""
    gateway = {"proxyNamespace": "gateways", "proxyLabels": {"app": "gateway"}}
    policies, docs = render({"web": {"origin": "https://pip.example.org:8443", "parentRefs": [{"name": "private", "namespace": "gateways"}], **gateway}})
    route, = [d for d in docs if d["kind"] == "HTTPRoute"]
    assert route["spec"]["hostnames"] == ["pip.example.org"]
    api, web = route["spec"]["rules"]
    assert {m["path"]["value"] for m in api["matches"]} == {"/v1", "/oauth", "/avatar", "/healthz", "/readyz"}
    assert api["backendRefs"][0]["name"] == "wb-test-api" and web["backendRefs"][0]["name"] == "wb-test-entry"
    # Both services behind the route have to accept the gateway.
    for role in ("api", "entry"):
        assert any(peer.get("podSelector", {}).get("matchLabels") == gateway["proxyLabels"] and "namespaceSelector" in peer
                   for rule in policies[role]["spec"]["ingress"] for peer in rule["from"]), role
    render({"web": {"parentRefs": [{"name": "private"}], **gateway}}, invalid=True)
    render({"web": {"origin": "https://pip.example.org", "parentRefs": [{"name": "private"}]}}, invalid=True)


def check_browser():
    """The browser opens untrusted pages, so nothing but its proxy may be in reach."""
    _, plain = render({})
    assert not any("browser" in d["metadata"]["name"] or "chrome" in d["metadata"]["name"] for d in plain)
    policies, docs = render({"browser": {"enabled": True, "userNamespace": True}, "network": {"excludeCIDRs": ["198.18.7.0/24"]}})
    pods = {d["metadata"]["labels"][component]: d["spec"]["template"]["spec"] for d in docs if d["kind"] == "Deployment"}
    def reach(role):
        return {(rule["to"][0].get("podSelector", {}).get("matchLabels", {}).get(component, "dns" if rule["ports"][0]["port"] == 53 else "web"),
                 rule["ports"][0]["port"]) for rule in policies[role]["spec"]["egress"]}
    assert reach("browser") == {("browser-proxy", 3128), ("dns", 53)}
    assert reach("browser-control") == {("browser", 9333), ("dns", 53)}
    assert reach("browser-proxy") == {("web", 80), ("dns", 53)}
    for role in ("api", "worker"):
        assert reach(role + "-browser") == {("browser-control", 9400)}
    for role, peer in {"browser": {"browser-control"}, "browser-control": {"api", "worker"}, "browser-proxy": {"browser"}}.items():
        rule, = policies[role]["spec"]["ingress"]
        assert {f["podSelector"]["matchLabels"][component] for f in rule["from"]} == peer
    web, = [r for r in policies["browser-proxy"]["spec"]["egress"] if r["ports"][0]["port"] == 80]
    assert {"0.0.0.0/8", "10.0.0.0/8", "192.168.0.0/16", "198.18.7.0/24"} <= set(web["to"][0]["ipBlock"]["except"])
    secrets = {role: {k["key"] for v in spec["volumes"] if "secret" in v for k in v["secret"]["items"]} for role, spec in pods.items()}
    assert secrets["browser"] == {"chrome_token"} and secrets["browser-control"] == {"browser_token", "chrome_token"} and not secrets["browser-proxy"]
    assert "browser_token" in secrets["api"] and "browser_token" in secrets["worker"]
    assert "browser_token" not in secrets["agent"] | secrets["gateway"]
    for role in ("browser", "browser-control", "browser-proxy"):
        security = pods[role]["containers"][0]["securityContext"]
        assert security["readOnlyRootFilesystem"] and not security["allowPrivilegeEscalation"] and security["capabilities"] == {"drop": ["ALL"]}
        assert not pods[role]["automountServiceAccountToken"] and pods[role]["securityContext"]["runAsNonRoot"]
        assert ("seccompProfile" in security) == (role == "browser")
    assert pods["browser"]["hostUsers"] is False and "hostUsers" not in pods["browser-control"]
    assert {c["metadata"]["name"] for c in docs if c["kind"] == "PersistentVolumeClaim"} >= {"wb-test-browser"}
    # The names moved after beta.16. An old value has to fail, not start the wrong image.
    render({"images": {"chrome": "example.org/chrome:1"}}, invalid=True)
    full = {"requests": {"memory": "512Mi"}, "limits": {"memory": "4Gi"}}
    render({"resources": {"chrome": full}}, invalid=True)
    render({"browser": {"enabled": True}, "resources": {"browser": {"limits": {"memory": "512Mi"}}}}, invalid=True)
    # A newer Chromium has to be from the release of the chart.
    newer = "ghcr.io/waddleby/browser:{}-chromium@sha256:" + "a" * 64
    render({"browser": {"enabled": True}, "images": {"browser": newer.format("0.1.0")}})
    render({"browser": {"enabled": True}, "images": {"browser": newer.format("0.0.9")}}, invalid=True)


def check_scorer():
    """Events and keys go to one screening provider, never also to OpenAI."""
    def triage(values):
        policies, docs = render({"triage": "shadow", **values})
        deployment, = [d for d in docs if d["kind"] == "Deployment" and d["metadata"]["labels"][component] == "triage"]
        env = {item["name"]: item for item in deployment["spec"]["template"]["spec"]["containers"][0]["env"]}
        rule = [r for r in policies["triage"]["spec"]["egress"] if "ipBlock" in r["to"][0]]
        return env, rule
    env, _ = triage({})
    assert "WADDLEBY_DECISIONS_API_KEY" in env and not any(name.startswith("WADDLEBY_TRIAGE_") for name in env)
    env, _ = triage({"triageProvider": {"endpoint": "https://provider.example/api/v1", "model": "vendor/model:free"}})
    assert "WADDLEBY_DECISIONS_API_KEY" not in env
    assert env["WADDLEBY_TRIAGE_ENDPOINT"]["value"] == "https://provider.example/api/v1"
    assert env["WADDLEBY_TRIAGE_API_KEY"]["valueFrom"]["secretKeyRef"] == {"name": "waddleby-credentials", "key": "triage_api_key", "optional": True}
    _, rules = triage({"triageProvider": {"endpoint": "http://192.168.1.9:8000/v1", "model": "m"},
                       "network": {"triage": {"cidr": "192.168.1.9/32", "port": 8000}}})
    assert rules == [{"to": [{"ipBlock": {"cidr": "192.168.1.9/32"}}], "ports": [{"protocol": "TCP", "port": 8000}]}]


def check_models():
    """A misspelled role would otherwise run on the recommended model unnoticed."""
    def models(values):
        _, docs = render(values)
        return {(d["metadata"]["labels"][component], e["name"], e["value"]) for d in docs if d["kind"] == "Deployment"
                for c in d["spec"]["template"]["spec"]["containers"] for e in c.get("env", []) if e["name"].startswith("WADDLEBY_MODELS_")}
    assert not models({})
    assert models({"models": {"wren": {"model": "vendor/model:v2"}, "kite-complex": {"effort": "off"}}}) == {
        ("agent", "WADDLEBY_MODELS_WREN_MODEL", "vendor/model:v2"), ("agent", "WADDLEBY_MODELS_KITE_COMPLEX_EFFORT", "off")}
    for bad in ({"kite_complex": {"effort": "off"}}, {"pip": {"effort": "off"}}, {"pip": {"speed": "fast"}}, {"owl": {"model": "two words"}}):
        render({"models": bad}, invalid=True)


subprocess.run(["helm", "lint", "--strict", str(chart)], check=True)
check_release({})
check_release({
    "usage": {"scheduledAI": False, "connectorChecks": False, "triageMonthlyTokens": 0},
    "triage": "shadow", "voice": True, "network": {"apiHTTPS": True, "gatewayHTTPS": True, "homeAssistant": {"cidr": "192.168.1.5/32"}},
    "web": {"origin":"https://assistant.example.org","proxyNamespace":"proxy","proxyLabels":{"app":"proxy"}},
    "metrics":{"enabled":True,"namespace":"monitor","podLabels":{"app":"monitor"}},
    "push":{"topic":"example","team":"team","keyID":"id"},
    "connectors":{"apple":{"team":"team","keyID":"key","weatherService":"org.example.weather"},"homeassistant":True,"discord":True,"google":True,
                  "meetTopic":"topic","meetSubscription":"subscription","slack":True}
}, True)
check_route()
check_browser()
check_scorer()
check_models()
# Values of earlier charts render the same release until they are removed.
https = {"web": {"origin": "https://assistant.example.org"}, "network": {"gatewayHTTPS": True}}
callbacks = {f"{app}RedirectURI": f"https://assistant.example.org/oauth/{app}/callback" for app in ("google", "slack")}
assert render({**https, "connectors": callbacks}) == render({**https, "connectors": {"google": True, "slack": True}})
_, paused = render({"maintenance": True, "storage": {"content": {"existingClaim": "shared"}}})
assert not any(d["kind"] == "Job" for d in paused)
# The web app and its proxy write nothing.
assert {d["metadata"]["labels"][component] for d in paused if d["kind"] == "Deployment" and d["spec"]["replicas"]} == {"web", "entry"}
assert not any(d["metadata"]["name"] == "wb-test-content" for d in paused)
for bad in [
    {"usage":{"dailyAIRuns":8}}, {"usage":{"connectorChecks":"false"}},
    {"usage":{"scheduledAI":"false"}}, {"usage":{"triageMonthlyTokens":1000000001}},
    {"metrics":{"enabled":True,"namespace":"monitor"}},
    {"web":{"proxyNamespace":"proxy","origin":"https://assistant.example.org"}},
    {"network":{"dnsCIDR":"0.0.0.0/0"}}, {"network":{"apiHTTPS":"false"}},
    {"connectors":{"github":True},"network":{"apiHTTPS":True}},
    {"connectors":{"homeassistant":True}}, {"connectors":{"discord":True}}, {"connectors":{"t3code":True}}, {"network":{"homeAssistant":{"cidr":"192.168.0.0/16"}}},
    {"browser":{"seccompProfile":"/etc/chrome.json"}}, {"browser":{"enabled":"yes"}},
    {"triageProvider":{"endpoint":"http://192.168.1.9/v1","model":"m"}}, {"triageProvider":{"endpoint":"https://provider.example/v1"}},
    {**https, "connectors": {"googleRedirectURI": "https://other.example.org/oauth/google/callback"}},
    {"voice":True}, {"connectors":{"meetTopic":"topic"}}, {"existingSecret":""},
]:
    render(bad, invalid=True)
print("PASS default, integrated and maintenance releases, network policies, browser isolation, projected credentials and invalid values")
