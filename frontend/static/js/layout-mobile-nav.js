            (function(){
                var c = document.getElementById('mobile-dynamic-nav-container');
                var saved = localStorage.getItem('ep_mobile_nav');
                if(!saved){ c.classList.remove('dynav-init'); return; }
                try {
                    var map = { requests_admin:{i:'fa-clapperboard',t:'工单',u:'/requests_admin'}, users:{i:'fa-users-gear',t:'用户',u:'/users_manage'}, messages:{i:'fa-comments',t:'消息',u:'/messages'}, details:{i:'fa-magnifying-glass-chart',t:'洞察',u:'/details'}, insight:{i:'fa-chart-pie',t:'全景',u:'/insight'}, gaps:{i:'fa-puzzle-piece',t:'缺失',u:'/gaps'}, refine:{i:'fa-wand-magic-sparkles',t:'洗版',u:'/refine'}, dedupe:{i:'fa-clone',t:'去重',u:'/dedupe'}, content:{i:'fa-film',t:'排行',u:'/content'}, history:{i:'fa-clock-rotate-left',t:'历史',u:'/history'}, calendar:{i:'fa-calendar-days',t:'日历',u:'/calendar'}, bot:{i:'fa-robot',t:'机器',u:'/bot'}, clients:{i:'fa-desktop',t:'管控',u:'/clients'}, risk:{i:'fa-shield-halved',t:'风控',u:'/risk'}, operations:{i:'fa-tower-broadcast',t:'事件',u:'/operations'}, settings:{i:'fa-gear',t:'设置',u:'/settings'}, about:{i:'fa-circle-info',t:'关于',u:'/about'} };
                    var permissions = Array.isArray(window.__EP_NAV_PERMISSIONS) ? window.__EP_NAV_PERMISSIONS : [];
                    var isAdmin = window.__EP_NAV_IS_ADMIN === true;
                    var keys = JSON.parse(saved).filter(function(key){ return Boolean(map[key]) && (isAdmin || permissions.includes('all') || permissions.includes(key) || (key === 'requests_admin' && permissions.includes('requests_approve')) || (key === 'operations' && permissions.includes('settings'))); }), path = location.pathname, html = '';
                    for(var j=0;j<keys.length;j++){ var m = map[keys[j]]||map['requests_admin']; var cls = path.indexOf(m.u)!==-1?'text-brand-500':'text-gray-500 dark:text-gray-400'; var b = keys[j]==='requests_admin'?'<span id="requests-badge-mobile" class="hidden absolute -top-0.5 -right-0.5 h-2 w-2 bg-red-500 rounded-full border border-white dark:border-apple-cardDark animate-pulse"></span>':''; html+='<a href="'+m.u+'" class="mobile-dock-item flex flex-col items-center justify-center flex-1 py-1 relative '+cls+'"><span class="mobile-dock-icon relative"><i class="fa-solid '+m.i+'"></i>'+b+'</span><span class="text-[10px] font-medium">'+m.t+'</span></a>'; }
                    c.innerHTML = html;
                } catch(e){}
                c.classList.remove('dynav-init');
            })();
