"""Validate authored subjects, never GitHub's synthetic merge messages."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys

subject = re.compile(
    r"(?:build|chore|ci|docs|feat|fix|perf|refactor|revert|style|test)"
    r"(?:\([a-z0-9][a-z0-9._/-]*\))?!?: \S[^\r\n]*"
)


def check(text, label):
    if not subject.fullmatch(text):
        raise SystemExit(f"{label} must use a conventional subject, e.g. fix(chat): preserve drafts")


def validate(event):
    if "merge_group" in event:
        # The queue admits a single PR at a time. Its title may have changed
        # after review, and will become the squash commit subject.
        ref = event["merge_group"]["head_ref"]
        match = re.search(r"/pr-([0-9]+)-[a-f0-9]+$", ref)
        if not match:
            raise SystemExit("Cannot resolve the queued pull request")
        path = f"repos/{os.environ['GITHUB_REPOSITORY']}/pulls/{match[1]}"
        pr = json.loads(subprocess.check_output(["gh", "api", path]))
        check(pr["title"], "Queued PR title")
        return
    pr = event["pull_request"]
    check(pr["title"], "PR title")
    changes = pr["base"]["sha"] + ".." + pr["head"]["sha"]
    records = subprocess.check_output(["git", "log", "--format=%h %s", changes], text=True)
    if not records:
        raise SystemExit("No commits to check")
    for record in records.splitlines():
        sha, _, title = record.partition(" ")
        check(title, f"Commit {sha}")


if __name__ == "__main__":
    if len(sys.argv) > 1:
        check(sys.argv[1], "Commit")
    else:
        validate(json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text()))
