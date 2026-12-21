import assert from 'node:assert/strict'
globalThis.window = {addEventListener(){}}
globalThis.matchMedia = () => ({matches:true,addEventListener(){}})
const {suggestions,peopleEditor} = await import('./web/people.js')
const person = {contactId:'c1',name:'Kim',emails:['kim@example.org']}
const sameName = {contactId:'c2',name:'Kim',emails:['other@example.org']}
const work = {id:'work.gmail',service:'gmail',label:'Work',seen:['kim@example.org']}
const home = {...work,id:'home.gmail',label:'Home',seen:['other@example.org']}
const linked = {account:work.id,key:work.seen[0]}
assert.equal(suggestions([person,sameName],[work],[])[0].contact,person)
assert.equal(suggestions([person,{...person,contactId:'c3'}],[work],[]).length,0)
assert.equal(suggestions([person],[work],[linked]).length,0)
assert.equal(suggestions([person],[home],[]).length,0)
assert.equal(suggestions([person],[{...work,service:'slack'}],[]).length,0)
class Widget {
  constructor(tag,cls,text){Object.assign(this,{tag,cls,textContent:text,children:[],isConnected:true})}
  append(...kids){this.children.push(...kids)}
  replaceChildren(...kids){this.children=kids}
  setAttribute(){}
  find(text){if(this.textContent===text)return this;for(const kid of this.children){const found=kid.find?.(text);if(found)return found}}
}
globalThis.Option = class {constructor(label,value){this.label=label;this.value=value}}
const editor = new Widget('form')
let rev='r1',links=[]
globalThis.fetch=async (url,req)=>{
  assert.equal(url,'/v1/settings/people')
  const data=JSON.parse(req.body)
  assert.equal(data.book,'work.contacts')
  if(data.action==='list')return {ok:true,status:200,json:async()=>({rev,links,contacts:[person],enabled:true,targets:[work]})}
  assert.equal(data.rev,rev)
  if(data.action==='link'){
    assert.equal(data.key,linked.key)
    assert.equal(data.account,linked.account)
    assert.equal(data.contact,person.contactId)
    links=[{...linked,id:'l1',name:'Kim',label:'Work'}]
    rev='r2'
  }else{
    assert.equal(data.action,'remove')
    assert.equal(data.id,'l1')
    links=[]
  }
  return {ok:true,status:204}
}
peopleEditor({editor,modal(){},el:(...args)=>new Widget(...args),title:s=>s,button:(text,click)=>Object.assign(new Widget('button','',text),{click})},{id:'work.contacts',name:'Work'})
await new Promise(resolve=>setImmediate(resolve))
await editor.find('Confirm link').click()
assert.equal(links.length,1)
await editor.find('Unlink').click()
assert.equal(links.length,0)
console.log('PASS separate accounts, duplicate address, same name, exact match, confirmation and unlink')
