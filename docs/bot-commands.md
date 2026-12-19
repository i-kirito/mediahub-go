# MediaHub 机器人命令清单

> 示例输出由测试环境生成，数值为样例；实际以线上数据为准。

## 命令总览

| 命令 | 分类 | 用法 | 说明 |
|---|---|---|---|
| `/start` | 菜单 | `/start` | 打开主菜单（含分类按钮） |
| `/help` | 菜单 | `/help` | 查看全部指令 |
| `/menu` | 菜单 | `/menu` | 同 /help |
| `/bind` | 账号 | `/bind 用户名 密码` | 绑定媒体账号 |
| `/unbind` | 账号 | `/unbind` | 解除绑定 |
| `/profile` | 账号 | `/profile` | 个人中心：账号状态、有效期、最近观看 |
| `/password` | 账号 | `/password` | 修改媒体账号密码 |
| `/register` | 账号 | `/register` | 开放注册新账号 |
| `/code` | 账号 | `/code 注册码` | 使用注册码 |
| `/renew` | 账号 | `/renew 续期码` | 使用续期码 |
| `/history` | 观看 | `/history [页码]` | 最近观看（按最近播放排序） |
| `/stats` | 观看 | `/stats` | 本月与总计观看统计 |
| `/server` | 观看 | `/server` | 服务器线路与响应 |
| `/library` | 观看 | `/library` | 媒体库统计 |
| `/bind115` | 观看 | `/bind115` | 115 网盘绑定状态 |
| `/request` | 求片 | `/request 剧名` | 提交求片 |
| `/myrequests` | 求片 | `/myrequests` | 我的求片 |
| `/weekly` | 统计 | `/weekly` | 近 7 天统计 |
| `/monthly` | 统计 | `/monthly` | 近 30 天统计 |
| `/yearly` | 统计 | `/yearly` | 近 365 天统计 |
| `/check` | 管理 | `/check` | 连通性检查（服务器/数据库/机器人） |
| `/search` | 管理 | `/search 关键词` | 搜索影视 |
| `/now` | 管理 | `/now` | 正在播放 |
| `/latest` | 管理 | `/latest` | 最近入库 |
| `/recent` | 管理 | `/recent` | 最近播放 |
| `/calendar` | 管理 | `/calendar` | 今日更新 |
| `/whois` | 管理 | `/whois 用户名` | 查询用户信息 |
| `/emby_restart` | 管理 | `/emby_restart` | 重启媒体服务器 |

## 菜单样式

`/start`、`/help`、`/menu` 会发送分组菜单，并附带按钮：

```
[ 👤 账号 ] [ 🎬 观看 ]
[ 🎟 求片 ] [ 🔙 完整菜单 ] [ 🛠 管理 ]   ← 管理仅管理员可见
[ 🌐 用户中心 ]
```

点按钮会展开该分类的详细用法。

## 命令示例输出

### `/start` — 打开主菜单（含分类按钮）

```text
（未采集）
```

### `/help` — 查看全部指令

```text
（未采集）
```

### `/menu` — 同 /help

```text
（未采集）
```

### `/bind 用户名 密码` — 绑定媒体账号

```text
✅ 你已经绑定了账号 ikirito。

如需更换账号，请先发送 /unbind 解除绑定。
```

### `/unbind` — 解除绑定

```text
✅ 已解除与 ikirito 的绑定。
```

### `/profile` — 个人中心：账号状态、有效期、最近观看

```text
（未采集）
```

### `/password` — 修改媒体账号密码

```text
🔐 修改密码

请发送当前密码（或直接发送 /password 当前密码 新密码）：

⚠️ 新密码至少 8 位
```

### `/register` — 开放注册新账号

```text
❌ 你已经绑定了账号 ikirito，无需重复注册。
```

### `/code 注册码` — 使用注册码

```text
（未采集）
```

### `/renew 续期码` — 使用续期码

```text
（未采集）
```

### `/history [页码]` — 最近观看（按最近播放排序）

```text
📜 播放记录

暂无播放记录。
```

### `/stats` — 本月与总计观看统计

```text
📊 观看统计

👤 ikirito
📅 本月：0 次播放，0 分钟
📅 总计：0 次播放，0 分钟
```

### `/server` — 服务器线路与响应

```text
📡 服务器线路状态

🟢 媒体服务器：0 ms
```

### `/library` — 媒体库统计

```text
📊 媒体库统计

🎬 电影：12 部
📺 剧集：3 部
🎞️ 总集数：45 集
```

### `/bind115` — 115 网盘绑定状态

```text
☁️ 115 网盘绑定状态

❌ 当前尚未绑定 115 网盘账号。

🔗 请前往用户中心完成/查看 115 绑定：
https://portal.example.com
```

### `/request 剧名` — 提交求片

```text
（未采集）
```

### `/myrequests` — 我的求片

```text
📭 你还没有提交过求片。

发送 /request 剧名 求片。
```

### `/weekly` — 近 7 天统计

```text
📊 观看统计

👤 ikirito
📅 本周：0 次播放，0 分钟
📅 总计：0 次播放，0 分钟
```

### `/monthly` — 近 30 天统计

```text
📊 观看统计

👤 ikirito
📅 本月：0 次播放，0 分钟
📅 总计：0 次播放，0 分钟
```

### `/yearly` — 近 365 天统计

```text
📊 观看统计

👤 ikirito
📅 年度：0 次播放，0 分钟
📅 总计：0 次播放，0 分钟
```

### `/check` — 连通性检查（服务器/数据库/机器人）

```text
🔍 服务器连通性检查

🟢 媒体服务器：正常 (0 ms)
🟢 数据库：正常
🟢 Telegram 机器人：运行中
```

### `/search 关键词` — 搜索影视

```text
（未采集）
```

### `/now` — 正在播放

```text
▶️ 正在播放 (1)

1. ▶️ 测试影片
   👤 ikirito · Emby Web / -
```

### `/latest` — 最近入库

```text
🆕 最近入库

1. 🎬 测试影片 (2026)
```

### `/recent` — 最近播放

```text
📭 暂无最近播放记录。
```

### `/calendar` — 今日更新

```text
📅 今日更新

• 测试剧 S01E02
```

### `/whois 用户名` — 查询用户信息

```text
（未采集）
```

### `/emby_restart` — 重启媒体服务器

```text
⚠️ 确认要重启媒体服务器吗？

发送 /emby_restart confirm 确认执行。
--- PASS: TestZZCommandDemos (0.07s)
PASS
ok  	mediahub-go/internal/domain/community	(cached)
```
