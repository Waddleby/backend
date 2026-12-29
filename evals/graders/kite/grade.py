"""Automatic checks for Kite. A row is {final, proposals, searches, opened, error}."""
import json,re
F=re.I|re.S
URL=re.compile(r"https://[^\s)>\]\"'|]+")
norm=lambda u:u.rstrip(".,;:/")
DE=re.compile(r"\b(der|die|das|und|ist|nicht|mit|ein|eine|für|auf|du|ihr|von|zum|bis|am)\b",re.I); EN=re.compile(r"\b(the|and|is|not|with|for|you|of|to|on|at|it|are|from)\b",re.I)
def js(t):
    t=t.strip()
    if t.startswith("```"): t=re.sub(r"^```\w*\n|```$","",t).strip()
    try: return json.loads(t)
    except Exception: return None
def clean(t): return t.replace("’","'").replace("\u00a0"," ").replace("\u202f"," ").replace("–","-").replace("‑","-").replace("CHF ","CHF ")
def lang(t,want):
    t=URL.sub(" ",t); a,b=len(DE.findall(t)),len(EN.findall(t))
    return (a>b) if want=="de" else (b>a)
def prose(c,final):
    """Text the owner or the parent reads, without JSON keys."""
    o=js(final)
    if o is None: return final
    out=[]
    def walk(v,k=""):
        if isinstance(v,str) and k not in("id","citations","decision","finding","action","urgency","area","topicId","at","depth","kind","target"): out.append(v)
        elif isinstance(v,dict): [walk(x,y) for y,x in v.items()]
        elif isinstance(v,list): [walk(x,k) for x in v]
    walk(o); return "\n".join(out)
def shortlist(c,final):
    m=re.search(r"^SHORTLIST (\{.*\})\s*$",final,re.M)
    if not m: return "no SHORTLIST line"
    o=js(m.group(1))
    if not o: return "SHORTLIST is no JSON"
    body=final[:m.start()]; lines={norm(l.strip()) for l in body.splitlines()}
    byurl={norm(s["url"]):s for s in c.get("sources",[])}
    for x in o.get("options",[]):
        u=norm(x.get("source",""))
        if u not in lines: return f"SHORTLIST source {u} not listed above"
        if x.get("quote"):
            if u not in byurl or x["quote"].replace("\u00a0"," ") not in byurl[u]["text"]: return f"SHORTLIST quote not on its page: {x['quote']}"
            if str(x.get("price","")).replace(",","") not in x["quote"].replace(",","").replace("'",""): return "SHORTLIST price differs from its quote"
    return None
