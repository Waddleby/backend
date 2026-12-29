"""Grades Kite's work. One JSON line in, one list of mistakes out."""
import json, sys
import grade, judge
CASES = judge.cases()
for line in sys.stdin:
    q = json.loads(line); c = CASES[q["case"]["id"]]
    print(json.dumps([("" if level == "S" else "minor: ") + text for level, text in grade.grade(c, judge.torow(c, q["part"]))], ensure_ascii=False), flush=True)
