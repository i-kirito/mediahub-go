    // 头像相关功能
    let currentAvatar = '';

    function openAvatarModal() {
        const modal = document.getElementById('avatar-modal');
        const container = document.getElementById('avatar-modal-container');
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        void modal.offsetWidth;
        modal.classList.remove('opacity-0');
        container.classList.remove('scale-95');

        // 显示当前头像
        const preview = document.getElementById('avatar-preview');
        const avatarImg = document.querySelector('.avatar-img');
        if (avatarImg && avatarImg.src) {
            currentAvatar = avatarImg.src;
            preview.innerHTML = `<img src="${currentAvatar}" class="w-full h-full object-cover">`;
        } else {
            preview.innerHTML = '<i class="fa-solid fa-user text-3xl"></i>';
        }
    }

    function closeAvatarModal() {
        const modal = document.getElementById('avatar-modal');
        const container = document.getElementById('avatar-modal-container');
        modal.classList.add('opacity-0');
        container.classList.add('scale-95');
        setTimeout(() => {
            modal.classList.add('hidden');
            modal.classList.remove('flex');
        }, 200);
    }

    function handleAvatarUpload(event) {
        const file = event.target.files[0];
        if (!file) return;

        // 使用 canvas 压缩图片
        const reader = new FileReader();
        reader.onload = function(e) {
            const img = new Image();
            img.onload = function() {
                // 限制最大尺寸 200x200
                const maxSize = 200;
                let width = img.width;
                let height = img.height;

                if (width > maxSize || height > maxSize) {
                    if (width > height) {
                        height = Math.round(height * maxSize / width);
                        width = maxSize;
                    } else {
                        width = Math.round(width * maxSize / height);
                        height = maxSize;
                    }
                }

                const canvas = document.createElement('canvas');
                canvas.width = width;
                canvas.height = height;
                const ctx = canvas.getContext('2d');
                ctx.drawImage(img, 0, 0, width, height);

                // 压缩质量 0.8
                currentAvatar = canvas.toDataURL('image/jpeg', 0.8);

                // 检查压缩后大小（base64 约 1.37 倍原始大小）
                if (currentAvatar.length > 2 * 1024 * 1024) {
                    showToast('error', '图片过大', '图片压缩后仍然过大，请选择更小的图片');
                    return;
                }

                const preview = document.getElementById('avatar-preview');
                preview.innerHTML = `<img src="${currentAvatar}" class="w-full h-full object-cover">`;
            };
            img.src = e.target.result;
        };
        reader.readAsDataURL(file);
    }

    async function saveAvatar() {
        if (!currentAvatar) {
            showToast('warning', '提示', '请先选择或上传头像');
            return;
        }

        const btn = document.getElementById('save-avatar-btn');
        const origText = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 保存中...';
        btn.disabled = true;

        try {
            const res = await fetch('/api/auth/avatar', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({avatar: currentAvatar})
            });
            const data = await res.json();

            if (data.status === 'success') {
                closeAvatarModal();
                showToast('success', '头像更新成功', '正在刷新页面...');
                // 刷新页面以加载新头像
                setTimeout(() => window.location.reload(), 500);
            } else {
                showToast('error', '保存失败', data.message || '请稍后重试');
            }
        } catch (e) {
            showToast('error', '网络错误', '请稍后重试');
        } finally {
            btn.innerHTML = origText;
            btn.disabled = false;
        }
    }
