    (function() {
        var bar = document.getElementById('nav-loading-bar');
        var navigating = false;

        function isNavTarget(el) {
            var a = el.closest && el.closest('a[href]');
            if (!a) return null;
            var href = a.getAttribute('href');
            if (!href || href.startsWith('#') || href.startsWith('javascript:') || href.startsWith('http')) return null;
            if (href === window.location.pathname) return null;
            return a;
        }

        function showLoadingBar() {
            if (navigating) return;
            navigating = true;
            bar.className = '';
            bar.style.width = '0';
            // 用 rAF 替代 void offsetWidth 强制回流，减少同步阻塞
            requestAnimationFrame(function() { bar.classList.add('active'); });
        }

        function hideLoadingBar() {
            bar.classList.remove('active');
            bar.classList.add('done');
            setTimeout(function() { bar.className = ''; bar.style.width = '0'; navigating = false; }, 500);
        }

        // capture 阶段拦截：在其他 handler 之前触发，确保即时反馈
        document.addEventListener('click', function(e) {
            if (!isNavTarget(e.target)) return;
            showLoadingBar();
            // 移动端关闭底栏
            var sheet = document.getElementById('bottom-sheet');
            if (sheet && !sheet.classList.contains('translate-y-full')) {
                sheet.classList.add('translate-y-full');
                var overlay = document.getElementById('bottom-sheet-overlay');
                if (overlay) overlay.classList.add('hidden', 'opacity-0');
            }
        }, true);

        // 新页面加载完成
        window.addEventListener('pageshow', hideLoadingBar);
        // 兜底：如果 pageshow 没触发（极端情况），3 秒后自动隐藏
        setTimeout(hideLoadingBar, 3000);
    })();
