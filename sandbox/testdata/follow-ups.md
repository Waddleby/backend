```waddleby
{"commitments":true}
const filter = ['all','owner','other'].includes(action) ? action : state.filter || 'all';
const escape = s => String(s).replaceAll('&','&amp;').replaceAll('<','&lt;').replaceAll('>','&gt;');
const groups = [['all','All'], ['owner','Mine'], ['other','Waiting on others']];
const visible = commitments.filter(c => filter === 'all' || c.waitingOn === filter);
const nav = groups.map(([key, title]) => '<button data-action="'+key+'"'+(filter === key ? ' disabled' : '')+'>'+title+'</button>').join('');
const cards = visible.slice(0,30).map(c =>
  '<article><strong>'+escape(c.title)+'</strong><small>'+
  (c.waitingOn === 'owner' ? 'Mine' : c.waitingOn === 'other' ? 'Waiting on others' : 'Follow-up')+
  ' · '+(c.state === 'due' ? 'Check now' : 'Check '+escape(c.checkAt.slice(0,10))+' UTC')+'</small></article>').join('');
const style = '<style>nav{display:flex;gap:.4rem;flex-wrap:wrap}button{padding:.5rem .7rem;border:1px solid #8191a577;border-radius:1rem;background:transparent;color:inherit}button:disabled{background:#376fbf;color:white}article{padding:.8rem 0;border-bottom:1px solid #8191a540}small{display:block;margin-top:.25rem;opacity:.8}</style>';
return {state:{filter},html:style+'<h2>Follow-ups</h2><nav>'+nav+'</nav><p>'+visible.length+' open</p>'+(cards||'<p>Nothing to check here.</p>')+(visible.length>30?'<small>Showing the first 30.</small>':'')};
```
