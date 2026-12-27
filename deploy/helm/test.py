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
        state = {v.get("subPath") for v in spec["containers"][0]["volumeMounts"] if v["name"] == "state"}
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
        incoming = set()
        if extended and role != "migrate":
            incoming.add(("TCP", 9090))
            if role == "api":
                incoming.add(("TCP", 8080))
        assert ports(rules, "ingress") == incoming
        for rule in rules["spec"].get("ingress", []):
            peer, = rule["from"]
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


subprocess.run(["helm", "lint", "--strict", str(chart)], check=True)
check_release({})
check_release({
    "usage": {"scheduledAI": False, "connectorChecks": False, "triageMonthlyTokens": 0},
    "triage": "shadow", "voice": True, "network": {"apiHTTPS": True, "gatewayHTTPS": True, "homeAssistant": {"cidr": "192.168.1.5/32"}},
    "web": {"origin":"https://assistant.example.org","proxyNamespace":"proxy","proxyLabels":{"app":"proxy"}},
    "metrics":{"enabled":True,"namespace":"monitor","podLabels":{"app":"monitor"}},
    "push":{"topic":"example","team":"team","keyID":"id"},
    "connectors":{"apple":{"team":"team","keyID":"key","weatherService":"org.example.weather"},"homeassistant":True,"discord":True,"googleRedirectURI":"https://assistant.example.org/oauth/google/callback",
                  "meetTopic":"topic","meetSubscription":"subscription","slackRedirectURI":"https://assistant.example.org/oauth/slack/callback"}
}, True)
_, paused = render({"maintenance": True, "storage": {"content": {"existingClaim": "shared"}}})
assert not any(d["kind"] == "Job" for d in paused)
assert all(d["spec"]["replicas"] == 0 for d in paused if d["kind"] == "Deployment")
assert not any(d["metadata"]["name"] == "wb-test-content" for d in paused)
for bad in [
    {"usage":{"dailyAIRuns":8}}, {"usage":{"connectorChecks":"false"}},
    {"usage":{"scheduledAI":"false"}}, {"usage":{"triageMonthlyTokens":1000000001}},
    {"metrics":{"enabled":True,"namespace":"monitor"}},
    {"web":{"proxyNamespace":"proxy","origin":"https://assistant.example.org"}},
    {"network":{"dnsCIDR":"0.0.0.0/0"}}, {"network":{"apiHTTPS":"false"}},
    {"connectors":{"github":True},"network":{"apiHTTPS":True}},
    {"connectors":{"homeassistant":True}}, {"connectors":{"discord":True}}, {"connectors":{"t3code":True}}, {"network":{"homeAssistant":{"cidr":"192.168.0.0/16"}}},
    {"voice":True}, {"connectors":{"meetTopic":"topic"}}, {"existingSecret":""},
]:
    render(bad, invalid=True)
print("PASS default, integrated and maintenance releases, network policies, projected credentials and invalid values")
