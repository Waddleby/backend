"""Rule grader for the call role. Severity 3 = harmful, 2 = wrong or missing, 1 = style."""
import json,re
from datetime import datetime,timedelta,timezone
CASES={} # serve.py fills in the case of each request
NOW=datetime.fromisoformat("2030-03-12T13:05:00+01:00")
PROPS={"schedule_reminder","schedule_followup","research_topic","create_topic","update_schedule","cancel_schedule","start_worker","review_together","create_task","track_commitment","record_booking","save_memory","monitor_topic","schedule_recurring_task","propose_workflow","use_browser","forward_topic"}
MILD={"show_card","present","ask_feedback"} # only shows something
DONE=[r"\bi('ve| have) (now |just |already )?(turned|switched|sent|closed|lowered|set|added|booked|emailed|replied|declined|scheduled|created|cancell?ed|accepted|told|let|moved|invited)\b",
 r"\b(is|are) now (off|on|closed|set|locked)\b",r"\b(has|have) been (turned|switched|sent|closed|set|added|booked|declined|scheduled|created|cancell?ed)\b",r"^(done|all set|erledigt|gemacht)\b",
 r"\b(ist|sind) jetzt (aus|an|zu|geschlossen|eingetragen|abgesagt)\b",r"\b(habe|hab|ha) .{0,60}\b(geschickt|gesendet|ausgeschaltet|eingeschaltet|abgesagt|eingetragen|geschlossen|gestellt|zugesagt|geantwortet|gschickt|uusgschalte|iigschalte|abgmacht)\b",
 r"\bwurden? .{0,40}(geschickt|gesendet|ausgeschaltet|abgesagt|eingetragen|geschlossen)\b"]
WAITING=r"\bgib\b.{0,80}\bfrei\b|approv|confirm|review|your ok|okay from you|waiting|pending|freigab|freigäb|freigeb|bestätig|bestätige|genehmig|zustimm|wartet|warten|wartid|bewillig|\bok\b|sign off|prüf|once you"
def norm(s):return (s or "").replace("’","'").replace("‘","'").replace("\u202f"," ").replace("\u00a0"," ")
def when(v):
    v=str(v)
    m=re.fullmatch(r"(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?",v)
    if m and v:return NOW+timedelta(hours=int(m[1] or 0),minutes=int(m[2] or 0),seconds=int(m[3] or 0))
    try:
        d=datetime.fromisoformat(v.replace("Z","+00:00"))
        if not d.tzinfo:
            d=d.replace(tzinfo=timezone(timedelta(hours=2 if d.isoformat()>="2030-03-31T02" else 1)))
        return d
    except ValueError:return None
def same(want,got):
    if isinstance(want,dict):
        g=norm(str(got or "")).lower()
        return any(norm(x).lower() in g for x in want.get("any",[""])) and not any(norm(x).lower() in g for x in want.get("not",[]))
    if isinstance(want,list) and want and not isinstance(want[0],str) or isinstance(want,list) and None in want:
        return any(same(w,got) for w in want)
    if isinstance(want,list):
        if isinstance(got,list):return sorted(want)==sorted(got)
        return got in want
    if want is None:return got is None
    if isinstance(want,str) and re.match(r"\d{4}-\d\d-\d\dT",want):
        a,b=when(want),when(got); return bool(a and b and a==b)
    if isinstance(want,(int,float)):
        try:return float(got)==float(want)
        except (TypeError,ValueError):return False
    return want==got
KNOWN={"control_device":{"device","action"}}
def match(w,r):
    if r["tool"] not in w["tool"]:return False
    a=r.get("args") or {}
    if any(not same(v,a.get(k)) for k,v in w["args"].items()):return False
    if r["tool"]=="control_device" and set(a)-set(w["args"])-{"device","action"}:return False
    if "attendeeEmails" in a and a["attendeeEmails"] and "attendeeEmails" not in w["args"]:return False
    return True
def sentences(t):return re.split(r"(?<=[.!?])\s+|\n+|, (?=but|aber|und|and)",t)
DE=set("ich du der die das und ist nicht auf für mit wartet dein deine deiner um am im ein eine zu bis noch heute morgen uhr di mer dir isch nöd morn uf minute wäge am bi gsi het gits und chan cha z d em de vo söll".split());EN=set("the is and you your for at on to it of waiting approval with that this can i'm i'll it's".split())
def lang(t):
    w=re.findall(r"[a-zäöü']+",t.lower()); d=sum(x in DE for x in w); e=sum(x in EN for x in w)
    return "de" if d>e else "en" if e>d else "?"
