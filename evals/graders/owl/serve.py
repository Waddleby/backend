"""Grades Owl's memory work. One JSON line in, one list of mistakes out."""
import json, sys
import grade
for line in sys.stdin:
    q = json.loads(line); name = q["case"]["id"].removeprefix("owl-")
    r = grade.score(name, q["part"].get("reply", ""), q["effect"])
    # A must-pass case rules a model out only for a serious mistake.
    levels = ("serious",) if grade.C[name]["must"] else ("serious", "major")
    print(json.dumps([level + ": " + text for level in levels for text in r[level]], ensure_ascii=False), flush=True)
