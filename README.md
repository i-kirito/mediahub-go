<div align="center">

<img src="frontend/static/img/logo-app-320.png" alt="MediaHub Logo" width="104" height="104" />

# MediaHub

**面向 Emby / FBZ / Jellyfin 的单容器 Go 媒体库自动化、画质洗版、多源补缺与社区运营平台**

[![Version](https://img.shields.io/github/v/release/i-kirito/mediahub-go?style=flat-square&color=4F46E5&label=Release)](https://github.com/i-kirito/mediahub-go/releases)
[![Go Version](https://img.shields.io/badge/Go-1.24%20%7C%20Zero%20CGO-00ADD8?style=flat-square&logo=go&logoColor=white)](go.mod)
[![Docker Hub](https://img.shields.io/badge/Docker%20Hub-ikirito%2Fmediahub-2496ED?style=flat-square&logo=docker&logoColor=white)](https://hub.docker.com/r/ikirito/mediahub)
[![SQLite WAL](https://img.shields.io/badge/Storage-Dual%20SQLite%20WAL-10B981?style=flat-square&logo=sqlite&logoColor=white)](#系统架构)
[![Memory](https://img.shields.io/badge/RSS-%E2%89%A4%20120%20MiB-F59E0B?style=flat-square)](#系统架构)

[核心特性](#核心特性) · [系统架构](#系统架构) · [快速部署](#快速部署) · [进阶集成](#进阶集成) · [常用环境变量](#常用环境变量) · [更新日志](CHANGELOG.md)

</div>

---

## 项目简介

**MediaHub** 是一款纯 Go 编写、零 CGO 依赖、单二进制四合一的高性能媒体库管理与自动化控制台。围绕 **Emby / FBZ / Jellyfin + 115 网盘 + MoviePilot** 生态，将**播放数据分析、剧集缺集补齐、画质智能洗版、双槽位电影去重、求片工单流转、Telegram / 企业微信 / 小程序交互**整合在同一个轻量容器内，常态内存占用低至 `<= 120 MiB`。

> 当前最新版本：**`v2.1.10`** — 查看完整版本演进请访问 [CHANGELOG.md](CHANGELOG.md) 或 [GitHub Releases](https://github.com/i-kirito/mediahub-go/releases)。

---

## 核心特性

### 1. 多源自动补缺与求片闭环
| 能力模块 | 说明 |
| :--- | :--- |
| **四源并发搜片与级联兜底** | 完整打通 **爱影 → 影巢（RE0）→ TG 频道监控 → 内置好好看** 四级资源链路，按优先级自动择优与降级接力。 |
| **115 分享精准按集精选转存** | 递归解析 115 分享快照并按目标缺失集号过滤，仅转存缺失分集；陈旧无新集分享包自动跳过并尝试下一候选源。 |
| **未完结连载「追更中」闭环** | 剧集部分入库后自动转入「追更中」状态持续追踪新播缺集；支持 FBZ 求片实时 Webhook 联动与 MoviePilot 状态后台缓存。 |
| **工单大厅与多端协同** | 支持用户社区提交求片/追新、管理员一键审核/自动接单/SLA 超时提醒，并根据当前媒体服务器动态适配 **FBZ / Emby / Jellyfin** 文案与直达链接。 |

### 2. 画质洗版、智能探测与双槽位去重
| 能力模块 | 说明 |
| :--- | :--- |
| **剧集整季聚合洗版** | 按 `(剧集 + 季号)` 自动聚合整季洗版条目（展示季集数、总体积与短板画质），搜片自动附带季号，彻底告别数万单集刷屏。 |
| **电影 1080p + 4K 双槽位共存去重** | 同目录电影支持最优 **4K** 与最优 **1080p** 双槽位和平共存，精准识别同槽位冗余低分副本及伴随高画质存在的 `<=720p` 版本。 |
| **115 原生探测与持久缓存** | 接入 115 原生视频接口补全分辨率/编码/码率/体积，探测结果持久化缓存且**仅在收到 Webhook 变更时精准失效**，结合防抖自动重扫与已探测优先排序实现毫秒级翻页。 |
| **FBZ 原生接管 / STRM 双模式门控** | 开启 FBZ 原生接管且目标非 `.strm` 时自动跳过 STRM 重建直转 115 并同步 FBZ 云媒体库；Emby/Jellyfin 或 `.strm` 条目自动回退 STRM 兜底链路。 |

### 3. 115 防风控引擎与企业级生态集成
- **115 批控节流与备用小号离线中转**：内置批次上限、强制冷却与限流熔断器；当主号离线配额不足时，自动切换备用 VIP 小号在临时目录完成离线并秒传回主号目标目录（Cookie 全程加密落盘，绝不输出明文）。
- **全链路播放分析与用户开服模板**：原生融合 FBZ 实时播放流水与 Emby 历史库统计（内置 `tzdata` 本地时区零点校准）；用户管理支持「VIP 全库 / 正经库 / 涩涩库」开服模板与 115 绑定状态巡检。
- **Telegram / 企业微信 / 微信小程序三端协同**：内置 TG 机器人命令与入库/播放/洗版通知；支持企业微信应用回调直接发送 115/磁力/ed2k 链接转存；支持小程序通过临时隔离设备自助绑定 FBZ 115 账号（用完即销）。
- **Apple Bento / Material Design 3 现代前端**：统一浅/深双主题微色差分层设计，全屏自适应容器网格（`1–5` 列随缩放与侧边栏动态重排）与结构化浮层通知卡片。

---

## 系统架构

```mermaid
flowchart LR
    U["Web 后台 / 用户门户<br/>TG Bot · 企微 · 小程序"] --> MH

    subgraph MH["MediaHub-Go 单二进制四合一 (<= 120 MiB)"]
        direction TB
        API["管理端 :10307 · 门户 :10308<br/>Edge :19298 · Webhook 桥 :10309"]
        DOM["领域引擎<br/>洗版 · 去重 · 补缺 · 工单 · 分析 · 通知 · 插件"]
        PLT["平台底座<br/>双 SQLite WAL · 持久队列 · 115 防风控节流 · 加密存储"]
        API --> DOM --> PLT
    end

    DOM --> SRC["四源资源与订阅<br/>影巢 RE0 · 爱影 · TG 频道 · 好好看 · MoviePilot"]
    DOM --> C115["115 原生接口<br/>分类+TMDB 锚点转存 · 备用小号离线中转"]
    DOM <--> MS["媒体服务器<br/>FBZ / Emby / Jellyfin + Webhook 闭环"]
```

<details>
<summary><b>展开查看源码目录结构</b></summary>

```text
cmd/
  ├── mediahub/          四合一主程序入口（管理端 :10307 + 门户 :10308 + Edge :19298 + Webhook 桥 :10309）
  └── re0-relay/         零第三方依赖的影巢（RE0）轻量独立 OAuth 中转网关（详见 deploy/re0-relay/）
internal/
  ├── domain/            核心业务领域（analytics / auth / community / ingestion / library / notify / ops / plugins / resources / sysops）
  ├── gateway/           外部服务网关（emby+fbz / cloud115 / aiying / hhkan / cms / moviepilot / tmdb / quark / telegram / wecom）
  ├── platform/          基础设施层（config / 双 SQLite WAL db / queue / throttle / playback / legacycrypto / logx / httpserver）
  ├── edge/              内置 PROXY Protocol v2 Edge 转发层
  └── web/               chi 路由装配、模板渲染、健康检查（/healthz /readyz /api/go/status）与适配器
frontend/                完整 HTML 模板、静态资源（CSS/JS/图标）与内置版本更新日志
migrations/              内嵌 mediahub.db 与 telemetry.db SQL 迁移脚本
```

</details>

---

## 快速部署

预构建镜像已发布至 Docker Hub：**`ikirito/mediahub:latest`**（指定版本如 `ikirito/mediahub:2.1.10`），已内置后端二进制、前端模板、静态资源与 `CHANGELOG.md`。

### 方式一：Docker Run（最快上手）

```bash
docker pull ikirito/mediahub:latest

docker run -d --name mediahub \
  --restart unless-stopped \
  --network host \
  -v /path/to/mediahub/config:/app/config \
  -v /path/to/mediahub/data:/app/data \
  -e TZ=Asia/Shanghai \
  -e EMBY_HOST=http://192.168.1.100:8096 \
  -e EMBY_API_KEY=your-emby-or-fbz-api-key \
  -e EP_EMBY_LINK_BASE=http://192.168.1.100:8096 \
  ikirito/mediahub:latest
```

### 方式二：Docker Compose（推荐生产使用）

```yaml
services:
  mediahub:
    image: ikirito/mediahub:latest
    container_name: mediahub
    restart: unless-stopped
    network_mode: host
    mem_limit: 256m
    environment:
      - TZ=Asia/Shanghai
      - MH_HOST=0.0.0.0
      - MH_PORT=10307
      - EMBY_HOST=http://192.168.1.100:8096
      - EMBY_API_KEY=your-emby-or-fbz-api-key
      - EP_EMBY_LINK_BASE=https://media.example.com
      - EP_PUBLIC_BASE_URL=https://portal.example.com
    volumes:
      - ./config:/app/config
      - ./data:/app/data
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://127.0.0.1:10307/healthz >/dev/null || exit 1"]
      interval: 30s
      timeout: 5s
      retries: 3
```

> 完整四合一生产编排示例见 [docker-compose.prod.yml](docker-compose.prod.yml)。务必持久化挂载 `/app/config` 与 `/app/data`，否则容器重建后配置、用户绑定、探测缓存与任务记录将会丢失。

### 默认监听端口与健康检查

| 端口 | 用途 | 备注 |
| :--- | :--- | :--- |
| **`10307`** | 管理后台与核心 API | 浏览器访问 `http://<IP>:10307` |
| **`10308`** | 社区 / 用户求片门户 | 容器内默认监听 `127.0.0.1:10308` |
| **`19298`** | 内置 Edge 代理入口 | 支持 PROXY Protocol v2 转发至 `:10308` |
| **`10309`** | Webhook 桥接端口 | 统一接收媒体服务器 Webhook 并转发至 `:10307` |

```bash
# 运行状态与脱敏自检（保证不输出任何明文凭据）
curl -s http://127.0.0.1:10307/healthz
curl -s http://127.0.0.1:10307/readyz
curl -s http://127.0.0.1:10307/api/go/status | jq .
```

---

## 进阶集成

<details>
<summary><b>影巢（RE0）原生 OAuth 2.0 与自建轻量中转网关（re0-relay）</b></summary>

1. **原生直连（RE0 OAuth 2.0）**：在「插件中心 → 影巢资源中心 → 解锁设置」选择 **本地 / 原生直连**，填入自己的 `Client ID`、`X-API-Key`（服务地址默认 `https://re0.me`）及可选 HTTP/SOCKS5 代理，点击 **OAuth 2.0 一键授权** 即可完成授权与 401 单飞自动续期（CMS / Symedia 通道仍作为默认兼容选项保留）。
2. **自建轻量中转网关**：仓库内置零第三方依赖的独立 Go 中转服务 `cmd/re0-relay`（部署配置位于 `deploy/re0-relay/`），由服务端统一托管 `X-API-Key`，MediaHub 客户端仅需填写中转网关地址即可自动发现配置并免 Secret 完成 OAuth 授权。

</details>

<details>
<summary><b>企业微信应用回调与 115 / 磁力一键转存</b></summary>

在「通知中心 → 渠道配置 → 企业微信应用回调」保存企业应用凭据与管理员 UserID 白名单，并在企业微信自建应用的「接收消息」页配置公网 HTTPS 回调路径 `/api/v1/wecom/callback`、Token 与 EncodingAESKey（默认关闭）。

| `config.json` 字段 | 对应环境变量 |
| :--- | :--- |
| `wecom_callback_enabled` | `WECOM_CALLBACK_ENABLED` |
| `wecom_callback_token` | `WECOM_CALLBACK_TOKEN` |
| `wecom_callback_aes_key` | `WECOM_CALLBACK_AES_KEY` |
| `wecom_admin_users` | `WECOM_ADMIN_USERS` |

启用后，管理员可直接在企微应用窗口发送一条或多条 115 分享链接（自动转存至 `cloud115` 默认或分类目录）；开启 `auto_offline` 后也支持直接发送磁力 / ed2k 链接提交离线下载，并内置 15 分钟消息与链接去重保护。

</details>

<details>
<summary><b>本地源码构建与测试（Go 1.24+）</b></summary>

```bash
# 静态检查与全仓竞态单测
make vet
make test

# 编译本机二进制 / 交叉编译无 CGO 静态 linux/amd64 二进制
make build
make build-linux

# 本地试跑
MH_DATA_DIR=/tmp/mediahub-go-data make run
```

</details>

---

## 常用环境变量

| 环境变量 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `MH_HOST` / `MH_PORT` | `0.0.0.0` / `10307` | 管理端监听地址与端口 |
| `MH_CONFIG_DIR` / `MH_DATA_DIR` | `/app/config` / `/app/data` | 配置文件与 SQLite 数据持久化目录 |
| `EMBY_HOST` / `EMBY_API_KEY` | — | Emby / FBZ / Jellyfin 服务端地址与 API 密钥 |
| `EP_EMBY_LINK_BASE` | — | 前端外链跳转使用的公网媒体服务器基地址 |
| `EP_PUBLIC_BASE_URL` | — | 用户求片门户公网访问地址 |
| `EP_HDHIVE_OAUTH_CALLBACK_BASE` | — | 影巢 RE0 OAuth 2.0 回调公网基地址 |
| `MH_TELEMETRY_RETENTION_DAYS` | `30` | `telemetry.db` 日志保留天数（自动 TTL 清理 + 增量 VACUUM） |
| `MH_CLOUD115_BATCH_SIZE` | `5` | 115 单批最大操作数（超限强制冷却防风控） |
| `MH_CLOUD115_BATCH_COOLDOWN` | `60s` | 115 批次间强制冷却时长 |
| `MH_CLOUD115_CIRCUIT_BREAK` | `10m` | 触发 115 限流信号后的基础熔断暂停时长 |
| `MH_EDGE_LISTEN` / `MH_WEBHOOK_BRIDGE_LISTEN` | 见 `Dockerfile` | 内置 Edge（`:19298`）与 Webhook 桥接（`:10309`）监听地址 |

---

## 更新日志与反馈

- 完整版本更新说明：[CHANGELOG.md](CHANGELOG.md)
- Telegram 机器人指令说明：[docs/bot-commands.md](docs/bot-commands.md)
- 问题反馈与建议：[GitHub Issues](https://github.com/i-kirito/mediahub-go/issues)
