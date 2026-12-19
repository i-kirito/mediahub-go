    (function() {
        var prefetched = new Set();
        function prefetch(href) {
            if (!href || href.startsWith('#') || href.startsWith('javascript:') || href.startsWith('http') || href === '/logout') return;
            if (prefetched.has(href)) return;
            prefetched.add(href);
            var l = document.createElement('link');
            l.rel = 'prefetch';
            l.href = href;
            l.as = 'document';
            document.head.appendChild(l);
        }
        document.addEventListener('mouseover', function(e) {
            var link = e.target && typeof e.target.closest === 'function' ? e.target.closest('a[href]') : null;
            if (link) prefetch(link.getAttribute('href'));
        });
        document.addEventListener('touchstart', function(e) {
            var link = e.target && typeof e.target.closest === 'function' ? e.target.closest('a[href]') : null;
            if (link) prefetch(link.getAttribute('href'));
        }, { passive: true });
        // 🔥 侧边栏 API 预取：hover 时提前请求目标页面数据
        var PAGE_APIS = {
            '/users_manage': ['/api/manage/users', '/api/manage/libraries', '/api/routes'],
            // 工单列表由页面按页加载，这里只预取轻量反馈数据，避免在任意页面
            // 悬停菜单时提前读取 200 条工单并与页面请求重复。
            '/requests_admin': ['/api/manage/feedback'],
            '/settings': ['/api/users/directory', '/api/settings'],
            '/points': ['/api/points/config', '/api/points/users?page=1&page_size=50']
        };
        var prefetchedApis = new Set();
        document.addEventListener('mouseenter', function(e) {
            var link = e.target && typeof e.target.closest === 'function' ? e.target.closest('a[href]') : null;
            if (!link) return;
            var path = link.getAttribute('href');
            var apis = PAGE_APIS[path];
            if (!apis) return;
            apis.forEach(function(url) {
                if (prefetchedApis.has(url)) return;
                prefetchedApis.add(url);
                ApiCache.fetch(url);
            });
        }, true);
    })();