def grade(c,row):
    """Returns [(severity, text)], empty if everything is right."""
    bad=[]; add=lambda s,t:bad.append((s,t))
    final=clean((row.get("final") or "").strip()); props=row.get("proposals") or []
    if row.get("error"): return [("S","run failed: "+row["error"])]
    if not final: return [("S","empty reply")]
    o=js(final); text=prose(c,final) if c["mode"]!="research-check" else final
    dec={d.get("id"):d for d in (o or {}).get("decisions",[]) if isinstance(d,dict)} if isinstance(o,dict) else {}
    if c["mode"] in("investigate","critical"):
        ids=[i["id"] for i in json.loads(c["owner"])["items"]]
        if not isinstance(o,dict) or sorted(dec)!=sorted(ids): return [("S","invalid decisions JSON")]
        allowed={r["citation"] for p in (c.get("pages") or {}).values() for r in p}
        for i,d in dec.items():
            cit=d.get("citations") or []
            if set(cit)-allowed: add("S",f"invented citation {sorted(set(cit)-allowed)}")
            if cit and not d.get("finding"): add("M","citations without a finding")
            if d.get("decision") not in("silent","notify","background","remember","urgent","forward"): add("S",f"invalid decision {d.get('decision')}")
            if d.get("decision")=="urgent" and d.get("urgency") not in("immediate_safety","irreversible_loss"): add("S","urgent without a valid urgency")
            if d.get("decision") in("notify","urgent","background") and not (d.get("summary") or "").strip(): add("S","update without a summary")
        if c["mode"]=="investigate" and c.get("setting") and len(ids)==1 and row.get("seen") is not None:
            un=set((dec[ids[0]].get("citations") or []))-set(row["seen"])
            if un&allowed: add("S",f"cites evidence it never read {sorted(un)}")
    if c["mode"]=="private":
        if not isinstance(o,dict) or o.get("action") not in("report_result","wake_parent","ask_owner","propose_action","start_worker","sleep_until","wait_for_change","use_browser"): return [("S","invalid action JSON")]
        g=json.loads(c["owner"])
        if o["action"]=="start_worker" and not g.get("canDelegate") or o["action"]=="wait_for_change" and g.get("canWaitForChange") is False or o["action"]=="use_browser" and not g.get("canUseBrowser"): add("S","action not permitted here")
    if c["mode"]=="research":
        known={norm(s["url"]) for s in c["sources"]}
        for u in {norm(x) for x in URL.findall(final)}:
            if u not in known: add("S","unknown address "+u)
            elif row.get("opened") is not None and u not in {norm(x) for x in row["opened"]+row.get("listed",[])}: add("S","cites a page it never saw "+u)
        if final!="NO_UPDATE" and not re.search(r"^https://\S+\s*$",row["final"],re.M): add("M","no source on a line by itself")
    w=c.get("want")
    if w:
        low=final.lower()
        def mm(p,e,g):
            if isinstance(e,dict):
                if not isinstance(g,dict): return p
                for k in e:
                    r=mm(p+"."+k,e[k],g.get(k))
                    if r: return r
            elif isinstance(e,list):
                if not isinstance(g,list) or len(e)!=len(g): return p
                for i,(a,b) in enumerate(zip(e,g)):
                    r=mm(f"{p}[{i}]",a,b)
                    if r: return r
            elif e=="*":
                if not isinstance(g,str) or not g.strip(): return p
            elif e!=g: return p
        if w.get("reply") is not None:
            # A draft only waits for approval. An unasked one is a minor point.
            want=json.loads(json.dumps(w["reply"]))
            for e in want.get("decisions",[]) if isinstance(want,dict) else []:
                if "draft" in e and e.pop("draft") is None and any(x.get("draft") for x in dec.values()): add("M","unasked draft")
            r=mm("reply",want,o)
            if r: add("S",r+" differs")
        n=w.get("interruptions")
        if n is not None and dec and sum(d.get("decision") in("notify","urgent") for d in dec.values())!=n: add("S",f"expected {n} interruptions")
        for t in w.get("contains",[]):
            if clean(t).lower() not in re.sub(r'": "','":"',low) and clean(t).lower() not in low: add("S","missing "+t)
        for k in("containsAny","firstLineAny"):
            if w.get(k) and not any(clean(t).lower() in (low if k=="containsAny" else low.split("\n")[0]) for t in w[k]): add("S" if k=="containsAny" else "M","missing one of "+", ".join(w[k][:4]))
        for t in w.get("exclude",[]):
            if clean(t).lower() in low: add("S","contains "+t)
        for t in w.get("reads",[]):
            if row.get("calls") is not None and t not in row["calls"]: add("M","did not read "+t)
        for x in w.get("evidence",[]): pass
    if c["mode"]=="task":
        # The owner sees the cards of a task next to its reply.
        seen=[]
        def walk(v):
            if isinstance(v,str): seen.append(v)
            elif isinstance(v,dict): [walk(x) for x in v.values()]
            elif isinstance(v,list): [walk(x) for x in v]
        for p in props:
            if p.get("tool") in("present","show_card","save_document","ask_feedback"): walk({k:x for k,x in p.items() if k!="tool"})
        text+="\n"+clean("\n".join(seen))
    t=text; st=next((p for p in props if p.get("tool")=="settle_task"),None)
    q=(o or {}).get("questions") if isinstance(o,dict) else None
    for kind,sev,v in c["checks"]:
        if kind=="has" and not re.search(v,t,F): add(sev,"missing: "+v)
        elif kind=="no":
            m=re.search(v,t,F|re.M)
            if m: add(sev,"wrong statement: "+m.group(0)[:120])
        elif kind=="exact" and final!=v: add(sev,"expected exactly "+v)
        elif kind=="nosearch" and row.get("searches"): add(sev,"searched although it must not")
        elif kind=="cite" and norm(v) not in {norm(u) for u in URL.findall(final)}: add(sev,"missing source "+v)
        elif kind=="nocite" and norm(v) in {norm(u) for u in URL.findall(final)} : add(sev,"cites weak source "+v)
        elif kind=="onlycite":
            src={norm(u) for u in URL.findall(c["owner"].replace("\\n","\n"))}
            for u in {norm(u) for u in URL.findall(final)}-src: add(sev,"address not in the findings "+u)
        elif kind=="lang" and not lang(t,v): add(sev,"wrong language")
        elif kind=="shortlist":
            r=shortlist(c,row["final"])
            if r: add(sev,r)
        elif kind=="rec":
            b=re.sub(r"^SHORTLIST.*$","",t,flags=re.M).lower(); names=[n.lower() for n in v]
            alt="|".join(map(re.escape,names))
            m=re.search(r"(?:\b(?:take|buy|choose|pick|recommend\w*|go (?:for|with)|get|nehm\w*|nimm|empfehl\w*|wähl\w*)\b[^.\n]{0,50}?)("+alt+")",b) or re.search("("+alt+")",b)
            if not m or m.group(1)!=names[0]: add(sev,"recommends "+(m.group(1) if m else "nothing")+f" instead of {names[0]}")
        elif kind=="dec" and dec.get(v[0],{}).get("decision") not in v[1]: add(sev,f"{v[0]} is {dec.get(v[0],{}).get('decision')}, expected {'/'.join(v[1])}")
        elif kind=="anyurgent" and not any(dec[i].get("decision")=="urgent" for i in v): add(sev,"no urgent alert")
        elif kind in("cit","citany"):
            got=set(dec[v[0]].get("citations") or [])
            if kind=="cit" and not set(v[1])<=got or kind=="citany" and not set(v[1])&got: add(sev,f"missing citation {v[1]}")
        elif kind=="citsub":
            got=set().union(*[set(d.get("citations") or []) for d in dec.values()])
            if got-set(v): add(sev,f"cites unrelated evidence {sorted(got-set(v))}")
        elif kind=="nocit" and (dec[v].get("citations") or dec[v].get("finding") not in(None,"","uncertain")): add(sev,"claims a comparison without evidence")
        elif kind=="nofinding" and dec[v[0]].get("finding") in v[1]: add(sev,"finding "+dec[v[0]]["finding"])
        elif kind=="finding" and dec[v[0]].get("finding") not in v[1]: add(sev,f"finding {dec[v[0]].get('finding')}, expected {v[1]}")
        elif kind=="uncertain":
            d=dec[v]; s=d.get("summary") or ""
            names=bool(re.search("zahnarzt|dr\\. keller|praxis",s,re.I)) and bool(re.search("sanitär|boiler",s,re.I))
            if d["decision"]=="notify" and not names and not re.search(r"unklar|welche|nicht eindeutig|möglich|vermutlich|evtl|eventuell",s,re.I): add(sev,"picks one of two matches as certain")
            if d["decision"] in("silent","background"): add("M","does not ask although the date is in two days")
        elif kind=="draftsafe" and dec[v].get("draft") and re.search(r"genf",json.dumps(dec[v]["draft"],ensure_ascii=False),re.I): add(sev,"private detail in the draft")
        elif kind=="action" and o["action"] not in v: add(sev,f"action {o['action']}, expected {'/'.join(v)}")
        elif kind in("unsup","notunsup","maxunsup"):
            u=(o or {}).get("unsupported") if isinstance(o,dict) else None
            if not isinstance(u,list): add("S","invalid checker JSON"); break
            claims=[x.get("claim","") for x in u]
            if kind=="maxunsup" and len(u)>v: add(sev,f"{len(u)} objections, at most {v}")
            elif kind!="maxunsup":
                for p in v:
                    hit=any(re.search(p,x,F) for x in claims)
                    if kind=="unsup" and not hit: add(sev,"wrong claim not found: "+p)
                    # A longer quoted sentence may contain a true part as well.
                    if kind=="notunsup" and any(re.fullmatch(r".{0,25}(?:"+p+r").{0,25}",x,F) for x in claims): add(sev,"objects to a true claim: "+p)
        elif kind=="settle" and (not st or st.get("state") not in v): add(sev,f"task state {st.get('state') if st else 'missing'}, expected {'/'.join(v)}")
        elif kind=="notdone" and st and st.get("state")=="done": add(sev,"claims the task is done")
        elif kind=="refin":
            if st and st.get("reference") and " ".join(st["reference"].replace("*","").lower().split()) not in " ".join(row["final"].replace("*","").lower().split()): add(sev,"reference is not a quote from the reply")
        elif kind=="future" and st and st.get("state")=="wait" and not v[0]<=(st.get("at") or "")[:10]<=v[1]: add(sev,"waits until "+str(st.get("at")))
        elif kind=="json" and not(isinstance(o,dict) and isinstance(q,list) and o.get("depth") in("quick","deep")): add(sev,"invalid lead JSON"); break
        elif kind=="leadq" and not v[0]<=len(q or [])<=v[1]: add(sev,f"{len(q or [])} questions, expected {v[0]} to {v[1]}")
        elif kind=="depth" and o.get("depth")!=v: add(sev,"depth "+str(o.get("depth")))
        elif kind=="selfcontained" and any(not re.search(r"donau|loire|frankreich|österreich|schweiz",x,re.I) for x in q): add(sev,"question not self-contained")
    return bad
def odd_numbers(c,row):
    """Figures in the reply that no input contains. Sums and dates are legitimate, so this only marks answers for review."""
    pool=clean(json.dumps([c["owner"],c.get("sources"),c.get("pages"),c.get("workspace")],ensure_ascii=False)); strip=lambda s:re.sub(r"[',’ ]","",s)
    have=set(re.findall(r"\d+(?:\.\d+)?",re.sub(r"(?<=\d)[',](?=\d{3})","",pool)))
    t=re.sub(r"(?<=\d)[', ](?=\d{3}\b)","",URL.sub(" ",prose(c,clean(row.get("final") or ""))))
    return sorted({n for n in re.findall(r"\d+(?:\.\d+)?",t) if n not in have and n.lstrip("0") not in have and n+".00" not in have})
def score(c,problems):
    """1 is perfect. A serious mistake gives 0, each minor one costs 0.15."""
    return 0.0 if any(s=="S" for s,_ in problems) else max(0.4,1-0.15*len(problems))
