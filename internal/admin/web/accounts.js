'use strict'

const accountPage=(()=>{
 const usageLink=()=>` <a class="planLink" href="https://chatgpt.com/settings/usage" target="_blank" rel="noreferrer">${t('manageUsage')}</a>`
 let waiting=false
 const quotaStates={
   available:['available','availableHint','dot ok'],
   limited:['limited','limitedHint','warn'],
   unavailable:['unavailable','unavailableHint','warn'],
   throttled:['throttled','throttledHint','warn'],
   ineligible:['ineligible','ineligibleHint','warn'],
   forbidden:['forbidden','forbiddenHint','warn'],
   auth:['expired','expiredHint','warn'],
   unknown:['unknown','unknownHint','warn']
 }
 function quotaState(status){
   const [label,hint,style]=Object.hasOwn(quotaStates,status)?quotaStates[status]:quotaStates.unknown
   return [t(label),t(hint),style]
 }
 const planLabels=new Map([
   ['plus','Plus'],['prolite','Pro Lite'],['pro','Pro'],['promax','Pro Max'],
   ['free','Free'],['go','Go'],['team','Team'],['business','Business'],['enterprise','Enterprise'],['edu','Edu']
 ])
 function planBadge(c){
   if(c?.Stage!=='bound'&&c?.Stage!=='confirm')return ''
   const label=planLabels.get(c.Plan)
   if(!label)return `<span class="planTier" title="${t('planHint')}">${c.Stage==='bound'&&!c.Limits?t('pendingPlan'):t('unknownPlan')}</span>`
   return `<span class="planTier" data-plan="${c.Plan}" title="${t('plan')} · ${label}">${label}</span>`
 }
 function planHeading(a,c){
   return `<div class="planHeading"><h3>${esc(a.Name)}</h3><span class="planTierSlot">${planBadge(c)}</span></div>`
 }
 function quotaWindow(w,label,compact=false){
   if(!w||!Number.isFinite(w.used_percent)||w.used_percent<0||w.used_percent>100)return ''
   const minutes=w.window_minutes
   const period=!minutes?label:minutes%1440===0?t('days',num(minutes/1440)):minutes%60===0?t('hours',num(minutes/60)):t('minutes',num(minutes))
   const left=100-w.used_percent
   const reset=w.reset_at?new Date(w.reset_at*1000):null
   const past=reset&&reset<=new Date()
   const bar=`<progress value="${left}" max="100" aria-label="${t('periodRemaining',period)}"></progress>`
   if(compact)return `<span class="quotaMark${left<=10&&!past?' low':''}">
     <span class="line"><span>${t('periodLeft',period)}</span><strong>${past?t('outdated'):num(left)+'%'}</strong></span>
     ${past?'<span class="quotaMissing"></span>':bar}</span>`
   return `<div class="quotaWindow"><div class="line"><strong>${t('periodLimit',period)}</strong><span>${past?t('resetPassed'):t('remaining',num(left))}</span></div>
    ${past?'':bar}
    <small>${reset?(past?t('lastReset'):t('resetTime'))+' '+esc(reset.toLocaleString(locale())):t('noReset')}${w.observed_at?' · '+t('recorded')+' '+esc(shortTime(w.observed_at)):''}</small></div>`
 }
 function latest(q){
   const direct=q?.Codex?.Limits
   if(!direct)return q
   // A response can update just one field and carry older values for the rest.
   const newer=(at,previous)=>at&&Date.parse(at)>Date.parse(previous||direct.At)
   const updates={}
   for(const key of ['Primary','Secondary']){
     if(newer(q[key]?.observed_at,direct[key]?.observed_at))updates[key]=q[key]
   }
   if(q.Balance!=null&&newer(q.BalanceAt,direct.BalanceAt)){
     updates.Balance=q.Balance
     updates.BalanceAt=q.BalanceAt
   }
   return Object.keys(updates).length?{...direct,...updates,At:q.At}:direct
 }
 const shortTime=at=>at?new Date(at).toLocaleString(locale(),{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}):''
 function quotaBar(q){
   const v=latest(q), c=q?.Codex
   const meters=!v?.Primary&&!v?.Secondary&&v?.Additional?.length
   const primary=meters?v.Additional[0]:v
   const bars=quotaWindow(primary?.Primary,t('primary'),true)+quotaWindow(primary?.Secondary,t('secondary'),true)
   const request=q?.Status?quotaState(q.Status)[0]:t('noRequests')
   const queried=c?.Limits&&v===c.Limits
   const status=queried?(c.Error?t('lastCheck'):t('codexQuota')):request
   const at=queried?c.Limits.At:q?.Status?q.At:null
   const text=({waiting:t('waiting'),confirm:t('pending'),failed:t('loginFailed'),bound:c?.Limits?t('noPercent'):t('clickRefresh')})[c?.Stage]||t('signIn')
   // Headers and frames from the current request normally precede completion.
   const since=Date.parse(queried?v.At:q?.StartedAt||v?.At)
   const prior=[primary?.Primary?.observed_at,primary?.Secondary?.observed_at,v?.BalanceAt].some(t=>t&&Date.parse(t)<since)
   return `${meters?`<small>${t('additional')}</small>`:''}${bars||`<span class="quotaMark"><span class="line"><span>${t('quotaLeft')}</span><strong>${text}</strong></span><span class="quotaMissing"></span></span>`}
      ${v?.Balance!=null?`<span class="line">${t('balance')}<strong>${num(v.Balance)}</strong></span>`:''}
      ${prior?`<small>${t('older')}</small>`:''}
      <small class="line"><span>${esc(status)}</span><span>${esc(shortTime(at))}</span></small>`
 }
 function quotaWindows(q){
   if(!q)return []
   return [q,...q.Additional||[]].flatMap(g=>[g.Primary,g.Secondary])
 }
 function quotaDetails(q){
   if(!q)return ''
   const pair=g=>quotaWindow(g.Primary,t('primary'))+quotaWindow(g.Secondary,t('secondary'))
   const windows=pair(q)+(q.Additional||[]).map((g,i)=>`<h3>${t('additional')} ${i+1}</h3>${pair(g)}`).join('')
   const credits=q.Balance!=null?`<div><div class="line"><strong>${t('balance')}</strong><span>${num(q.Balance)}</span></div>${q.BalanceAt?`<small>${t('recorded')} ${esc(shortTime(q.BalanceAt))}</small>`:''}</div>`:''
   return windows+credits
 }
 function requestTiming(timing){
   if(!timing)return ''
   const duration=ms=>ms>=1000?(ms/1000).toFixed(2)+' '+t('seconds'):num(ms)+' '+t('ms')
   const row=(label,ms)=>Number.isFinite(ms)?`<div class="line"><span>${label}</span><strong>${duration(ms)}</strong></div>`:''
   const first=timing.FirstTextMS!=null?' · '+t('firstText')+' '+duration(timing.FirstTextMS):timing.FirstToolMS!=null?' · '+t('firstTool')+' '+duration(timing.FirstToolMS):''
   const cache=timing.CachedTokens!=null?t('cached',num(timing.CachedTokens)):''
   return `<details class="spacer"><summary>${t('forwarding')} ${duration(timing.TotalMS)}${first}</summary>
    <div class="quotaBox">
     ${timing.Reused?`<span>${t('reused')}</span>`:row(t('authorization'),timing.AuthMS)+row(t('handshake'),timing.HandshakeMS)}
     ${row(t('prepare'),timing.PrepareMS)}
     <small>${timing.Incremental?t('incremental'):t('standalone')} · ${t('bytes',num(timing.BodyBytes))}</small>
     ${timing.InputTokens!=null?`<small>${t('tokenCounts',num(timing.InputTokens),cache,num(timing.OutputTokens))}</small>`:''}
     ${row(t('firstEvent'),timing.FirstEventMS)}${row(t('textTime'),timing.FirstTextMS)}${row(t('toolTime'),timing.FirstToolMS)}
     ${row(t('endTime'),timing.TotalMS)}
     <small>${t('timingHint')}</small>
    </div></details>`
 }
 // The primary account belongs to the client. Keep its usage only while
 // this page is open, outside the linked account list and login actions.
 let primaryInfo,primaryLoading=false,primaryVisit=0
 function primaryContent(){
   const q=primaryInfo?.Limits
   const loading=primaryLoading||!primaryInfo
   const codex={...primaryInfo,Stage:'bound'}
   const badge=codex.Plan||q?planBadge(codex):''
   const empty=q?.Balance==null&&!quotaWindows(q).some(Boolean)
   const status=loading?t('readingPrimary'):problem(primaryInfo.Error)||(empty?t('emptyPrimary'):'')
   return `<div class="name"><span class="avatar">${icon('user',20)}</span>
     <div><div class="planHeading"><h2>${t('primaryAccount')}</h2>${badge}</div><small>${t('managedByCodex')}</small></div></div>
     <div class="quotaCell" aria-live="polite">
      ${status?`<span class="${primaryInfo?.Error?'notice warn':'sub'}">${esc(status)}</span>`:`
       <button type="button" class="plain planQuota" data-action="account-primary-details" aria-label="${t('primaryDetails')}" aria-describedby="primaryReadout" title="${t('primaryDetailsHint')}">
        <span class="quotaReadout" id="primaryReadout">${quotaBar({Codex:codex})}</span>
       </button>`}
      <button type="button" class="icon quotaSync" title="${t('primaryRefresh')}" aria-label="${t('primaryRefresh')}" data-action="account-primary-refresh" ${loading?'disabled':''}>${icon('refresh',16)}</button>
     </div>`
 }
 function primaryDetails(){
   delete editor.dataset.quota
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${t('primaryQuota')}</h2><button type="button" data-action="close" class="icon" aria-label="${t('close')}">${icon('close')}</button></div>
    <div class="panelBody quota"><div class="quotaBox">${quotaDetails(primaryInfo.Limits)}</div></div>
    <div class="formFoot">${button('close',t('done'),'','primary')}</div>`
   editor.showModal()
 }
 function drawPrimary(){
   const el=$('#primaryAccount')
   if(el&&view==='accounts'&&state)el.innerHTML=primaryContent()
 }
 async function refreshPrimary(){
   if(primaryLoading||view!=='accounts')return
   const visit=primaryVisit
   primaryLoading=true
   primaryInfo=null
   drawPrimary()
   let result
   try{result=await api('account/primary-quota')}
   catch(e){result={Error:e.cause||e.message}}
   primaryLoading=false
   if(view!=='accounts'||!state)return
   // Discard an old response if we left the page and came back mid-query.
   if(visit!==primaryVisit)return refreshPrimary()
   primaryInfo=result
   drawPrimary()
   scheduleReset()
 }
 function open(){
   if(!primaryInfo)refreshPrimary()
 }
 function close(){
   primaryVisit++
   primaryInfo=null
   clearTimeout(resetTimer)
   clearTimeout(quotaTimer)
 }
 function codexControls(a,c){
   const action=(kind,title,style='primary')=>button('account-quota-'+kind,title,'',style,a.ID)
   const disconnect=action('disconnect',c?.Stage==='bound'?t('signOut'):t('cancelLogin'),'')
   if(c?.Stage==='waiting')return `<p role="status">${t('signInHint',esc(a.Name))}</p><div>${disconnect}</div>`
   if(c?.Stage==='failed')return `<p role="alert" class="notice warn">${esc(problem(c.Error))}</p><div>${disconnect}</div>`
   if(c?.Stage==='confirm')return `<h3>${t('confirmAccount')}</h3><div>${esc(c.Email)}<br>${esc(c.Workspace||t('workspaceMissing'))}</div>
    <p class="sub">${t('confirmAccountHint',esc(a.Name))}</p>
    <div class="chips">${disconnect}${action('confirm',t('confirmLink'))}</div>`
   if(c?.Stage==='bound')return `<div><h3>${t('officialQuota')}</h3><small>${c.Workspace?esc(c.Workspace)+' · ':''}${c.Limits?t('checked')+' '+esc(new Date(c.Limits.At).toLocaleString(locale())):t('refreshHint')}</small></div>
    ${c.Error?`<p class="notice warn">${esc(problem(c.Error))}</p>`:''}
    ${quotaDetails(c.Limits)||(c.Limits?`<p class="sub">${t('emptyLimits')}</p>`:'')}
    <div class="chips">${disconnect}${action('refresh',t('refreshLimits'))}</div>`
   return `<div><h3>${t('signIn')}</h3><p class="sub">${t('loginHint')}</p></div>
    <div>${action('start',t('signIn'))}</div>`
 }
 function updateQuotaBars(){
   clearTimeout(resetTimer)
   if(view!=='accounts'||!state)return
   drawPrimary()
   for(const el of $$('.planRow .planQuota')){
     const q=state.planQuotas?.[el.dataset.id]
     el.querySelector('.quotaReadout').innerHTML=quotaBar(q)
     el.closest('.planRow').querySelector('.planTierSlot').innerHTML=planBadge(q?.Codex)
     el.nextElementSibling.hidden=q?.Codex?.Stage!=='bound'
   }
   scheduleReset()
 }
 let resetTimer
 function scheduleReset(){
   clearTimeout(resetTimer)
   const now=Date.now()
   const all=[primaryInfo?.Limits,...Object.values(state.planQuotas||{}).map(latest)]
   const resets=all.flatMap(quotaWindows).map(w=>w?.reset_at*1000).filter(t=>t>now)
   if(resets.length)resetTimer=setTimeout(updateQuotaBars,Math.min(2147483647,Math.min(...resets)-now+50))
 }
 let quotaTimer
 function quotaDialog(a,snapshot){
   clearTimeout(quotaTimer)
   const q=snapshot?.Status?snapshot:null,c=snapshot?.Codex
   const [status,detail,style]=q?quotaState(q.Status):[t('noHistory'),t('noHistoryHint'),'']
   const checks=quotaDetails(q)
   editor.dataset.quota=a.ID
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${a.Draft?t('linkSubscription'):t('planQuota')}</h2><button type="button" data-action="close" aria-label="${t('close')}" class="icon">${icon('close')}</button></div>
    <div class="panelBody quota">
     <div class="line"><div>${planHeading(a,c)}<small>${esc(a.Hint||'ChatGPT')}</small></div>${pill(status,style)}</div>
     <div class="quotaBox spacer">${codexControls(a,c)}</div>
     ${q?`<p class="sub spacer">${t('recentRequest')} · ${esc(q.Model)}${q.Transport?' · '+esc(q.Transport):''} · ${esc(new Date(q.At).toLocaleString(locale()))}</p>`:''}
     ${requestTiming(q?.Timing)}
     <p class="spacer">${detail}</p>
     ${checks?`<div class="quotaBox spacer"><h3>${t('responseHistory')}</h3>${checks}</div>`:q&&!c?`<p class="sub">${t('noUsageData')}</p>`:''}
     <div class="spacer">${usageLink()}<p class="sub">${t('workspaceHint')}</p></div>
     <p class="sub spacer">${t('noInference')}</p>
     ${a.Issue?`<p class="notice warn spacer">${esc(problem(a.Issue))}</p>`:''}
    </div><div class="formFoot"><span id="feedback" role="alert"></span>${button('close',t('done'),'','primary')}</div>`
   if(!editor.open)editor.showModal()
   if(c?.Stage==='waiting')quotaTimer=setTimeout(()=>watchQuota(a),1100)
 }
 function quotaOpen(a){
   return view==='accounts'&&editor.open&&editor.dataset.quota===a.ID&&!!editor.querySelector('.quota')
 }
 function saveQuota(a,q){
   if(view!=='accounts'||!state.accounts.some(v=>v.ID===a.ID))return
   state.planQuotas={...state.planQuotas,[a.ID]:q}
   updateQuotaBars()
 }
 async function watchQuota(a){
   if(!quotaOpen(a)||waiting)return
   const prev=state.planQuotas?.[a.ID]
   try{
     const q=await api('account/quota',{ID:a.ID})
     if(!quotaOpen(a)||waiting||prev!==state.planQuotas?.[a.ID])return
     if(q.Codex?.Stage!=='waiting'){
       saveQuota(a,q)
       quotaDialog(a,q)
       return
     }
   }catch(e){if(quotaOpen(a))$('#feedback').textContent=e.message}
   if(quotaOpen(a))quotaTimer=setTimeout(()=>watchQuota(a),1500)
 }
 async function quotaAction(a,kind,name){
   clearTimeout(quotaTimer)
   const current=state.planQuotas?.[a?.ID]?.Codex
   if(kind==='disconnect'&&current?.Stage==='bound'&&!await ask(t('signOutTitle'),t('signOutHint'),t('confirmSignOut')))return
   if(kind==='start'){
     const win=window.open('about:blank','_blank')
     if(win)win.opener=null
     try{
       const r=a?await api('account/quota-start',{ID:a.ID,Confirm:true}):await api('account/start',{Name:name,Confirm:true})
       const u=new URL(r.URL)
       if(u.origin!=='https://auth.openai.com'||u.pathname!=='/oauth/authorize')throw Error(t('invalidLoginURL'))
       if(win&&!win.closed)win.location.replace(u.href)
       if(!a){
         load(await api('state'))
         a=state.accounts.find(v=>v.ID===r.ID)
         if(!a)throw Error(t('loginUnavailable'))
       }
       const q={...state.planQuotas?.[a.ID],Codex:{Stage:'waiting'}}
       saveQuota(a,q)
       if(view==='accounts'){
         quotaDialog(a,q)
         if(!win||win.closed)editor.querySelector('.quotaBox').insertAdjacentHTML('beforeend',`<a href="${esc(u.href)}" class="planLink" target="_blank" rel="noreferrer">${t('openLogin')}</a>`)
       }
     }catch(e){win?.close();throw e}
     return
   }
   if(quotaOpen(a))$('#feedback').textContent=kind==='disconnect'?t('signingOut'):kind==='confirm'?t('checkingModels'):t('checkingLimits')
   const data={ID:a.ID,Confirm:true}
   if(kind==='confirm')data.Challenge=current?.Challenge
   const sync=$$('.quotaSync').find(b=>b.dataset.id===a.ID)
   if(sync)sync.disabled=true
   let q
   try{
     q=await api('account/quota-'+kind,data)
   }catch(e){
     if(kind==='refresh'){
       const last=await api('account/quota',{ID:a.ID}).catch(()=>null)
       if(last){
         saveQuota(a,last)
         if(quotaOpen(a))quotaDialog(a,last)
       }
     }
     throw e
   }finally{if(sync)sync.disabled=false}
   if(kind==='confirm'||kind==='disconnect'){
     load(await api('state'))
     if(quotaOpen(a))editor.close()
     toast(kind==='confirm'?t('linked'):a.Draft?t('canceled'):t('signedOut'))
     return
   }
   saveQuota(a,q)
   if(quotaOpen(a))quotaDialog(a,q)
   else toast(t('updatedLimits'))
 }
 function content(){
   const accounts=state.accounts||[],n=state.native
   const draft=accounts.find(a=>a.Draft)
   scheduleReset()
   const count=accounts.reduce((n,a)=>n+(a.Models?.length||0),0)
   const active=n.active&&!n.pending
   return `<section class="panel panelBody primaryPlan" id="primaryAccount" aria-label="${t('clientPrimary')}">${primaryContent()}</section>
   <section class="panel plans">
    <div class="line panelHead"><h2>${t('linkedPlans')} · ${accounts.length-(draft?1:0)}</h2>
      ${state.accountIssue||draft?'':button('account-add',t('linkAccount'),'plus','primary')}</div>
    ${state.accountIssue?`<p class="notice warn">${esc(problem(state.accountIssue))}</p>`:''}
    ${accounts.length?accounts.map((a,i)=>{
      const m=a.Models?.length||0,stats=state.stats[a.ID],q=state.planQuotas?.[a.ID]
      const logged=a.Codex||q?.Codex?.Stage==='bound'
      const pending=q?.Codex&&q.Codex.Stage!=='bound'
      return `<div class="box planRow">
       <div class="name"><span class="avatar a${i%4}">${icon('accounts',20)}</span>
       <div>${planHeading(a,q?.Codex)}<small>${esc(a.Hint||'ChatGPT')} · ${t('modelCount',m)}</small></div></div>
       <div>${pending?pill(({waiting:t('waiting'),confirm:t('pending'),failed:t('loginFailed')})[q.Codex.Stage],'warn'):!logged?pill(t('loginNeeded'),'warn'):a.Issue?pill(t('needsAction'),'warn'):pill(t('signedIn'),'dot ok')}
         ${logged&&q?.Transport?`<small>${esc(q.Transport)}</small>`:''}
         <small>${t('requestCount',num(stats?.requests))}</small></div>
       <div class="quotaCell">
       <button type="button" class="plain planQuota" data-action="account-quota" data-id="${esc(a.ID)}" aria-label="${t('viewLimits')}" aria-describedby="quota-${i}" title="${t('quotaHint')}">
         <span class="quotaReadout" id="quota-${i}">${quotaBar(state.planQuotas?.[a.ID])}</span>${icon('arrow',14)}
       </button>
       <button type="button" class="icon quotaSync" title="${t('refreshCodex')}" aria-label="${t('refreshCodex')}" data-action="account-quota-refresh" data-id="${esc(a.ID)}" ${state.planQuotas?.[a.ID]?.Codex?.Stage==='bound'?'':'hidden'}>${icon('refresh',16)}</button></div>
       <div class="chips">${pending?button('account-quota',t('loginProgress'),'','primary',a.ID):logged?button('account-models',t('refreshModels'),'refresh','plain',a.ID):button('account-quota-start',t('signIn'),'','primary',a.ID)}
       ${a.Draft?'':button('account-rename',t('rename'),'','plain',a.ID)+button('account-remove',t('unlink'),'','plain danger',a.ID)}</div>
       ${a.Issue&&logged?`<p class="notice warn">${esc(problem(a.Issue))}</p>`:''}
       ${!logged&&!pending&&m?`<p class="sub notice">${t('relogin')}</p>`:''}
      </div>`
    }).join(''):`<div class="box empty">${t('noAccounts')}<br>${t('noImport')}</div>`}
   </section>
   <section class="panel panelBody plans">
    <div class="line"><h2>${t('usingCodex')}</h2>${count||n.pending?pill(n.active?n.pending?t('pendingCatalog'):t('published'):t('awaitingIntegration'),active?'dot ok':'warn'):''}</div>
    <p class="spacer">${n.pending?t('syncModels'):count&&active?t('newChat'):t('chooseModels')}</p>
    <p class="sub">${t('switchRisk')}${usageLink()}</p>
    ${count||n.pending?`<div class="chips spacer">${button('nav',t('catalog'),'cube','','cube')}${button('nav',t('goIntegration'),'arrow',active?'':'primary','link')}</div>`:''}
   </section>`
 }
 function dialog(mode,a){
   const rename=mode==='rename'
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${rename?t('renameAccount'):t('linkSubscription')}</h2></div>
    <div class="panelBody">${!a||rename?field('planName',t('accountName'),a?.Name||'',`maxlength="32" placeholder="${t('accountExample')}" autocomplete="off"`):`<strong>${esc(a.Name)}</strong>`}
     <p class="sub spacer">${rename?t('renameHint'):t('linkHint')}</p>
    </div><div class="formFoot"><span id="feedback" role="alert"></span>${button('account-cancel',t('cancel'))}${button(rename?'account-save':'account-start',rename?t('save'):t('signIn'),'','primary',a?.ID||'')}</div>`
   editor.showModal()
   editor.querySelector('input')?.focus()
 }

 async function act(action,id){
   if(action==='account-primary-refresh')return refreshPrimary()
   if(action==='account-primary-details')return primaryDetails()
   if(waiting)return
   const a=state.accounts.find(a=>a.ID===id)
   waiting=true
   try{
     switch(action){
     case 'account-add':dialog('add');break
     case 'account-rename':dialog('rename',a);break
     case 'account-cancel':editor.close();break
     case 'account-start':{
       const name=editor.querySelector('input')?.value.trim()
       if(!name)throw Error(t('needName'))
       await quotaAction(null,'start',name)
       break
     }
     case 'account-save':
       load(await api('account/rename',{ID:id,Name:editor.querySelector('input').value.trim()}))
       editor.close();break
     case 'account-quota-start':
     case 'account-quota-confirm':
     case 'account-quota-refresh':
     case 'account-quota-disconnect':
       await quotaAction(a,action.slice('account-quota-'.length));break
     case 'account-quota':{
       const snapshot=await api('account/quota',{ID:id})
       if(view==='accounts'&&!editor.open&&a){
         saveQuota(a,snapshot)
         quotaDialog(a,snapshot)
       }
       break
     }
     case 'account-models':
       toast(t('fetching'))
       load(await api('account/models',{ID:id}))
       toast(t('fetched'));break
     case 'account-remove':{
       if(!await ask(t('unlinkTitle'),t('unlinkHint',a.Name),t('unlink')))return
       const {revoked}=await api('account/remove',{ID:id,Confirm:true})
       load(await api('state'))
       if(revoked)toast(t('unlinked'))
       else await ask(t('localOnly'),t('revokeHint'),t('ok'))
       break
     }
     }
   }catch(e){
     if(editor.open)$('#feedback').textContent=e.message
     else toast(e.message)
     // A failed renewal can revoke the models even though refresh returned an error.
     if(action==='account-models'&&state){
       const previous=state
       const current=await api('state').catch(()=>null)
       if(current&&state===previous)load(current)
     }
   }finally{waiting=false}
 }
 return {render:content,open,close,act,usageLink}
})()
