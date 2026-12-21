// Helpers return passive markup. Scale plots to the supplied data bounds.
const escapeText = value => String(value).replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
function bars(rows) {
  const values=rows.filter(r=>Array.isArray(r)&&Number.isFinite(Number(r[1]))).slice(0,36), peak=Math.max(1,...values.map(r=>Math.abs(Number(r[1]))));
  return values.map(([label,n])=>'<div style="margin:8px 0"><strong>'+escapeText(label)+'</strong> · '+escapeText(n)+'<div style="margin-top:4px;height:9px;background:#8796aa30;border-radius:6px"><div style="height:100%;border-radius:6px;background:#3683e6;width:'+Math.abs(Number(n))*100/peak+'%"></div></div></div>').join('');
}
function routeMap(points) {
  const rows=points.slice(0,24).filter(p=>Number.isFinite(p[1])&&Number.isFinite(p[2])&&Math.abs(p[1])<=90&&Math.abs(p[2])<=180);
  if(!rows.length)return '';
  function scale(i) {
    const a=rows.map(p=>p[i]),min=Math.min(...a),max=Math.max(...a);
    return x=>max===min?50:10+80*(x-min)/(max-min);
  }
  const lat=scale(1),lon=scale(2);
  return '<figure style="margin:0"><div style="position:relative;aspect-ratio:1;background:#5494c817;border-radius:12px">'+rows.map(([label,y,x],i)=>{
    let a=lon(x),b=100-lat(y),line='';
    if(i) {
      const prev=rows[i-1],dx=lon(prev[2])-a,dy=100-lat(prev[1])-b;
      line='<span style="position:absolute;left:'+a+'%;top:'+b+'%;height:2px;background:#4091e8;transform-origin:left;transform:rotate('+Math.atan2(dy,dx)+'rad);width:'+Math.hypot(dx,dy)+'%"></span>';
    }
    return line+'<span title="'+escapeText(label)+'" style="position:absolute;z-index:1;left:'+a+'%;top:'+b+'%;transform:translate(-50%,-50%);border-radius:50%;background:#1762bf;color:white;padding:5px 9px">'+(i+1)+'</span>';
  }).join('')+'</div><figcaption><ol>'+rows.map(r=>'<li>'+escapeText(r[0])+'</li>').join('')+'</ol></figcaption></figure>';
}
