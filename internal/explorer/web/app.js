'use strict';
const $ = selector => document.querySelector(selector);
const pages = {overview:'Network overview',blocks:'Blocks',transfers:'Transfers',accounts:'Accounts',voters:'Voters'};
const icons = {
  block:'M12 2 2 7.5v10L12 23l10-5.5v-10ZM2 7.5l10 5.4 10-5.4M12 13v10M7 5l10 5.4',
  transfer:'M3 7h17l-4-4m5 14H4l4 4',
  account:'M20 8H4a2 2 0 0 1 0-4h13v4M2 6v12q0 2 2 2h16V8m1 4h-5v4h5Z',
  nodes:'M4 4h16v6H4zm0 10h16v6H4zM7 7h1m-1 10h1',
  next:'M4 12h16m-6-6 6 6-6 6',
  copy:'M8 8h12v13H8zM4 16H3V3h12v1',
  close:'m5 5 14 14M5 19 19 5',
  volume:'M12 2 3 8v8l9 6 9-6V8ZM3 8l9 6 9-6M12 14v8'
};
const icon = name => `<svg aria-hidden="true" viewBox="0 0 24 24"><path d="${icons[name]}"/></svg>`;
const number = n => n.toLocaleString('en-US');
const short = s => s.slice(0,9)+'…'+s.slice(-5);
const date = t => new Date(t).toUTCString().replace('GMT','UTC').slice(5);
const empty = message => `<div class="empty">${message}</div>`;
const openBtn = (type,id,label,cls='') => `<button class="link ${cls}" data-open="${type}" data-id="${id}">${label}</button>`;
const address = a => openBtn('account',a,short(a),'mono');
const blockLink = i => openBtn('block',i,'#'+number(i),'mono');
const txLink = b => openBtn('transfer',b.height,short(b.transfer),'mono');
const title = (text,right='') => `<div class="title"><h2>${text}</h2>${right}</div>`;
const more = page => `<a href="#${page}">View all ${icon('next')}</a>`;
const size = 10;
let state, historyData, blocks=[], accounts=[], page='overview', offset=0, range=24, currentDetail, lastSuccess=0;
const dialog = $('dialog');

function index(h) {
  historyData=h;
  blocks=h ? [...h.blocks].reverse() : [];
  const map=new Map();
  function account(id) {
    if(!map.has(id)) map.set(id,{id,balance:0,nonce:0,count:0});
    return map.get(id);
  }
  if(h) {
    account(h.treasury).balance=h.supply;
    for(const b of h.blocks) {
      const from=account(b.from), to=account(b.to);
      from.balance-=b.amount;
      from.nonce=b.nonce;
      from.count++;
      to.balance+=b.amount;
      to.count++;
    }
  }
  accounts=[...map.values()].sort((a,b)=>b.balance-a.balance);
}

function stats() {
  const values=[
    ['block','Block height',number(blocks.length),'blocks'],
    ['transfer','Transfers',number(blocks.length),'transfers'],
    ['account','Accounts',number(accounts.length),'accounts'],
    ['volume','Total supply',number(historyData.supply)+' <small>SVRZ</small>','accounts']
  ];
  return `<section class="stats">${values.map(([i,label,value,dest])=>
    `<a class="card" href="#${dest}"><span><i>${icon(i)}</i>${label}</span><strong>${value}</strong></a>`).join('')}</section>`;
}

