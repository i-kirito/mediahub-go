function downloadCenter() {
    return {
        loading: true, refreshing: false, refreshQueued: false, lastRefreshAt: 0, clients: [], tasks: [], errors: [], summary: {}, query: '', _initStarted:false,
        selectedClient: 'all', statusFilter: 'all', filterOpen: false, selected: new Set(), poller: null, destroyed: false,
        advancedFilters:{site:'all',category:'all',tag:'all',activity:'all',linked:'all',size:'all',limit:'all'}, sortBy:'added_desc',
        filters: [
            {key:'all',label:'全部任务',icon:'fa-solid fa-layer-group'}, {key:'downloading',label:'正在下载',icon:'fa-solid fa-arrow-down'},
            {key:'queued',label:'等待队列',icon:'fa-solid fa-hourglass'}, {key:'paused',label:'已暂停',icon:'fa-solid fa-pause'},
            {key:'seeding',label:'做种/完成',icon:'fa-solid fa-seedling'}, {key:'error',label:'异常停滞',icon:'fa-solid fa-triangle-exclamation'}
        ],
        clientModal:{open:false,editing:false,saving:false,testing:false,testOk:false,testMessage:''},
        form:{}, addModal:{open:false,client_id:null,url:'',category:'embypulse',save_path:''},
        detail:{open:false,loading:false,task:null,files:[],trackers:[],requestQuery:'',requests:[],category:'',tags:'',downloadLimit:0},
        traffic:{open:false,loading:false,loaded:false,period:'7d',clientId:'all',start:'',end:'',data:{points:[],clients:[]}},
        confirm:{open:false,tasks:[],deleteFiles:false}, moreActionsOpen:false,
        operation:{active:false,label:'',stage:''}, rememberedView:null,

        sortOptions:[{key:'added_desc',label:'最近添加'},{key:'added_asc',label:'最早添加'},{key:'speed_desc',label:'下载速度'},{key:'upload_speed_desc',label:'上传速度'},{key:'progress_desc',label:'进度最高'},{key:'size_desc',label:'文件最大'},{key:'uploaded_desc',label:'累计上传'},{key:'ratio_desc',label:'分享率最高'},{key:'completed_desc',label:'最近完成'},{key:'name_asc',label:'名称排序'}],
        async init(){
            // Alpine 会自动调用 init，模板保留 x-init 时可能再次调用；只允许一次初始化。
            if(this._initStarted)return;this._initStarted=true;
            const saved=window.AppRuntime?.listState?.load('downloads',{})||{};
            this.selectedClient=String(saved.selectedClient||'all');this.statusFilter=saved.statusFilter||'all';this.sortBy=saved.sortBy||'added_desc';this.query=saved.query||'';
            this.advancedFilters={...this.advancedFilters,...(saved.advancedFilters||{})};this.rememberedView=saved.view||null;
            if(saved.traffic)this.traffic={...this.traffic,...saved.traffic,open:false,loading:false,loaded:false,data:{points:[],clients:[]}};
            ['selectedClient','statusFilter','sortBy','query','advancedFilters','traffic.period','traffic.clientId','traffic.start','traffic.end'].forEach(key=>this.$watch(key,()=>this.saveViewState()));
            const params=new URLSearchParams(location.search);this.query=params.get('q')||'';const quickAction=params.get('action')||'';
            if(this.query.trim()){this.selectedClient='all';this.resetFilters();this.rememberedView=null}
            document.body.classList.remove('download-detail-open','download-traffic-open','download-overlay-open');
            window.addEventListener('pagehide',()=>{this.destroyed=true;if(this.poller)clearTimeout(this.poller);document.body.classList.remove('download-detail-open','download-traffic-open','download-overlay-open')},{once:true});
            await this.load();
            if(quickAction==='add')(this.clients.length?this.openAdd():this.openClient());
            else if(quickAction==='clients')this.openClient();
            else if(this.rememberedView?.type==='traffic')this.openTraffic();
            else if(this.rememberedView?.type==='detail'){const task=this.tasks.find(item=>this.key(item)===this.rememberedView.key);if(task)this.openDetail(task)}
            if(quickAction){params.delete('action');history.replaceState(null,'',location.pathname+(params.toString()?'?'+params.toString():''))}
            this.schedulePoll();
        },
        saveViewState(view=this.rememberedView){
            this.rememberedView=view;
            window.AppRuntime?.listState?.save('downloads',{selectedClient:this.selectedClient,statusFilter:this.statusFilter,sortBy:this.sortBy,query:this.query,advancedFilters:this.advancedFilters,view,traffic:{period:this.traffic.period,clientId:this.traffic.clientId,start:this.traffic.start,end:this.traffic.end}});
        },
        beginOperation(label,stage='正在提交请求'){this.operation={active:true,label,stage}},
        operationStage(stage){this.operation={...this.operation,active:true,stage}},
        endOperation(){this.operation={active:false,label:'',stage:''}},
        pollDelay(){
            if(this.traffic.open)return 15000;
            if(this.tasks.some(t=>['downloading','queued','checking'].includes(t.status)||(Number(t.download_speed)||0)>0))return 3000;
            if(this.tasks.some(t=>['error','stalled'].includes(t.status)))return 5000;
            if(this.tasks.length&&this.tasks.every(t=>['seeding','completed','paused'].includes(t.status)))return 30000;
            return this.tasks.length?10000:15000;
        },
        schedulePoll(){
            if(this.destroyed)return;
            if(this.poller)clearTimeout(this.poller);
            this.poller=setTimeout(async()=>{
                if(!document.hidden&&!this.traffic.open)await this.load(false);
                this.schedulePoll();
            },this.pollDelay());
        },
        async api(url, options={}){const data=await window.apiJson(url,{cache:'no-store',retries:0,...options});return data.data},
        async load(force=false){
            if(!force&&this.traffic.open)return;
            const hasActive=this.tasks.some(t=>['downloading','queued','checking'].includes(t.status)||(Number(t.download_speed)||Number(t.upload_speed)));
            if(!force&&this.tasks.length&&Date.now()-this.lastRefreshAt<(hasActive?2800:8000))return;
            if(this.refreshing){this.refreshQueued=this.refreshQueued||force;return}
            this.refreshing=true;
            if(force||!this.tasks.length)this.loading=true;
            try{
                const data=await this.api('/api/download-center/snapshot'+(force?'?force=true':''));
                this.clients=data.clients||[]; this.summary=data.summary||{}; this.errors=data.errors||[];
                this.tasks=[]; (data.snapshots||[]).forEach(s=>(s.tasks||[]).forEach(t=>this.tasks.push({...t,client_id:s.client.id,client_name:s.client.name,client_type:s.client.client_type})));
                this.lastRefreshAt=Date.now();
                if(this.detail.open&&this.detail.task){const current=this.tasks.find(t=>this.key(t)===this.key(this.detail.task));if(current)this.detail.task=current}
            }catch(e){ this.notify(e.message,'error'); try{this.clients=await this.api('/api/download-center/clients')}catch(_){} }
            finally{this.loading=false;this.refreshing=false;if(this.refreshQueued){const queued=this.refreshQueued;this.refreshQueued=false;setTimeout(()=>this.load(queued),0)}}
        },
        get siteOptions(){return [...new Set(this.tasks.map(t=>t.site_name).filter(Boolean))].sort((a,b)=>a.localeCompare(b,'zh-CN'))},
        get categoryOptions(){return [...new Set(this.tasks.map(t=>t.category).filter(Boolean))].sort((a,b)=>a.localeCompare(b,'zh-CN'))},
        get tagOptions(){return [...new Set(this.tasks.flatMap(t=>t.tags||[]).filter(Boolean))].sort((a,b)=>a.localeCompare(b,'zh-CN'))},
        get activeFilterCount(){return Object.values(this.advancedFilters).filter(v=>v!=='all').length+(this.sortBy!=='added_desc'?1:0)+(this.statusFilter!=='all'?1:0)},
        get refreshLabel(){if(this.refreshing)return '正在刷新';if(!this.lastRefreshAt)return '尚未同步';return '更新于 '+new Date(this.lastRefreshAt).toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit',second:'2-digit',hour12:false})},
        resetFilters(){this.statusFilter='all';this.advancedFilters={site:'all',category:'all',tag:'all',activity:'all',linked:'all',size:'all',limit:'all'};this.sortBy='added_desc'},
        get filteredTasks(){
            const q=this.query.trim().toLowerCase();
            const exactTaskQuery=!!q&&this.tasks.some(t=>[t.task_id,t.hash,t.id].some(id=>id!=null&&String(id).toLowerCase()===q));
            const f=this.advancedFilters,gb=1024**3;
            const result=this.tasks.filter(t=>(this.selectedClient==='all'||String(t.client_id)===this.selectedClient)
                && (this.statusFilter==='all'||(this.statusFilter==='seeding'?["seeding","completed"].includes(t.status):this.statusFilter==='error'?["error","stalled"].includes(t.status):t.status===this.statusFilter))
                && (f.site==='all'||(t.site_name||'DHT/无站点')===f.site)
                && (f.category==='all'||t.category===f.category)
                && (f.tag==='all'||(t.tags||[]).includes(f.tag))
                && (f.activity==='all'||(f.activity==='active'?(Number(t.download_speed)||Number(t.upload_speed)):(Number(t.download_speed)||0)===0&&(Number(t.upload_speed)||0)===0))
                && (f.linked==='all'||(f.linked==='linked'?!!t.link?.request_id:!t.link?.request_id))
                && (f.size==='all'||(f.size==='small'?t.size<10*gb:f.size==='medium'?t.size>=10*gb&&t.size<50*gb:t.size>=50*gb))
                && (f.limit==='all'||(f.limit==='limited'?!!(Number(t.download_limit)||Number(t.upload_limit)):!(Number(t.download_limit)||Number(t.upload_limit))))
                && (!q||(exactTaskQuery?[t.task_id,t.hash,t.id].some(id=>id!=null&&String(id).toLowerCase()===q):[t.name,t.client_name,t.category,String(t.task_id??''),String(t.hash??''),String(t.id??''),(t.tags||[]).join(' '),t.link?.title,String(t.link?.request_id||'')].join(' ').toLowerCase().includes(q))))
            const sorters={added_desc:(a,b)=>(b.added_at||0)-(a.added_at||0),added_asc:(a,b)=>(a.added_at||0)-(b.added_at||0),speed_desc:(a,b)=>(b.download_speed||0)-(a.download_speed||0),upload_speed_desc:(a,b)=>(b.upload_speed||0)-(a.upload_speed||0),progress_desc:(a,b)=>(b.progress||0)-(a.progress||0),size_desc:(a,b)=>(b.size||0)-(a.size||0),uploaded_desc:(a,b)=>(b.uploaded||0)-(a.uploaded||0),ratio_desc:(a,b)=>(b.ratio||0)-(a.ratio||0),completed_desc:(a,b)=>(b.completed_at||0)-(a.completed_at||0),name_asc:(a,b)=>(a.link?.title||a.name||'').localeCompare(b.link?.title||b.name||'','zh-CN')};
            return result.sort(sorters[this.sortBy]||sorters.added_desc);
        },
        statusLabel(s){return {all:'全部任务',downloading:'下载中',queued:'等待中',paused:'已暂停',checking:'校验中',seeding:'做种中',completed:'已完成',error:'错误',stalled:'停滞'}[s]||'未知'},
        taskIcon(s){return {downloading:'fa-solid fa-arrow-down',queued:'fa-solid fa-hourglass',paused:'fa-solid fa-pause',checking:'fa-solid fa-shield',seeding:'fa-solid fa-seedling',completed:'fa-solid fa-check',error:'fa-solid fa-triangle-exclamation',stalled:'fa-solid fa-link-slash'}[s]||'fa-solid fa-download'},
        countStatus(s){ if(s==='all')return this.tasks.length;if(s==='seeding')return this.tasks.filter(t=>['seeding','completed'].includes(t.status)).length;if(s==='error')return this.tasks.filter(t=>['error','stalled'].includes(t.status)).length;return this.tasks.filter(t=>t.status===s).length },
        clientError(id){return this.errors.some(e=>e.client_id===id)},
        size(n){n=Number(n)||0;if(!n)return '0 B';const u=['B','KB','MB','GB','TB'];const i=Math.min(Math.floor(Math.log(n)/Math.log(1024)),4);return (n/Math.pow(1024,i)).toFixed(i>1?2:0)+' '+u[i]},
        speed(n){return this.size(n)+'/s'},
        eta(n){n=Number(n);if(!n||n<0||n>8640000)return '—';if(n<60)return n+'秒';if(n<3600)return Math.floor(n/60)+'分钟';if(n<86400)return Math.floor(n/3600)+'小时 '+Math.floor(n%3600/60)+'分';return Math.floor(n/86400)+'天'},
        duration(n){n=Math.max(0,Number(n)||0);if(!n)return '—';const d=Math.floor(n/86400),h=Math.floor(n%86400/3600),m=Math.floor(n%3600/60);return (d?d+'天 ':'')+(h?h+'小时 ':'')+(!d&&m?m+'分钟':'')||'不足1分钟'},
        dateTime(ts){ts=Number(ts)||0;if(!ts)return '—';return new Date(ts*1000).toLocaleString('zh-CN',{month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hour12:false})},
        fullDate(ts){ts=Number(ts)||0;if(!ts)return '尚未开始记录';return new Date(ts*1000).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',hour12:false})},
        limitText(task){const dl=Number(task?.download_limit)||0,up=Number(task?.upload_limit)||0;if(!dl&&!up)return '不限速';return '↓'+(dl?this.speed(dl):'不限')+' · ↑'+(up?this.speed(up):'不限')},
        key(t){return t.client_id+'|'+t.task_id}, isSelected(t){return this.selected.has(this.key(t))},
        toggleSelect(t){const n=new Set(this.selected),k=this.key(t);n.has(k)?n.delete(k):n.add(k);this.selected=n},
        actionLabel(action){return {pause:'暂停',resume:'继续',delete:'删除',recheck:'校验',reannounce:'汇报',force_start:'强制开始',set_category:'更新分类',set_tags:'更新标签',set_limits:'更新限速',file_priority:'更新文件选择'}[action]||'操作'},
        optimisticStatus(task,action){if(action==='pause')return 'paused';if(action==='resume'||action==='force_start')return Number(task.progress)>=99.9?'seeding':'queued';return task.status},
        applyOptimistic(actions){
            const byKey=new Map(actions.map(item=>[item.key,item.action]));
            if([...byKey.values()].includes('delete'))this.tasks=this.tasks.filter(task=>byKey.get(this.key(task))!=='delete');
            this.tasks=this.tasks.map(task=>{const action=byKey.get(this.key(task));if(!action||!['pause','resume','force_start'].includes(action))return task;const next={...task,status:this.optimisticStatus(task,action)};if(action==='pause'){next.download_speed=0;next.upload_speed=0}return next});
            if(this.detail.open&&this.detail.task){const action=byKey.get(this.key(this.detail.task));if(action==='delete')this.closeDetail();else if(action)this.detail.task=this.tasks.find(task=>this.key(task)===this.key(this.detail.task))||this.detail.task}
            this.summary={...this.summary,total:this.tasks.length,downloading:this.tasks.filter(task=>task.status==='downloading').length,queued:this.tasks.filter(task=>task.status==='queued').length,paused:this.tasks.filter(task=>task.status==='paused').length,error:this.tasks.filter(task=>['error','stalled'].includes(task.status)).length,completed:this.tasks.filter(task=>['completed','seeding'].includes(task.status)).length,download_speed:this.tasks.reduce((sum,task)=>sum+(Number(task.download_speed)||0),0),upload_speed:this.tasks.reduce((sum,task)=>sum+(Number(task.upload_speed)||0),0)};
        },
        actionSettled(item){const task=this.tasks.find(candidate=>this.key(candidate)===item.key);if(item.action==='delete')return !task;if(!task)return false;if(item.action==='pause')return task.status==='paused';if(item.action==='resume'||item.action==='force_start')return task.status!=='paused';return true},
        async reconcileActions(actions){
            const tracked=actions.filter(item=>['pause','resume','force_start','delete'].includes(item.action));if(!tracked.length){await this.load(true);return}
            for(const delay of [450,900,1500]){await new Promise(resolve=>setTimeout(resolve,delay));await this.load(true);const pending=tracked.filter(item=>!this.actionSettled(item));if(!pending.length)return;this.applyOptimistic(pending)}
        },
        async post(url,body){return this.api(url,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)})},
        async act(task,action,options={}){const label=this.actionLabel(action),tracked=[{key:this.key(task),action}];this.beginOperation(`正在${label}任务`,'正在提交到 '+(task.client_name||'下载器'));try{await this.post('/api/download-center/tasks/action',{client_id:task.client_id,task_ids:[task.task_id],action,options});this.applyOptimistic(tracked);this.operationStage('下载器已确认，正在同步最终状态');this.notify(`${label}操作已执行`);await this.reconcileActions(tracked);if(this.detail.open)this.detail.task=this.tasks.find(t=>this.key(t)===this.key(task))||this.detail.task}catch(e){this.notify(e.message,'error')}finally{this.endOperation()}},
        async batch(action){const groups={},tracked=[];for(const key of this.selected){const [cid,...rest]=key.split('|');(groups[cid]??=[]).push(rest.join('|'));tracked.push({key,action})}const entries=Object.entries(groups),label=this.actionLabel(action);this.beginOperation(`正在批量${label}`,`准备处理 ${this.selected.size} 个任务`);try{for(let index=0;index<entries.length;index++){const [cid,ids]=entries[index];this.operationStage(`正在处理第 ${index+1} / ${entries.length} 台下载器`);await this.post('/api/download-center/tasks/action',{client_id:Number(cid),task_ids:ids,action,options:{}})}this.applyOptimistic(tracked);this.operationStage('下载器已确认，正在同步最终状态');this.selected=new Set();this.notify(`批量${label}已执行`);await this.reconcileActions(tracked)}catch(e){this.notify(e.message,'error')}finally{this.endOperation()}},
        confirmDelete(batch=false,task=null){this.confirm={open:true,tasks:batch?this.tasks.filter(t=>this.selected.has(this.key(t))):[task],deleteFiles:false}},
        async doDelete(){const groups={},tracked=this.confirm.tasks.map(task=>({key:this.key(task),action:'delete'}));for(const t of this.confirm.tasks)(groups[t.client_id]??=[]).push(t.task_id);this.beginOperation('正在删除下载任务','等待下载器确认');try{for(const [cid,ids] of Object.entries(groups))await this.post('/api/download-center/tasks/action',{client_id:Number(cid),task_ids:ids,action:'delete',options:{delete_files:this.confirm.deleteFiles}});this.applyOptimistic(tracked);this.operationStage('删除已确认，正在同步任务列表');this.confirm.open=false;this.selected=new Set();this.notify('任务已删除');await this.reconcileActions(tracked)}catch(e){this.notify(e.message,'error')}finally{this.endOperation()}},

        openClient(){this.addModal.open=false;this.clientModal={open:true,editing:!this.clients.length,saving:false,testing:false,testOk:false,testMessage:''};if(!this.clients.length)this.newClient()},
        newClient(){this.clientModal.editing=true;this.clientModal.testMessage='';this.form={id:null,name:'',client_type:'qbittorrent',base_url:'',username:'',password:'',enabled:true,is_default:!this.clients.length,gap_intercept_enabled:!this.clients.length,verify_tls:true,default_category:'embypulse'}},
        editClient(c){this.clientModal.editing=true;this.clientModal.testMessage='';this.form={...c,password:'',enabled:!!c.enabled,is_default:!!c.is_default,gap_intercept_enabled:!!c.gap_intercept_enabled,verify_tls:!!c.verify_tls}},
        async testConnection(){this.clientModal.testing=true;this.clientModal.testMessage='';try{const d=await this.post('/api/download-center/clients/test',this.form);this.clientModal.testOk=true;this.clientModal.testMessage='连接成功 · '+(d.version||'客户端可用')}catch(e){this.clientModal.testOk=false;this.clientModal.testMessage=e.message}finally{this.clientModal.testing=false}},
        async saveClient(){this.clientModal.saving=true;try{await this.post('/api/download-center/clients',this.form);this.notify('下载器已保存');await this.load(true);this.clientModal.editing=false}catch(e){this.notify(e.message,'error')}finally{this.clientModal.saving=false}},
        async removeClient(){const accepted=await window.showConfirm({type:'danger',title:'删除下载器配置',message:'只会移除 MediaHub 中的连接配置，不会删除下载器里的任务和文件。',confirmText:'删除配置'});if(!accepted)return;try{await this.api('/api/download-center/clients/'+this.form.id,{method:'DELETE'});this.notify('下载器配置已删除');await this.load(true);this.clientModal.editing=false;if(!this.clients.length)this.clientModal.open=false}catch(e){this.notify(e.message,'error')}},
        openAdd(){if(!this.clients.length){this.openClient();return}this.clientModal.open=false;const c=this.clients.find(c=>c.is_default)||this.clients[0];this.addModal={open:true,client_id:c.id,url:'',category:c.default_category||'embypulse',save_path:''}},
        async submitAdd(){this.beginOperation('正在添加下载任务','正在校验链接并提交到下载器');try{await this.post('/api/download-center/tasks/add',{client_id:this.addModal.client_id,url:this.addModal.url,options:{category:this.addModal.category,save_path:this.addModal.save_path}});this.operationStage('下载器已接收，等待任务出现在列表');this.addModal.open=false;this.notify('任务已添加');setTimeout(()=>this.load(true),1000)}catch(e){this.notify(e.message,'error')}finally{setTimeout(()=>this.endOperation(),500)}},
        openTraffic(){const now=new Date(),today=[now.getFullYear(),String(now.getMonth()+1).padStart(2,'0'),String(now.getDate()).padStart(2,'0')].join('-');this.traffic.open=true;this.saveViewState({type:'traffic'});document.body.classList.add('download-traffic-open');if(!this.traffic.start)this.traffic.start=today;if(!this.traffic.end)this.traffic.end=today;if(this.traffic.loaded)this.$nextTick(()=>requestAnimationFrame(()=>this.renderTrafficChart()));this.loadTraffic()},
        closeTraffic(){this.traffic.open=false;this.saveViewState(null);document.body.classList.remove('download-traffic-open');if(this._trafficChart){this._trafficChart.destroy();this._trafficChart=null}},
        setTrafficPeriod(period){this.traffic.period=period;if(period!=='custom')this.loadTraffic()},
        async loadTraffic(){const requestId=(this._trafficRequestId||0)+1;this._trafficRequestId=requestId;this.traffic.loading=true;let loaded=false;try{const q=new URLSearchParams({period:this.traffic.period});if(this.traffic.clientId!=='all')q.set('client_id',this.traffic.clientId);if(this.traffic.period==='custom'){q.set('start',this.traffic.start);q.set('end',this.traffic.end)}const data=await this.api('/api/download-center/traffic?'+q.toString());if(requestId!==this._trafficRequestId)return;this.traffic.data=data;this.traffic.loaded=true;loaded=true}catch(e){if(requestId===this._trafficRequestId)this.notify(e.message,'error')}finally{if(requestId===this._trafficRequestId){this.traffic.loading=false;if(loaded)this.$nextTick(()=>requestAnimationFrame(()=>this.renderTrafficChart()))}}},
        renderTrafficChart(){
            const host=document.getElementById('downloadTrafficChartHost');
            if(!host||typeof Chart==='undefined'||!this.traffic.open||!this.traffic.loaded)return;
            if(host.clientWidth<1||host.clientHeight<1){requestAnimationFrame(()=>this.renderTrafficChart());return}
            const data=this.traffic.data,points=data.points||[],format=n=>this.size(n),dark=document.documentElement.classList.contains('dark'),text=dark?'#a8a8b3':'#71788a',grid=dark?'rgba(255,255,255,.055)':'rgba(148,163,184,.13)';
            const labels=points.map(p=>p.label),downloads=points.map(p=>p.download_bytes),uploads=points.map(p=>p.upload_bytes);
            if(this._trafficChart){this._trafficChart.destroy();this._trafficChart=null}
            host.replaceChildren();
            const canvas=document.createElement('canvas');
            canvas.id='downloadTrafficChart';
            canvas.setAttribute('aria-label',this.trafficRangeLabel()+'上传下载流量趋势');
            host.appendChild(canvas);
            this._trafficChart=new Chart(canvas,{type:'bar',data:{labels,datasets:[{label:'下载',data:downloads,backgroundColor:'rgba(14,165,233,.78)',borderRadius:5,maxBarThickness:28},{label:'上传',data:uploads,backgroundColor:'rgba(139,92,246,.78)',borderRadius:5,maxBarThickness:28}]},options:{responsive:true,maintainAspectRatio:false,animation:false,interaction:{mode:'index',intersect:false},plugins:{legend:{position:'top',align:'end',labels:{color:text,usePointStyle:true,pointStyle:'circle',boxWidth:7,font:{size:10}}},tooltip:{callbacks:{label:ctx=>ctx.dataset.label+'：'+format(ctx.raw)}}},scales:{x:{grid:{display:false},ticks:{color:text,maxRotation:0,autoSkip:true,maxTicksLimit:window.innerWidth<821?6:14,font:{size:9}}},y:{beginAtZero:true,grid:{color:grid},ticks:{color:text,font:{size:9},callback:value=>format(value)}}}}});
        },
        trafficRangeLabel(){const start=Number(this.traffic.data.start)||0,end=Math.max(start,Number(this.traffic.data.end||0)-1);if(!start)return '当前范围';const fmt=ts=>new Date(ts*1000).toLocaleDateString('zh-CN',{timeZone:'Asia/Shanghai',month:'2-digit',day:'2-digit'});const first=fmt(start),last=fmt(end);return first===last?first:`${first} 至 ${last}`},
        get trafficRows(){return [...(this.traffic.data.points||[])].reverse()},
        trafficShare(client){const total=Number(this.traffic.data.total_bytes)||0;return total?Math.round((Number(client.download_bytes||0)+Number(client.upload_bytes||0))*100/total):0},
        async openDetail(task){this.moreActionsOpen=false;this.detail={open:true,loading:true,task,files:[],trackers:[],requestQuery:'',requests:[],category:task.category||'',tags:'',downloadLimit:0};this.saveViewState({type:'detail',key:this.key(task)});document.body.classList.add('download-detail-open');try{const d=await this.api(`/api/download-center/clients/${task.client_id}/tasks/${encodeURIComponent(task.task_id)}/detail`);this.detail.files=d.files||[];this.detail.trackers=d.trackers||[]}catch(e){this.notify(e.message,'error')}finally{this.detail.loading=false}},
        closeDetail(){this.moreActionsOpen=false;this.detail.open=false;this.saveViewState(null);document.body.classList.remove('download-detail-open')},
        async saveTaskSettings(){try{if(this.detail.task.client_type==='qbittorrent'){await this.act(this.detail.task,'set_category',{category:this.detail.category});if(this.detail.tags.trim())await this.act(this.detail.task,'set_tags',{tags:this.detail.tags})}await this.act(this.detail.task,'set_limits',{download_limit:(Number(this.detail.downloadLimit)||0)*1024});this.notify('任务设置已应用')}catch(e){this.notify(e.message,'error')}},
        async setFileWanted(file){const skip=file.priority!==0&&file.wanted!==false;try{await this.act(this.detail.task,'file_priority',{file_ids:[file.id],priority:skip?0:1});file.priority=skip?0:1;file.wanted=!skip}catch(e){this.notify(e.message,'error')}},
        async searchRequests(){if(!this.detail.requestQuery.trim()){this.detail.requests=[];return}try{this.detail.requests=await this.api('/api/download-center/requests?q='+encodeURIComponent(this.detail.requestQuery))}catch(e){this.detail.requests=[]}},
        async linkRequest(r){try{await this.post('/api/download-center/tasks/link',{client_id:this.detail.task.client_id,task_id:this.detail.task.task_id,request_id:r.request_id});this.detail.task.link={request_id:r.request_id,title:r.title,tmdb_id:r.tmdb_id,season:r.season};this.notify('已关联工单');await this.load(true)}catch(e){this.notify(e.message,'error')}},
        notify(message,type='success'){if(window.showToast)window.showToast(type,type==='error'?'操作失败':type==='warning'?'请注意':'操作成功',message);else console.info(message)}
    }
}

// ep-download-search-task-id-v264
