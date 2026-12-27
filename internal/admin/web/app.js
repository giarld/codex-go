'use strict'
const $=s=>document.querySelector(s)
const $$=s=>Array.from(document.querySelectorAll(s))
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))
const icons={
 user:'M16 8a4 4 0 1 1-8 0 4 4 0 1 1 8 0 M4 21v-2a5 5 0 0 1 5-5h6a5 5 0 0 1 5 5v2',
 accounts:'M15 8a4 4 0 1 1-8 0 4 4 0 1 1 8 0 M3 20v-2a5 5 0 0 1 5-5h6a5 5 0 0 1 5 5v2 M19 7h4 M21 5v4',
 home:'M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
 server:'M3 4h18v6H3z M3 14h18v6H3z M6 7h2 M6 17h2',
 cube:'m12 2 9 5v10l-9 5-9-5V7z M3 7l9 5 9-5 M12 12v10 M8 5l9 5',
 link:'M10 13a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-2 2 M14 11a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l2-2',
 moon:'M20 15A9 9 0 0 1 9 3a9 9 0 1 0 11 12Z',
 sun:'M16 12a4 4 0 1 0-8 0 4 4 0 0 0 8 0 M12 2v2 M12 20v2 M2 12h2 M20 12h2 M5 5l1 1 M18 18l1 1 M5 19l1-1 M18 6l1-1',
 refresh:'M3 11a9 9 0 0 1 15-6l2 3 M20 3v5h-5 M21 13a9 9 0 0 1-15 6l-2-3 M4 21v-5h5',
 arrow:'M4 12h16 M14 6l6 6-6 6',
 up:'M6 15l6-6 6 6',down:'M6 9l6 6 6-6',
 grip:'M9 5h.1M15 5h.1M9 12h.1M15 12h.1M9 19h.1M15 19h.1',
 sort:'M7 20V4L3 8M7 4l4 4M17 4v16l4-4M17 20l-4-4',
 plus:'M12 5v14 M5 12h14', close:'m6 6 12 12 M6 18 18 6',
 activity:'M2 12h5l3-8 4 16 3-8h5',
 chart:'M3 3v18h18 M8 16v-5 M13 16V5 M18 16V9',
 coin:'M21 12a9 9 0 1 1-18 0 9 9 0 1 1 18 0 M8 9h8 M12 9v7',
 pencil:'M14 5l5 5 M3 21l1-5L17 3a2 2 0 0 1 3 0l1 1a2 2 0 0 1 0 3L8 20Z',
 trash:'M3 6h18 M9 6V3h6v3 M5 6l1 15h12l1-15 M10 10v7 M14 10v7',
 download:'M12 3v12 M7 10l5 5 5-5 M4 16v5h16v-5'
}
const icon=(id,size=17)=>`<svg width="${size}" height="${size}" viewBox="0 0 24 24" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="${icons[id]}"/></svg>`
const button=(action,text,i='',cls='',id='')=>`<button type="button" data-action="${action}" data-id="${esc(id)}" class="${cls}">${i?icon(i):''}${text}</button>`
const pill=(text,cls='')=>`<span class="pill ${cls}">${esc(text)}</span>`
const pages={home:'概览',accounts:'订阅账号',server:'供应商',cube:'模型目录',chart:'统计',link:'原生接入'}
const num=v=>Number(v||0).toLocaleString('zh-CN')
let state,view='home',noticeTimer,activity=false,updated='',session=sessionStorage.getItem('session')||''
const editor=$('#editor'),confirmBox=$('#confirm')
function setTheme(theme){
 document.documentElement.dataset.theme=theme
 $('#theme').innerHTML=icon(theme==='dark'?'sun':'moon',20)
 localStorage.setItem('theme',theme)
}
setTheme(localStorage.getItem('theme')||(matchMedia('(prefers-color-scheme:dark)').matches?'dark':'light'))
$('#theme').onclick=()=>setTheme(document.documentElement.dataset.theme==='dark'?'light':'dark')
function toast(msg){
 $('#toast').textContent=msg;$('#toast').hidden=false
 clearTimeout(noticeTimer);noticeTimer=setTimeout(()=>$('#toast').hidden=true,4300)
}
const reopenHint='通过 codex-go 重新打开管理台。'
const restoreHint='若无法启动网关，请运行 codex-go restore 恢复官方直连，再重启客户端。'
function accessError(reason){
 return Error(state?reason+'。'+reopenHint:reason)
}
async function api(action,payload={}){
 let r
 try{r=await fetch('/admin/api/'+action,{method:'POST',headers:{'Content-Type':'application/json','X-Codex-Go':'admin','X-Session':session},body:JSON.stringify(payload),signal:AbortSignal.timeout(action.startsWith('account/')?35000:18000)})}
 catch{throw accessError('无法连接本机网关')}
 const data=await r.json()
 if(r.status===401)throw accessError(data.error)
 if(!r.ok)throw Error(data.error||'操作失败')
 return data
}
async function checkUpdate(){
 const link=$('#update')
 try{
   const {version,url}=await api('update')
   if(!state||!version||!url)return
   link.insertAdjacentHTML('afterbegin',icon('download',15))
   link.href=url
   link.querySelector('span').textContent='v'+version
   link.title='下载更新 v'+version+'（安装前请先停止网关）'
   link.setAttribute('aria-label',link.title)
   link.hidden=false
 }catch{/* 更新检测失败不影响管理台。 */}
}
function ask(title,body,yes){
 return new Promise(resolve=>{
 confirmBox.innerHTML=`<div class="panelBody"><h2 id="confirm-title">${title}</h2><p class="spacer">${esc(body)}</p></div><div class="formFoot">${button('cancel','取消')}${button('yes',yes,'','primary')}</div>`
 confirmBox.returnValue=''
 confirmBox.onclose=()=>resolve(confirmBox.returnValue==='yes')
 confirmBox.showModal()
 })
}
function diagram(){
 return `<svg viewBox="0 0 360 184" class="diagram" aria-hidden="true"><defs><pattern id="grid" width="13" height="13" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r="1" fill="currentColor" opacity=".16"/></pattern></defs><rect width="360" height="184" fill="url(#grid)"/><g fill="none" stroke="currentColor" stroke-width="1.6"><path opacity=".55" d="M39 92H285M151 92C221 92 191 34 239 34H285 M151 92C221 92 191 150 239 150H285"/><path stroke-dasharray="3 5" d="M96 92h30M222 92h46M244 34h26M244 150h26"/></g><g fill="currentColor"><circle cx="91" cy="92" r="4"/><circle cx="241" cy="34" r="4"/><circle cx="225" cy="92" r="4"/><circle cx="247" cy="150" r="4"/></g><g fill="var(--card)" stroke="var(--grid)" stroke-width="1.5"><rect x="11" y="68" width="48" height="48" rx="13"/><rect x="275" y="13" width="42" height="42" rx="11"/><rect x="275" y="71" width="42" height="42" rx="11"/><rect x="275" y="129" width="42" height="42" rx="11"/></g><rect x="114" y="54" width="76" height="76" rx="21" fill="currentColor" opacity=".12"/><rect x="121" y="61" width="62" height="62" rx="16" fill="#007760"/><g stroke="white" fill="none" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"><path d="m137 82 10 10-10 10m18 0h13m-12-20h11v11m-11 0 11-11"/></g><g stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" stroke-linecap="round"><path d="m31 85-7 7 7 7m8-14 7 7-7 7 M296 23l10 6v11l-10 6-10-6V29z M286 29l10 6 10-6 M296 35v11 M287 85h18v6h-18z M287 95h18v6h-18z M286 150h5l4-9 4 18 3-9h4"/></g></svg>`
}
const tokenTotal=s=>s?.usage_reports?num(s.input_tokens+s.output_tokens):'—'
const hitRate=s=>s?.cache_input_tokens?(100*s.cached_tokens/s.cache_input_tokens).toFixed(1)+'%':'未报告'
function suppliers(){
 const entries=Object.entries(state.providers||{})
 if(!entries.length)return '<div class="empty">还没有供应商，点击“添加供应商”开始配置。</div>'
 return `<div class="tableWrap"><table class="suppliers"><thead><tr><th>供应商</th><th>状态</th><th class="columnHide">启用模型</th><th class="columnHide">请求数</th><th class="columnHide">Token</th><th class="columnHide">缓存命中率</th><th class="columnHide">最近耗时</th><th>操作</th></tr></thead><tbody>${entries.map(([id,p],i)=>{
 const s=state.stats[id],key=state.keys[id]
 const enabled=p.Enabled?(p.Models||[]).filter(m=>m.Enabled).length:0
 return `<tr><td><div class="name"><span class="avatar a${i%4}">${esc((p.Name||id)[0].toUpperCase())}</span><div>${esc(p.Name||id)}<small>${esc(id)}</small></div></div></td><td>${!p.Enabled?pill('未启用'):key==='missing'?pill('缺少密钥','warn'):pill('已启用','dot ok')}</td><td class="columnHide">${enabled} / ${(p.Models||[]).length}</td><td class="columnHide">${num(s?.requests)}</td><td class="columnHide">${tokenTotal(s)}</td><td class="columnHide">${hitRate(s)}</td><td class="columnHide">${s?.requests>s?.inflight?s.last_ms+' ms':'—'}</td><td>${button('edit','配置','pencil','plain link',id)}</td></tr>`
 }).join('')}</tbody></table></div>`
}
function speeds(m){
 const names={priority:'Fast',fast:'Fast',ultrafast:'Ultrafast'}
 return [...new Set([...(m.service_tiers||[]).map(x=>x.id),...(m.additional_speed_tiers||[])].map(id=>Object.hasOwn(names,id)?names[id]:id))]
}
const isVisible=slug=>state.hidden?.[slug]!==true
function catalogRows(){
 const rows=(state.native.official||[]).filter(m=>m.visibility==='list').map(m=>({
   name:m.display_name||m.slug,slug:m.slug,source:'官方订阅',
   modes:[...(m.supported_reasoning_levels||[]).map(x=>x.effort),...speeds(m)].join(' · ')
 }))
 for(const [id,p] of Object.entries(state.providers||{})){
   if(!p.Enabled)continue
   for(const m of p.Models||[]){
     if(!m.Enabled)continue
     const alias=m.Alias||m.ID
     rows.push({name:m.DisplayName||p.Name+' / '+alias,slug:id+'/'+alias,source:p.Name,modes:(m.Efforts||[]).join(' · '),id})
   }
 }
 for(const a of state.accounts||[]){
   for(const m of a.Models||[])rows.push({name:m.DisplayName,slug:a.ID+'/'+m.ID,source:a.Name,
     modes:[...(m.Efforts||[]),...(m.Fast?['Fast']:[])].join(' · '),linked:true})
 }
 const byID=new Map(rows.map(row=>[row.slug,row]))
 return (state.order||[]).map(slug=>byID.get(slug))
}
function models(rows,shown){
 const n=state.native
 const hint=state.issue||(!n.active?'设置在原生接入后生效，官方直连不受影响。':n.pending?'请更新统一目录并重启 Codex，使更改生效。':'设置与统一目录一致。')
 return `<div class="panel">
 <div class="line panelHead"><div><h2>在 Codex 中显示 · ${shown} / ${rows.length}</h2>
 <p class="sub">${esc(hint)}</p></div><div class="chips catalogTools"><input id="filter" type="search" placeholder="搜索模型名称、ID 或供应商" aria-label="搜索模型">
 ${rows.length>1||state.customOrder?button('sort','调整排序','sort'):''}</div></div>
 <div class="tableWrap"><table class="catalog"><thead><tr><th>名称 / 模型 ID</th><th>来源</th><th class="columnHide">推理与速度</th><th>显示</th><th>配置</th></tr></thead>
 <tbody>${rows.map(({name,slug,source,modes,id,linked})=>`<tr>
 <td><div class="name"><div>${esc(name)}<small class="mono">${esc(slug)}</small></div></div></td>
 <td>${pill(source,id?'':'ok')}</td><td class="columnHide"><small>${esc(modes||'上游默认')}</small></td>
 <td><button type="button" role="switch" class="modelSwitch" data-action="visibility" data-id="${esc(slug)}" aria-label="在 Codex 中显示 ${esc(slug)}" aria-checked="${isVisible(slug)}"></button></td>
 <td>${linked?button('nav','订阅','','plain link','accounts'):id?button('edit','编辑','','plain link',id):'<small>原生</small>'}</td></tr>`).join('')}</tbody></table></div>
 <div id="empty" class="empty" ${rows.length?'hidden':''}>没有匹配的模型</div></div>`
}
function sortModels(){
 const rows=catalogRows().filter(row=>isVisible(row.slug))
 const hint=rows.length>1?'拖动模型或使用上下箭头调整顺序。手动排序会保留隐藏模型的位置。':'请在模型目录中开启至少两个模型的显示开关，再调整顺序。'
 editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">调整模型排序</h2>
 <button type="button" data-action="close" class="icon" aria-label="关闭">${icon('close')}</button></div>
 <div class="panelBody"><p class="sub">${hint}</p>
 <ol id="orderList">${rows.map(({slug,name,source})=>`<li draggable="true" data-id="${esc(slug)}">
 <span class="grip">${icon('grip',20)}</span>
 <div class="orderName">${esc(name)}<small class="mono">${esc(slug)}</small></div>
 ${pill(source)}
 <button type="button" class="plain" data-step="-1" aria-label="上移 ${esc(slug)}">${icon('up',20)}</button>
 <button type="button" class="plain" data-step="1" aria-label="下移 ${esc(slug)}">${icon('down',20)}</button>
 </li>`).join('')}</ol></div>
 <div class="formFoot"><button type="button" class="plain link" id="defaultOrder">恢复默认</button><span role="alert" id="feedback"></span>
 ${button('close','取消')}${button('saveOrder','保存排序','','primary')}</div>`
 const list=$('#orderList'),save=$('[data-action=saveOrder]'),reset=$('#defaultOrder')
 const items=new Map(Array.from(list.children,li=>[li.dataset.id,li]))
 function update(useDefault){
   list.dataset.reset=String(useDefault)
   const changed=Array.from(list.children).some((li,i)=>li.dataset.id!==rows[i].slug)
   save.disabled=!changed&&!(useDefault&&state.customOrder)
   reset.disabled=useDefault||(!changed&&!state.customOrder)
   for(const li of list.children){
     li.querySelector('[data-step="-1"]').disabled=!li.previousElementSibling
     li.querySelector('[data-step="1"]').disabled=!li.nextElementSibling
   }
 }
 function move(li,target){
   if(!target||li===target)return
   const down=li.compareDocumentPosition(target)&Node.DOCUMENT_POSITION_FOLLOWING
   list.insertBefore(li,down?target.nextElementSibling:target)
   update(false)
   li.scrollIntoView({block:'nearest'})
 }
 reset.onclick=()=>{
   for(const slug of state.defaultOrder||[])if(items.has(slug))list.append(items.get(slug))
   update(true)
   editor.scrollTop=0
 }
 list.onclick=e=>{
   const b=e.target.closest('[data-step]')
   if(!b)return
   const li=b.closest('li')
   move(li,b.dataset.step==='1'?li.nextElementSibling:li.previousElementSibling)
   const focus=b.disabled?li.querySelector('button:enabled'):b
   focus?.focus({preventScroll:true})
 }
 let dragged
 list.ondragstart=e=>{
   dragged=e.target.closest('li')
   e.dataTransfer.effectAllowed='move'
   e.dataTransfer.setData('application/x-codex-go-model',dragged.dataset.id)
   dragged.classList.add('dragging')
 }
 function clearDrop(){
   list.querySelector('.before,.after')?.classList.remove('before','after')
 }
 list.ondragover=e=>{
   if(!dragged)return
   e.preventDefault()
   clearDrop()
   const target=e.target.closest('li')
   if(target&&target!==dragged)target.classList.add(dragged.compareDocumentPosition(target)&Node.DOCUMENT_POSITION_FOLLOWING?'after':'before')
 }
 list.ondrop=e=>{
   e.preventDefault()
   if(dragged)move(dragged,e.target.closest('li'))
 }
 list.ondragend=()=>{
   clearDrop()
   dragged?.classList.remove('dragging')
   dragged=null
 }
 update(false)
 editor.showModal()
 editor.scrollTop=0
}
function capabilities(entries){
 const models=(entries||[]).filter(m=>m.visibility==='list')
 if(!models.length)return ''
 const count=(k,tier)=>models.filter(m=>tier?speeds(m).includes(k):(m.supported_reasoning_levels||[]).some(e=>e.effort===k)).length
 const levels=[['Ultra','ultra',false],['Fast','Fast',true],['持续模式','persistent',false]]
 const tags=levels.map(([name,key,tier])=>{const n=count(key,tier);return pill(name+' · '+(n?n+' 个模型':'未列出'),n?'ok':'')})
 return '<section class="panel panelBody"><h2>官方目录中的模式</h2><div class="chips spacer">'+tags.join('')+'</div><p class="sub spacer">Ultra 控制推理和任务委派，Fast 是速度档位。这里显示缓存中的声明，实际可用性由账号、客户端与服务端决定。</p></section>'
}
function render(){
 const n=state.native,ps=Object.values(state.providers||{})
 const rows=catalogRows()
 const shown=rows.filter(r=>isVisible(r.slug)),third=shown.filter(r=>r.id).length,linked=shown.filter(r=>r.linked).length,official=shown.length-third-linked
 const headline={home:'网关概览',accounts:'订阅账号',server:'供应商管理',cube:'模型目录',link:'原生接入'}[view]
 $('nav').innerHTML=Object.entries(pages).map(([k,v])=>`<button class="tab" data-action="nav" data-id="${k}" ${view===k?'aria-current="page"':''}>${icon(k)}${v}</button>`).join('')
 $('#status').textContent='运行中'
 $('footer').hidden=false
 const mins=Math.floor((Date.now()-Date.parse(state.started))/60000)
 $('#info').textContent='codex-go '+state.version+'   ·   '+state.address+'   ·   已运行 '+(mins>0?mins+' 分钟':'不足 1 分钟')
 usagePage.close()
 if(view!=='accounts')accountPage.close()
 document.title=view==='chart'?'用量统计 · codex-go':'codex-go · 本地管理台'
 if(view==='chart'){usagePage.open();return}
 let html=`<div class="line title"><div><h1>${headline}</h1><div class="sub">${{home:'本机服务  ·  数据更新于 '+updated,accounts:'关联账号登录一次即可使用模型和查询额度。模型推理优先使用 WebSocket。',server:'仅在你点击测试或获取模型时访问供应商。',cube:'开关自动保存。隐藏模型后，仍可通过模型 ID 调用。',link:'保留内置 openai 供应商，在原生客户端加载合并后的目录。'}[view]}</div></div><div class="chips">${button('refresh','刷新','refresh')}${view==='server'?button('add','添加供应商','plus','primary'):view==='cube'?button('nav','前往原生接入','arrow',n.pending?'primary':'','link'):''}</div></div>`
 if(view==='accounts')html+=accountPage.render()
 if(view==='home'){
 const hasExtraModels=rows.some(r=>r.id||r.linked)
 html+=`<section class="hero">${diagram()}<div class="kicker">原生模型列表　/　${n.active?'已接入':'尚未接入'}</div><h2>${n.active?'统一目录已配置':hasExtraModels?'把模型加入原生选择器':'只用官方模型也能接入'}</h2><p class="sub">${n.active?'已接入的模型请求都经过本机网关。请保持服务运行。':'启用前请检查配置变更。启用后官方推理请求也会经过本机。'}</p>
 <div class="heroActions">${button('nav',n.active?'管理接入':'预览原生接入','arrow','primary','link')}${!hasExtraModels?button('nav','关联订阅账号','accounts','','accounts'):''}</div></section>`
 const requests=(name,s)=>[name+'请求 · 72h',num(s.requests),'activity',num(s.inflight)+' 处理中 · '+num(s.errors)+' 错误']
 const metrics=[['目录可见模型',shown.length,'cube',official+' 原生 · '+linked+' 关联 · '+third+' 第三方'],['已启用供应商',ps.filter(p=>p.Enabled).length,'server','共 '+ps.length+' 个第三方供应商'],requests('原生订阅',state.subscription),requests('第三方',state.third_party)]
 html+=`<section class="stats">${metrics.map(([k,v,i,note])=>`<div class="stat"><div class="line">${k}${icon(i,18)}</div><b>${v}</b><small>${note}</small></div>`).join('')}</section>`
 html+=`<section class="panel panelBody line"><div><h2>跟随系统启动</h2>
 <p class="sub" id="startupHint">${esc(state.autostartIssue||'登录系统时后台启动网关，不打开浏览器。')}</p></div>
 <button type="button" role="switch" class="modelSwitch" data-action="autostart" aria-label="跟随系统启动" aria-describedby="startupHint" aria-checked="${state.autostart}" ${state.autostartIssue?'disabled':''}></button></section>`
 if(state.storage_error)html+='<p class="notice warn">本机用量文件读写异常，统计可能不完整。</p>'
 }
 if(view==='home'||view==='server'){
 html+=`<section class="panel"><div class="line panelHead"><h2>第三方供应商</h2>${view==='home'?button('add','添加供应商','plus','plain link'):button('reload','重新载入配置','refresh','plain link')}</div>${ps.length?'<div class="supplierNote sub">请求数、Token 和缓存命中率按近 72 小时统计。</div>':''}${suppliers()}</section>`
 }
 if(view==='cube'){
   const hidden=rows.filter(r=>!isVisible(r.slug))
   html+=models(shown.concat(hidden),shown.length)
 }
 if(view==='link'){
 html+=`<section class="panel"><div class="line panelHead"><h2>Codex CLI 与桌面客户端</h2>${pill(n.active?'已接入':'未接入',n.active?'dot ok':'')}</div><div class="box"><div class="notice warn">实验性接入。官方推理也会经过本机，只向官方端点转发原生认证。切换账号或供应商可能传输完整对话和代码，并使用所选账号的订阅或积分。网关离线时，请运行 codex-go start。${restoreHint}</div>
 <p class="spacer">统一目录将显示 ${official} 个原生模型、${linked} 个关联订阅模型和 ${third} 个第三方模型。隐藏的模型仍可按 ID 调用。</p>
 ${n.pending?'<div class="notice warn spacer">当前目录与预览不同。更新会先备份现有目录，完成后请重启原生客户端。</div>':''}
 <p class="sub spacer">配置文件　${esc(n.config)}</p><pre>${esc(n.preview)}</pre>
 <p class="sub">首次接入会备份原配置。保存后完全退出再打开原生客户端。子代理、Computer Use 和高阶模式的在线可用性仍需按账号验证。</p>
 ${state.issue?`<div class="notice warn spacer">${esc(state.issue)}</div>`:''}
 <div class="chips spacer">${!state.issue?button('integrate',n.active?'更新统一目录':'备份并接入','link','primary'):''}${n.active?button('restore','恢复官方直连','','danger'):''}</div></div></section>
 ${capabilities(n.official)}`
 }
 $('#page').innerHTML=html
 if(view==='accounts')accountPage.open()
 if($('#filter'))$('#filter').oninput=e=>{
 const v=e.target.value.trim().toLowerCase()
 const rows=$$('tbody tr')
 for(const tr of rows)tr.hidden=!tr.textContent.toLowerCase().includes(v)
 $('#empty').hidden=rows.some(r=>!r.hidden)
 }
}

const field=(name,title,value='',extra='')=>`<label>${title}<input name="${name}" value="${esc(value)}" ${extra}></label>`
const check=(name,title,on)=>`<label class="check"><input type="checkbox" name="${name}" ${on?'checked':''}>${title}</label>`
function windowHint(id){
 const value=state.native.presets?.[id]?.context_window
 return value>0?'同名模型 '+num(value):'默认 '+num(state.defaultWindow)
}
function row(m={}){
 return `<div class="row"><input name="active" type="checkbox" aria-label="启用此模型" ${m.Enabled!==false?'checked':''}>
 ${field('id','',m.ID,'aria-label="上游模型 ID" placeholder="上游模型 ID" required')}
 ${field('alias','',m.Alias,'aria-label="模型别名" placeholder="别名（可选）"')}
 <button type="button" class="icon danger" aria-label="删除模型" data-action="remove">${icon('trash')}</button>
 <details><summary>${esc(m.DisplayName||'显示名称与模型能力')}</summary><div class="fields">
 ${field('name','显示名称',m.DisplayName)}${field('window','上下文窗口（token）',m.Window||'','type="number" min="0" placeholder="'+windowHint(m.ID)+'"')}
 ${field('efforts','推理级别，用逗号分隔',(m.Efforts||[]).join(', '),'placeholder="low, medium, high"')}${field('default','默认推理级别',m.Default)}
 ${field('priority','默认排序（小值靠前）',m.Priority||0,'type="number" min="0"')}
 <div class="chips">${check('image','图片输入',m.Image)}${check('audio','音频输入',m.Audio)}${check('summary','推理摘要',m.Summary)}</div>
 </div></details></div>`
}
let existing=''
function edit(id=''){
 existing=id
 const p=state.providers?.[id]||{Enabled:true}
 const stored=state.keys[id]==='encrypted'
 const env=!stored&&p.KeyEnv&&state.keys[id]==='env'
 editor.innerHTML=`<form id="form" autocomplete="off"><div class="dialogHead"><h2 id="editor-title">${id?'配置 '+esc(p.Name):'添加供应商'}</h2><button type="button" data-action="close" class="icon" aria-label="关闭">${icon('close')}</button></div>
 <div class="panelBody"><div class="fields">
 ${field('providerName','供应商名称',p.Name,'placeholder="如 我的服务" required')}
 ${field('providerID','供应商 ID',id,'placeholder="如 my-service" required pattern="[a-z][a-z0-9_\\-]{0,62}" '+(id?'disabled':''))}
 <div class="wide">${field('url','API 地址',p.BaseURL,'type="url" placeholder="https://example.com/v1" required')}</div>
 <label>认证方式<select name="mode"><option value="protected">本机加密保存</option><option value="env" ${env?'selected':''}>环境变量</option></select></label>
 <div id="secret">${field('key','API Key','','type="password" autocomplete="new-password" placeholder="'+(stored?'留空保留现有密钥':'输入供应商密钥')+'"')}</div>
 <div id="env">${field('variable','环境变量名',p.KeyEnv,'placeholder="PROVIDER_API_KEY"')}</div>
 <div class="wide chips">${check('enabled','启用供应商',p.Enabled)}${check('private','允许内网',p.AllowPrivate)}${check('http','允许明文 HTTP',p.AllowHTTP)}${check('loop','允许本机上游',p.AllowLoopback)}</div></div>
 <div class="notice warn" id="httpWarn" hidden>明文 HTTP 会暴露密钥和会话内容，仅限受信网络。</div>
 <div class="line section"><h3>模型与别名</h3><div class="chips">${button('test','测试连接','activity')}${button('discover','获取模型','download')}${button('row','手动添加','plus')}</div></div>
 <p class="sub">测试和获取只请求该地址的 /models。勾选要启用的模型，别名中不能有斜杠。</p>
 <div id="probe" role="status"></div>
 <div id="discovery" hidden>
 <div class="line selectionBar"><span id="selectionCount" role="status"></span>${button('import','加入所选模型','plus','primary')}</div>
 <div id="discovered" role="group" aria-label="可选模型"></div>
 </div>
 <div id="rows">${(p.Models||[]).map(row).join('')}</div>
 <p class="sub">窗口留空或填 0 时，统一目录按上游模型 ID 使用同名官方模型的默认窗口，未匹配时采用 ${num(state.defaultWindow)} token。若供应商限制更低，请手动填写实际值，以便 Codex 及时压缩。</p>
 <p class="sub spacer">启用后，供应商可能收到历史消息、代码和工具结果。保存会备份并重新生成网关 TOML，原注释保留在备份中。</p></div>
 <div class="formFoot">${id?button('delete','删除','','plain danger'):''}<span role="alert" id="feedback"></span>${button('close','取消')}<button class="primary" type="submit">保存配置</button></div></form>`
 const f=$('#form').elements
 function toggle(){
 $('#secret').hidden=f.mode.value==='env'
 $('#env').hidden=!$('#secret').hidden
 $('#httpWarn').hidden=!f.http.checked
 }
 f.mode.onchange=toggle;f.http.onchange=toggle;toggle()
 $('#discovered').onchange=updateSelection
 $('#rows').oninput=e=>{
 if(e.target.name==='id')e.target.closest('.row').querySelector('[name=window]').placeholder=windowHint(e.target.value.trim())
 }
 $('#form').onsubmit=e=>{e.preventDefault();act('save')}
 editor.showModal();editor.scrollTop=0
}
editor.onclose=()=>{editor.replaceChildren()}
function updateSelection(){
 const total=$('#discovered').childElementCount
 const count=$$('#discovered input:checked').length
 $('#selectionCount').textContent='共 '+total+' 个模型 · 已选 '+count+' 个'
 $('#discovery [data-action=import]').disabled=count===0
}
function payload(){
 const f=$('#form').elements
 const models=$$('#rows .row').map(r=>{
 const v=n=>r.querySelector('[name="'+n+'"]')
 return {ID:v('id').value.trim(),Alias:v('alias').value.trim(),DisplayName:v('name').value.trim(),
 Window:Number(v('window').value),Priority:Number(v('priority').value),Default:v('default').value.trim(),
 Efforts:v('efforts').value.split(/[,，\s]+/).filter(Boolean),Enabled:v('active').checked,
 Image:v('image').checked,Audio:v('audio').checked,Summary:v('summary').checked}
 })
 const env=f.mode.value==='env'
 const id=f.providerID.value.trim()
 if(!existing&&Object.hasOwn(state.providers||{},id))throw Error('该供应商 ID 已存在，请使用其他 ID')
 if(!f.providerID.reportValidity()||!f.providerName.reportValidity()||!f.url.reportValidity())throw Error('请填写有效的名称、ID 与 API 地址')
 return {ID:id,Key:env?'':f.key.value.trim(),UseStored:!env&&existing!==''&&state.keys[id]==='encrypted',Revision:state.revision,
 Provider:{Name:f.providerName.value.trim(),BaseURL:f.url.value.trim(),Type:'openai-responses',KeyEnv:env?f.variable.value.trim():'',
 Enabled:f.enabled.checked,AllowPrivate:f.private.checked,AllowLoopback:f.loop.checked,AllowHTTP:f.http.checked,Models:models}}
}
function load(data){
 state=data;updated=new Date().toLocaleTimeString('zh-CN',{hour12:false});render()
}
function offline(message){
 usagePage.close()
 accountPage.close()
 state=null
 $('#update').hidden=true
 $('nav').replaceChildren();$('footer').hidden=true;$('#status').textContent='未连接'
 $('#page').innerHTML=`<section class="panel panelBody"><h2>${esc(message)}</h2><p class="sub spacer">${reopenHint}${restoreHint}</p></section>`
}
async function act(action,id='',el=null){
 if(action==='yes'||action==='cancel'){confirmBox.close(action);return}
 if(activity)return
 if(action==='nav'){
   if(id!==view&&(id==='chart'||view==='chart')){
     history.replaceState({view},'')
     history.pushState({view:id},'',id==='chart'?'/admin/stats':'/admin')
   }
   view=id;render();window.scrollTo(0,0);return
 }
 if(action.startsWith('account-')){await accountPage.act(action,id);return}
 if(action==='sort'){sortModels();return}
 if(action==='edit'||action==='add'){edit(id);return}
 if(action==='close'){editor.close();return}
 if(action==='remove'){el.closest('.row').remove();return}
 if(action==='row'){
 $('#rows').insertAdjacentHTML('beforeend',row())
 $('#rows').lastElementChild.querySelector('[name=id]').focus();return
 }
 if(action==='import'){
 const selected=$$('#discovered input:checked')
 if(!selected.length)return
 const ids=new Set($$('#rows [name=id]').map(e=>e.value))
 for(const item of selected){
 if(!ids.has(item.value))$('#rows').insertAdjacentHTML('beforeend',row({ID:item.value,Alias:item.value.includes('/')?item.value.replaceAll('/','-'):''}))
 else for(const e of $$('#rows [name=id]'))if(e.value===item.value)e.closest('.row').querySelector('[name=active]').checked=true
 }
 $('#discovery').hidden=true;$('#probe').textContent='已加入 '+selected.length+' 个模型，请保存配置。';return
 }
 if($('#feedback'))$('#feedback').textContent=''
 activity=true
 const old=el?.innerHTML
 if(el&&el.getAttribute('role')!=='switch'){el.disabled=true;el.textContent='处理中…'}
 try{
 let data
 switch(action){
 case 'test':case 'discover':{
 const p=payload()
 $('#probe').textContent='正在连接…';$('#discovery').hidden=true
 const result=await api(action,p)
 $('#probe').textContent=action==='test'?'连接成功，模型列表接口已响应。':''
 if(action==='discover'){
 $('#discovered').innerHTML=result.models.map(x=>`<label class="check"><input type="checkbox" value="${esc(x)}">${esc(x)}</label>`).join('')
 updateSelection()
 $('#discovery').hidden=false
 $('#discovered').scrollTop=0
 $('#discovery').scrollIntoView({block:'nearest'})
 }
 return
 }
 case 'saveOrder':case 'visibility':{
 if(action==='saveOrder'){
   const list=$('#orderList')
   // The API validates the full catalog. Only replace visible positions.
   const visible=Array.from(list.children,li=>li.dataset.id)
   let i=0
   const order=list.dataset.reset==='true'?[]:state.order.map(slug=>isVisible(slug)?visible[i++]:slug)
   data=await api('order',{Order:order,Revision:state.revision})
   editor.close()
 }else{
   data=await api('visibility',{ID:id,Visible:!isVisible(id),Revision:state.revision})
 }
 const filter=$('#filter').value
 // Regrouping moves the toggled model. Stay in the same filtered row so
 // keyboard navigation continues with neighboring models, not the footer.
 const switches=()=>$$('.catalog tr:not([hidden]) .modelSwitch')
 const position=action==='visibility'?switches().indexOf(el):-1
 load(data)
 $('#filter').value=filter
 $('#filter').dispatchEvent(new Event('input'))
 if(action==='saveOrder')$('[data-action=sort]')?.focus({preventScroll:true})
 else{
   const matches=switches()
   const focus=matches[Math.min(position,matches.length-1)]||$('#filter')
   focus.focus({preventScroll:true})
   focus.scrollIntoView({block:'nearest',inline:'nearest'})
 }
 toast(data.native.pending?'已保存，请更新统一目录并重启 Codex':'目录设置已保存')
 return
 }
 case 'save':
 data=await api('save',payload());editor.close()
 toast(data.native.active?'配置已保存，请到原生接入更新统一目录':'配置已保存并生效');break
 case 'delete':
 if(!await ask('删除供应商','此操作会移除该供应商、已保存密钥及其全部模型。','删除'))return
 data=await api('delete',{ID:existing,Revision:state.revision});editor.close();toast('供应商已删除');break
 case 'integrate':
 if(!await ask('确认更新原生配置','官方请求会经过本机网关。切换到关联账号或第三方会发送可回放的历史消息，并可能消耗积分或产生费用。使用原生接入时请保持网关运行。是否继续？','确认接入'))return
 data=await api('integrate',{Confirm:true,Revision:state.native.revision,GatewayRevision:state.revision})
 toast('目录已更新，请完全退出并重新打开原生客户端');break
 case 'restore':
 if(!await ask('恢复官方直连','仅移除 codex-go 接入区块。请先在客户端选回官方模型，恢复后重启客户端。','恢复直连'))return
 data=await api('restore',{Confirm:true});toast('已恢复，请重启原生客户端');break
 case 'autostart':{
 const enable=!state.autostart
 if(!await ask(enable?'开启跟随系统启动？':'关闭跟随系统启动？',enable?'将当前程序和配置目录加入本用户的登录启动项。下次登录后自动运行网关，不打开浏览器，也不会改变原生接入设置。':'将移除本用户的登录启动项。当前网关会继续运行，下次登录后需手动启动。',enable?'确认开启':'确认关闭'))return
 data=await api('autostart',{Enabled:enable,Confirm:true})
 load(data)
 $('[data-action=autostart]')?.focus({preventScroll:true})
 toast(data.autostartIssue||(data.autostart?'已开启跟随系统启动':'已关闭跟随系统启动'))
 return
 }
 case 'stop':
 if(!await ask('停止本机网关','正在进行的请求可能中断。若已启用原生接入，Codex 将暂时无法通过网关访问模型。所有配置都会保留，重启网关后即可继续使用。','确认停止'))return
 await api('stop',{Confirm:true});sessionStorage.removeItem('session');offline('网关已停止');return
 case 'reload':data=await api('reload');toast('已重新读取网关配置');break
 case 'refresh':data=await api('state');break
 default:return
 }
 load(data)
 }catch(err){
 if(editor.open){$('#feedback').textContent=err.message;if($('#probe'))$('#probe').textContent=''}
 else toast(err.message)
 }finally{activity=false;if(el){el.disabled=false;el.innerHTML=old}}
}
document.addEventListener('click',e=>{
 const b=e.target.closest('[data-action]')
 if(b)act(b.dataset.action,b.dataset.id||'',b)
})
window.addEventListener('popstate',e=>{
 if(!state)return
 view=location.pathname==='/admin/stats'?'chart':e.state?.view||'home'
 render()
})
;(async()=>{
 const ticket=location.hash.slice(1)
 if(location.pathname==='/admin/stats')view='chart'
 history.replaceState({view},'',view==='chart'?'/admin/stats':'/admin')
 try{
 if(ticket){session=(await api('login',{Ticket:ticket})).session;sessionStorage.setItem('session',session)}
 const initial=await api('state')
 if(view==='home'&&initial.accounts?.some(a=>a.Draft))view='accounts'
 load(initial)
 checkUpdate()
 }catch(err){offline(err.message)}
})()
