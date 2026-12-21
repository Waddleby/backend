import assert from 'node:assert/strict'
globalThis.window = {addEventListener(){}}
globalThis.matchMedia = () => ({matches:true,addEventListener(){}})
const {gateway} = await import('./web/gateway.js')
class Node {
  constructor(tag,cls,text) {
    Object.assign(this,{tag,cls,textContent:text,children:[],isConnected:true,classList:{add(){}}})
  }
  setAttribute(k,v){this[k]=v}
  focus(){}
  append(...kids){this.children.push(...kids)}
  replaceChildren(...kids){this.children=kids}
  find(key){if(this.textContent===key || this.tag===key)return this;for(const k of this.children){const match=k.find?.(key);if(match)return match}}
}
const el=(...args)=>new Node(...args),editor=el('form')
const button=(label,click)=>Object.assign(el('button','',label),{click})
const row=(service,title,detail,click)=>button(title,click)
let onclose
const dialog={open:false,addEventListener:(_,fn)=>{onclose=fn},close(){this.open=false;onclose()}}
const tools=gateway({el,button,row,editor,dialog,icon:()=>el('icon'),modal:(name)=>{dialog.open=true;const title=el('h2','',name);editor.replaceChildren(title);return title},notice(){},refresh:async()=>{}})
const fixture={id:'one',provider:'Google Calendar',label:'Studio',service:'calendar',expires:new Date(Date.now()+600000).toISOString(),
  query:{account:'work.calendar',tool:'respond_to_event',arguments:'{"eventId":"123","responseStatus":"declined"}'},
  card:{version:1,kind:'calendar',confirm:'Decline invitation',title:'Decline invitation',reject:'Don’t send',effect:'Notify organizer',
  fields:[{label:'Meeting',value:'Planning <script>'},{label:'When',value:'Monday at noon'}]}}
let calls=[], rows=[fixture]
globalThis.fetch=async(_,req)=>{
  if(req.method==='GET')return {ok:true,status:200,json:async()=>({reviews:rows})}
  calls.push(JSON.parse(req.body))
  return {ok:true,status:200,json:async()=>({state:'denied'})}
}
await tools.load()
await tools.reviews()[0].click()
assert(editor.find('Planning <script>'))
assert(editor.find('Monday at noon'))
assert.equal(editor.find('details').open,false)
assert.equal(editor.find('Later'),undefined)
assert.equal(editor.find('×')['aria-label'],'Close without deciding')
assert(editor.find('Google Calendar · Studio'))
editor.find('×').click()
assert.equal(calls.length,0)
await tools.reviews()[0].click()
const deny=editor.find('Don’t send')
await Promise.all([deny.click(),deny.click()])
assert.deepEqual(calls,[{action:'deny',id:'one'}])
fixture.expires = new Date(Date.now()-1000).toISOString()
await tools.reviews()[0].click()
const actions = editor.children.at(-1)
assert.deepEqual(actions.children.map(button=>button.textContent),['Don’t send','Decline invitation'])
await actions.find('Decline invitation').click()
assert(editor.find('This request has expired.'))
assert.equal(calls.length,1)
dialog.close()
fixture.expires = new Date(Date.now()+600000).toISOString()
fixture.originId='same'
rows.push({...fixture,id:'two',provider:'Gmail',service:'gmail',editField:'body',
  query:{account:'studio.gmail',tool:'send_message',arguments:'{"to":"test@example.org","body":"Hello"}'},
  card:{...fixture.card,title:'Send email',fields:[{label:'Message',value:'Hello'}]}})
await tools.load()
assert.equal(tools.reviews().length,1)
await tools.reviews()[0].click()
const toggle=editor.find('input')
toggle.checked=false
toggle.onchange()
const draft=editor.find('textarea')
draft.value='Revised'
draft.oninput()
await editor.find('Approve 1 · Skip 1').click()
assert.deepEqual(calls.at(-1),{action:'decide',id:'one',decisions:[{id:'one',action:'deny'},{id:'two',action:'approve',text:'Revised'}]})
rows.pop()
fixture.card={version:99,title:'Ignored'}
await tools.reviews()[0].click()
assert(editor.find('Approve once'))
assert(editor.find('details').open)
tools.syncReviews([])
assert(!editor.find('Approve once'))
dialog.close()
console.log('PASS single and grouped reviews, edited draft, duplicate click, expiry, unknown card and stale review')
