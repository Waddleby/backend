```waddleby
{"language":"python","tasks":true,"commitments":true}
def escape(value):
    return str(value).replace("&","&amp;").replace("<","&lt;").replace(">","&gt;")
mode = action if action in ["all","open"] else state.get("mode","open")
done = len([t for t in tasks if t["state"] == "done"])
items = [[t["title"],t["state"]] for t in tasks if mode == "all" or t["state"] != "done"]
items += [[c["title"], c["waitingOn"] or "Follow-up"] for c in commitments]
count = len(items)
rows = items[:30]
html = '<style>meter{width:100%;height:1.2rem}article{display:flex;justify-content:space-between;padding:.6rem 0;border-bottom:1px solid #8885}button{padding:.45rem;margin-right:.4rem}</style>'
html += '<h2>Project board</h2><strong>'+str(done)+' of '+str(len(tasks))+' tasks complete</strong>'
html += '<meter max="'+str(max(len(tasks),1))+'" value="'+str(done)+'"></meter>'
html += '<button data-action="open">Open</button><button data-action="all">All</button>'
for row in rows:
    html += '<article><span>'+escape(row[0])+'</span><small>'+escape(row[1])+'</small></article>'
if not rows:
    html += '<p>No matching work.</p>'
{"html":html, "state":{"mode":mode}, "log":["Showing "+str(len(rows))+" of "+str(count)], "export":{"format":"xlsx","title":"Project board","rows":[["Item","Status or owner"]]+rows}}
```
