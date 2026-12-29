"""Grades spoken requests. One JSON line in, one list of mistakes out."""
import json, sys
import grade
for line in sys.stdin:
    q = json.loads(line); c, p = q["case"], q["part"]
    grade.CASES[c["id"]] = {**c, "apps": c.get("household") or {}}
    row = {"case": c["id"], "final": p.get("reply", ""), "proposed": p.get("proposals") or [], "calls": (p.get("trace") or {}).get("calls") or [],
           "requests": [{"tool": a["action"], "args": a.get("data") or {}} for a in p.get("actions") or []]}
    print(json.dumps([f"{text} [{level}]" for text, level in grade.grade(row) if level >= 2], ensure_ascii=False), flush=True)
