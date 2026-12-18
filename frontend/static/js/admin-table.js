(function () {
    'use strict';

    const enhanced = new WeakSet();
    let activeTable = null;
    let modal = null;

    function hash(value) {
        let result = 2166136261;
        for (let i = 0; i < value.length; i += 1) {
            result ^= value.charCodeAt(i);
            result = Math.imul(result, 16777619);
        }
        return (result >>> 0).toString(36);
    }

    function headers(table) {
        return Array.from(table.querySelectorAll('thead th')).map((cell, index) => ({
            index,
            label: (cell.textContent || '').trim() || `第 ${index + 1} 列`
        }));
    }

    function keyFor(table) {
        const labels = headers(table).map(item => item.label).join('|');
        return `admin-table:${table.id || hash(labels)}`;
    }

    function preference(table) {
        return window.AppRuntime?.listState?.load(keyFor(table), { density: 'comfortable', hidden: [] }) || { density: 'comfortable', hidden: [] };
    }

    function save(table, value) {
        window.AppRuntime?.listState?.save(keyFor(table), value);
    }

    function apply(table) {
        const config = preference(table);
        const hidden = new Set((config.hidden || []).map(Number));
        table.dataset.appTable = '';
        table.dataset.appDensity = ['compact', 'comfortable', 'relaxed'].includes(config.density) ? config.density : 'comfortable';
        table.querySelectorAll('tr').forEach(row => Array.from(row.children).forEach((cell, index) => {
            cell.toggleAttribute('data-app-column-hidden', hidden.has(index));
        }));
        const toolbar = table._appTableToolbar;
        const densityLabel = toolbar?.querySelector('[data-density-label]');
        if (densityLabel) densityLabel.textContent = { compact:'紧凑', comfortable:'标准', relaxed:'宽松' }[table.dataset.appDensity];
    }

    function ensureModal() {
        if (modal) return modal;
        modal = document.createElement('div');
        modal.className = 'app-table-modal hidden';
        modal.dataset.appModal = '';
        modal.innerHTML = `<div class="app-table-backdrop" data-table-close></div><section class="app-table-dialog" data-app-modal-surface role="dialog" aria-modal="true" aria-labelledby="app-table-title"><header><span><i class="fa-solid fa-table-columns"></i></span><div><h3 id="app-table-title">表格视图</h3><p>只调整当前浏览器的显示，不修改业务数据</p></div><button type="button" data-table-close aria-label="关闭"><i class="fa-solid fa-xmark"></i></button></header><div class="app-table-dialog-body"><section><h4>显示密度</h4><div class="app-table-density" data-density-options></div></section><section><h4>显示列</h4><div class="app-table-columns" data-column-options></div></section></div><footer data-modal-actions><button type="button" class="secondary" data-table-reset>恢复默认</button><button type="button" class="primary" data-table-close>完成</button></footer></section>`;
        document.body.appendChild(modal);
        modal.querySelectorAll('[data-table-close]').forEach(button => button.addEventListener('click', closeModal));
        modal.querySelector('[data-table-reset]').addEventListener('click', () => {
            if (!activeTable) return;
            save(activeTable, { density: 'comfortable', hidden: [] });
            renderModal(activeTable);
            apply(activeTable);
        });
        return modal;
    }

    function renderModal(table) {
        const config = preference(table);
        const hidden = new Set((config.hidden || []).map(Number));
        const densityOptions = ensureModal().querySelector('[data-density-options]');
        densityOptions.innerHTML = '';
        [['compact','紧凑'],['comfortable','标准'],['relaxed','宽松']].forEach(([value, label]) => {
            const button = document.createElement('button');
            button.type = 'button';
            button.textContent = label;
            button.classList.toggle('active', config.density === value);
            button.addEventListener('click', () => {
                save(table, { ...preference(table), density: value });
                renderModal(table);
                apply(table);
            });
            densityOptions.appendChild(button);
        });
        const columnOptions = ensureModal().querySelector('[data-column-options]');
        columnOptions.innerHTML = '';
        headers(table).forEach(column => {
            const label = document.createElement('label');
            const input = document.createElement('input');
            const text = document.createElement('span');
            input.type = 'checkbox';
            input.checked = !hidden.has(column.index);
            text.textContent = column.label;
            label.append(input, text);
            input.addEventListener('change', () => {
                const next = new Set((preference(table).hidden || []).map(Number));
                input.checked ? next.delete(column.index) : next.add(column.index);
                if (next.size >= headers(table).length) {
                    input.checked = true;
                    window.AppRuntime?.toast('warning', '至少保留一列', '表格不能隐藏全部列');
                    return;
                }
                save(table, { ...preference(table), hidden: Array.from(next) });
                apply(table);
            });
            columnOptions.appendChild(label);
        });
    }

    function openModal(table) {
        activeTable = table;
        renderModal(table);
        ensureModal().classList.remove('hidden');
        document.documentElement.classList.add('app-modal-open');
    }

    function closeModal() {
        if (modal) modal.classList.add('hidden');
        document.documentElement.classList.remove('app-modal-open');
        activeTable = null;
    }

    function enhance(table) {
        if (enhanced.has(table) || table.closest('[data-no-table-tools]')) return;
        const tableHeaders = headers(table);
        if (tableHeaders.length < 3) return;
        enhanced.add(table);
        const anchor = table.closest('.overflow-x-auto, .overflow-auto') || table;
        const fullPage = anchor.hasAttribute('data-app-table-page');
        if (anchor !== table && !fullPage) anchor.dataset.appTableScroll = '';
        const toolbar = document.createElement('div');
        toolbar.className = 'app-table-toolbar';
        toolbar.dataset.appTableToolbar = keyFor(table);
        toolbar.innerHTML = `<span><i class="fa-solid ${fullPage ? 'fa-list' : 'fa-thumbtack'}"></i> ${fullPage ? '按页完整展示' : '表头已固定'}</span><button type="button"><i class="fa-solid fa-table-columns"></i><b>表格视图</b><small data-density-label>标准</small></button>`;
        toolbar.querySelector('button').addEventListener('click', () => openModal(table));
        anchor.parentNode?.insertBefore(toolbar, anchor);
        table._appTableToolbar = toolbar;
        apply(table);
    }

    function scan(root = document) {
        if (root.matches?.('table') && root.closest('main')) enhance(root);
        root.querySelectorAll?.('table').forEach(table => { if (table.closest('main')) enhance(table); });
        document.querySelectorAll('table[data-app-table]').forEach(apply);
    }

    function init() {
        scan();
        const observer = new MutationObserver(records => requestAnimationFrame(() => records.forEach(record => record.addedNodes.forEach(node => {
            if (node.nodeType === 1) scan(node);
        }))));
        observer.observe(document.body, { childList: true, subtree: true });
    }

    window.AppTableTools = { scan, apply, open: openModal };
    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init, { once: true });
    else init();
})();
