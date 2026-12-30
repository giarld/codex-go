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
const pages={home:'home',accounts:'accounts',server:'providers',cube:'catalog',chart:'usage',link:'integration'}
const num=v=>Number(v||0).toLocaleString(locale())
let state,view='home',noticeTimer,activity=false,updated='',session=sessionStorage.getItem('session')||''
const editor=$('#editor'),confirmBox=$('#confirm')
function setTheme(theme){
 document.documentElement.dataset.theme=theme
 $('#theme').innerHTML=icon(theme==='dark'?'sun':'moon',20)
 localStorage.setItem('theme',theme)
}
setTheme(localStorage.getItem('theme')||(matchMedia('(prefers-color-scheme:dark)').matches?'dark':'light'))
$('#theme').onclick=()=>setTheme(document.documentElement.dataset.theme==='dark'?'light':'dark')
function updateTitle(){
 const link=$('#update')
 if(!link.dataset.version)return
 link.title=t('download',link.dataset.version)
 link.setAttribute('aria-label',link.title)
}
function translateShell(){
 const language=$('#language'),english=locale()==='en'
 language.textContent=english?'中文':'English'
 language.lang=english?'zh-CN':'en'
 language.title=t('language')
 $('nav').setAttribute('aria-label',t('navigation'))
 $('#github').title=t('github')
 $('#github').setAttribute('aria-label',t('github'))
 $('#theme').setAttribute('aria-label',t('theme'))
 $('#update b').textContent=t('update')
 updateTitle()
 $('[data-action=stop]').textContent=t('stop')
}
translateShell()
document.title=t('dashboard')
$('#status').textContent=t('connecting')
$('#page').textContent=t('verifying')
$('#language').onclick=async()=>{
 if(activity||!state)return
 activity=true
 $('#language').disabled=true
 try{
   const {language}=await api('language',{Language:$('#language').lang})
   const filter=$('#filter')?.value
   document.documentElement.lang=language
   $('#toast').hidden=true
   translateShell()
   render()
   if(filter&&$('#filter')){
     $('#filter').value=filter
     $('#filter').dispatchEvent(new Event('input'))
   }
 }catch(err){toast(err.message)}
 finally{activity=false;$('#language').disabled=!state}
}
function toast(msg){
 $('#toast').textContent=msg;$('#toast').hidden=false
 clearTimeout(noticeTimer);noticeTimer=setTimeout(()=>$('#toast').hidden=true,4300)
}
function accessError(reason){
 return Error(state?reason+(locale()==='en'?'. ':'。')+t('reopen'):reason)
}
async function api(action,payload={}){
 let r
 try{r=await fetch('/admin/api/'+action,{method:'POST',headers:{'Content-Type':'application/json','X-Codex-Go':'admin','X-Session':session},body:JSON.stringify(payload),signal:AbortSignal.timeout(action.startsWith('account/')?35000:18000)})}
 catch{throw accessError(t('disconnected'))}
 const data=await r.json()
 if(r.status===401)throw accessError(problem(data.error))
 // A cached quota error may need to be rendered again in another language.
 if(!r.ok)throw Error(problem(data.error)||t('failed'),{cause:data.error})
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
   link.dataset.version=version
   updateTitle()
   link.hidden=false
 }catch{/* 更新检测失败不影响管理台。 */}
}
function ask(title,body,yes){
 return new Promise(resolve=>{
 confirmBox.innerHTML=`<div class="panelBody"><h2 id="confirm-title">${title}</h2><p class="spacer">${esc(body)}</p></div><div class="formFoot">${button('cancel',t('cancel'))}${button('yes',yes,'','primary')}</div>`
 confirmBox.returnValue=''
 confirmBox.onclose=()=>resolve(confirmBox.returnValue==='yes')
 confirmBox.showModal()
 })
}
function diagram(){
 return `<svg viewBox="0 0 360 184" class="diagram" aria-hidden="true"><defs><pattern id="grid" width="13" height="13" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r="1" fill="currentColor" opacity=".16"/></pattern></defs><rect width="360" height="184" fill="url(#grid)"/><g fill="none" stroke="currentColor" stroke-width="1.6"><path opacity=".55" d="M39 92H285M151 92C221 92 191 34 239 34H285 M151 92C221 92 191 150 239 150H285"/><path stroke-dasharray="3 5" d="M96 92h30M222 92h46M244 34h26M244 150h26"/></g><g fill="currentColor"><circle cx="91" cy="92" r="4"/><circle cx="241" cy="34" r="4"/><circle cx="225" cy="92" r="4"/><circle cx="247" cy="150" r="4"/></g><g fill="var(--card)" stroke="var(--grid)" stroke-width="1.5"><rect x="11" y="68" width="48" height="48" rx="13"/><rect x="275" y="13" width="42" height="42" rx="11"/><rect x="275" y="71" width="42" height="42" rx="11"/><rect x="275" y="129" width="42" height="42" rx="11"/></g><rect x="114" y="54" width="76" height="76" rx="21" fill="currentColor" opacity=".12"/><rect x="121" y="61" width="62" height="62" rx="16" fill="#007760"/><g stroke="white" fill="none" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"><path d="m137 82 10 10-10 10m18 0h13m-12-20h11v11m-11 0 11-11"/></g><g stroke="currentColor" stroke-width="2" fill="none" stroke-linejoin="round" stroke-linecap="round"><path d="m31 85-7 7 7 7m8-14 7 7-7 7 M296 23l10 6v11l-10 6-10-6V29z M286 29l10 6 10-6 M296 35v11 M287 85h18v6h-18z M287 95h18v6h-18z M286 150h5l4-9 4 18 3-9h4"/></g></svg>`
}
const tokenTotal=s=>s?.usage_reports?num(s.input_tokens+s.output_tokens):'—'
const hitRate=s=>s?.cache_input_tokens?(100*s.cached_tokens/s.cache_input_tokens).toFixed(1)+'%':t('notReported')
function suppliers(){
 const entries=Object.entries(state.providers||{})
 if(!entries.length)return `<div class="empty">${t('noProviders')}</div>`
 return `<div class="tableWrap"><table class="suppliers"><thead><tr><th>${t('provider')}</th><th>${t('status')}</th><th class="columnHide">${t('enabledModels')}</th><th class="columnHide">${t('requests')}</th><th class="columnHide">${t('tokens')}</th><th class="columnHide">${t('hitRate')}</th><th class="columnHide">${t('latency')}</th><th>${t('actions')}</th></tr></thead><tbody>${entries.map(([id,p],i)=>{
 const s=state.stats[id],key=state.keys[id]
 const enabled=p.Enabled?(p.Models||[]).filter(m=>m.Enabled).length:0
 return `<tr><td><div class="name"><span class="avatar a${i%4}">${esc((p.Name||id)[0].toUpperCase())}</span><div>${esc(p.Name||id)}<small>${esc(id)}</small></div></div></td><td>${!p.Enabled?pill(t('disabled')):key==='missing'?pill(t('missingKey'),'warn'):pill(t('enabled'),'dot ok')}</td><td class="columnHide">${enabled} / ${(p.Models||[]).length}</td><td class="columnHide">${num(s?.requests)}</td><td class="columnHide">${tokenTotal(s)}</td><td class="columnHide">${hitRate(s)}</td><td class="columnHide">${s?.requests>s?.inflight?s.last_ms+' ms':'—'}</td><td>${button('edit',t('configure'),'pencil','plain link',id)}</td></tr>`
 }).join('')}</tbody></table></div>`
}
function speeds(m){
 const names={priority:'Fast',fast:'Fast',ultrafast:'Ultrafast'}
 return [...new Set([...(m.service_tiers||[]).map(x=>x.id),...(m.additional_speed_tiers||[])].map(id=>Object.hasOwn(names,id)?names[id]:id))]
}
const isVisible=slug=>state.hidden?.[slug]!==true
function catalogRows(){
 const rows=(state.native.official||[]).filter(m=>m.visibility==='list').map(m=>({
   name:m.display_name||m.slug,slug:m.slug,source:t('official'),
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
 const hint=problem(state.issue)||(!n.active?t('catalogInactive'):n.pending?t('catalogPending'):t('catalogCurrent'))
 return `<div class="panel">
 <div class="line panelHead"><div><h2>${t('visibleInCodex')} · ${shown} / ${rows.length}</h2>
 <p class="sub">${esc(hint)}</p></div><div class="chips catalogTools"><input id="filter" type="search" placeholder="${t('searchHint')}" aria-label="${t('search')}">
 ${rows.length>1||state.customOrder?button('sort',t('reorder'),'sort'):''}</div></div>
 <div class="tableWrap"><table class="catalog"><thead><tr><th>${t('modelName')}</th><th>${t('source')}</th><th class="columnHide">${t('reasoningSpeed')}</th><th>${t('show')}</th><th>${t('configure')}</th></tr></thead>
 <tbody>${rows.map(({name,slug,source,modes,id,linked})=>`<tr>
 <td><div class="name"><div>${esc(name)}<small class="mono">${esc(slug)}</small></div></div></td>
 <td>${pill(source,id?'':'ok')}</td><td class="columnHide"><small>${esc(modes||t('upstreamDefault'))}</small></td>
 <td><button type="button" role="switch" class="modelSwitch" data-action="visibility" data-id="${esc(slug)}" aria-label="${t('showModel',esc(slug))}" aria-checked="${isVisible(slug)}"></button></td>
 <td>${linked?button('nav',t('subscription'),'','plain link','accounts'):id?button('edit',t('edit'),'','plain link',id):`<small>${t('native')}</small>`}</td></tr>`).join('')}</tbody></table></div>
 <div id="empty" class="empty" ${rows.length?'hidden':''}>${t('noModels')}</div></div>`
}
function sortModels(){
 const rows=catalogRows().filter(row=>isVisible(row.slug))
 const hint=rows.length>1?t('orderHint'):t('orderTooFew')
 editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${t('orderTitle')}</h2>
 <button type="button" data-action="close" class="icon" aria-label="${t('close')}">${icon('close')}</button></div>
 <div class="panelBody"><p class="sub">${hint}</p>
 <ol id="orderList">${rows.map(({slug,name,source})=>`<li draggable="true" data-id="${esc(slug)}">
 <span class="grip">${icon('grip',20)}</span>
 <div class="orderName">${esc(name)}<small class="mono">${esc(slug)}</small></div>
 ${pill(source)}
 <button type="button" class="plain" data-step="-1" aria-label="${t('up',esc(slug))}">${icon('up',20)}</button>
 <button type="button" class="plain" data-step="1" aria-label="${t('down',esc(slug))}">${icon('down',20)}</button>
 </li>`).join('')}</ol></div>
 <div class="formFoot"><button type="button" class="plain link" id="defaultOrder">${t('resetOrder')}</button><span role="alert" id="feedback"></span>
 ${button('close',t('cancel'))}${button('saveOrder',t('saveOrder'),'','primary')}</div>`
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
 const levels=[['Ultra','ultra',false],['Fast','Fast',true],[t('persistent'),'persistent',false]]
 const tags=levels.map(([name,key,tier])=>{const n=count(key,tier);return pill(name+' · '+(n?t('modelCount',n):t('notListed')),n?'ok':'')})
 return `<section class="panel panelBody"><h2>${t('modes')}</h2><div class="chips spacer">`+tags.join('')+`</div><p class="sub spacer">${t('modesHint')}</p></section>`
}
function render(){
 const n=state.native,ps=Object.values(state.providers||{})
 const rows=catalogRows()
 const shown=rows.filter(r=>isVisible(r.slug)),third=shown.filter(r=>r.id).length,linked=shown.filter(r=>r.linked).length,official=shown.length-third-linked
 const headline={home:t('overview'),accounts:t('accounts'),server:t('manageProviders'),cube:t('modelCatalog'),link:t('nativeIntegration')}[view]
 $('nav').innerHTML=Object.entries(pages).map(([k,v])=>`<button class="tab" data-action="nav" data-id="${k}" ${view===k?'aria-current="page"':''}>${icon(k)}${t(v)}</button>`).join('')
 $('#status').textContent=t('running')
 $('footer').hidden=false
 const mins=Math.floor((Date.now()-Date.parse(state.started))/60000)
 $('#info').textContent='codex-go '+state.version+'   ·   '+state.address+'   ·   '+t('uptime',mins>0?t('minutes',mins):t('justStarted'))
 usagePage.close()
 if(view!=='accounts')accountPage.close()
 document.title=view==='chart'?t('usageTitle')+' · codex-go':t('dashboard')
 if(view==='chart'){usagePage.open();return}
 let html=`<div class="line title"><div><h1>${headline}</h1><div class="sub">${{home:t('overviewHint',updated.toLocaleTimeString(locale(),{hour12:false})),accounts:t('accountsHint'),server:t('providersHint'),cube:t('modelsHint'),link:t('integrationHint')}[view]}</div></div><div class="chips">${button('refresh',t('refresh'),'refresh')}${view==='server'?button('add',t('addProvider'),'plus','primary'):view==='cube'?button('nav',t('goIntegration'),'arrow',n.pending?'primary':'','link'):''}</div></div>`
 if(view==='accounts')html+=accountPage.render()
 if(view==='home'){
 const hasExtraModels=rows.some(r=>r.id||r.linked)
 html+=`<section class="hero">${diagram()}<div class="kicker">${t('picker')}　/　${n.active?t('integrated'):t('notYet')}</div><h2>${n.active?t('ready'):hasExtraModels?t('addModels'):t('officialOnly')}</h2><p class="sub">${n.active?t('keepRunning'):t('previewFirst')}</p>
 <div class="heroActions">${button('nav',n.active?t('manageIntegration'):t('previewIntegration'),'arrow','primary','link')}${!hasExtraModels?button('nav',t('linkSubscription'),'accounts','','accounts'):''}</div></section>`
 const requests=(name,s)=>[name,num(s.requests),'activity',t('requestStatus',num(s.inflight),num(s.errors))]
 const metrics=[[t('visible'),shown.length,'cube',t('visibleCounts',official,linked,third)],[t('enabledProviders'),ps.filter(p=>p.Enabled).length,'server',t('providerCount',ps.length)],requests(t('primaryRequests'),state.subscription),requests(t('thirdRequests'),state.third_party)]
 html+=`<section class="stats">${metrics.map(([k,v,i,note])=>`<div class="stat"><div class="line">${k}${icon(i,18)}</div><b>${v}</b><small>${note}</small></div>`).join('')}</section>`
 html+=`<section class="panel panelBody line"><div><h2>${t('autostart')}</h2>
 <p class="sub" id="startupHint">${esc(problem(state.autostartIssue)||t('autostartHint'))}</p></div>
 <button type="button" role="switch" class="modelSwitch" data-action="autostart" aria-label="${t('autostart')}" aria-describedby="startupHint" aria-checked="${state.autostart}" ${state.autostartIssue?'disabled':''}></button></section>`
 if(state.storage_error)html+=`<p class="notice warn">${t('storageError')}</p>`
 }
 if(view==='home'||view==='server'){
 html+=`<section class="panel"><div class="line panelHead"><h2>${t('thirdParty')}</h2>${view==='home'?button('add',t('addProvider'),'plus','plain link'):button('reload',t('reload'),'refresh','plain link')}</div>${ps.length?`<div class="supplierNote sub">${t('providerStats')}</div>`:''}${suppliers()}</section>`
 }
 if(view==='cube'){
   const hidden=rows.filter(r=>!isVisible(r.slug))
   html+=models(shown.concat(hidden),shown.length)
 }
 if(view==='link'){
 html+=`<section class="panel"><div class="line panelHead"><h2>${t('clients')}</h2>${pill(n.active?t('integrated'):t('notIntegrated'),n.active?'dot ok':'')}</div><div class="box"><div class="notice warn">${t('integrationWarning')}${t('restoreHint')}</div>
 <p class="spacer">${t('previewCounts',official,linked,third)}</p>
 ${n.pending?`<div class="notice warn spacer">${t('previewDiffers')}</div>`:''}
 <p class="sub spacer">${t('configFile')}　${esc(n.config)}</p><pre>${esc(n.preview.replace('/native/<本机随机路径>/v1','/native/<'+t('randomPath')+'>/v1'))}</pre>
 <p class="sub">${t('backupHint')}</p>
 ${state.issue?`<div class="notice warn spacer">${esc(problem(state.issue))}</div>`:''}
 <div class="chips spacer">${!state.issue?button('integrate',n.active?t('updateCatalog'):t('integrate'),'link','primary'):''}${n.active?button('restore',t('restore'),'','danger'):''}</div></div></section>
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
 return value>0?t('matchedWindow',num(value)):t('defaultWindow',num(state.defaultWindow))
}
function row(m={}){
 return `<div class="row"><input name="active" type="checkbox" aria-label="${t('enableModel')}" ${m.Enabled!==false?'checked':''}>
 ${field('id','',m.ID,`aria-label="${t('upstreamID')}" placeholder="${t('upstreamID')}" required`)}
 ${field('alias','',m.Alias,`aria-label="${t('alias')}" placeholder="${t('aliasHint')}"`)}
 <button type="button" class="icon danger" aria-label="${t('removeModel')}" data-action="remove">${icon('trash')}</button>
 <details><summary>${esc(m.DisplayName||t('modelDetails'))}</summary><div class="fields">
 ${field('name',t('displayName'),m.DisplayName)}${field('window',t('contextWindow'),m.Window||'','type="number" min="0" placeholder="'+windowHint(m.ID)+'"')}
 ${field('efforts',t('efforts'),(m.Efforts||[]).join(', '),'placeholder="low, medium, high"')}${field('default',t('defaultEffort'),m.Default)}
 ${field('priority',t('priority'),m.Priority||0,'type="number" min="0"')}
 <div class="chips">${check('image',t('image'),m.Image)}${check('audio',t('audio'),m.Audio)}${check('summary',t('summary'),m.Summary)}</div>
 </div></details></div>`
}
let existing=''
function edit(id=''){
 existing=id
 const p=state.providers?.[id]||{Enabled:true}
 const stored=state.keys[id]==='encrypted'
 const env=!stored&&p.KeyEnv&&state.keys[id]==='env'
 editor.innerHTML=`<form id="form" autocomplete="off"><div class="dialogHead"><h2 id="editor-title">${id?t('configureProvider',esc(p.Name)):t('addProvider')}</h2><button type="button" data-action="close" class="icon" aria-label="${t('close')}">${icon('close')}</button></div>
 <div class="panelBody"><div class="fields">
 ${field('providerName',t('providerName'),p.Name,`placeholder="${t('providerExample')}" required`)}
 ${field('providerID',t('providerID'),id,`placeholder="${t('idExample')}" required pattern="[a-z][a-z0-9_\\-]{0,62}" `+(id?'disabled':''))}
 <div class="wide">${field('url',t('apiURL'),p.BaseURL,'type="url" placeholder="https://example.com/v1" required')}</div>
 <label>${t('auth')}<select name="mode"><option value="protected">${t('encrypted')}</option><option value="env" ${env?'selected':''}>${t('environment')}</option></select></label>
 <div id="secret">${field('key','API Key','','type="password" autocomplete="new-password" placeholder="'+(stored?t('keepKey'):t('keyHint'))+'"')}</div>
 <div id="env">${field('variable',t('envName'),p.KeyEnv,'placeholder="PROVIDER_API_KEY"')}</div>
 <div class="wide chips">${check('enabled',t('enableProvider'),p.Enabled)}${check('private',t('allowPrivate'),p.AllowPrivate)}${check('http',t('allowHTTP'),p.AllowHTTP)}${check('loop',t('allowLocal'),p.AllowLoopback)}</div></div>
 <div class="notice warn" id="httpWarn" hidden>${t('httpWarning')}</div>
 <div class="line section"><h3>${t('aliases')}</h3><div class="chips">${button('test',t('test'),'activity')}${button('discover',t('fetch'),'download')}${button('row',t('manual'),'plus')}</div></div>
 <p class="sub">${t('probeHint')}</p>
 <div id="probe" role="status"></div>
 <div id="discovery" hidden>
 <div class="line selectionBar"><span id="selectionCount" role="status"></span>${button('import',t('importModels'),'plus','primary')}</div>
 <div id="discovered" role="group" aria-label="${t('availableModels')}"></div>
 </div>
 <div id="rows">${(p.Models||[]).map(row).join('')}</div>
 <p class="sub">${t('windowHint',num(state.defaultWindow))}</p>
 <p class="sub spacer">${t('saveHint')}</p></div>
 <div class="formFoot">${id?button('delete',t('delete'),'','plain danger'):''}<span role="alert" id="feedback"></span>${button('close',t('cancel'))}<button class="primary" type="submit">${t('saveConfig')}</button></div></form>`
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
 $('#selectionCount').textContent=t('selection',total,count)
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
 if(!existing&&Object.hasOwn(state.providers||{},id))throw Error(t('duplicateProvider'))
 if(!f.providerID.reportValidity()||!f.providerName.reportValidity()||!f.url.reportValidity())throw Error(t('invalidForm'))
 return {ID:id,Key:env?'':f.key.value.trim(),UseStored:!env&&existing!==''&&state.keys[id]==='encrypted',Revision:state.revision,
 Provider:{Name:f.providerName.value.trim(),BaseURL:f.url.value.trim(),Type:'openai-responses',KeyEnv:env?f.variable.value.trim():'',
 Enabled:f.enabled.checked,AllowPrivate:f.private.checked,AllowLoopback:f.loop.checked,AllowHTTP:f.http.checked,Models:models}}
}
function load(data){
 $('#language').disabled=false
 state=data;updated=new Date();render()
}
function offline(message){
 usagePage.close()
 accountPage.close()
 state=null
 $('#language').disabled=true
 $('#update').hidden=true
 $('nav').replaceChildren();$('footer').hidden=true;$('#status').textContent=t('offline')
 $('#page').innerHTML=`<section class="panel panelBody"><h2>${esc(message)}</h2><p class="sub spacer">${t('reopen')} ${t('restoreHint')}</p></section>`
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
 $('#discovery').hidden=true;$('#probe').textContent=t('imported',selected.length);return
 }
 if($('#feedback'))$('#feedback').textContent=''
 activity=true
 const old=el?.innerHTML
 if(el&&el.getAttribute('role')!=='switch'){el.disabled=true;el.textContent=t('working')}
 try{
 let data
 switch(action){
 case 'test':case 'discover':{
 const p=payload()
 $('#probe').textContent=t('testing');$('#discovery').hidden=true
 const result=await api(action,p)
 $('#probe').textContent=action==='test'?t('testOK'):''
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
 toast(data.native.pending?t('orderPending'):t('orderSaved'))
 return
 }
 case 'save':
 data=await api('save',payload());editor.close()
 toast(data.native.active?t('configPending'):t('configSaved'));break
 case 'delete':
 if(!await ask(t('deleteProvider'),t('deleteWarning'),t('delete')))return
 data=await api('delete',{ID:existing,Revision:state.revision});editor.close();toast(t('deleted'));break
 case 'integrate':
 if(!await ask(t('confirmIntegration'),t('confirmWarning'),t('confirmConnect')))return
 data=await api('integrate',{Confirm:true,Revision:state.native.revision,GatewayRevision:state.revision})
 toast(t('integratedToast'));break
 case 'restore':
 if(!await ask(t('restore'),t('restoreWarning'),t('confirmRestore')))return
 data=await api('restore',{Confirm:true});toast(t('restored'));break
 case 'autostart':{
 const enable=!state.autostart
 if(!await ask(enable?t('startOn'):t('startOff'),enable?t('startOnHint'):t('startOffHint'),enable?t('enable'):t('disable')))return
 data=await api('autostart',{Enabled:enable,Confirm:true})
 load(data)
 $('[data-action=autostart]')?.focus({preventScroll:true})
 toast(problem(data.autostartIssue)||(data.autostart?t('startedOn'):t('startedOff')))
 return
 }
 case 'stop':
 if(!await ask(t('stopTitle'),t('stopWarning'),t('confirmStop')))return
 await api('stop',{Confirm:true});sessionStorage.removeItem('session');offline(t('stopped'));return
 case 'reload':data=await api('reload');toast(t('reloaded'));break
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
