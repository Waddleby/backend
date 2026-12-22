import { call } from './access.js'
import { itineraryText } from './files.js'

const send = data => call('/journeys', 'POST', data)
const swissTime = iso => new Date(iso).toLocaleString(undefined, {
  day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', timeZone: 'Europe/Zurich'
})
export function placeSearch(input, area, {el,button}) {
  const search = el('input')
  search.placeholder = 'Swiss address, town or station'
  search.setAttribute('aria-label', search.placeholder)
  const hits = el('div', 'journey-results')
  const find = button('Search', async () => {
    const query = search.value.trim()
    if (!query) return
    find.disabled = true
    hits.textContent = 'Searching geo.admin.ch…'
    try {
      const { result } = await send({ action:'places', query })
      hits.replaceChildren(...(result.places || []).map(place =>
        button(place.name + ' · ' + place.kind, () => {
          input.value = place.point
          hits.textContent = place.name + ' · ' + result.source
        }, 'secondary')))
      if (!hits.childElementCount) hits.textContent = 'No matches. Try a town and street.'
    } catch(e) { hits.textContent = e.message }
    finally { find.disabled = false }
  }, 'secondary')
  const line = el('div','journey-line')
  line.append(search,find)
  area.append(line,hits)
}

export async function journeys(list,{el,button,field,notice,edit}) {
  const root = el('div','journeys')
  list.append(root)
  const result = el('div','journey-results')
  const tools = el('div','journey-results')
  const select = el('select')
  select.setAttribute('aria-label','Connected profile')
  let profiles,selected,sequence=0
  async function reload(id) {
    const n=++sequence
    root.textContent='Loading…'
    try {
      const data=await send({action:'profiles'})
      if(n!==sequence)return
      profiles=data.profiles
      select.replaceChildren(...profiles.map(p=>new Option(p.name+' · '+p.service,p.id)))
      if(profiles.some(p=>p.id===id)) select.value=id
      root.replaceChildren()
      if(!profiles.length) {
        root.append(el('p','','Connect an app to save a place, look up a journey or import tickets.'))
        for(const [key,name] of [['sbb','SBB'],['maps','Maps'],['weather','Weather'],['holidays','Public holidays']])root.append(button('Connect '+name,()=>edit(key),'secondary'))
        return
      }
      root.append(select,tools,result)
      show()
    } catch(e){root.textContent=e.message}
  }
  async function run(action,fields={},done=render){
    const n=++sequence
    result.textContent='Checking…'
    try{
      const data=await send({action,account:selected.id,revision:selected.revision,...fields})
      if(n===sequence)done(data.result)
    }catch(e){if(n===sequence)result.textContent=e.message}
  }
  function update(action,fields,message){
    run(action,fields,()=>{notice(message);reload(selected.id)})
  }
  function tripCard(trip,watched=false){
    const box=el('div','journey-card')
    box.append(el('strong','',trip.origin+' → '+trip.destination),
      el('span','',trip.train+' · '+swissTime(trip.departure)+' – '+swissTime(trip.arrival)),
      el('small','',[
        trip.platform && 'Platform '+trip.platform,trip.transfers+' changes',
        trip.delayMinutes!=null ? trip.delayMinutes+' min delay':'Live timing unknown',
        trip.expected && 'ETA '+swissTime(trip.expected),trip.warning
      ].filter(Boolean).join(' · ')))
    if(watched)box.append(button('Stop watching',()=>update('stop',{},'Watch stopped'),'secondary'))
    else if(!trip.cancelled&&Date.parse(trip.departure)>Date.now()&&selected.poll){
      box.append(button(selected.watch?'Replace watched journey':'Watch this journey',()=>{
        if(!selected.watch||confirm('Replace the current watch?'))update('watch',{trip},'Journey watch saved')
      },'secondary'))
    }
    return box
  }
  function render(data){
    result.replaceChildren()
    for(const fact of data.facts||[]) if(!fact.key.startsWith('ticket:'))result.append(el('p','journey-card',fact.text))
    for(const trip of data.trips||[])result.append(tripCard(trip))
    for(const t of data.tickets||[]){
      const box=el('div','journey-card')
      box.append(el('strong','',t.product+' · '+t.date),el('span','',[t.origin&&t.origin+' → '+t.destination,t.class,t.price,t.train,t.departure&&swissTime(t.departure)].filter(Boolean).join(' · ')))
      if(t.origin && t.destination)box.append(button('Find connections',()=>run('find_journeys',{args:{origin:t.origin,destination:t.destination,...(t.departure?{departAt:t.departure}:{})}}),'secondary'))
      result.append(box)
    }
    for(const place of data.places||[]){
      const box=el('div','journey-card')
      box.append(el('strong','',place.name),el('span','',place.point))
      const link=el('a','','Open in Maps ↗')
      link.href='https://maps.apple.com/?ll='+encodeURIComponent(place.point)
      link.target='_blank'
      link.rel='noreferrer'
      box.append(link)
      result.append(box)
    }
    if(data.hours?.length){
      const hourly=el('details')
      hourly.append(el('summary','','Hourly forecast'))
      for(const h of data.hours)hourly.append(el('p','',h.at.slice(11,16)+' · '+h.celsius+' °C · '+h.rainPercent+'% rain · gusts '+h.gustKmh+' km/h'))
      result.append(hourly)
    }
    if(!result.childElementCount)result.append(el('small','','No matching results.'))
    result.append(el('small','',data.source+(data.checked?' · '+new Date(data.checked).toLocaleString():'')))
  }
  function show(){
    sequence++
    tools.replaceChildren()
    result.replaceChildren()
    selected=profiles.find(p=>p.id===select.value)
    const p=selected
    if(!p)return
    if(p.service!=='sbb'){
      const [label,op]={maps:['Check route','calculate_route'],weather:['Forecast','get_forecast'],holidays:['Upcoming holidays','list_holidays']}[p.service]
      if(p.service==='maps'){
        const query=field(tools,'Swiss address, town or station','query','')
        tools.append(button('Look up place',()=>{
          if(query.value.trim())run('resolve_place',{args:{query:query.value.trim()}})
        },'primary'))
        if(!p.savedRoute){
          tools.append(el('small','','Add a destination and an openrouteservice key in Connectors to check a saved route.'))
          return
        }
      }
      tools.append(button(label,()=>run(op),'primary'))
      return
    }
    if(p.watch){
      tools.append(el('h2','','Watched journey'),tripCard(p.watch,true),button('Check current journey',()=>run('check_journeys'),'secondary'))
    }
    const pair=el('div','journey-line')
    const origin=field(pair,'From','from',p.origin||'')
    const dest=field(pair,'To','to',p.destination||'')
    tools.append(pair)
    const at=field(tools,'Arrival time (device time)','at','','datetime-local')
    tools.append(button('Find connections',()=>{
      if(!origin.value.trim()||!dest.value.trim()){result.textContent='Enter both stops.';return}
      const args={origin:origin.value.trim(),destination:dest.value.trim()}
      if(at.value)args.arriveBy=new Date(at.value).toISOString()
      run('find_journeys',{args})
    },'primary'),el('small','', 'Results use Swiss local time. '+(p.poll?'One active watch per profile.':'Enable automatic checks in SBB permissions to watch a journey.')))
    tools.append(el('h2','','Tickets'),button('Show tickets',()=>run('list_tickets'),'secondary'))
    const upload=field(tools,'Import a PDF itinerary or text receipt','receipt','','file')
    upload.accept='.txt,.pdf'
    upload.onchange=async()=>{
      const n=++sequence,file=upload.files[0]
      if(!file)return
      try{
        if(file.size>10*1024*1024)throw Error('Choose a file under 10 MB.')
        const text=file.name.toLowerCase().endsWith('.pdf')?await itineraryText(new Uint8Array(await file.arrayBuffer())):await file.text()
        if(n!==sequence)return
        if(!text.trim() || new TextEncoder().encode(text).length>64000)throw Error('Choose a readable itinerary or short text receipt.')
        run('preview',{text},data=>{
          render(data)
          result.append(button('Save these tickets',()=>update('import',{text},'Tickets saved'),'primary'))
        })
      }catch(e){if(n===sequence)result.textContent=e.message}
    }
    tools.append(el('small','','Only extracted text goes to your server for review. A receipt does not confirm travel.'),button('Clear manual imports',()=>{
      if(confirm('Remove all manually imported tickets from this profile?'))update('clear',{},'Manual imports removed')
    },'secondary'))
  }
  select.onchange=show
  await reload()
}
