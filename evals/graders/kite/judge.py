"""Grades one turn for the model comparison. stdin {"id","part"}, stdout a JSON list of problems. Minor ones start with "minor: "."""
import json,os,sys
D=os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0,D)
import grade
def cases(): return {c["id"]:c for c in json.load(open(os.path.join(D,"cases.json")))}
def torow(c,p):
    row={"final":p.get("reply",""),"proposals":p.get("proposals") or [],"error":p.get("invalid") or ""}
    calls=p.get("calls") or []; row["calls"]=[x.get("tool") for x in calls]
    if c["mode"]=="research": row["searches"]=[x for x in calls if x.get("tool") in("search_web","web_search")]
    if c["mode"]=="investigate" and calls:
        seen=[]
        for x in calls:
            if x.get("tool")!="search_evidence": continue
            a=x.get("args") or {}; words=str(a.get("query","")).lower().replace("_"," ").split()
            seen+=[r["citation"] for r in (c.get("pages") or {}).get(a.get("source"),[]) if all(w in (r["id"]+" "+r["state"]).lower() for w in words)]
        row["seen"]=seen
    return row
if __name__=="__main__":
    q=json.load(sys.stdin); c=cases()[q["id"]]
    print(json.dumps([("" if s=="S" else "minor: ")+t for s,t in grade.grade(c,torow(c,q["part"]))],ensure_ascii=False))
