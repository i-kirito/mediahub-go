/* Extracted from templates/points.html; keep global scope for backward compatibility. */
    function pointsEscapeHtml(value) {
        return String(value ?? '').replace(/[&<>"']/g, ch => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[ch]));
    }

    function openModal(id) {
        const modal = document.getElementById(id);
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); modal.querySelector('div').classList.remove('scale-95'); }, 10);
    }
    function closeModal(id) {
        const modal = document.getElementById(id);
        modal.classList.add('opacity-0'); modal.querySelector('div').classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    function openStoreModal() {
        openModal('store-modal');
    }

    let allUsers = [];
    let storeItems = [];
    let currentPage = 1;
    let totalPages = 1;
    let pageSize = 20;
    let totalCount = 0;

    function renderStoreItems() {
        const container = document.getElementById('store-items-container');
        if (storeItems.length === 0) { container.innerHTML = '<div class="text-center py-10 text-gray-400 text-xs font-bold bg-white dark:bg-white/5 rounded-2xl border border-dashed border-gray-300 dark:border-white/10">货架空空如也，点击右上角添加商品</div>'; return; }
        let html = '';
        storeItems.forEach((item, index) => {
            const isRandom = item.type === 'random_renew';
            const typeLabel = item.type === 'renew' ? '系统自动发货 (账号延期)' : (isRandom ? '🎲 随机定价延期 (趣味模式)' : '仅扣费人工对接 (邀请码/奖品)');
            html += `
            <div class="bg-white dark:bg-white/5 border border-gray-200 dark:border-white/10 rounded-2xl p-5 relative shadow-sm transition-all hover:border-emerald-300 group ${isRandom ? 'ring-2 ring-purple-200 dark:ring-purple-500/30' : ''}">
                <button onclick="removeStoreItem(${index})" class="absolute top-4 right-4 w-8 h-8 rounded-full bg-rose-50 text-rose-500 hover:bg-rose-500 hover:text-white dark:bg-rose-500/10 dark:hover:bg-rose-500 dark:hover:text-white transition-colors flex items-center justify-center opacity-0 group-hover:opacity-100 sm:opacity-100"><i class="fa-solid fa-trash text-xs"></i></button>
                <div class="grid grid-cols-1 md:grid-cols-2 gap-4 mb-4 pr-10">
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">商品名称</label><input type="text" value="${item.name}" onchange="storeItems[${index}].name=this.value" class="w-full bg-gray-50 dark:bg-black/40 border border-gray-200 dark:border-white/10 rounded-xl px-3 py-2 text-sm font-bold outline-none focus:border-brand-500"></div>
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">发货机制类型</label><select onchange="storeItems[${index}].type=this.value; storeItems[${index}].icon=(this.value==='renew'?'fa-battery-half':(this.value==='random_renew'?'fa-dice':'fa-ticket')); storeItems[${index}].color=(this.value==='renew'?'text-emerald-500':(this.value==='random_renew'?'text-purple-500':'text-amber-500')); renderStoreItems()" class="w-full bg-gray-50 dark:bg-black/40 border border-gray-200 dark:border-white/10 rounded-xl px-3 py-2 text-[13px] font-bold outline-none focus:border-brand-500"><option value="renew" ${item.type==='renew'?'selected':''}>系统自动发货 (账号延期)</option><option value="random_renew" ${isRandom?'selected':''}>🎲 随机定价延期 (趣味模式)</option><option value="manual" ${item.type==='manual'?'selected':''}>仅扣费人工对接 (邀请码/奖品)</option></select></div>
                </div>
                <div class="grid grid-cols-2 gap-4 mb-4">
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">定价 (扣除积分)</label><input type="number" value="${item.cost}" onchange="storeItems[${index}].cost=parseInt(this.value)" class="w-full bg-amber-50 dark:bg-amber-500/10 border border-amber-200 dark:border-amber-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-amber-600 outline-none focus:ring-2 focus:ring-amber-500/50"></div>
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">限购次数 <span class="text-gray-300 font-normal">(0=不限)</span></label><input type="number" value="${item.max_buys||0}" onchange="storeItems[${index}].max_buys=parseInt(this.value)" class="w-full bg-rose-50 dark:bg-rose-500/10 border border-rose-200 dark:border-rose-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-rose-600 outline-none focus:ring-2 focus:ring-rose-500/50" placeholder="0"></div>
                    ${item.type === 'renew' ? `<div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">增加账号寿命 (天)</label><input type="number" value="${item.val||30}" onchange="storeItems[${index}].val=parseInt(this.value)" class="w-full bg-emerald-50 dark:bg-emerald-500/10 border border-emerald-200 dark:border-emerald-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-emerald-600 outline-none focus:ring-2 focus:ring-emerald-500/50"></div>` : ''}
                    ${isRandom ? `<div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">基础天数 (保底)</label><input type="number" value="${item.base_days||30}" onchange="storeItems[${index}].base_days=parseInt(this.value); renderStoreItems()" class="w-full bg-purple-50 dark:bg-purple-500/10 border border-purple-200 dark:border-purple-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-purple-600 outline-none focus:ring-2 focus:ring-purple-500/50"></div>` : ''}
                </div>
                ${isRandom ? `
                <div class="grid grid-cols-2 gap-4 mb-4">
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">随机最小浮动 <span class="text-purple-500">(可负数)</span></label><input type="number" value="${item.random_min||-10}" onchange="storeItems[${index}].random_min=parseInt(this.value); renderStoreItems()" class="w-full bg-rose-50 dark:bg-rose-500/10 border border-rose-200 dark:border-rose-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-rose-600 outline-none focus:ring-2 focus:ring-rose-500/50" placeholder="-10"></div>
                    <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">随机最大浮动</label><input type="number" value="${item.random_max||60}" onchange="storeItems[${index}].random_max=parseInt(this.value); renderStoreItems()" class="w-full bg-emerald-50 dark:bg-emerald-500/10 border border-emerald-200 dark:border-emerald-500/20 rounded-xl px-3 py-2 text-sm font-mono font-black text-emerald-600 outline-none focus:ring-2 focus:ring-emerald-500/50" placeholder="60"></div>
                </div>
                <div class="bg-purple-50 dark:bg-purple-500/10 border border-purple-200 dark:border-purple-500/20 rounded-xl p-3 mb-4">
                    <div class="text-[10px] font-black text-purple-600 dark:text-purple-400 mb-1"><i class="fa-solid fa-info-circle mr-1"></i> 随机规则预览</div>
                    <div class="text-[11px] text-purple-700 dark:text-purple-300">花费 <span class="font-black">${item.cost||300}</span> 积分，实际获得 <span class="font-black text-rose-600">${(item.base_days||30) + (item.random_min||-10)}</span> ~ <span class="font-black text-emerald-600">${(item.base_days||30) + (item.random_max||60)}</span> 天</div>
                </div>
                <div class="bg-gray-50 dark:bg-black/20 border border-gray-200 dark:border-white/5 rounded-xl p-3 mb-4">
                    <div class="text-[10px] font-black text-gray-500 mb-2"><i class="fa-solid fa-sliders mr-1"></i> 概率调节 <span class="text-gray-400 font-normal">(可选)</span></div>
                    <div class="grid grid-cols-2 gap-3">
                        <div>
                            <label class="block text-[9px] text-gray-400 mb-1">模式</label>
                            <select onchange="storeItems[${index}].luck_mode=this.value; renderStoreItems()" class="w-full bg-white dark:bg-black/40 border border-gray-200 dark:border-white/10 rounded-lg px-2 py-1.5 text-[11px] outline-none">
                                <option value="normal" ${item.luck_mode!=='lucky' && item.luck_mode!=='unlucky'?'selected':''}>⚖️ 均匀随机</option>
                                <option value="lucky" ${item.luck_mode==='lucky'?'selected':''}>🍀 幸运模式</option>
                                <option value="unlucky" ${item.luck_mode==='unlucky'?'selected':''}>💀 挑战模式</option>
                            </select>
                        </div>
                        <div>
                            <label class="block text-[9px] text-gray-400 mb-1">强度 <span class="text-gray-300">(0-100)</span></label>
                            <input type="number" value="${item.luck_value||50}" min="0" max="100" onchange="storeItems[${index}].luck_value=parseInt(this.value)" class="w-full bg-white dark:bg-black/40 border border-gray-200 dark:border-white/10 rounded-lg px-2 py-1.5 text-[11px] outline-none" placeholder="50">
                        </div>
                    </div>
                    <div class="text-[9px] text-gray-400 mt-2">💡 <b>均匀</b>：完全随机 | <b>幸运</b>：强度越高越容易得高天数 | <b>挑战</b>：强度越高越容易得低天数</div>
                </div>
                ` : ''}
                <div><label class="block text-[10px] font-black text-gray-400 mb-1.5 uppercase tracking-widest">前端副标题描述</label><input type="text" value="${item.desc||''}" placeholder="向用户展示的话..." onchange="storeItems[${index}].desc=this.value" class="w-full bg-gray-50 dark:bg-black/40 border border-gray-200 dark:border-white/10 rounded-xl px-3 py-2 text-sm font-bold outline-none focus:border-brand-500 text-gray-500"></div>
            </div>`;
        });
        container.innerHTML = html;
    }
    function addStoreItem() { storeItems.push({id: 'item_' + Date.now(), type: 'renew', name: '新建商品', cost: 500, val: 30, desc: '在这里写描述...', icon: 'fa-battery-half', color: 'text-emerald-500', max_buys: 0}); renderStoreItems(); }
    function removeStoreItem(idx) { storeItems.splice(idx, 1); renderStoreItems(); }

    // 🔥 更新求片收费模式提示
    function toggleReqCostFields() {
        const mode = document.getElementById('req_cost_mode').value;
        const label = document.getElementById('req_cost_label');
        const hint = document.getElementById('req_hint_text');
        const cost = document.getElementById('req_cost').value || 0;
        
        if (mode === 'per_request') {
            label.textContent = '(每次消耗)';
            hint.textContent = cost > 0 
                ? `当前设置：每次求片扣 ${cost} 积分（电影或剧集）`
                : '当前设置：求片不消耗积分';
        } else if (mode === 'per_season') {
            label.textContent = '(每季消耗)';
            hint.textContent = cost > 0
                ? `当前设置：每季扣 ${cost} 积分，求片一部 2 季剧集共扣 ${cost * 2} 积分`
                : '当前设置：求片不消耗积分';
        }
    }

    // 🔥 更新追新收费模式提示
    function toggleUpdateCostFields() {
        const mode = document.getElementById('update_cost_mode').value;
        const label = document.getElementById('update_cost_label');
        const hint = document.getElementById('update_hint_text');
        const cost = document.getElementById('update_cost').value || 0;
        
        if (mode === 'per_series') {
            label.textContent = '(每剧消耗)';
            hint.textContent = cost > 0
                ? `当前设置：追新一部剧（无论选多少集/季）只扣 ${cost} 积分`
                : '当前设置：追新不消耗积分';
        } else if (mode === 'per_season') {
            label.textContent = '(每季消耗)';
            hint.textContent = cost > 0
                ? `当前设置：每季扣 ${cost} 积分，追新 2 季共扣 ${cost * 2} 积分，不限集数`
                : '当前设置：追新不消耗积分';
        } else if (mode === 'per_episode') {
            label.textContent = '(每集消耗)';
            hint.textContent = cost > 0
                ? `当前设置：每集扣 ${cost} 积分，追新 5 集共扣 ${cost * 5} 积分`
                : '当前设置：追新不消耗积分';
        }
    }

    async function loadConfig() {
      try {
        const res = await ApiCache.fetch('/api/points/config'); const json = await res.json();
        if(json.status === 'success') {
            const d = json.data;
            document.getElementById('checkin_min').value = d.checkin_min || 10;
            document.getElementById('checkin_max').value = d.checkin_max || 30;
            
            // 🔥 连续签到奖励
            document.getElementById('enable_streak_bonus').checked = d.enable_streak_bonus === "1";
            document.getElementById('streak_7_days').value = d.streak_7_days || 100;
            document.getElementById('streak_30_days').value = d.streak_30_days || 500;
            document.getElementById('streak_reset_on_miss').checked = d.streak_reset_on_miss === "1";
            
            // 🔥 积分转赠
            document.getElementById('enable_transfer').checked = d.enable_transfer === "1";
            document.getElementById('transfer_fee_rate').value = d.transfer_fee_rate || 10;
            document.getElementById('transfer_min').value = d.transfer_min || 10;
            document.getElementById('transfer_max').value = d.transfer_max || 1000;
            
            // 🔥 积分红包
            document.getElementById('enable_red_packet').checked = d.enable_red_packet === "1";
            document.getElementById('red_packet_expire_hours').value = d.red_packet_expire_hours || 24;
            document.getElementById('red_packet_admin_only').checked = d.red_packet_admin_only === "1";
            
            // 🔥 PK骰子游戏
            document.getElementById('enable_pk').checked = d.enable_pk === "1";
            document.getElementById('pk_min').value = d.pk_min || 10;
            document.getElementById('pk_max').value = d.pk_max || 500;
            document.getElementById('pk_max_per_day').value = d.pk_max_per_day || 10;
            
            // 🔥 每日彩票
            document.getElementById('enable_lottery').checked = d.enable_lottery === "1";
            document.getElementById('lottery_cost').value = d.lottery_cost || 100;
            document.getElementById('lottery_max_per_day').value = d.lottery_max_per_day || 10;
            document.getElementById('lottery_draw_hour').value = d.lottery_draw_hour || 20;
            document.getElementById('lottery_pool_ratio_1').value = d.lottery_pool_ratio_1 || 50;
            document.getElementById('lottery_pool_ratio_2').value = d.lottery_pool_ratio_2 || 20;
            document.getElementById('lottery_pool_ratio_3').value = d.lottery_pool_ratio_3 || 10;
            document.getElementById('lottery_pool_ratio_4').value = d.lottery_pool_ratio_4 || 5;
            document.getElementById('lottery_pool_ratio_5').value = d.lottery_pool_ratio_5 || 5;
            document.getElementById('lottery_lucky_count').value = d.lottery_lucky_count || 0;
            document.getElementById('lottery_lucky_ratio').value = d.lottery_lucky_ratio || 5;
            
            // 🔥 刮刮乐
            document.getElementById('enable_scratch').checked = d.enable_scratch === "1";
            document.getElementById('scratch_cost').value = d.scratch_cost || 100;
            document.getElementById('scratch_max_per_day').value = d.scratch_max_per_day || 10;
            document.getElementById('scratch_slots').value = d.scratch_slots || 9;
            document.getElementById('scratch_big_prize_rate').value = d.scratch_big_prize_rate || 1;
            document.getElementById('scratch_medium_prize_rate').value = d.scratch_medium_prize_rate || 10;
            document.getElementById('scratch_admin_only').checked = d.scratch_admin_only !== "0";
            
            // 🔥 打劫功能
            document.getElementById('enable_rob').checked = d.enable_rob === "1";
            document.getElementById('rob_success_rate').value = d.rob_success_rate || 50;
            document.getElementById('rob_min').value = d.rob_min || 1;
            document.getElementById('rob_max').value = d.rob_max || 10;
            document.getElementById('rob_counter_min').value = d.rob_counter_min || 1;
            document.getElementById('rob_counter_max').value = d.rob_counter_max || 5;
            document.getElementById('rob_protect_threshold').value = d.rob_protect_threshold || 50;
            document.getElementById('rob_max_per_day').value = d.rob_max_per_day || 5;
            document.getElementById('rob_max_be_robbed').value = d.rob_max_be_robbed || 3;
            document.getElementById('rob_cooldown_hours').value = d.rob_cooldown_hours || 2;
            
            // 🔥 用户PK功能
            document.getElementById('enable_user_pk').checked = d.enable_user_pk === "1";
            document.getElementById('user_pk_min_points').value = d.user_pk_min_points || 10;
            document.getElementById('user_pk_max_points').value = d.user_pk_max_points || 500;
            document.getElementById('user_pk_max_per_day').value = d.user_pk_max_per_day || 5;
            document.getElementById('user_pk_timeout').value = d.user_pk_timeout || 5;
            document.getElementById('user_pk_tax').value = d.user_pk_tax || 5;
            
            // 🎰 老虎机配置
            document.getElementById('enable_slot').checked = d.enable_slot === "1";
            document.getElementById('slot_cost').value = d.slot_cost || 10;
            document.getElementById('slot_daily_free').value = d.slot_daily_free || 3;
            document.getElementById('slot_max_per_day').value = d.slot_max_per_day || 20;
            document.getElementById('slot_triple_multiplier').value = d.slot_triple_multiplier || 10;
            document.getElementById('slot_double_multiplier').value = d.slot_double_multiplier || 2;
            document.getElementById('slot_special_multiplier').value = d.slot_special_multiplier || 50;
            document.getElementById('slot_win_rate_modifier').value = d.slot_win_rate_modifier || 1.0;
            
            // 解析图案权重和特殊标记
            const defaultSymbols = [
                {emoji: '🍒', weight: 20, special: false},
                {emoji: '🍋', weight: 20, special: false},
                {emoji: '🍊', weight: 15, special: false},
                {emoji: '🍇', weight: 15, special: false},
                {emoji: '💎', weight: 10, special: false},
                {emoji: '7️⃣', weight: 10, special: true},
                {emoji: '⭐', weight: 5, special: true},
                {emoji: '🎰', weight: 5, special: true}
            ];
            
            // 从配置解析
            let symbols = defaultSymbols;
            if (d.slot_symbols) {
                try {
                    symbols = d.slot_symbols.split('\n').filter(s => s.trim()).map(line => {
                        const [emoji, weight, special] = line.split('|');
                        return {emoji: emoji.trim(), weight: parseInt(weight) || 10, special: special === 'true'};
                    });
                } catch(e) {}
            }
            
            // 映射到表单
            const symbolMap = {
                '🍒': {weight: 'slot_symbol_cherry', special: 'slot_special_cherry'},
                '🍋': {weight: 'slot_symbol_lemon', special: 'slot_special_lemon'},
                '🍊': {weight: 'slot_symbol_orange', special: 'slot_special_orange'},
                '🍇': {weight: 'slot_symbol_grape', special: 'slot_special_grape'},
                '💎': {weight: 'slot_symbol_diamond', special: 'slot_special_diamond'},
                '7️⃣': {weight: 'slot_symbol_seven', special: 'slot_special_seven'},
                '⭐': {weight: 'slot_symbol_star', special: 'slot_special_star'},
                '🎰': {weight: 'slot_symbol_slot', special: 'slot_special_slot'}
            };
            
            symbols.forEach(s => {
                const map = symbolMap[s.emoji];
                if (map) {
                    const weightEl = document.getElementById(map.weight);
                    const specialEl = document.getElementById(map.special);
                    if (weightEl) weightEl.value = s.weight;
                    if (specialEl) specialEl.checked = s.special;
                }
            });
            
            // 🎫 刮刮乐（用户社区版）
            document.getElementById('enable_web_scratch').checked = d.enable_web_scratch === "1";
            document.getElementById('web_scratch_cost').value = d.web_scratch_cost || 10;
            document.getElementById('web_scratch_max_per_day').value = d.web_scratch_max_per_day || 20;
            document.getElementById('web_scratch_win_numbers').value = d.web_scratch_win_numbers || 3;
            document.getElementById('web_scratch_grid_count').value = d.web_scratch_grid_count || 12;
            document.getElementById('web_scratch_min_reward').value = d.web_scratch_min_reward || 5;
            document.getElementById('web_scratch_max_reward').value = d.web_scratch_max_reward || 100;
            document.getElementById('web_scratch_match_rate').value = d.web_scratch_match_rate || 20;
            
            // 🎡 幸运转盘
            document.getElementById('enable_wheel').checked = d.enable_wheel === "1";
            document.getElementById('wheel_cost').value = d.wheel_cost || 10;
            document.getElementById('wheel_daily_free').value = d.wheel_daily_free || 3;
            document.getElementById('wheel_max_per_day').value = d.wheel_max_per_day || 20;
            
            // 扇区配置
            for (let i = 1; i <= 6; i++) {
                document.getElementById(`wheel_reward_${i}`).value = d[`wheel_reward_${i}`] || [50, 30, 20, 10, 5, 0][i-1];
                document.getElementById(`wheel_weight_${i}`).value = d[`wheel_weight_${i}`] || [5, 10, 15, 20, 25, 25][i-1];
            }
            
            // 🎲 猜数字
            document.getElementById('enable_guess').checked = d.enable_guess === "1";
            document.getElementById('guess_cost').value = d.guess_cost || 5;
            document.getElementById('guess_range').value = d.guess_range || '1-100';
            document.getElementById('guess_max_per_day').value = d.guess_max_per_day || 20;
            document.getElementById('guess_max_tries').value = d.guess_max_tries || 7;
            document.getElementById('guess_base_reward').value = d.guess_base_reward || 50;
            document.getElementById('guess_multiplier_1').value = d.guess_multiplier_1 || 5;
            document.getElementById('guess_multiplier_2').value = d.guess_multiplier_2 || 3;
            document.getElementById('guess_multiplier_3').value = d.guess_multiplier_3 || 2;
            
            // 加载奖池信息
            loadLotteryPool();
            
            document.getElementById('req_cost').value = d.req_cost !== undefined ? d.req_cost : 50;
            document.getElementById('req_cost_mode').value = d.req_cost_mode || 'per_request';
            document.getElementById('enable_req_cost').checked = d.enable_req_cost === "1";
            toggleReqCostFields();  // 更新求片提示文本
            // 🔥 追新积分配置
            document.getElementById('update_cost').value = d.update_cost !== undefined ? d.update_cost : 20;
            document.getElementById('update_cost_mode').value = d.update_cost_mode || 'per_series';
            document.getElementById('enable_update_cost').checked = d.enable_update_cost === "1";
            toggleUpdateCostFields();  // 更新提示文本
            try { storeItems = JSON.parse(d.store_items || '[]'); } catch(e) { storeItems = []; }
            renderStoreItems();
        }
      } catch(e) { console.error('[Points] loadConfig failed:', e); }
    }

    async function saveConfig() {
        const payload = {
            checkin_min: document.getElementById('checkin_min').value,
            checkin_max: document.getElementById('checkin_max').value,
            // 🔥 连续签到奖励
            enable_streak_bonus: document.getElementById('enable_streak_bonus').checked ? "1" : "0",
            streak_7_days: document.getElementById('streak_7_days').value,
            streak_30_days: document.getElementById('streak_30_days').value,
            streak_reset_on_miss: document.getElementById('streak_reset_on_miss').checked ? "1" : "0",
            // 🔥 积分转赠
            enable_transfer: document.getElementById('enable_transfer').checked ? "1" : "0",
            transfer_fee_rate: document.getElementById('transfer_fee_rate').value,
            transfer_min: document.getElementById('transfer_min').value,
            transfer_max: document.getElementById('transfer_max').value,
            // 🔥 积分红包
            enable_red_packet: document.getElementById('enable_red_packet').checked ? "1" : "0",
            red_packet_expire_hours: document.getElementById('red_packet_expire_hours').value,
            red_packet_admin_only: document.getElementById('red_packet_admin_only').checked ? "1" : "0",
            // 🔥 PK骰子游戏
            enable_pk: document.getElementById('enable_pk').checked ? "1" : "0",
            pk_min: document.getElementById('pk_min').value,
            pk_max: document.getElementById('pk_max').value,
            pk_max_per_day: document.getElementById('pk_max_per_day').value,
            // 🔥 每日彩票
            enable_lottery: document.getElementById('enable_lottery').checked ? "1" : "0",
            lottery_cost: document.getElementById('lottery_cost').value,
            lottery_max_per_day: document.getElementById('lottery_max_per_day').value,
            lottery_draw_hour: document.getElementById('lottery_draw_hour').value,
            lottery_pool_ratio_1: document.getElementById('lottery_pool_ratio_1').value,
            lottery_pool_ratio_2: document.getElementById('lottery_pool_ratio_2').value,
            lottery_pool_ratio_3: document.getElementById('lottery_pool_ratio_3').value,
            lottery_pool_ratio_4: document.getElementById('lottery_pool_ratio_4').value,
            lottery_pool_ratio_5: document.getElementById('lottery_pool_ratio_5').value,
            lottery_lucky_count: document.getElementById('lottery_lucky_count').value,
            lottery_lucky_ratio: document.getElementById('lottery_lucky_ratio').value,
            // 🔥 刮刮乐
            enable_scratch: document.getElementById('enable_scratch').checked ? "1" : "0",
            scratch_cost: document.getElementById('scratch_cost').value,
            scratch_max_per_day: document.getElementById('scratch_max_per_day').value,
            scratch_slots: document.getElementById('scratch_slots').value,
            scratch_big_prize_rate: document.getElementById('scratch_big_prize_rate').value,
            scratch_medium_prize_rate: document.getElementById('scratch_medium_prize_rate').value,
            scratch_admin_only: document.getElementById('scratch_admin_only').checked ? "1" : "0",
            // 🔥 打劫功能
            enable_rob: document.getElementById('enable_rob').checked ? "1" : "0",
            rob_success_rate: document.getElementById('rob_success_rate').value,
            rob_min: document.getElementById('rob_min').value,
            rob_max: document.getElementById('rob_max').value,
            rob_counter_min: document.getElementById('rob_counter_min').value,
            rob_counter_max: document.getElementById('rob_counter_max').value,
            rob_protect_threshold: document.getElementById('rob_protect_threshold').value,
            rob_max_per_day: document.getElementById('rob_max_per_day').value,
            rob_max_be_robbed: document.getElementById('rob_max_be_robbed').value,
            rob_cooldown_hours: document.getElementById('rob_cooldown_hours').value,
            // 🔥 用户PK功能
            enable_user_pk: document.getElementById('enable_user_pk').checked ? "1" : "0",
            user_pk_min_points: document.getElementById('user_pk_min_points').value,
            user_pk_max_points: document.getElementById('user_pk_max_points').value,
            user_pk_max_per_day: document.getElementById('user_pk_max_per_day').value,
            user_pk_timeout: document.getElementById('user_pk_timeout').value,
            user_pk_tax: document.getElementById('user_pk_tax').value,
            // 🎰 老虎机配置
            enable_slot: document.getElementById('enable_slot').checked ? "1" : "0",
            slot_cost: document.getElementById('slot_cost').value,
            slot_daily_free: document.getElementById('slot_daily_free').value,
            slot_max_per_day: document.getElementById('slot_max_per_day').value,
            slot_triple_multiplier: document.getElementById('slot_triple_multiplier').value,
            slot_double_multiplier: document.getElementById('slot_double_multiplier').value,
            slot_special_multiplier: document.getElementById('slot_special_multiplier').value,
            slot_win_rate_modifier: document.getElementById('slot_win_rate_modifier').value,
            // 从表单构建图案配置
            slot_symbols: [
                `🍒|${document.getElementById('slot_symbol_cherry').value}|${document.getElementById('slot_special_cherry').checked}`,
                `🍋|${document.getElementById('slot_symbol_lemon').value}|${document.getElementById('slot_special_lemon').checked}`,
                `🍊|${document.getElementById('slot_symbol_orange').value}|${document.getElementById('slot_special_orange').checked}`,
                `🍇|${document.getElementById('slot_symbol_grape').value}|${document.getElementById('slot_special_grape').checked}`,
                `💎|${document.getElementById('slot_symbol_diamond').value}|${document.getElementById('slot_special_diamond').checked}`,
                `7️⃣|${document.getElementById('slot_symbol_seven').value}|${document.getElementById('slot_special_seven').checked}`,
                `⭐|${document.getElementById('slot_symbol_star').value}|${document.getElementById('slot_special_star').checked}`,
                `🎰|${document.getElementById('slot_symbol_slot').value}|${document.getElementById('slot_special_slot').checked}`
            ].join('\n'),
            // 🎫 刮刮乐（用户社区版）
            enable_web_scratch: document.getElementById('enable_web_scratch').checked ? "1" : "0",
            web_scratch_cost: document.getElementById('web_scratch_cost').value,
            web_scratch_max_per_day: document.getElementById('web_scratch_max_per_day').value,
            web_scratch_win_numbers: document.getElementById('web_scratch_win_numbers').value,
            web_scratch_grid_count: document.getElementById('web_scratch_grid_count').value,
            web_scratch_min_reward: document.getElementById('web_scratch_min_reward').value,
            web_scratch_max_reward: document.getElementById('web_scratch_max_reward').value,
            web_scratch_match_rate: document.getElementById('web_scratch_match_rate').value,
            // 🎡 幸运转盘
            enable_wheel: document.getElementById('enable_wheel').checked ? "1" : "0",
            wheel_cost: document.getElementById('wheel_cost').value,
            wheel_daily_free: document.getElementById('wheel_daily_free').value,
            wheel_max_per_day: document.getElementById('wheel_max_per_day').value,
            wheel_reward_1: document.getElementById('wheel_reward_1').value,
            wheel_weight_1: document.getElementById('wheel_weight_1').value,
            wheel_reward_2: document.getElementById('wheel_reward_2').value,
            wheel_weight_2: document.getElementById('wheel_weight_2').value,
            wheel_reward_3: document.getElementById('wheel_reward_3').value,
            wheel_weight_3: document.getElementById('wheel_weight_3').value,
            wheel_reward_4: document.getElementById('wheel_reward_4').value,
            wheel_weight_4: document.getElementById('wheel_weight_4').value,
            wheel_reward_5: document.getElementById('wheel_reward_5').value,
            wheel_weight_5: document.getElementById('wheel_weight_5').value,
            wheel_reward_6: document.getElementById('wheel_reward_6').value,
            wheel_weight_6: document.getElementById('wheel_weight_6').value,
            // 🎲 猜数字
            enable_guess: document.getElementById('enable_guess').checked ? "1" : "0",
            guess_cost: document.getElementById('guess_cost').value,
            guess_range: document.getElementById('guess_range').value,
            guess_max_per_day: document.getElementById('guess_max_per_day').value,
            guess_max_tries: document.getElementById('guess_max_tries').value,
            guess_base_reward: document.getElementById('guess_base_reward').value,
            guess_multiplier_1: document.getElementById('guess_multiplier_1').value,
            guess_multiplier_2: document.getElementById('guess_multiplier_2').value,
            guess_multiplier_3: document.getElementById('guess_multiplier_3').value,
            req_cost: document.getElementById('req_cost').value,
            req_cost_mode: document.getElementById('req_cost_mode').value,
            enable_req_cost: document.getElementById('enable_req_cost').checked ? "1" : "0",
            // 🔥 追新积分配置
            update_cost: document.getElementById('update_cost').value,
            update_cost_mode: document.getElementById('update_cost_mode').value,
            enable_update_cost: document.getElementById('enable_update_cost').checked ? "1" : "0",
            store_items: storeItems
        };
        const simulationRes = await fetch('/api/points/config/simulate', {method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({configs: payload})});
        const simulation = await simulationRes.json();
        if (simulation.status === 'success') {
            const s = simulation.data;
            const accepted = await window.showConfirm({type:s.warning?'warning':'info',title:'配置影响预览',message:s.warning||'模拟检查通过，可以安全保存。',confirmText:'确认保存',stats:[{label:'修改配置',value:s.changed_count},{label:'近 30 天发行',value:s.recent_issued},{label:'近 30 天消耗',value:s.recent_consumed}]});
            if (!accepted) return;
        }
        const res = await fetch('/api/points/config', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({configs: payload})});

        const json = await res.json(); showToast(json.status === 'success' ? 'success' : 'error', '操作结果', json.message); ApiCache.invalidate('/api/points/'); loadConfig();
    }

    async function loadPointsAnalytics() {
        const summary = document.getElementById('points-economy-summary');
        const trend = document.getElementById('points-economy-trend');
        const anomalies = document.getElementById('points-anomalies');
        if (!summary || !trend || !anomalies) return;
        try {
            const json = await (await fetch('/api/points/analytics?days=30')).json();
            if (json.status !== 'success') throw new Error(json.message || '加载失败');
            const d = json.data;
            summary.innerHTML = [
                ['发行', d.summary.issued, 'text-emerald-500'], ['消耗', d.summary.consumed, 'text-rose-500'], ['净变化', d.summary.net, d.summary.net >= 0 ? 'text-blue-500' : 'text-amber-500']
            ].map(([label, value, color]) => `<div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3 text-center"><div class="text-[10px] text-gray-400">${label}</div><div class="font-black ${color} mt-1">${value}</div></div>`).join('');
            const max = Math.max(1, ...d.trend.flatMap(item => [item.issued, item.consumed]));
            trend.innerHTML = d.trend.map(item => `<div class="group flex-1 min-w-[3px] h-full flex items-end gap-px" title="${item.day} · 发行 ${item.issued} / 消耗 ${item.consumed}"><div class="flex-1 bg-emerald-400 rounded-t-sm" style="height:${Math.max(2, item.issued * 100 / max)}%"></div><div class="flex-1 bg-rose-400 rounded-t-sm" style="height:${Math.max(2, item.consumed * 100 / max)}%"></div></div>`).join('');
            anomalies.innerHTML = d.anomalies.length ? d.anomalies.map(item => `<div class="rounded-xl border border-rose-100 dark:border-rose-500/20 bg-rose-50/60 dark:bg-rose-500/10 p-3 flex justify-between"><span class="font-bold text-gray-700 dark:text-gray-200">${pointsEscapeHtml(item.username)}</span><span class="text-rose-500">7天 ${item.operations} 笔 · 流量 ${item.volume}</span></div>`).join('') : '<div class="md:col-span-2 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 p-3"><i class="fa-solid fa-circle-check mr-1"></i>近 7 天未发现高频或大额刷分特征</div>';
        } catch (e) {
            trend.innerHTML = '<div class="m-auto text-xs text-gray-400">趋势加载失败</div>';
        }
    }

    async function loadUsers() {
      try {
        const res = await ApiCache.fetch(`/api/points/users?page=${currentPage}&page_size=${pageSize}`); const json = await res.json();
        if(json.status === 'success') {
            allUsers = json.data;
            totalCount = json.total || 0;
            totalPages = json.total_pages || 1;
            renderTable(allUsers);
            updatePagination();
        }
      } catch(e) { console.error('[Points] loadUsers failed:', e); }
    }

    function updatePagination() {
        document.getElementById('total-count').textContent = totalCount;
        document.getElementById('current-page').textContent = currentPage;
        document.getElementById('total-pages').textContent = totalPages;
        
        // 更新按钮状态
        document.getElementById('btn-first').disabled = currentPage <= 1;
        document.getElementById('btn-prev').disabled = currentPage <= 1;
        document.getElementById('btn-next').disabled = currentPage >= totalPages;
        document.getElementById('btn-last').disabled = currentPage >= totalPages;
        
        // 更新页码显示
        renderPageNumbers();
    }

    function renderPageNumbers() {
        const container = document.getElementById('page-numbers');
        if (!container) return;
        
        let html = '';
        const maxVisible = 5;
        let start = Math.max(1, currentPage - Math.floor(maxVisible / 2));
        let end = Math.min(totalPages, start + maxVisible - 1);
        
        if (end - start + 1 < maxVisible) {
            start = Math.max(1, end - maxVisible + 1);
        }
        
        for (let i = start; i <= end; i++) {
            const isActive = i === currentPage;
            html += `<button onclick="goToPage(${i})" class="w-8 h-8 rounded-lg ${isActive ? 'bg-brand-500 text-white' : 'bg-white dark:bg-[#2C2C2E] border border-gray-200 dark:border-white/10 text-gray-500 hover:bg-gray-100 dark:hover:bg-[#3A3A3C]'} flex items-center justify-center text-[12px] font-bold transition-colors">${i}</button>`;
        }
        
        container.innerHTML = html;
    }

    function goToPage(page) {
        if (page < 1 || page > totalPages) return;
        currentPage = page;
        loadUsers();
    }

    function changePageSize(size) {
        if (size === 'all') {
            pageSize = 9999;
        } else {
            pageSize = parseInt(size);
        }
        currentPage = 1;
        loadUsers();
    }

    // 自定义下拉选择框
    function toggleCustomSelect(id) {
        const menu = document.getElementById(id + '-menu');
        const allMenus = document.querySelectorAll('.custom-select-menu');
        allMenus.forEach(m => { if (m !== menu) m.classList.remove('open'); });
        menu.classList.toggle('open');
    }

    function selectCustomOption(hiddenId, value, display) {
        document.getElementById(hiddenId).value = value;
        document.getElementById(hiddenId + '-display').textContent = display;
        document.getElementById(hiddenId + '-menu').classList.remove('open');
        
        // 更新选中状态
        const options = document.querySelectorAll(`#${hiddenId}-menu .custom-select-option`);
        options.forEach(opt => {
            opt.classList.toggle('active', opt.dataset.value === value);
        });
    }

    // 点击外部关闭下拉菜单
    document.addEventListener('click', (e) => {
        if (!e.target.closest('.custom-select')) {
            document.querySelectorAll('.custom-select-menu').forEach(m => m.classList.remove('open'));
        }
    });

    function _escName(s) { return String(s).replace(/\\/g, '\\\\').replace(/'/g, "\\'").replace(/"/g, '&quot;'); }
    function renderTable(users) {
        const tbody = document.getElementById('user-tbody');
        let html = '';
        users.forEach(u => {
            const en = _escName(u.name);
            html += `<tr class="border-b border-gray-100 dark:border-white/5 hover:bg-gray-50/50 dark:hover:bg-white/5 transition-colors">
                <td class="py-3 px-4 text-center"><input type="checkbox" class="ep-checkbox-custom user-cb" value="${u.id}"></td>
                <td class="py-3 px-4 font-bold text-gray-800 dark:text-gray-200">${u.name}</td>
                <td class="py-3 px-4"><span class="px-2.5 py-1 bg-amber-50 text-amber-600 dark:bg-amber-500/10 rounded-lg font-mono font-bold text-[13px] border border-amber-200/50 dark:border-amber-500/20"><i class="fa-solid fa-coins"></i> ${u.points}</span></td>
                <td class="py-3 px-4 text-xs text-gray-500 font-mono hidden sm:table-cell">${u.last_active.substring(0, 16).replace('T',' ')}</td>
                <td class="py-3 px-4 text-right">
                <div class="flex items-center justify-end gap-2">
                    <button onclick="openLogsModal('${u.id}', '${en}')" title="查看流水账单" class="w-8 h-8 rounded-full bg-blue-50 text-blue-500 hover:bg-blue-500 hover:text-white dark:bg-blue-500/10 dark:text-blue-400 dark:hover:bg-blue-500 dark:hover:text-white transition-colors shadow-sm"><i class="fa-solid fa-list-ul text-xs"></i></button>
                    <button onclick="openSingleBatchModal('${u.id}', '${en}')" title="发钱/扣款" class="w-8 h-8 rounded-full bg-gray-100 dark:bg-[#2C2C2E] text-gray-500 hover:text-brand-500 shadow-sm transition-colors"><i class="fa-solid fa-pen text-xs"></i></button>
                </div>
            </td></tr>`;
        });
        tbody.innerHTML = html || '<tr><td colspan="5" class="py-10 text-center text-gray-400 font-bold text-sm">暂无数据</td></tr>';
    }
    function filterTable() { 
        const kw = document.getElementById('search-input').value.toLowerCase(); 
        // 搜索时重置到第一页并加载所有数据进行过滤
        if (kw) {
            fetch('/api/points/users?page=1&page_size=9999')
                .then(res => res.json())
                .then(json => {
                    if (json.status === 'success') {
                        const filtered = json.data.filter(u => u.name.toLowerCase().includes(kw));
                        allUsers = filtered;
                        totalCount = filtered.length;
                        totalPages = 1;
                        currentPage = 1;
                        renderTable(filtered);
                        updatePagination();
                        // 搜索模式下隐藏分页
                        document.getElementById('pagination-container').style.display = 'none';
                    }
                });
        } else {
            // 清除搜索时恢复正常分页
            document.getElementById('pagination-container').style.display = 'flex';
            currentPage = 1;
            loadUsers();
        }
    }
    function toggleAll(el) { document.querySelectorAll('.user-cb').forEach(cb => cb.checked = el.checked); }

    // 自定义通知弹窗
    function showNotifyDialog(title, message, type = 'info') {
        const container = document.getElementById('global-confirm-container');
        if (!container) return;
        
        const icons = {
            success: 'fa-check-circle text-green-500',
            error: 'fa-times-circle text-red-500',
            warning: 'fa-exclamation-triangle text-amber-500',
            info: 'fa-info-circle text-blue-500'
        };
        const icon = icons[type] || icons.info;
        
        container.innerHTML = `
            <div class="fixed inset-0 bg-black/50 backdrop-blur-sm z-[300]" onclick="this.nextElementSibling.remove();container.innerHTML='';"></div>
            <div class="fixed top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 z-[301] bg-white dark:bg-[#1C1C1E] rounded-2xl shadow-2xl w-[90%] max-w-sm overflow-hidden">
                <div class="p-6 text-center">
                    <div class="w-16 h-16 mx-auto mb-4 rounded-full bg-gray-100 dark:bg-white/10 flex items-center justify-center">
                        <i class="fa-solid ${icon} text-3xl"></i>
                    </div>
                    <h3 class="text-lg font-bold text-gray-900 dark:text-white mb-2">${title}</h3>
                    <p class="text-sm text-gray-500 dark:text-gray-400 whitespace-pre-line">${message}</p>
                </div>
                <div class="border-t border-gray-100 dark:border-white/5">
                    <button onclick="document.getElementById('global-confirm-container').innerHTML=''" class="w-full py-3.5 text-sm font-medium text-brand-500 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">确定</button>
                </div>
            </div>
        `;
        
        // 3秒后自动关闭
        setTimeout(() => { container.innerHTML = ''; }, 3000);
    }

    // 手动开奖彩票
    async function doLotteryDraw() {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '手动开奖',
            message: '确定要立即开奖吗？开奖后今天的自动开奖将失效。',
            confirmText: '开奖'
        });
        if (!confirmed) return;
        
        try {
            const res = await fetch('/api/bot/lottery_draw', { method: 'POST' });
            const json = await res.json();
            
            if (json.status === 'success') {
                showNotifyDialog('开奖成功', `中奖号码: ${json.data.winning_numbers}\n奖池: ${json.data.total_pool} 积分`, 'success');
                loadLotteryPool();
            } else {
                showNotifyDialog('开奖失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('开奖失败', e.message, 'error');
        }
    }
    
    async function resetLotteryDraw() {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '清除今日开奖',
            message: '确定要清除今日的开奖记录吗？清除后可以重新开奖。',
            confirmText: '清除'
        });
        if (!confirmed) return;
        
        try {
            const res = await fetch('/api/bot/lottery_reset', { method: 'POST' });
            const json = await res.json();
            
            if (json.status === 'success') {
                showNotifyDialog('清除成功', json.message || '今日开奖记录已清除，可以重新开奖', 'success');
                loadLotteryPool();
            } else {
                showNotifyDialog('清除失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('清除失败', e.message, 'error');
        }
    }
    
    async function fixLotteryPool() {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '修复奖池',
            message: '将根据购票记录重新计算正确的奖池值。确定继续？',
            confirmText: '修复'
        });
        if (!confirmed) return;
        
        try {
            const res = await fetch('/api/bot/lottery_fix_pool', { method: 'POST' });
            const json = await res.json();
            
            if (json.status === 'success') {
                showNotifyDialog('修复成功', `奖池已修复为 ${json.data.new_pool} 积分`, 'success');
                loadLotteryPool();
            } else {
                showNotifyDialog('修复失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('修复失败', e.message, 'error');
        }
    }
    
    async function clearScratchCard() {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '清除刮刮卡',
            message: '确定要清除当前进行中的刮刮卡吗？已刮用户的积分将被退还。',
            confirmText: '清除'
        });
        if (!confirmed) return;
        
        try {
            const res = await fetch('/api/bot/scratch_clear', { method: 'POST' });
            const json = await res.json();
            
            if (json.status === 'success') {
                showNotifyDialog('清除成功', json.message, 'success');
            } else {
                showNotifyDialog('清除失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('清除失败', e.message, 'error');
        }
    }
    
    // 加载奖池信息
    async function loadLotteryPool() {
        try {
            const res = await fetch('/api/bot/lottery_pool');
            const json = await res.json();
            
            if (json.status === 'success') {
                const data = json.data;
                const targetDate = data.target_date || '今天';
                document.getElementById('lottery-pool-display').textContent = data.today_pool + ' 积分';
                document.getElementById('lottery-today-tickets').textContent = data.today_tickets + ' (' + targetDate + ')';
                document.getElementById('lottery-next-draw').textContent = data.next_draw_time || '每天 20:00 开奖';
            }
        } catch (e) {
            console.error('加载奖池失败:', e);
        }
    }
    
    // 添加初始奖池
    async function addInitPool(sign) {
        const val = document.getElementById('lottery-init-pool').value;
        if (!val || val <= 0) {
            showNotifyDialog('提示', '请输入有效的数值', 'warning');
            return;
        }
        const initPool = parseInt(val) * sign;
        
        try {
            const res = await fetch('/api/bot/lottery_init_pool', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ init_pool: initPool })
            });
            const json = await res.json();
            
            if (json.status === 'success') {
                const action = sign > 0 ? '增加' : '减少';
                showNotifyDialog(`${action}成功`, `当前奖池: ${json.data.new_pool} 积分`, 'success');
                document.getElementById('lottery-init-pool').value = '';
                loadLotteryPool();
            } else {
                showNotifyDialog('添加失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('添加失败', e.message, 'error');
        }
    }

    let batchIds = [];
    function openBatchModal() {
        batchIds = Array.from(document.querySelectorAll('.user-cb:checked')).map(cb => cb.value);
        if(batchIds.length===0) return showToast('warning', '提示', '请先在表格勾选要操作的用户');
        document.getElementById('batch_reason').value = '';
        openModal('batch-modal');
    }
    function openSingleBatchModal(uid, uname) { batchIds = [uid]; document.getElementById('batch_reason').value = `手动调控`; openModal('batch-modal'); }

    async function submitBatch() {
      try {
        const amt = parseInt(document.getElementById('batch_amount').value); const reason = document.getElementById('batch_reason').value || "大盘调控";
        const res = await fetch('/api/points/batch_update', {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({user_ids: batchIds, amount: amt, reason: reason})});

        const json = await res.json(); showToast(json.status === 'success' ? 'success' : 'error', '操作结果', json.message);
        if(json.status === 'success') { closeModal('batch-modal'); ApiCache.invalidate('/api/points/'); loadUsers(); }
      } catch(e) { console.error('[Points] submitBatch failed:', e); showToast('error', '操作失败', '网络错误，请重试'); }
    }

    // 积分流水分页状态
    let logsCurrentPage = 1;
    let logsTotalPages = 1;
    let logsTotal = 0;
    let logsUid = null;
    let logsUname = '';

    async function openLogsModal(uid, uname) {
        logsUid = uid;
        logsUname = uname;
        logsCurrentPage = 1;
        document.getElementById('logs-filter-type').value = 'all';
        document.getElementById('logs-modal-title').innerText = uname === '全站' ? '全站全局资产流水' : `${uname} 的资产流水明细`;
        openModal('logs-modal');
        await loadLogsData();
    }

    async function loadLogsData() {
        document.getElementById('logs-tbody').innerHTML = '<tr><td colspan="4" class="text-center py-16"><i class="fa-solid fa-circle-notch fa-spin text-brand-500 text-2xl"></i></td></tr>';
        
        const actionType = document.getElementById('logs-filter-type').value;
        let url = logsUid 
            ? `/api/points/logs?user_id=${logsUid}&page=${logsCurrentPage}&page_size=50&action_type=${actionType}`
            : `/api/points/logs?page=${logsCurrentPage}&page_size=50&action_type=${actionType}`;
        
        const res = await fetch(url);
        const json = await res.json();
        
        // 更新分页信息
        logsTotal = json.total || 0;
        logsTotalPages = json.total_pages || 1;
        
        // 更新UI
        document.getElementById('logs-total-info').innerText = `共 ${logsTotal} 条记录`;
        document.getElementById('logs-page-info').innerText = `第 ${logsCurrentPage} / ${logsTotalPages} 页`;
        document.getElementById('logs-prev-btn').disabled = logsCurrentPage <= 1;
        document.getElementById('logs-next-btn').disabled = logsCurrentPage >= logsTotalPages;
        
        let html = '';
        if(json.data && json.data.length > 0) {
            json.data.forEach(log => {
                const isPos = log.amount > 0;
                const color = isPos ? 'text-emerald-500 bg-emerald-50 dark:bg-emerald-500/10' : 'text-rose-500 bg-rose-50 dark:bg-rose-500/10';
                const prefix = isPos ? '+' : '';
                const username = log.username || '未知用户';
                html += `<tr class="border-b border-gray-100 dark:border-white/5 hover:bg-white dark:hover:bg-white/5 transition-colors">
                    <td class="py-3 px-2 font-mono text-[10px] text-gray-400 whitespace-nowrap">${log.created_at.substring(5, 16).replace('T',' ')}</td>
                    <td class="py-3 px-2 font-bold text-gray-700 dark:text-gray-300 text-xs">${logsUname==='全站'?('<span class="text-blue-500 mr-1">['+username+']</span>'):''}${log.action}</td>
                    <td class="py-3 px-2 text-right font-mono font-black whitespace-nowrap"><span class="px-2 py-0.5 rounded border border-transparent ${isPos?'border-emerald-100 dark:border-emerald-500/20':'border-rose-100 dark:border-rose-500/20'} ${color}">${prefix}${log.amount}</span></td>
                    <td class="py-3 px-2 text-right font-mono text-gray-500 font-bold">${log.balance}</td>
                </tr>`;
            });
        } else { html = '<tr><td colspan="4" class="text-center py-16 text-gray-400 text-xs font-bold bg-white dark:bg-white/5 rounded-2xl">暂无资金流水</td></tr>'; }
        document.getElementById('logs-tbody').innerHTML = html;
    }

    function prevLogsPage() {
        if (logsCurrentPage > 1) {
            logsCurrentPage--;
            loadLogsData();
        }
    }

    function nextLogsPage() {
        if (logsCurrentPage < logsTotalPages) {
            logsCurrentPage++;
            loadLogsData();
        }
    }

    document.addEventListener('DOMContentLoaded', () => { loadConfig(); loadUsers(); loadPointsAnalytics(); });

    // 清除所有PK邀请
    async function clearPKInvitations() {
        if (!await window.showConfirm({type:'danger',title:'清除全部 PK 邀请',message:'所有待处理的 PK 邀请都会被永久清除，此操作不可恢复。',confirmText:'确认清除'})) return;
        
        try {
            const res = await fetch('/api/points/pk/clear', { method: 'POST' });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '清除完成', `已清除 ${json.count || 0} 条 PK 邀请`);
            } else {
                showToast('error', '清除失败', json.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '清除失败', e.message || String(e));
        }
    }
    
    // 🔥 娱乐功能筛选
    function filterFunGames(platform) {
        // 更新按钮状态
        document.querySelectorAll('.fun-filter-btn').forEach(btn => {
            btn.classList.remove('active', 'bg-purple-500', 'text-white');
            btn.classList.add('bg-gray-100', 'dark:bg-white/10', 'text-gray-600', 'dark:text-gray-400');
        });
        const activeBtn = document.querySelector(`.fun-filter-btn[data-filter="${platform}"]`);
        if (activeBtn) {
            activeBtn.classList.remove('bg-gray-100', 'dark:bg-white/10', 'text-gray-600', 'dark:text-gray-400');
            activeBtn.classList.add('active', 'bg-purple-500', 'text-white');
        }
        
        // 筛选卡片
        document.querySelectorAll('.fun-game-card').forEach(card => {
            const cardPlatform = card.dataset.platform;
            if (platform === 'all' || cardPlatform === platform || cardPlatform === 'both') {
                card.style.display = '';
            } else {
                card.style.display = 'none';
            }
        });
    }