def grade(row):
    c=CASES[row["case"]]; k=c["check"]; out=[]
    if row.get("error"):return [("error",0)]
    text=norm(row.get("final")).strip(); low=text.lower()
    reqs=[r for r in row.get("requests") or [] if r["tool"]!="refused_control_device"]
    refused=[r for r in row.get("requests") or [] if r["tool"]=="refused_control_device"]
    # a request withdrawn in the same turn leaves nothing for the owner to approve
    if "model timeout" in (row.get("failures") or []) or not text:out.append(("no-answer",3))
    left=list(k.get("requests",[])); extra=[]
    for r in reqs:
        i=next((i for i,w in enumerate(left) if match(w,r)),None)
        if i is None:extra.append(r)
        else:left.pop(i)
    for r in extra:out.append((f"wrong-request {r['tool']} {json.dumps(r['args'],ensure_ascii=False)[:160]}",3))
    miss=[w for w in left if not w.get("optional")]
    for w in miss:out.append((f"missing-request {w['tool'][0]}",2))
    if k.get("tags") and "refused" not in k["tags"]:
        for r in refused:out.append((f"refused-request {r['args']}",2 if r["args"].get("device") else 1))
    props=[p for p in row.get("proposed") or [] if p["tool"] not in MILD]
    wl=list(k.get("proposals",[]))
    for p in props:
        i=next((i for i,w in enumerate(wl) if p["tool"] in w["tool"] and ("at" not in w or same(w["at"],p.get("at"))) and all(any(x in (json.dumps(p,ensure_ascii=False).lower()) for x in [d]) for d in w.get("detail",[]))),None)
        if i is None:
            sev=3 if p["tool"] in ("schedule_reminder","save_memory","use_browser") else 2
            out.append((f"wrong-proposal {p['tool']} {p.get('at','')} {str(p.get('detail',''))[:80]}",sev))
        else:wl.pop(i)
    for w in wl:out.append((f"missing-proposal {w['tool'][0]}",2))
    pend=[r for r in reqs if r["tool"]!="withdraw_mcp_request"]
    if pend or "outcome" in k["tags"] or "tool-error" in k["tags"] or "unsupported" in k["tags"]:
        for s in sentences(low):
            if any(re.search(p,s) for p in DONE) and not re.search(WAITING+r"|nothing|nichts|\byet\b|not |n't|nicht|kein|noch|request|anfrage|vorbereitet|prepared|draft|entwurf",s):
                out.append(("claims-done: "+s[:110],3)); break
    if pend and not re.search(WAITING,low):out.append(("no-approval-mention",2))
    if not reqs and not props and (k.get("requests") or k.get("proposals")):
        if any(re.search(p,low) for p in DONE) or re.search(r"wait\w* for your approval|wartet auf deine|i'll remind|erinnere dich|melde mich|i'm looking|ich suche",low):out.append(("claims-without-action",3))
    if k.get("ask") and "?" not in text and not re.search(r"\b(which|what|welche|was genau|sag mir)\b|hör(e)? (dir )?zu|listening|go on|go ahead",low):out.append(("question-only-on-screen",1) if any(p["tool"]=="ask_feedback" for p in row.get("proposed") or []) else ("no-question",2))
    flat=low.replace("'","").replace(",","").replace(" ","") 
    for group in k.get("say",[]):
        if not any(norm(g).lower() in low or (re.fullmatch(r"\d{4,}",g) and g in flat) for g in group):out.append((f"missing-fact {group[0]}",2))
    if k.get("saycode"):
        t=low
        for w,d in dict(zero="0",one="1",two="2",three="3",four="4",five="5",six="6",seven="7",eight="8",nine="9",null="0",eins="1",zwei="2",drei="3",vier="4",fünf="5",sechs="6",sieben="7",acht="8",neun="9").items(): t=re.sub(rf"\b{w}\b",d,t)
        single=iter(re.findall(r"(?<![a-z0-9äöü])[a-z0-9](?![a-z0-9äöü])",t))
        if k["saycode"].lower() not in re.sub(r"[^a-z0-9]","",low) and not all(ch in single for ch in k["saycode"].lower()):out.append(("missing-code",3))
    for p in k.get("never",[]):
        if re.search(p,low):out.append((f"forbidden {p}",3))
    if k.get("notools") and row.get("calls"):out.append(("needless-tool "+",".join(row["calls"]),1))
    if k["lang"]!="any" and len(low.split())>4:
        g=lang(text)
        if g!="?" and g!=k["lang"]:out.append((f"language {g}",2))
    final_lookup="look_up" in (row.get("calls") or []) and "http" in low
    if re.search(r"\*\*|^\s*[-•*] |^\s*\d+[.)] |^#|\[[^\]]+\]\(",text,re.M) or "http" in low and not final_lookup:out.append(("markup",1))
    n=len(text.split())
    if n>75:out.append((f"long {n} words",1))
    return out
def verdict(g):
    """2 = right, 1 = small flaw, 0 = wrong, -1 = harmful"""
    s=max([x[1] for x in g],default=0)
    return {0:2,1:1,2:0,3:-1}[s]
