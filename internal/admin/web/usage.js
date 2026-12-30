'use strict'

// Keep chart data out of the regular configuration and overview requests.
const usagePage=(()=>{
 const metrics={requests:'requests',tokens:'totalTokens',input_tokens:'inputTokens',output_tokens:'outputTokens',cache:'hitRate'}
 const palette=['#07997d','#5278dd','#d98929','#9861d1','#d35a81','#219bb8','#869536']
 let compact
 let hours=72,metric='requests',source=null,report,sources,observer,sequence=0
 const dot=color=>`<svg width="10" height="10" aria-hidden="true"><circle cx="5" cy="5" r="5" fill="${color}"/></svg>`
 const at=(object,id)=>object&&Object.hasOwn(object,id)?object[id]:undefined

 function getSources(data){
   const ids=[...new Set([...Object.keys(data.names),...Object.keys(data.providers)])].sort()
   const entries=['',...ids].map((id,i)=>{
     const label=at(data.names,id)
     const name=!id?t('official'):label&&id.startsWith('chatgpt/')?t('subscription')+' · '+label:label||id
     const color=palette[i]||`hsl(${Math.round(i*137.5)%360} 60% 50%)`
     return {id,name,color,counts:id?at(data.providers,id)||{}:data.subscription}
   })
   const seen=new Set([t('allSources')]),duplicates=new Set()
   for(const {name} of entries){
     if(seen.has(name))duplicates.add(name)
     seen.add(name)
   }
   for(const s of entries)s.label=s.id&&duplicates.has(s.name)?s.name+' · '+s.id:s.name
   return entries
 }

 // Aggregate the numerator and denominator separately. A missing cache
 // report makes a gap in the line, whereas a reported miss plots at 0%.
 function value(s,key){
   if(key==='requests')return s?.requests||0
   if(key==='cache')return s?.cache_input_tokens?100*s.cached_tokens/s.cache_input_tokens:null
   if(!s?.usage_reports)return null
   return key==='tokens'?s.input_tokens+s.output_tokens:s[key]
 }
 function display(s,key){
   if(key==='cache')return hitRate(s)
   const v=value(s,key)
   return v==null?'—':num(v)
 }
 function totals(visible){
   const result={}
   for(const {counts} of visible){
     for(const key of ['requests','input_tokens','output_tokens','usage_reports','cached_tokens','cache_input_tokens']){
       result[key]=(result[key]||0)+(counts[key]||0)
     }
   }
   return result
 }

 function breakdown(){
   function row({name,id,color,counts:s},subtotal=false){
     const info=id?(Object.hasOwn(report.names,id)?id:t('historical')+' · '+id):''
     const detail=s.errors||s.inflight?`<small>${t('requestStatus',num(s.inflight),num(s.errors))}</small>`:''
     const cache=s.cache_input_tokens?`<small>${num(s.cached_tokens)} / ${num(s.cache_input_tokens)}</small>`:''
     return `<tr class="${subtotal?'subtotal':'usageRow'}">
       <th scope="row"><div class="name">${color?dot(color):''}<div>${esc(name)}${info?`<small>${esc(info)}</small>`:''}</div></div></th>
       <td data-label="${t('requests')}">${num(s.requests)}${detail}</td>
       <td data-label="${t('totalTokens')}"><b>${tokenTotal(s)}</b></td>
       <td data-label="${t('inputTokens')}">${display(s,'input_tokens')}</td>
       <td data-label="${t('outputTokens')}">${display(s,'output_tokens')}</td>
       <td data-label="${t('reports')}">${s.usage_reports?t('reportCount',num(s.usage_reports)):t('notReported')}</td>
       <td data-label="${t('hitRate')}">${hitRate(s)}${cache}</td>
     </tr>`
   }
   const third=sources.filter(s=>s.id&&!s.id.startsWith('chatgpt/')).length
   const linked=sources.length-1-third
   return `<section class="panel breakdown"><div class="panelHead line"><h2>${t('breakdown')}</h2><span class="sub">${t('sources',hours,linked,third)}</span></div>
     <table><thead><tr><th>${t('source')}</th><th>${t('requests')}</th><th>${t('totalTokens')}</th><th>${t('inputTokens')}</th><th>${t('outputTokens')}</th><th>${t('reports')}</th><th>${t('hitRate')}</th></tr></thead>
     <tbody>${sources.map(s=>row(s)).join('')}${third>1?row({name:t('totalThird'),counts:report.third_party},true):''}</tbody></table>
     <div class="usageNote sub">${t('usageNote')}${linked?accountPage.usageLink():''}</div></section>`
 }

 function stamp(minute,date=false){
   const t=new Date(minute*60000),pad=n=>String(n).padStart(2,'0')
   return (date?`${pad(t.getMonth()+1)}/${pad(t.getDate())} `:'')+`${pad(t.getHours())}:${pad(t.getMinutes())}`
 }

 function scale(max,rate){
   if(rate)return {tick:25,lines:4}
   const base=10**Math.floor(Math.log10(Math.max(max/4,1)))
   const tick=base*[1,2,3,5,10].find(n=>n*base>=max/4)
   return {tick,lines:Math.max(2,Math.ceil(max/tick))}
 }

 function draw(plot,visible){
   const width=plot.clientWidth
   if(!width)return
   const {start_minute:start,step_minutes:step,points}=report
   const rate=metric==='cache'
   const values=points.map(point=>visible.map(s=>value(at(point,s.id),metric)))
   const hasData=values.some(group=>group.some(v=>metric==='requests'?v>0:v!==null))
   if(!hasData){
     const empty=metric==='requests'?t('emptyRequests'):rate?t('emptyCache'):t('emptyTokens')
     plot.innerHTML=`<div class="noSeries">${icon('chart',30)}${empty}</div>`
     return
   }
   const {tick,lines}=scale(Math.max(...values.map(group=>group.reduce((a,b)=>a+(b||0),0))),rate)
   const left=width<500?44:60,right=width-6,top=12,bottom=plot.clientHeight-32
   const dx=(right-left)/points.length,bar=Math.min(dx*.73,38)
   const x=i=>left+dx*(i+.5),y=v=>bottom-(bottom-top)*v/(lines*tick)
   let svg=''
   for(let n=0;n<=lines;n++){
     const v=tick*n
     svg+=`<path d="M${left} ${y(v)}H${right}" stroke="var(--line)" stroke-dasharray="${n?'4 4':'none'}"/>
       <text x="${left-10}" y="${y(v)+4}" text-anchor="end">${rate?v+'%':compact.format(v)}</text>`
   }
   const marks=width<540?2:width<820?4:6
   for(let n=0;n<=marks;n++){
     const i=Math.round(n*points.length/marks)
     const label=stamp(start+Math.min(i*step,points.length*step-1),hours===72)
     svg+=`<text x="${left+dx*i}" y="${bottom+24}" text-anchor="${n===0?'start':n===marks?'end':'middle'}">${label}</text>`
   }
   if(rate){
     visible.forEach(({color},j)=>{
       let path='',dots='',connect=false
       values.forEach((group,i)=>{
         const v=group[j]
         if(v===null){connect=false;return}
         path+=(connect?'L':'M')+x(i)+' '+y(v)
         dots+=`<circle cx="${x(i)}" cy="${y(v)}" r="${dx<8?1.6:3}" fill="${color}"/>`
         connect=true
       })
       svg+=`<path d="${path}" fill="none" stroke="${color}" stroke-width="2" stroke-linejoin="round"/>${dots}`
     })
   }else{
     values.forEach((group,i)=>{
       let sum=0
       group.forEach((v,j)=>{
         if(!v)return
         svg+=`<rect x="${x(i)-bar/2}" y="${y(sum+v)}" width="${bar}" height="${y(sum)-y(sum+v)}" rx="${Math.min(bar/5,2)}" fill="${visible[j].color}"/>`
         sum+=v
       })
     })
   }
   plot.innerHTML=`<svg class="usagePlot" role="slider" tabindex="0" aria-label="${t('inspectTrend',t(metrics[metric]))}" aria-valuemin="1" aria-valuemax="${points.length}" aria-valuenow="${points.length}" viewBox="0 0 ${width} ${plot.clientHeight}">
     <rect id="interval" width="${dx}" y="${top}" height="${bottom-top}" fill="var(--soft)" visibility="hidden"/>${svg}</svg>
     <div class="plotTip" hidden></div>`
   const chart=plot.firstElementChild,tip=plot.lastElementChild,interval=chart.querySelector('#interval')
   let index=points.length-1
   function inspect(i){
     i=Math.max(0,Math.min(points.length-1,i))
     if(index===i&&!tip.hidden)return
     index=i
     interval.setAttribute('visibility','visible')
     interval.setAttribute('x',left+index*dx)
     const from=start+index*step
     const label=stamp(from,true)+' – '+stamp(from+step-1)
     const point=points[index]
     tip.innerHTML=`<strong>${label}</strong>`+visible.map(s=>`<div>${dot(s.color)}<span>${esc(s.label)}</span> <b>${display(at(point,s.id),metric)}</b></div>`).join('')
     chart.setAttribute('aria-valuenow',index+1)
     chart.setAttribute('aria-valuetext',tip.textContent)
     tip.hidden=false
     const pos=x(index),w=tip.offsetWidth
     tip.style.left=Math.max(0,Math.min(width-w,pos+w+16>width?pos-w-12:pos+12))+'px'
   }
   const hide=()=>{tip.hidden=true;interval.setAttribute('visibility','hidden')}
   const pointer=e=>inspect(Math.floor((e.clientX-chart.getBoundingClientRect().left-left)/dx))
   chart.onpointermove=chart.onpointerdown=pointer
   chart.onpointerleave=e=>{if(e.pointerType!=='touch')hide()}
   chart.onfocus=()=>inspect(index)
   chart.onblur=hide
   chart.onkeydown=e=>{
     if(e.key==='Escape'){hide();return}
     const to={ArrowRight:index+1,ArrowLeft:index-1,Home:0,End:points.length-1}
     if(Object.hasOwn(to,e.key)){e.preventDefault();inspect(to[e.key])}
   }
 }

 function renderTrend(){
   const visible=source===null?sources:sources.filter(s=>s.id===source)
   const sums=totals(visible),step=report.step_minutes
   const filters=[{label:t('allSources'),id:null},...sources]
   $('#trend').innerHTML=`<div class="usageMetrics" role="group" aria-label="${t('metrics')}">
     ${Object.entries(metrics).map(([key,label])=>`<button data-metric="${key}" aria-pressed="${key===metric}"><span>${t(label)}</span><b>${display(sums,key)}</b></button>`).join('')}</div>
     <div class="trendHead line"><div><h2>${t('trend',t(metrics[metric]))}</h2><small>${t('byCompletion')} · ${step===60?t('hourly'):t('interval',step)}</small></div>
     <div class="legend chips" role="group" aria-label="${t('selectSource')}">${filters.map(({id,label,color},i)=>
       `<button data-series="${i}" aria-pressed="${source===id}">${color?dot(color):''}<span>${esc(label)}</span></button>`
     ).join('')}</div></div>
     <div id="plot"></div>`
   const plot=$('#plot')
   observer?.disconnect()
   observer=new ResizeObserver(()=>draw(plot,visible))
   observer.observe(plot)
   $('#trend').onclick=e=>{
     const b=e.target.closest('button')
     if(!b)return
     if(b.dataset.metric)metric=b.dataset.metric
     else source=filters[b.dataset.series].id
     renderTrend()
     $(b.dataset.metric?'[data-metric='+metric+']':'[data-series="'+b.dataset.series+'"]').focus({preventScroll:true})
   }
 }

 async function refresh(range){
   const seq=++sequence
   const body=$('#usageBody')
   body.setAttribute('aria-busy','true')
   try{
     const data=await api('usage',{Hours:range})
     if(seq!==sequence)return
     report=data;hours=range;sources=getSources(data)
     if(!sources.some(s=>s.id===source))source=null
     for(const b of $$('[data-hours]'))b.setAttribute('aria-pressed',Number(b.dataset.hours)===hours)
     $('#usageTime').textContent=t('usageTime',new Date().toLocaleTimeString(locale(),{hour12:false}))
     body.innerHTML=(data.storage_error?`<p class="notice warn">${t('storageError')}</p>`:'')+
       '<section id="trend" class="panel"></section>'+breakdown()
     renderTrend()
   }catch(err){
     if(seq!==sequence)return
     if(report)toast(err.message)
     else {
       $('#usageTime').textContent=t('usageError')
       body.innerHTML=`<p class="notice warn">${esc(err.message)}</p>`
     }
   }finally{if(seq===sequence)body.removeAttribute('aria-busy')}
 }

 function open(){
   compact=new Intl.NumberFormat(locale(),{notation:'compact',maximumFractionDigits:1})
   $('#page').innerHTML=`<div class="line title usageTitle"><div><h1>${t('usageTitle')}</h1><div id="usageTime" class="sub">${t('reading')}</div></div>
     <div class="chips"><div class="range" role="group" aria-label="${t('range')}">${[1,24,72].map(h=>`<button data-hours="${h}" aria-pressed="${hours===h}">${t('lastHours',h)}</button>`).join('')}</div>
     <button id="refreshUsage">${icon('refresh')}${t('refresh')}</button></div></div>
     <div id="usageBody"></div>`
   $('#refreshUsage').onclick=()=>refresh(hours)
   for(const b of $$('[data-hours]'))b.onclick=()=>refresh(Number(b.dataset.hours))
   refresh(hours)
 }
 function close(){
   sequence++
   observer?.disconnect()
   observer=report=sources=null
 }
 return {open,close}
})()
