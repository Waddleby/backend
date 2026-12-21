```waddleby
{}
const first = (state.first ?? 8) + (action === 'add' ? 1 : 0);
const second = state.second ?? 12;
const reached = first >= 9;
const chart = bars([['Room 1', first], ['Room 2', second]]);
return {state:{first,second}, alert:reached, html:`<style>section{font:16px system-ui;padding:16px}button{background:#12645b;color:white;border:0;border-radius:8px;padding:10px 16px;font:inherit}aside{margin:12px 0;padding:12px;background:#fff0ce;color:#714000;border-radius:8px}</style><section><h2>Spring exhibit</h2><p>Room 1: <strong>${escapeText(first)}</strong> · Room 2: <strong>${escapeText(second)}</strong></p>${chart}${reached ? '<aside role="alert">Room 1 has reached the 9-visitor threshold.</aside>' : ''}<p>Room 1</p><button data-action="add">Add visitor</button></section>`};
```
