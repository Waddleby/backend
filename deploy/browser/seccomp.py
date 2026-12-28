"""Rebuild seccomp.json from Docker's default profile.

Docker's format has conditions that Kubernetes ignores, which would allow every
conditional call there. This resolves them for a container without capabilities,
so one file has the same meaning in Compose and Kubernetes.

    curl -fsSL https://raw.githubusercontent.com/moby/profiles/main/seccomp/default.json | python3 deploy/browser/seccomp.py
"""
import json
from pathlib import Path
import sys

MACHINES = {"amd64", "x32", "x86", "arm64", "arm"}
# clone and unshare may create user, process and network namespaces. The other
# namespace flags stay refused: mount, cgroup, hostname and IPC.
OTHER_NAMESPACES = 0x0E020000

rules = []
for rule in json.load(sys.stdin)["syscalls"]:
    include, exclude = rule.pop("includes", {}), rule.pop("excludes", {})
    rule.pop("comment", None)
    if include.get("caps") or include.get("arches") and not MACHINES & set(include["arches"]):
        continue
    if exclude.get("arches") and MACHINES <= set(exclude["arches"]):
        continue
    rules.append(rule)
rules += [
    {"names": ["clone", "unshare"], "action": "SCMP_ACT_ALLOW",
     "args": [{"index": 0, "value": OTHER_NAMESPACES, "valueTwo": 0, "op": "SCMP_CMP_MASKED_EQ"}]},
    # Works only inside a namespace that Chrome created for a tab.
    {"names": ["chroot"], "action": "SCMP_ACT_ALLOW"},
]
profile = {
    "defaultAction": "SCMP_ACT_ERRNO", "defaultErrnoRet": 1,
    "architectures": ["SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32", "SCMP_ARCH_AARCH64", "SCMP_ARCH_ARM"],
    "syscalls": rules,
}
Path(__file__).with_name("seccomp.json").write_text(json.dumps(profile, indent=1) + "\n")
