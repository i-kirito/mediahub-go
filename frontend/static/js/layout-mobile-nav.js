            (function(){
                var c = document.getElementById('mobile-dynamic-nav-container');
                var saved = localStorage.getItem('ep_mobile_nav');
                if(!saved){ c.classList.remove('dynav-init'); return; }
                try {
                    var map = { subscriptions:{i:'fa-rss',t:'订阅',u:'/subscriptions'}, requests_admin:{i:'fa-clapperboard',t:'工单',u:'/requests_admin'}, users:{i:'fa-users-gear',t:'用户',u:'/users_manage'}, details:{i:'fa-magnifying-glass-chart',t:'洞察',u:'/details'}, gaps:{i:'fa-puzzle-piece',t:'缺失',u:'/gaps'}, refine:{i:'fa-wand-magic-sparkles',t:'画质',u:'/refine'}, dedupe:{i:'fa-clone',t:'去重',u:'/dedupe'}, content:{i:'fa-film',t:'排行',u:'/content'}, history:{i:'fa-clock-rotate-left',t:'历史',u:'/history'}, calendar:{i:'fa-calendar-days',t:'日历',u:'/calendar'}, bot:{i:'fa-robot',t:'机器',u:'/bot'}, clients:{i:'fa-desktop',t:'管控',u:'/clients'}, settings:{i:'fa-gear',t:'设置',u:'/settings'}, about:{i:'fa-circle-info',t:'关于',u:'/about'} };
                    var permissions = Array.isArray(window.__EP_NAV_PERMISSIONS) ? window.__EP_NAV_PERMISSIONS : [];
                    var isAdmin = window.__EP_NAV_IS_ADMIN === true;
                    var rawKeys = JSON.parse(saved), seen = {}, migrated = [];
                    if (Array.isArray(rawKeys)) {
                        for (var i = 0; i < rawKeys.length; i++) {
                            var k = rawKeys[i] === 'insight' ? 'refine' : rawKeys[i];
                            if (k && !seen[k]) { seen[k] = 1; migrated.push(k); }
                        }
                    }
                    var keys = migrated.filter(function(key){ if (!map[key]) return false; if (key === 'subscriptions' || key === 'plugins') return isAdmin; return isAdmin || permissions.includes('all') || permissions.includes(key) || permissions.some(function(p){ return p.indexOf(key + ':') === 0; }) || (key === 'refine' && permissions.some(function(p){ return p === 'insight' || p.indexOf('insight:') === 0; })) || (key === 'requests_admin' && permissions.includes('requests_approve')); }), path = location.pathname, html = '';
                    for(var j=0;j<keys.length;j++){ var m = map[keys[j]]||map['requests_admin']; var cls = (path.indexOf(m.u)!==-1 || (m.u==='/refine' && path==='/refiner'))?'text-brand-500':'text-gray-500 dark:text-gray-400'; var b = keys[j]==='requests_admin'?'<span id="requests-badge-mobile" class="hidden absolute -top-0.5 -right-0.5 h-2 w-2 bg-red-500 rounded-full border border-white dark:border-apple-cardDark animate-pulse"></span>':''; html+='<a href="'+m.u+'" class="mobile-dock-item flex flex-col items-center justify-center flex-1 py-1 relative '+cls+'"><span class="mobile-dock-icon relative"><i class="fa-solid '+m.i+'"></i>'+b+'</span><span class="text-[10px] font-medium">'+m.t+'</span></a>'; }
                    c.innerHTML = html;
                } catch(e){}
                c.classList.remove('dynav-init');
            })();
