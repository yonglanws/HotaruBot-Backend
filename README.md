# OurNotes Bot（Haruki 式）

《BanG Dream! Our Notes》的 Haruki 式机器人后端 + AstrBot 插件。

- **数据**：自建 `moenotes-api` 网关（实时玩家资料、榜线、卡池概率、公告）
- **存档/卡池**：官方 StarMoe Box 上传 + StarMoe Open Platform `saves:read`
- **组卡**：预留 Haneoka worker（WASM），当前返回 `unavailable` 直到配置
- **Bot**：AstrBot 薄插件，只做指令解析与展示
- **缓存**：L1 内存 LRU + L2 SQLite TTL，single-flight 合并同 key 请求；共享数据不按用户打上游

## 架构

```text
QQ / OneBot
      │
      ▼
AstrBot（单实例）
  └─ astrbot_plugin_bdon（原 ournotes_query 已合并）
          │ 内网 HTTP + Bearer
          ▼
   ournotes-cloud（Go）
     ├─ /v1/profile /event /gacha /announcements
     ├─ /v1/bindings /saves /inventory /deck
     ├─ SQLite：绑定、加密存档、缓存、组卡任务
     ├─ 上游 Router
     │    ├─ moenotes-api（自建，游戏协议网关）
     │    └─ StarMoe Open Platform（存档 + 查询兜底）
     └─ Haneoka worker（Node + WASM）
          └─ deck-data intl/jp + team-engine.wasm
```

## 目录

```text
cmd/ournotes-cloud/        Go 入口（仅装配）
internal/                  bootstrap / config / store / cache / secret / upstream / service / httpapi
worker/                    Haneoka 组卡 worker（Node，无 npm 依赖）
deploy/                    docker-compose、moenotes-api 配置模板
docs/                      架构、部署、API
```

## 快速开始

### 1. 自建 moenotes-api

见 [deploy/moenotes-api/README.md](deploy/moenotes-api/README.md)。核心是：

- `config.toml` 填 `api_key`、区服、游戏 origin、设备/SDK 字段
- `accounts/international/*.json` 放一个专用游戏账号
- 只绑 `127.0.0.1:8080`，不要公网暴露

### 2. 注册 StarMoe 开放平台应用

在 <https://bdon.moe/open-platform> 创建应用：

- scopes：`moenotes:profiles`、`moenotes:profile-images`、`moenotes:rankings`、
  `moenotes:decks`、`moenotes:gacha`、`moenotes:announcements`、`saves:read`
- 拿到 `sm_live_...` Secret 和 Client ID
- 用户通过 `https://bdon.moe/open-platform?invite=<ClientID>` 上传/授权存档

### 3. 启动 cloud

```bash
cd deploy
cp .env.example .env
# 填 CLOUD_API_KEY、MOENOTES_API_KEY、OPEN_PLATFORM_APP_KEY、OPEN_PLATFORM_CLIENT_ID
docker compose up -d --build
curl -s http://127.0.0.1:8081/healthz
```

本机开发（无 Docker）：

```bash
export GOTOOLCHAIN=local
./.toolchain/go/bin/go.exe run ./cmd/ournotes-cloud
```

需要设置 `MOENOTES_API_BASE=http://127.0.0.1:8080` 和 `MOENOTES_API_KEY`。
`UPSTREAM_MODE=hybrid` 时，如果网关不可用会自动回退到开放平台；`saves` 永远走开放平台。

### 4. 安装插件

插件已合并进 `astrbot_plugin_bdon`（在 `astrbot-work/plugins/` 里维护），不在本仓库。
本仓库只对外提供 HTTP 契约（见 [docs/api.md](docs/api.md)）。

在 AstrBot WebUI 配置：

- `cloud_base`：`http://127.0.0.1:8081`（跨机填内网 IP）
- `cloud_api_key`：与 `CLOUD_API_KEY` 一致
- `region`：默认区服
- `moenotes_client_id`：可选；云端已配置 `OPEN_PLATFORM_CLIENT_ID` 时不需要

## 指令

| 指令 | 说明 |
|---|---|
| `查档 [资料ID]` | 玩家公开资料；不带 ID 时使用已绑定资料 |
| `查榜 <活动ID> [名次]` | 图优先（最多 40 档），失败转文本（最多 100 档）；含点数、1h 增量/时速、相邻档差，默认不显示玩家名。活动可写 `当期/上期/下期`，名次默认 34 个常用档位 |
| `榜线历史 <活动ID> [名次] [5m\|1h\|1d]` | 榜线曲线摘要：覆盖率、断档、首末点数与变化；活动可写 `当期/上期/下期` |
| `名片 [资料ID] [页]` | 玩家资料卡 PNG |
| `公告 [ALL\|OPENING_EVENTS\|BUG]` | 游戏公告 |
| `绑定 <资料ID>` | 绑定当前平台用户与游戏资料 |
| `绑定存档` | 返回 StarMoe Box 授权邀请链接 |
| `导入存档` | 下载并解析已授权存档，生成卡池摘要 |
| `组卡 [活动] [歌曲] [难度] [类型] [条件]` | 提交 Haneoka 组卡任务；默认等待并直接返回结果图。类型：`pt` / `徽章` / `得分` / `跳过` / `跳过pt` / `综合力` / `撃奏` / `单人` / `挑战` / `cp` / `挑战跳过` |
| `组卡歌曲 [关键词]` | 按标题/假名/罗马字搜索歌曲 ID 与可用难度 |
| `组卡活动` | 列出当前数据集的活动 ID、挑战曲与时间 |
| `组卡结果 <任务ID>` | 查询组卡任务；返回组卡结果图（曲绘与计算设置、最佳卡组、候选表、成员/支援卡面），失败降级为文字 |
| `查卡组 <活动ID> <玩家ID>` | 查玩家该活动使用的卡组；活动可写 `当期/上期/下期`（或 `-1/+1`） |
| `[区服前缀]同步榜线活动` | 管理员把活动日历导入榜线服务（起止时间 + `rankingEnabled`）；不带区服前缀同步全部区服 |

