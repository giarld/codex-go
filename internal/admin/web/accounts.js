'use strict'

const accountPage=(()=>{
 const usageLink=' <a class="planLink" href="https://chatgpt.com/settings/usage" target="_blank" rel="noreferrer">管理 ChatGPT 用量 ↗</a>'
 let waiting=false
 const quotaStates={
   available:['请求成功','该模型在上次请求时可用。','dot ok'],
   limited:['已达使用上限','可能是应用、工作区或订阅的限制。请到官方用量页核对。','warn'],
   unavailable:['暂时无法查询','官方服务暂时无法核实额度，请稍后重试。','warn'],
   throttled:['请求受限','官方限制了本次请求，暂时无法判断剩余额度。','warn'],
   ineligible:['不符合使用条件','请检查账号订阅和工作区策略。','warn'],
   forbidden:['访问受限','请核对模型权限、账号和工作区设置。','warn'],
   auth:['授权失效','请在额度详情中退出该账号，再登录 Codex。','warn'],
   unknown:['结果未知','未收到完整的推理结果，请稍后再试。','warn']
 }
 const planLabels=new Map([
   ['plus','Plus'],['prolite','Pro Lite'],['pro','Pro'],['promax','Pro Max'],
   ['free','Free'],['go','Go'],['team','Team'],['business','Business'],['enterprise','Enterprise'],['edu','Edu']
 ])
 function planBadge(c){
   if(c?.Stage!=='bound'&&c?.Stage!=='confirm')return ''
   const label=planLabels.get(c.Plan)
   if(!label)return `<span class="planTier" title="刷新额度或模型可更新订阅等级">${c.Stage==='bound'&&!c.Limits?'等级待更新':'等级未知'}</span>`
   return `<span class="planTier" data-plan="${c.Plan}" title="订阅等级 · ${label}">${label}</span>`
 }
 function planHeading(a,c){
   return `<div class="planHeading"><h3>${esc(a.Name)}</h3><span class="planTierSlot">${planBadge(c)}</span></div>`
 }
 function quotaWindow(w,label,compact=false){
   if(!w||!Number.isFinite(w.used_percent)||w.used_percent<0||w.used_percent>100)return ''
   const minutes=w.window_minutes
   const period=!minutes?label:minutes%1440===0?num(minutes/1440)+' 天':minutes%60===0?num(minutes/60)+' 小时':num(minutes)+' 分钟'
   const left=100-w.used_percent
   const reset=w.reset_at?new Date(w.reset_at*1000):null
   const past=reset&&reset<=new Date()
   const bar=`<progress value="${left}" max="100" aria-label="${period}剩余额度"></progress>`
   if(compact)return `<span class="quotaMark${left<=10&&!past?' low':''}">
     <span class="line"><span>${period}剩余</span><strong>${past?'待更新':num(left)+'%'}</strong></span>
     ${past?'<span class="quotaMissing"></span>':bar}</span>`
   return `<div class="quotaWindow"><div class="line"><strong>${period}额度</strong><span>${past?'已过重置时间':'剩余 '+num(left)+'%'}</span></div>
    ${past?'':bar}
    <small>${reset?(past?'上次重置时间 ':'重置时间 ')+esc(reset.toLocaleString('zh-CN')):'未提供重置时间'}${w.observed_at?' · 记录于 '+esc(shortTime(w.observed_at)):''}</small></div>`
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
 const shortTime=at=>at?new Date(at).toLocaleString('zh-CN',{month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}):''
 function quotaBar(q){
   const v=latest(q), c=q?.Codex
   const meters=!v?.Primary&&!v?.Secondary&&v?.Additional?.length
   const primary=meters?v.Additional[0]:v
   const bars=quotaWindow(primary?.Primary,'主要',true)+quotaWindow(primary?.Secondary,'次要',true)
   const request=q?.Status?(quotaStates[q.Status]||quotaStates.unknown)[0]:'暂无请求记录'
   const queried=c?.Limits&&v===c.Limits
   const status=queried?(c.Error?'上次查询':'Codex 额度'):request
   const at=queried?c.Limits.At:q?.Status?q.At:null
   const text=({waiting:'等待登录',confirm:'待确认',failed:'登录失败',bound:c?.Limits?'暂无比例':'点击刷新'})[c?.Stage]||'登录 Codex'
   // Headers and frames from the current request normally precede completion.
   const since=Date.parse(queried?v.At:q?.StartedAt||v?.At)
   const prior=[primary?.Primary?.observed_at,primary?.Secondary?.observed_at,v?.BalanceAt].some(t=>t&&Date.parse(t)<since)
   return `${meters?'<small>分项额度</small>':''}${bars||`<span class="quotaMark"><span class="line"><span>剩余额度</span><strong>${text}</strong></span><span class="quotaMissing"></span></span>`}
      ${v?.Balance!=null?`<span class="line">积分余额<strong>${num(v.Balance)}</strong></span>`:''}
      ${prior?'<small>含历史数据 · 查看详情</small>':''}
      <small class="line"><span>${esc(status)}</span><span>${esc(shortTime(at))}</span></small>`
 }
 function quotaWindows(q){
   if(!q)return []
   return [q,...q.Additional||[]].flatMap(g=>[g.Primary,g.Secondary])
 }
 function quotaDetails(q){
   if(!q)return ''
   const pair=g=>quotaWindow(g.Primary,'主要')+quotaWindow(g.Secondary,'次要')
   const windows=pair(q)+(q.Additional||[]).map((g,i)=>`<h3>分项额度 ${i+1}</h3>${pair(g)}`).join('')
   const credits=q.Balance!=null?`<div><div class="line"><strong>积分余额</strong><span>${num(q.Balance)}</span></div>${q.BalanceAt?`<small>记录于 ${esc(shortTime(q.BalanceAt))}</small>`:''}</div>`:''
   return windows+credits
 }
 function requestTiming(t){
   if(!t)return ''
   const duration=ms=>ms>=1000?(ms/1000).toFixed(2)+' 秒':num(ms)+' 毫秒'
   const row=(label,ms)=>Number.isFinite(ms)?`<div class="line"><span>${label}</span><strong>${duration(ms)}</strong></div>`:''
   const first=t.FirstTextMS!=null?' · 首字 '+duration(t.FirstTextMS):t.FirstToolMS!=null?' · 首个工具调用 '+duration(t.FirstToolMS):''
   const cache=t.CachedTokens!=null?'，其中缓存 '+num(t.CachedTokens):''
   return `<details class="spacer"><summary>转发耗时 ${duration(t.TotalMS)}${first}</summary>
    <div class="quotaBox">
     ${t.Reused?'<span>复用 WebSocket 连接</span>':row('账号授权',t.AuthMS)+row('WebSocket 握手',t.HandshakeMS)}
     ${row('读取与校验请求',t.PrepareMS)}
     <small>${t.Incremental?'增量请求':'未引用上一响应'} · 压缩前 ${num(t.BodyBytes)} 字节</small>
     ${t.InputTokens!=null?`<small>Token：输入 ${num(t.InputTokens)}${cache} · 输出 ${num(t.OutputTokens)}</small>`:''}
     ${row('收到首个响应事件',t.FirstEventMS)}${row('收到首段正文',t.FirstTextMS)}${row('收到首个完整工具调用',t.FirstToolMS)}
     ${row('转发结束',t.TotalMS)}
     <small>响应事件、正文、工具调用和结束时间均从开始向上游发送算起，包含网络等待，不含授权、握手和请求校验。</small>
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
   const status=loading?'正在读取主账号额度…':primaryInfo.Error||(empty?'官方未返回可显示的额度':'')
   return `<div class="name"><span class="avatar">${icon('user',20)}</span>
     <div><div class="planHeading"><h2>主账号</h2>${badge}</div><small>由 Codex 客户端管理</small></div></div>
     <div class="quotaCell" aria-live="polite">
      ${status?`<span class="${primaryInfo?.Error?'notice warn':'sub'}">${esc(status)}</span>`:`
       <button type="button" class="plain planQuota" data-action="account-primary-details" aria-label="查看主账号额度详情" aria-describedby="primaryReadout" title="查看主账号额度详情和重置时间">
        <span class="quotaReadout" id="primaryReadout">${quotaBar({Codex:codex})}</span>
       </button>`}
      <button type="button" class="icon quotaSync" title="刷新主账号额度" aria-label="刷新主账号额度" data-action="account-primary-refresh" ${loading?'disabled':''}>${icon('refresh',16)}</button>
     </div>`
 }
 function primaryDetails(){
   delete editor.dataset.quota
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">主账号额度</h2><button type="button" data-action="close" class="icon" aria-label="关闭">${icon('close')}</button></div>
    <div class="panelBody quota"><div class="quotaBox">${quotaDetails(primaryInfo.Limits)}</div></div>
    <div class="formFoot">${button('close','完成','','primary')}</div>`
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
   catch(e){result={Error:e.message}}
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
   const disconnect=action('disconnect',c?.Stage==='bound'?'退出登录':'取消登录','')
   if(c?.Stage==='waiting')return `<p role="status">请在官方页面登录「${esc(a.Name)}」对应的账号和工作区，完成后回到这里核对。</p><div>${disconnect}</div>`
   if(c?.Stage==='failed')return `<p role="alert" class="notice warn">${esc(c.Error)}</p><div>${disconnect}</div>`
   if(c?.Stage==='confirm')return `<h3>确认关联 Codex 账号</h3><div>${esc(c.Email)}<br>${esc(c.Workspace||'未显示工作区名称')}</div>
    <p class="sub">请核对「${esc(a.Name)}」的账号和工作区，确认后将使用同一份登录调用模型和查询额度。</p>
    <div class="chips">${disconnect}${action('confirm','确认关联')}</div>`
   if(c?.Stage==='bound')return `<div><h3>Codex 官方额度</h3><small>${c.Workspace?esc(c.Workspace)+' · ':''}${c.Limits?'查询于 '+esc(new Date(c.Limits.At).toLocaleString('zh-CN')):'点击刷新读取最新额度'}</small></div>
    ${c.Error?`<p class="notice warn">${esc(c.Error)}</p>`:''}
    ${quotaDetails(c.Limits)||(c.Limits?'<p class="sub">本次查询没有返回可显示的额度窗口或积分余额。</p>':'')}
    <div class="chips">${disconnect}${action('refresh','刷新额度')}</div>`
   return `<div><h3>登录 Codex</h3><p class="sub">本账号需要一次 Codex 登录才能调用模型和查询额度。原有模型别名会保留，主账号保持登录。</p></div>
    <div>${action('start','登录 Codex')}</div>`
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
   const [status,detail,style]=q?quotaStates[q.Status]||quotaStates.unknown:['暂无记录','当前网关启动后还没有此账号的推理结果。','']
   const checks=quotaDetails(q)
   editor.dataset.quota=a.ID
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${a.Draft?'关联订阅账号':'订阅额度'}</h2><button type="button" data-action="close" aria-label="关闭" class="icon">${icon('close')}</button></div>
    <div class="panelBody quota">
     <div class="line"><div>${planHeading(a,c)}<small>${esc(a.Hint||'ChatGPT')}</small></div>${pill(status,style)}</div>
     <div class="quotaBox spacer">${codexControls(a,c)}</div>
     ${q?`<p class="sub spacer">最近请求 · ${esc(q.Model)}${q.Transport?' · '+esc(q.Transport):''} · ${esc(new Date(q.At).toLocaleString('zh-CN'))}</p>`:''}
     ${requestTiming(q?.Timing)}
     <p class="spacer">${detail}</p>
     ${checks?`<div class="quotaBox spacer"><h3>推理响应记录</h3>${checks}</div>`:q&&!c?'<p class="sub">本机暂无从推理响应中读到的额度数据。</p>':''}
     <div class="spacer">${usageLink}<p class="sub">请核对浏览器登录的账号和工作区。额度以当前工作区为准。</p></div>
     <p class="sub spacer">额度查询不发起模型请求。网关重启后可点击刷新重新读取。</p>
     ${a.Issue?`<p class="notice warn spacer">${esc(a.Issue)}</p>`:''}
    </div><div class="formFoot"><span id="feedback" role="alert"></span>${button('close','完成','','primary')}</div>`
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
   if(kind==='disconnect'&&current?.Stage==='bound'&&!await ask('退出此 Codex 账号','此账号的模型调用和额度查询将停止，账号名称会保留。客户端主账号不受影响。','确认退出'))return
   if(kind==='start'){
     const win=window.open('about:blank','_blank')
     if(win)win.opener=null
     try{
       const r=a?await api('account/quota-start',{ID:a.ID,Confirm:true}):await api('account/start',{Name:name,Confirm:true})
       const u=new URL(r.URL)
       if(u.origin!=='https://auth.openai.com'||u.pathname!=='/oauth/authorize')throw Error('登录地址无效')
       if(win&&!win.closed)win.location.replace(u.href)
       if(!a){
         load(await api('state'))
         a=state.accounts.find(v=>v.ID===r.ID)
         if(!a)throw Error('无法读取登录进度，请刷新订阅账号')
       }
       const q={...state.planQuotas?.[a.ID],Codex:{Stage:'waiting'}}
       saveQuota(a,q)
       if(view==='accounts'){
         quotaDialog(a,q)
         if(!win||win.closed)editor.querySelector('.quotaBox').insertAdjacentHTML('beforeend',`<a href="${esc(u.href)}" class="planLink" target="_blank" rel="noreferrer">打开 Codex 登录页 ↗</a>`)
       }
     }catch(e){win?.close();throw e}
     return
   }
   if(quotaOpen(a))$('#feedback').textContent=kind==='disconnect'?'正在退出…':kind==='confirm'?'正在读取模型和额度…':'正在读取官方额度…'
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
     toast(kind==='confirm'?'已关联 Codex 账号，请在模型目录中选择要显示的模型':a.Draft?'已取消关联':'已退出此账号')
     return
   }
   saveQuota(a,q)
   if(quotaOpen(a))quotaDialog(a,q)
   else toast('已更新额度')
 }
 function content(){
   const accounts=state.accounts||[],n=state.native
   const draft=accounts.find(a=>a.Draft)
   scheduleReset()
   const count=accounts.reduce((n,a)=>n+(a.Models?.length||0),0)
   const active=n.active&&!n.pending
   return `<section class="panel panelBody primaryPlan" id="primaryAccount" aria-label="客户端主账号">${primaryContent()}</section>
   <section class="panel plans">
    <div class="line panelHead"><h2>关联订阅 · ${accounts.length-(draft?1:0)}</h2>
      ${state.accountIssue||draft?'':button('account-add','关联账号','plus','primary')}</div>
    ${state.accountIssue?`<p class="notice warn">${esc(state.accountIssue)}</p>`:''}
    ${accounts.length?accounts.map((a,i)=>{
      const m=a.Models?.length||0,stats=state.stats[a.ID],q=state.planQuotas?.[a.ID]
      const logged=a.Codex||q?.Codex?.Stage==='bound'
      const pending=q?.Codex&&q.Codex.Stage!=='bound'
      return `<div class="box planRow">
       <div class="name"><span class="avatar a${i%4}">${icon('accounts',20)}</span>
       <div>${planHeading(a,q?.Codex)}<small>${esc(a.Hint||'ChatGPT')} · ${m} 个模型</small></div></div>
       <div>${pending?pill(({waiting:'等待登录',confirm:'待确认',failed:'登录失败'})[q.Codex.Stage],'warn'):!logged?pill('待登录','warn'):a.Issue?pill('需要处理','warn'):pill('已登录','dot ok')}
         ${logged&&q?.Transport?`<small>${esc(q.Transport)}</small>`:''}
         <small>近 72 小时 · ${num(stats?.requests)} 次请求</small></div>
       <div class="quotaCell">
       <button type="button" class="plain planQuota" data-action="account-quota" data-id="${esc(a.ID)}" aria-label="查询额度" aria-describedby="quota-${i}" title="查看额度详情和官方用量页">
         <span class="quotaReadout" id="quota-${i}">${quotaBar(state.planQuotas?.[a.ID])}</span>${icon('arrow',14)}
       </button>
       <button type="button" class="icon quotaSync" title="刷新 Codex 额度" aria-label="刷新 Codex 额度" data-action="account-quota-refresh" data-id="${esc(a.ID)}" ${state.planQuotas?.[a.ID]?.Codex?.Stage==='bound'?'':'hidden'}>${icon('refresh',16)}</button></div>
       <div class="chips">${pending?button('account-quota','查看登录进度','','primary',a.ID):logged?button('account-models','刷新模型','refresh','plain',a.ID):button('account-quota-start','登录 Codex','','primary',a.ID)}
       ${a.Draft?'':button('account-rename','改名','','plain',a.ID)+button('account-remove','解除关联','','plain danger',a.ID)}</div>
       ${a.Issue&&logged?`<p class="notice warn">${esc(a.Issue)}</p>`:''}
       ${!logged&&!pending&&m?'<p class="sub notice">请登录同一账号的 Codex 以启用模型推理和额度查询。</p>':''}
      </div>`
    }).join(''):`<div class="box empty">使用 Codex 登录其他账号，一次登录即可使用模型和查询额度。<br>客户端主账号保持登录，无需导入密钥。</div>`}
   </section>
   <section class="panel panelBody plans">
    <div class="line"><h2>在 Codex 中使用</h2>${count||n.pending?pill(n.active?n.pending?'目录待更新':'已发布':'待接入',active?'dot ok':'warn'):''}</div>
    <p class="spacer">${n.pending?'请更新统一目录并重启客户端，移除或刷新过的模型也会同步。':count&&active?'在新会话中选择带账号名称的模型，使用该账号的订阅或积分。':'关联账号后，先在「模型目录」选择要显示的模型，再到「原生接入」确认并重启客户端。'}</p>
    <p class="sub">推理、生图和改图使用所选账号，失败不切换账号。切换账号会发送可回放的消息、图片和代码，建议分开会话。${usageLink}</p>
    ${count||n.pending?`<div class="chips spacer">${button('nav','模型目录','cube','','cube')}${button('nav','前往原生接入','arrow',active?'':'primary','link')}</div>`:''}
   </section>`
 }
 function dialog(mode,a){
   const rename=mode==='rename'
   editor.innerHTML=`<div class="dialogHead"><h2 id="editor-title">${rename?'修改账号名称':'关联订阅账号'}</h2></div>
    <div class="panelBody">${!a||rename?field('planName','账号名称',a?.Name||'','maxlength="32" placeholder="例如：个人订阅" autocomplete="off"'):`<strong>${esc(a.Name)}</strong>`}
     <p class="sub spacer">${rename?'新名称会显示在模型列表和统计中，请更新目录后重启客户端。':'在官方页面登录额外的 Codex 账号。登录由 Codex 保存在本机独立凭据库中，推理、生图、改图与额度查询共用此次登录，主账号保持不变。'}</p>
    </div><div class="formFoot"><span id="feedback" role="alert"></span>${button('account-cancel','取消')}${button(rename?'account-save':'account-start',rename?'保存':'登录 Codex','','primary',a?.ID||'')}</div>`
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
       if(!name)throw Error('请填写账号名称')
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
       toast('正在获取订阅模型…')
       load(await api('account/models',{ID:id}))
       toast('已获取可用模型');break
     case 'account-remove':{
       if(!await ask('解除订阅关联',`将从本机删除「${a.Name}」的授权和模型，退出该账号的 Codex 登录。不会退出客户端主账号，也不会取消订阅。`,'解除关联'))return
       const {revoked}=await api('account/remove',{ID:id,Confirm:true})
       load(await api('state'))
       if(revoked)toast('已解除关联')
       else await ask('本机关联已删除','未确认远端撤销。请到 ChatGPT 设置中检查并断开该应用。','知道了')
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
