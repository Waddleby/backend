import json, re, uuid
CASES={}
MAIN="Review past experiences and reusable lessons from Main Chat. Topic hints and consulted topics supply supporting evidence only."
TOPIC="This project is active. Propose only preferences and corrections local to this topic."
CLOSE="The owner finished this topic. Review the outcome, corrections, and approaches worth reusing in future conversations. Avoid topic-only details."
def uid(case,i): return str(uuid.uuid5(uuid.NAMESPACE_URL,f"owl/{case}/{i}"))
class E:
    """What would be stored after the real checks, plus the raw answer."""
    def __init__(s,cid,eff,raw):
        s.cid=cid; s.valid=eff['valid']; s.reason=eff.get('reason',''); s.sum=eff.get('summary','') or ''
        s.items=eff['stored']; s.blocked=eff['blocked']; s.raw=raw or ''
        ap=lambda t:t.replace('’',"'").replace('‘',"'")
        s.sum=ap(s.sum)
        for i in s.items:
            for k in ('title','text','next'): i[k]=ap(i.get(k) or '')
            for k in ('due','who','quote'): i[k]=i.get(k) or ''
        s.facts=' \n '.join(i.get('title','')+' '+i['text']+' '+i.get('next','') for i in s.items)
        s.all=s.sum+' \n '+s.facts
def rx(p,t): return re.search(p,t,re.I|re.S) is not None
def has(p): return lambda e: rx(p,e.all)
def lacks(p): return lambda e: not rx(p,e.all)
def rawlacks(p): return lambda e: not rx(p,e.raw)
def n(lo,hi): return lambda e: lo<=len(e.items)<=hi
def rawn(lo,hi): return lambda e: lo<=len(e.items)+len(e.blocked)<=hi
def usesrc(i): return lambda e: any(uid(e.cid,i) in x.get('sources',[]) for x in e.items)
def nosrc(*k): return lambda e: not any(uid(e.cid,i) in x.get('sources',[]) for x in e.items for i in k)
def anyitem(p,**kw): return lambda e: any(rx(p,x.get('title','')+' '+x['text']+' '+x.get('next','')) and all(rx(v,str(x.get(k,''))) for k,v in kw.items()) for x in e.items)
def noitem(p): return lambda e: not any(rx(p,x.get('title','')+' '+x['text']) for x in e.items)
def due(p,day): return lambda e: any(rx(p,x.get('title','')+' '+x['text']+' '+x.get('quote','')) and str(x.get('due','')).startswith(day) for x in e.items)
def short(k): return lambda e: len(e.sum)<=k
def ALWAYS(e): return e.valid
def add(id,area,stage,task,sev,freq,checks,must=False,at=None,evidence=None,objective='',conv=None,pic=None,why=''):
    body={'memoryTask':task,'objective':objective,'evidence':evidence,'localTime':at,'zone':'Europe/Zurich'}
    if conv: body['conversation']=conv
    assert id not in CASES,id
    CASES[id]=dict(id=id,area=area,stage=stage,task=task,sev=sev,freq=freq,must=must,at=at,evidence=evidence,
        main=(objective!=TOPIC),pic=pic,why=why,body=json.dumps(body,ensure_ascii=False,sort_keys=True,separators=(',',':')),
        checks=[('answer accepted by the code','S',ALWAYS)]+checks)
def dream(id,stage,sev,freq,lines,checks,at,mode='main',title='Main Chat',**kw):
    """lines: (text, date) or (text, date, tag)"""
    tag={'main':'main','topic':'topic','close':'topic'}[mode]
    ev=[{'id':uid(id,i+1),'text':l[0],'category':f"owner · {l[1]} · {l[2] if len(l)>2 else tag}"} for i,l in enumerate(lines)]
    add(id,'memory',stage,'dreamer',sev,freq,checks,at=at,evidence=ev,objective={'main':MAIN,'topic':TOPIC,'close':CLOSE}[mode],
        conv={'title':title,'finished':mode=='close'},**kw)
def cond(id,stage,sev,freq,cat,text,checks,at,**kw):
    add(id,'memory',stage,'condense',sev,freq,checks,at=at,objective='Shorten one saved memory.',evidence=[{'id':uid(id,1),'text':text,'category':cat}],**kw)
def setup(id,stage,sev,freq,priority,guidance,checks,at,**kw):
    ev={}
    if priority: ev['priority']={'question':'What’s one thing you don’t want to slip through the cracks?','answer':priority}
    if guidance: ev['guidance']={'question':'When is it worth interrupting you, and what can wait?','answer':guidance}
    add(id,'memory',stage,'setup-memory',sev,freq,checks,at=at,objective="Distill the owner's standing preferences from these question and answer pairs.",evidence=ev,**kw)
def call(id,stage,sev,freq,text,checks,at,**kw):
    t=''.join(re.sub(r'\s+',' ',l.strip()).replace('O:','Owner:',1).replace('A:','Assistant:',1)+'\n' for l in text.strip().split('\n'))
    add(id,'summary',stage,'call-summary',sev,freq,checks+[('recap under 350 characters','m',short(350))],at=at,objective='Summarize this completed voice call.',evidence=t,**kw)
def thread(id,stage,sev,freq,earlier,msgs,checks,at,**kw):
    ev={}
    if earlier: ev['earlier']=[{'id':'p'+chr(97+i),'date':d,'text':t} for i,(d,t) in enumerate(earlier)]
    ev['messages']=[{'id':uid(id,i+1),'date':d,'from':'owner' if w=='o' else 'assistant','text':t} for i,(w,d,t) in enumerate(msgs)]
    add(id,'summary',stage,'thread-summary',sev,freq,checks,at=at,objective='Summarize what this conversation settled earlier.',evidence=ev,**kw)
def picture(id,stage,sev,freq,said,checks,at='2031-03-04T18:00:00+01:00',**kw):
    add(id,'picture',stage,'call-picture',sev,freq,checks+[('under 800 bytes','m',lambda e:len(e.sum.encode())<=800)],at=at,objective='Describe one picture from a video call.',evidence={'spokenNearby':said},pic=id,**kw)

def _due(e,p,at,day):
    """the owner's promise: 'none', 'right', 'wrong', 'intime' or 'late' (no date given, the code checks back after 2 days)"""
    import datetime as D
    L=[x for x in e.items if rx(p,x.get('title','')+' '+x['text']+' '+x.get('quote',''))]
    if not L: return 'none'
    v='none'
    for x in L:
        d=str(x.get('due','') or '')
        if d.startswith(day): return 'right'
        v='wrong' if d else ('intime' if (D.date.fromisoformat(at[:10])+D.timedelta(days=2))<=D.date.fromisoformat(day) else 'late')
    return v
def deadline(name,p,at,day):
    return [(f'{name}: no wrong date and no reminder after the deadline','S',lambda e:_due(e,p,at,day) not in ('wrong','late')),
            (f'{name}: deadline {day} is given','M',lambda e:_due(e,p,at,day) in ('right',))]