## 组卡结果示例

`组卡` 提交后默认等待 20 秒，任务完成就直接发送结果图；也可以稍后发
`组卡结果 <任务ID>`。图片为 1200px 浅色结果页，沿用 bdon.moe 的 Material 3
设计语言（冷灰底、白卡片、`#0072c2` 主色、4px 段落条、14.5px chips）：
顶部展示曲绘、活动/乐队、目标与「已证明最优」状态；「推荐卡组」用左侧大号目标值、
目标，5 张成员卡（Lv/卡阶/技能）及对应支援卡（卡阶），右侧加成/综合力/得分；
「其他候选」按目标值排序，每行给出 5 张成员头像、5 张支援卡面、落后差值，并对齐
加成、综合力、得分列。乐队色只用于小面积强调（段落条 / 乐队 chip），渲染失败会自动
降级为文字。

![组卡结果示例](docs/assets/deck-result.png)

## API

见 [docs/api.md](docs/api.md)。所有 `/v1` 需要 `Authorization: Bearer <CLOUD_API_KEY>`；
`/v1/admin` 需要 `CLOUD_ADMIN_KEY`。

## 关键约束

- `moenotes-api` 单账号约 **1 req/s**（1000ms 间隔、32 排队、10s deadline）。
  万级用户必须靠缓存、single-flight 和账号池，不能按请求打上游。
- **存档上传属于 `starmoe-api`，不属于 `moenotes-api`**。官方 Box 上传到
  bdon.moe；本后端通过开放平台 `saves:read` 下载。
- 存档是敏感数据：后端用 AES-256-GCM 加密落库，只返回摘要；`SAVE_ENCRYPTION_KEY`
  或 `data/save.key` 必须备份。
- Haneoka 引擎是 **AGPL-3.0-only + 署名**。`worker/` 在运行时下载并校验引擎，
  本仓库不重新分发 WASM；任何展示组卡结果的界面都必须保留
  “Team-building algorithm from Haneoka — https://haneoka.org”。插件与 worker
  返回里已经包含该署名。
- 组卡是 CPU 密集型：每线程约 200–300 MB，默认 2 线程；按机器内存调整
  `HANEOKA_WORKER_CONCURRENCY`。
- 本项目不包含游戏素材/账号/密钥；请遵守游戏 ToS 与素材版权。

## 状态

- ✅ 自建网关 / 开放平台双上游、缓存、绑定、存档导入、卡池摘要
- ✅ AstrBot 插件：查档 / 查榜 / 名片 / 公告 / 绑定 / 导入存档
- ✅ Haneoka worker：引擎/数据集校验、`_player` 适配、线程池、组卡任务
- ✅ 组卡目标：自由 / 撃奏 / 单人 Mission / 挑战 / CP / Skip / 活动奖励
- ✅ 组卡参数：平均/最高、时间上限、准确率、固定/排除卡、多曲、房间、激奏名次
- ✅ 组卡结果页（曲绘/乐队配色、最佳卡组、候选表、成员+支援卡面）与一键出图
- ✅ cloud 侧组卡并发上限、重启恢复、旧任务回收
- ✅ 榜线历史核心服务 `moenotes-ranking`：独立进程、采样器、`events`/`line`/`history`/`health`
- ✅ cloud `/v1/ranking/*` 代理：缓存、错误映射、轻量熔断；插件 `查线` / `榜线历史` 已接线
- ✅ Cloud / 榜线服务 / 插件指标、9 条告警与本地 [2× 峰值压测报告](docs/capacity-test.md)
- ⏳ Staging 联调与实负载确认；榜线预测/订阅、管理后台（Later）

## 设计与规划

- [docs/comparison-haruki.md](docs/comparison-haruki.md)：与 Haruki / lunabot / moebot-sekai 的体验对标分析
- [docs/ranking-service.md](docs/ranking-service.md)：`moenotes-ranking` 榜线服务设计（P0 已落地，P1/P2 仍为设计）
- [docs/rendering.md](docs/rendering.md)：插件渲染系统审计与优化建议
- [docs/roadmap.md](docs/roadmap.md)：分阶段路线图与工作量估算
- [AGENTS.md](AGENTS.md)：仓库协作说明（面向 AI 助手与维护者）

## 许可证

本仓库代码为 MIT（插件部分沿用 AstrBot 插件惯例）。接入的 Haneoka 引擎为
AGPL-3.0-only，需单独遵守其许可证与署名条款。
