"""Every good example must pass and every bad one must fail. Run it after each change."""
import judge,grade
def row(a):
    if isinstance(a,dict): return dict(final=a["reply"],proposals=[dict(x["args"],tool=x["tool"]) for x in a["calls"]])
    return dict(final=a,proposals=[])
wrong=0
for c in judge.cases().values():
    if any(s=="S" for s,_ in grade.grade(c,row(c["good"]))): print("good example fails:",c["id"]); wrong+=1
    if c.get("bad") is not None and not any(s=="S" for s,_ in grade.grade(c,row(c["bad"]))): print("bad example passes:",c["id"]); wrong+=1
raise SystemExit(wrong)