function chart() {
  const set=blocks.slice(0,range).reverse();
  const controls=[8,16,24].map(n=>`<button data-range="${n}" aria-pressed="${n===range}">${n}</button>`).join('');
  const heading=title('Transfer volume',`<div class="ranges" aria-label="Most recent blocks">${controls}</div>`);
  if(!set.length) return heading+empty('No transfers since genesis.');
  const peak=Math.max(...set.map(b=>b.amount));
  const unit=10**Math.max(0,Math.floor(Math.log10(peak/4)));
  const step=Math.ceil(peak/(4*unit))*unit;
  const ymax=4*step;
  const pts=set.map((b,i)=>[(i+.5)*640/set.length,156-150*b.amount/ymax]);
  const path='M'+pts.join(' L');
  const total=set.reduce((sum,b)=>sum+b.amount,0);
  return heading+`<div class="chartSummary"><strong>${number(total)} <small>SVRZ</small></strong><span>Last ${set.length} block${set.length===1?'':'s'}</span></div>
  <div class="plot">
  <div class="axis">${[4,3,2,1,0].map(i=>`<span>${number(i*step)}</span>`).join('')}</div>
  <div class="graph">
    <svg viewBox="0 0 640 156" preserveAspectRatio="none" aria-hidden="true">
      <defs><linearGradient id="fade" x1="0" y1="0" x2="0" y2="1"><stop stop-color="#a181ff" stop-opacity=".48"/><stop offset="1" stop-color="#8053fc" stop-opacity=".02"/></linearGradient></defs>
      ${[6,43.5,81,118.5,156].map(y=>`<path d="M0 ${y}H640" stroke="#353340" stroke-dasharray="4 5"/>`).join('')}
      <path d="${path} L${pts.at(-1)[0]} 156 H${pts[0][0]}Z" fill="url(#fade)"/>
      <path d="${path}" stroke="#b394ff" stroke-width="2.6" stroke-linejoin="round" vector-effect="non-scaling-stroke"/>
      ${pts.map(([x,y],i)=>`<circle cx="${x}" cy="${y}" r="${i===pts.length-1?4.8:3}" fill="#ceb7ff" stroke="#6e4df0" stroke-width="1.5"/>`).join('')}
    </svg>
    <div class="hits">${set.map((b,i)=>`<button data-open="block" data-id="${b.height}" aria-label="Block ${b.height}, ${number(b.amount)} SVRZ"><span>${i%Math.ceil(set.length/6)===0?'#'+b.height:''}</span><b>#${b.height} · ${number(b.amount)} SVRZ</b></button>`).join('')}</div>
  </div></div>`;
}

function voters(compact) {
  const active=state.voters.filter(v=>v.online);
  const leader=active.find(v=>v.leader===v.id && active.filter(x=>x.leader===v.id && x.term===v.term).length>=3);
  const matched=active.filter(v=>v.tip===historyData?.tip).length;
  const rows=state.voters.map(v=>{
    const role=!v.online?'Offline':state.consensus==='distributed'?(leader?.id===v.id?'Coordinator':'Validator'):state.consensus==='bft'?'Validator':leader?.id===v.id?'Leader':!v.leader?'Electing':v.leader===v.id?'Candidate':'Follower';
    return `<button class="node" data-open="voter" data-id="${v.id}">
    <i>${icon('nodes')}</i>Voter 0${v.id}<small class="${['Coordinator','Leader'].includes(role)?'lead':''}">${role}</small>
    <span>${v.online?'#'+number(v.height):'—'}</span><u class="${!v.online?'off':v.tip!==historyData?.tip?'lag':''}"></u></button>`;
  }).join('');
  return `<section class="card voters">${title('Network voters',`<span class="online">${active.length}/4 online</span>`)}
   ${rows}<div class="agreement">${historyData?matched+' of 4 match the displayed tip':'Waiting for a verified tip'} ${compact?more('voters'):'<span>3 required</span>'}</div></section>`;
}

function table(type,list) {
  if(!list.length) return empty('No '+type+' to display yet.');
  const columns={
    blocks:['Block','Block hash','Author','Time (UTC)','Amount (SVRZ)'],
    transfers:['Transfer ID','Block','From','To','Amount (SVRZ)'],
    accounts:['Address','Transfers','Last nonce','Balance (SVRZ)']
  };
  const rows=list.map(b=>{
    if(type==='accounts')return [address(b.id)+(b.id===historyData.treasury?' <small>Treasury</small>':''),b.count,b.nonce,number(b.balance)];
    if(type==='transfers')return [txLink(b),blockLink(b.height),address(b.from),address(b.to),number(b.amount)];
    return [icon('block')+blockLink(b.height),openBtn('block',b.height,short(b.hash),'mono'),'Voter 0'+b.author,date(b.unix*1000).slice(0,-4),number(b.amount)];
  });
  return `<div class="scroll" tabindex="0"><table><thead><tr>${columns[type].map(t=>`<th>${t}</th>`).join('')}</tr></thead><tbody>${rows.map(r=>`<tr>${r.map(v=>`<td>${v}</td>`).join('')}</tr>`).join('')}</tbody></table></div>`;
}

function render() {
  if(!state)return;
  let html='';
  if(page==='voters') html=voters(false);
  else if(!historyData) html=voters(false)+empty('Waiting for three matching reports and successful verification.');
  else if(page==='overview') html=stats()+`<div class="panels"><section class="card chart">${chart()}</section>${voters(true)}</div>
    <section class="card">${title('Latest blocks',more('blocks'))}${table('blocks',blocks.slice(0,5))}</section>`;
  else {
    const list=page==='accounts'?accounts:blocks;
    const paging=`<div class="pager"><button data-step="-1" ${offset===0?'disabled':''}>Previous</button><button data-step="1" ${offset+size>=list.length?'disabled':''}>Next</button></div>`;
    html=`<section class="card">${title(list.length?`${offset+1}–${Math.min(list.length,offset+size)} of ${list.length}`:'0 records',paging)}${table(page,list.slice(offset,offset+size))}</section>`;
  }
  if(historyData)html+=`<div class="chain">Genesis ${openBtn('block',0,short(historyData.chain),'mono')}<span>·</span> Latest verified tip ${blockLink(blocks.length)}</div>`;
  $('#content').innerHTML=html;
}

function navigate() {
  const route=location.hash.slice(1);
  page=Object.hasOwn(pages,route)?route:'overview';
  offset=0;
  $('h1').textContent=pages[page];
  for(const a of document.querySelectorAll('nav a')) {
    if(a.hash==='#'+page)a.setAttribute('aria-current','page');
    else a.removeAttribute('aria-current');
  }
  render();
  window.scrollTo(0,0);
}


const full = s => /^(?:sz1)?[a-f0-9]{96}$/i.test(s) ? `<div class="full"><code>${s}</code><button data-copy="${s}" aria-label="Copy identifier">${icon('copy')}</button></div>` : 'Invalid identifier';
function detail(type,id) {
  const b=historyData?.blocks[Number(id)-1];
  let name, rows, extra='';
  if(type==='voter'){
    const v=state.voters[Number(id)-1];
    name='Voter 0'+v.id;
    rows=v.online?[['Height',number(v.height)],...(state.consensus==='distributed' ? [['Consensus','Distributed BFT · 3 of 4'],['Time slot',v.term],['Coordinator','Voter 0'+v.leader]] : state.consensus==='bft' ? [['Consensus','BFT · 3 of 4'],['Open round',v.term||'None']] : [['Reported leader',v.leader?'Voter 0'+v.leader:'Election in progress'],['Term',v.term]]),['Reported tip',full(v.tip)],['Matches displayed tip',v.tip===historyData?.tip?'Yes':'No']]:[['Status','Unavailable']];
  } else if(type==='account'){
    const a=accounts.find(x=>x.id===id);
    name=id===historyData.treasury?'Treasury':'Account';
    rows=[['Address',full(id)],['Balance',number(a.balance)+' SVRZ'],['Last nonce',a.nonce]];
    extra=title('Transfers · '+a.count)+table('transfers',blocks.filter(b=>b.from===id||b.to===id));
  } else if(!Number(id)){
    name='Genesis';
    rows=[['Chain ID',full(historyData.chain)],['Treasury',address(historyData.treasury)],['Initial supply',number(historyData.supply)+' SVRZ']];
  } else {
    const transfer=type==='transfer';
    name=transfer?'Transfer':'Block #'+b.height;
    rows=transfer?[['Transfer ID',full(b.transfer)],['Block',blockLink(b.height)]]:
      [['Block hash',full(b.hash)],['Previous',blockLink(b.height-1)+' '+short(b.previous)],['Author','Voter 0'+b.author],['Transfer',txLink(b)]];
    rows.push(['Timestamp',date(b.unix*1000)],['Amount',number(b.amount)+' SVRZ'],['From',address(b.from)],['To',address(b.to)],['Sender nonce',b.nonce]);
  }
  currentDetail=[type,id];
  $('#details').innerHTML=`<div class="title"><h2 id="heading">${name}</h2><button data-close aria-label="Close">${icon('close')}</button></div>
    <p class="stamp">${state.mode==='demo'?'Recorded demo':'Observer'} · ${date(state.observed)}</p>
    <dl>${rows.map(([k,v])=>`<div><dt>${k}</dt><dd>${v}</dd></div>`).join('')}</dl>${extra}`;
  if(!dialog.open)dialog.showModal();
  dialog.scrollTop=0;
  $('[data-close]').focus();
}

document.addEventListener('click',async e=>{
  if(!e.target.closest('.search'))$('#match').hidden=true;
  const el=e.target.closest('button');
  if(!el)return;
  const d=el.dataset;
  if(d.open)detail(d.open,d.id);
  if(d.close!==undefined)dialog.close();
  if(d.range){range=Number(d.range);$('.chart').innerHTML=chart();$('button[data-range="'+range+'"]').focus();}
  if(d.step){offset+=size*Number(d.step);render();}
  if(d.copy) {
    try {await navigator.clipboard.writeText(d.copy);el.textContent='Copied';}
    catch {window.getSelection().selectAllChildren(el.previousElementSibling);el.textContent='Selected';}
  }
});
$('form').addEventListener('submit',e=>{
  e.preventDefault();
  const q=$('#query').value.trim().toLowerCase();
  const matches=[];
  if(historyData && /^#?\d+$/.test(q) && Number(q.replace('#',''))<=blocks.length)matches.push(['block',Number(q.replace('#',''))]);
  else if(historyData && /^(sz1)?[0-9a-f]{6,}$/.test(q)){
    if(historyData.chain.startsWith(q))matches.push(['block',0]);
    for(const b of blocks){
      if(b.hash.startsWith(q))matches.push(['block',b.height]);
      if(b.transfer.startsWith(q))matches.push(['transfer',b.height]);
    }
    for(const a of accounts)if(a.id.startsWith(q))matches.push(['account',a.id]);
  }
  if(matches.length===1){$('#match').hidden=true;detail(...matches[0]);return;}
  $('#match').textContent=matches.length?'Multiple matches. Enter a longer prefix.':'No match. Try a block number or at least six hex digits of an identifier.';
  $('#match').hidden=false;
});
$('#query').oninput=()=>$('#match').hidden=true;
document.addEventListener('keydown',e=>{
  if(e.key==='/' && !dialog.open && e.target!==$('#query')){e.preventDefault();$('#query').focus();}
  if(e.key==='Escape')$('#match').hidden=true;
});

function message(error=''){
  const w=error||state?.warning||'';
  $('#warning').hidden=!w;
  $('#warning').textContent=w+(w && historyData?' Showing the last verified history from '+date(state.verified)+'.':'');
}
async function update() {
  try {
    const response=await fetch('snapshot.json',{cache:'no-store',signal:AbortSignal.timeout(8000)});
    if(!response.ok)throw Error();
    const next=await response.json();
    if(!['live','demo'].includes(next.mode))throw Error();
    const changed=state?.history?.tip!==next.history?.tip || !state;
    const refresh=changed || JSON.stringify(state?.voters)!==JSON.stringify(next.voters);
    state=next;
    lastSuccess=Date.now();
    if(changed){index(state.history);offset=0;}
    $('#mode').textContent=state.mode==='demo'?'Recorded demo':state.consensus==='distributed'?'Distributed BFT':state.consensus==='bft'?'BFT observer':'Raft observer';
    $('#sync').textContent=(state.mode==='demo'?'Recorded ':'Last observation ')+date(state.observed);
    message(next.mode==='live' && Date.now()-Date.parse(next.observed)>12000 ? 'Observation delayed.' : '');
    if(refresh){
      render();
      if(dialog.open)detail(...currentDetail);
    }
  } catch {
    message(state?'Observer connection lost.':'Waiting for the explorer service. Retrying…');
  } finally {
    if(state?.mode!=='demo')setTimeout(update,3000);
  }
}
setInterval(()=>{
  if(state?.mode==='live' && (Date.now()-lastSuccess>12000 || Date.now()-Date.parse(state.observed)>12000))
    message('Observation delayed.');
},3000);
window.addEventListener('hashchange',navigate);
navigate();
update();
