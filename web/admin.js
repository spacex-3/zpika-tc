const $ = id => document.getElementById(id);
const fmt = new Intl.NumberFormat('zh-CN', {maximumFractionDigits: 2});
function size(n) {
  const i = n >= 1e9 ? 3 : n >= 1e6 ? 2 : n >= 1000 ? 1 : 0;
  return fmt.format(n / (1000 ** i)) + ' ' + ['B','KB','MB','GB'][i];
}
const local = time => new Date(new Date(time).getTime()+28800000).toISOString().slice(0,16);
const stamp = t => local(t).replace('T',' ');
let rows = [], sort = 'Bytes', direction = -1, serial = 0;

function node(tag, text) {
  const el = document.createElement(tag);
  el.textContent = text;
  return el;
}
function metric(parent,title,value,n,max) {
  const el = document.createElement('div');
  el.append(node('small',title),node('strong',value));
  if (max) {
    const bar = document.createElement('progress');
    bar.setAttribute('aria-label',title);
    bar.max = max;
    bar.value = n;
    el.append(bar, node('small',fmt.format(n/max*100)+'%'));
    if (n/max>=0.8) el.className = 'warn';
  }
  $(parent).append(el);
}
function drawRows() {
  $('rows').replaceChildren();
  $('empty').hidden = rows.length !== 0;
  for (const btn of document.querySelectorAll('[data-sort]')) {
    btn.setAttribute('aria-pressed',String(sort===btn.dataset.sort));
    btn.classList.toggle('asc',direction===1);
  }
  rows.sort((a,b) => direction*(a[sort]-b[sort]));
  for (const r of rows) {
    const tr = document.createElement('tr');
    const username=node('td',r.Username || '—');
    username.className='username';
    username.dir='auto';
    const customer=node('td',r.ID || '待识别');
    const mobileName=node('bdi',username.textContent);
    mobileName.className='mobile-name';
    customer.append(mobileName);
    tr.append(customer,username);
    for (const v of [r.Images,r.Videos,r.Audio,size(r.Bytes),r.Files,size(r.Current),r.Last?stamp(r.Last):'—']) tr.append(node('td',v));
    $('rows').append(tr);
  }
}
function drawBuckets(c) {
  const scope=$('scope');
  const selected=scope.value;
  const details=c.Details||[];
  scope.replaceChildren(new Option('账户合计',''));
  $('bucket-rows').replaceChildren();
  for (const b of details) {
    scope.add(new Option(b.Label,b.Label));
    const tr=document.createElement('tr');
    const button=node('button',b.Label);
    button.title='查看每日峰值';
    button.onclick=()=>{scope.value=b.Label;scope.onchange();};
    tr.insertCell().append(button);
    const share=c.AllBytes?b.Bytes/c.AllBytes:0;
    const percent=node('td',fmt.format(share*100)+'%');
    const bar=document.createElement('progress');
    bar.value=share;
    bar.setAttribute('aria-label',b.Label+' 占比');
    percent.prepend(bar);
    const values=b.Peaks.filter(n=>n!==null);
    tr.append(node('td',fmt.format(b.Objects)),node('td',size(b.Bytes)),percent,
      node('td',values.length?size(Math.max(...values)):'暂无'),node('td',stamp(b.Sample)));
    $('bucket-rows').append(tr);
  }
  if (details.some(b=>b.Label===selected)) scope.value=selected;
  scope.onchange=()=>{
    const bucket=details.find(b=>b.Label===scope.value);
    for(const tr of $('bucket-rows').rows) tr.classList.toggle('selected',tr.cells[0].textContent===scope.value);
    drawTrend(c.Dates,bucket?bucket.Peaks:c.Peaks);
  };
  scope.onchange();
}
function drawCloud(c,guard) {
  $('guard').hidden=!guard?.Limit;
  if (guard?.Limit) {
    const paused=guard.State!=='open';
    $('guard').classList.toggle('caution',paused);
    const status=guard.State==='unknown'?'采样缺失或过期，已暂停上传':paused?'已暂停新上传':'允许上传';
    $('guard').textContent=status+' · 账户保护线 '+size(guard.Limit)+' · Bark 预警 70% / 85% / 95%';
  }
  $('cloud').hidden = !c;
  $('budget').replaceChildren();
  $('chart').replaceChildren();
  if (!c) {
    $('stamp').textContent = '暂无 Cloudflare 快照。标准存储每月免费 10 GB-month，A 类 100 万次，B 类 1000 万次。';
    return;
  }
  metric('storage','共享桶 · '+fmt.format(c.Objects)+' 个对象',size(c.BucketBytes));
  metric('storage','账户合计 · '+c.Buckets+' 个桶',size(c.AllBytes));
  $('stamp').textContent = '共享桶采样 '+stamp(c.Sample)+' · 同步 '+stamp(c.Updated)+(Date.now()-Date.parse(c.Updated)>7200000?' · 数据待更新':'');
  const average = c.Peaks.reduce((s,x)=>s+x,0)/c.Peaks.length;
  drawBuckets(c);
  metric('budget','标准存储 · 免费 10 GB-month',size(average),average,1e10);
  metric('budget','A 类操作 · 免费 100 万次',fmt.format(c.ClassA)+' 次',c.ClassA,1e6);
  metric('budget','B 类操作 · 免费 1000 万次',fmt.format(c.ClassB)+' 次',c.ClassB,1e7);
  $('method').textContent = '各桶日峰值相加后取平均。请求按操作类型估算，未分类 '+fmt.format(c.Other)+' 次。免费额度按月共享，实际费用以 Cloudflare 账单为准。';
}
function drawTrend(dates,peaks) {
  $('chart').replaceChildren();
  const values=peaks.filter(n=>n!==null);
  const summary=values.length?'日均峰值 '+size(values.reduce((s,x)=>s+x,0)/values.length)+' · '+values.length+' 天有采样':'暂无采样';
  $('average').textContent=summary;
  const max = Math.max(...values,1);
  const ns = 'http://www.w3.org/2000/svg';
  peaks.forEach((n,i) => {
    const svg = document.createElementNS(ns,'svg');
    if(n===null)svg.classList.add('missing');
    const label = dates[i]+' · '+(n===null?'无采样':size(n));
    const title = document.createElementNS(ns,'title');
    title.textContent = label;
    const rect = document.createElementNS(ns,'rect');
    const h = n/max*100;
    rect.setAttribute('height',h+'%');
    rect.setAttribute('y',100-h+'%');
    rect.setAttribute('width','100%');
    svg.setAttribute('tabindex','0');
    svg.setAttribute('aria-label',label);
    for (const ev of ['mouseenter','focus','click']) svg.addEventListener(ev,()=>{$('average').textContent=label;});
    for (const ev of ['mouseleave','blur']) svg.addEventListener(ev,()=>{$('average').textContent=summary;});
    svg.append(title,rect);
    $('chart').append(svg);
  });
  $('start').textContent=dates[0];
  $('end').textContent=dates.at(-1);
}
function draw(data) {
  rows = Object.values(data.rows);
  const sum = field=>rows.reduce((s,r)=>s+r[field],0);
  $('totals').replaceChildren();
  metric('totals','区间上传文件',fmt.format(sum('Images')+sum('Videos')+sum('Audio'))+' 个');
  metric('totals','区间上传量',size(sum('Bytes')));
  metric('totals','当前占用 · '+sum('Files')+' 个文件',size(sum('Current')));
  drawRows();
  $('note').textContent = '当前占用不受日期限制。完整记录始于 '+stamp(data.since)+'，更早仅含上线时留存的文件。'+(data.incomplete?'部分记录写入失败。':'');
  if (data.usernames_unavailable) $('note').textContent += ' 用户名暂时无法读取，请稍后刷新。';
  $('storage').replaceChildren();
  metric('storage','图床实时占用 · 上限 '+size(data.capacity),size(data.used),data.used,data.capacity);
  drawCloud(data.cloud,data.guard);
  $('updated').textContent=stamp(data.now)+' 北京时间';
}
function dates() {
  const days = Number($('range').value);
  if (!days) return;
  const today = Date.parse(local(Date.now()).slice(0,10)+'T00:00:00+08:00');
  $('from').value = local(today-(days-1)*86400000);
  $('to').value = local(today+86400000);
}
function loggedIn(active) {
  $('login').hidden=active;
  $('dashboard').hidden=$('logout').hidden=!active;
  if(!active) {
    rows=[];
    for(const id of ['rows','totals','storage','chart','budget','scope','bucket-rows','guard']) $(id).replaceChildren();
    $('uid').value='';
  }
}
async function request(path,body) {
  const res=await fetch('/admin/'+path,body ? {method:'POST',headers:{'Content-Type':'application/json','X-TC-Admin':'1'},body:JSON.stringify(body)}:{cache:'no-store'});
  if(res.status===401) {
    loggedIn(false);
    if(body) throw Error('管理口令无效');
    return;
  }
  if(res.status===429) throw Error('尝试过多，请稍后再试');
  if(!res.ok) throw Error('请求失败，请稍后重试');
  return res.json();
}
async function refresh() {
  const id=++serial;
  dates();
  const from=$('from').value.slice(0,16)+':00+08:00',to=$('to').value.slice(0,16)+':00+08:00';
  const span=Date.parse(to)-Date.parse(from);
  if(!(span>0 && span<=91*86400000)) throw Error('请选择有效时间，单次查询最多 91 天');
  const query=new URLSearchParams({from,to,uid:$('uid').value,kind:$('kind').value});
  const data=await request('usage?'+query);
  if(id!==serial||!data)return;
  draw(data);
  loggedIn(true);
}
async function action(fn) {
  $('message').textContent='';
  try {await fn();} catch(e) {$('message').textContent=e.message;}
}
$('range').onchange=dates;
$('from').oninput=$('to').oninput=()=>{$('range').value='0';};
$('filters').onsubmit=e=>{e.preventDefault();action(refresh);};
$('refresh').onclick=()=>action(refresh);
$('login').onsubmit=e=>{
  e.preventDefault();
  const password=$('password').value;
  $('password').value='';
  action(async()=>{await request('login',{password});await refresh();});
};
$('logout').onclick=()=>action(async()=>{
  serial++;
  await request('logout',{});
  location.replace('/admin');
});
for(const button of document.querySelectorAll('[data-sort]')) button.onclick=()=>{
  direction=sort===button.dataset.sort?-direction:-1;
  sort=button.dataset.sort;
  drawRows();
};
action(refresh);
