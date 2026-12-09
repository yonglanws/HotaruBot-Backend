# 架构（方案 A）

## 目标

- Haruki 式全功能：个人资料、榜线、卡组、名片、公告、组卡
- 万级注册用户，单 bot
- 自建 `moenotes-api` 查询网关
- 存档走官方 StarMoe Box + 开放平台 `saves:read`
- 图片渲染先用 `astrbot-t2i`（不在本仓库内）

## 组件

| 组件 | 职责 | 部署 |
|---|---|---|
| AstrBot | 消息平台接入、指令解析、展示 | 现有 .55 |
| `astrbot_plugin_bdon` | 薄客户端，调 cloud | AstrBot 插件目录 |
| `ournotes-cloud`（本仓库） | API、缓存、绑定、存档、组卡队列 | Go，Docker/本机 |
| `moenotes-ranking`（本仓库 `cmd/moenotes-ranking`） | 榜线历史：采样、SQLite、`line`/`history`/`events` | Go，独立进程，内网 `:8083` |
| `moenotes-api`（自建） | 游戏协议网关 | Docker，内网 |
| StarMoe Open Platform | 存档下载 + 查询兜底 | bdon.moe（官方） |
| Haneoka worker（本仓库 `worker/`） | 组卡搜索：WASM 引擎 + 数据集 + 线程池 | Node，Docker/本机，内网 |
| `astrbot-t2i` | 图片渲染 | 现有 .54 |

## 数据流

### 查档

```text
插件 → cloud /v1/profile/{region}/{id}
  → L1 内存 LRU 命中？返回
  → L2 SQLite 缓存命中？返回（并回填 L1）
  → singleflight 合并同 key 并发请求
  → Router → moenotes-api /v1/{region}/profile/{id}
  → 失败且可重试 → 开放平台 moenotes/{region}/profile/{id}
  → 写 L2 + L1（默认 10 分钟）
```

缓存分两级：进程内 LRU（512 条、单条 2 MiB、总计 64 MiB）做热数据，SQLite `cache` 表
做重启后仍可用的 L2；`/v1/status` 的 `cache.memoryHits/storeHits/misses/memoryBytes` 可看命中率与内存占用。

### 查榜

```text
插件 → cloud /v1/event/{region}/{id}/ranking
  → 缓存（默认 30 秒，single-flight）
  → 上游原始 JSON
```

榜线是共享数据，所有用户读同一份；不要把 `ranks` 拆成每用户请求。

### 榜线历史

```text
ranking 采样器 → moenotes-api gateway（只走 gateway，默认 0.25 rps）
  → 解析 rank/point（丢弃玩家名/ID）
  → ranking.db：变化样本 + 30 分钟心跳 + 每次 poll 一行 poll_log
插件（X-03）→ cloud /v1/ranking/*（已代理）→ ranking /v1/events/.../line|history
```

- 历史与实时是两条链路：cloud 的 `/v1/event/.../ranking` 仍是 30 秒缓存的实时快照；
  `moenotes-ranking` 只提供历史/当前线，不替换它。
- cloud 代理负责 Bearer、缓存（line 10s / history 60s / events 300s）、错误映射
  （超时显式 504 `ranking_timeout`）与轻量熔断（连续 3 次失败冷却 30 秒）；
  `RANKING_BASE` 为空时返回 503 `ranking_disabled`。插件在 502/503/504 时回退旧端点。
- `line` 的缺失档位返回 `missing:true`，绝不拿相邻档位顶替；`history.gaps` 只来自
  `ranking_poll_log`，档位心跳不算断档。
- 采样器与 cloud 共用同一个游戏账号时按 0.25 rps 限速；独立账号可单独配置。
  详见 [`ranking-service.md`](ranking-service.md) §2.5。

### 绑定存档

```text
用户：官方 StarMoe Box 上传存档 → bdon.moe
用户：/open-platform?invite=<clientID> 授权
插件 → cloud /v1/saves/import
  → 开放平台 GET /saves/{intl|jp}/{accountId}
  → gzip 解压 → _player
  → 摘要 + AES-256-GCM 加密原文
  → SQLite
```

**关键**：`moenotes-api` 没有存档接口；存档上传属于 `starmoe-api`。所以自建
`moenotes-api` 不影响 Box 上传；Box 仍传官方 bdon.moe。

### 组卡

```text
插件 → cloud /v1/deck/jobs
  → 检查 inventory 是否存在
  → 建 job（SQLite）
  → 入有界队列（DECK_QUEUE_SIZE，默认 max(16, 并发×8)）；满则 429 deck_queue_full
  → DECK_MAX_CONCURRENT 个 worker 异步 POST {HANEOKA_WORKER_URL}/v1/recommend
       body: {region, profileId, eventId, songId, difficulty, goal, player}
  → worker:
       1. region → intl / jp
       2. _player → ournotes.account/1（coverage complete，VIP Rank 默认 1）
       3. goal → ournotes-deck.recommendation-request/2
          （自由 Live / 撃奏 / Mission / 挑战 / Skip / CP / 活动奖励；支持平均/最高、
           准确率、时间上限、固定/排除卡、多曲、房间与激奏名次）
       4. 线程池里的 DeckSolver 调 WASM
       5. 精简结果（队伍、综合力、得分、PT、加成、成员/支援 ID、
          成员 Lv/R/Sk 与支援 R）
  → cloud 存 result → job done
插件 → /v1/deck/jobs/{id} 查询
```

worker 启动时从 `bdon.moe/haneoka-team-engine/runtime.json` 和
`storage.bdon.moe/moenotes/{,jp/}music-data/build.json` 拉取引擎与 `deck-data.json`，
逐文件校验 `sha256`/字节数后缓存在 `DATA_DIR`。数据集哈希同时作为账号信封的
`datasetId`，防止引擎和数据错配。

`HANEOKA_WORKER_URL` 为空时 job 直接 `unavailable`，不假装成功。

组卡是 CPU 密集型：每个线程持有独立 WASM 实例和数据集（约 200–300 MB），
默认 2 线程；超过时间预算的搜索由 worker 终止并重启线程。结果里始终带
`attribution`，插件展示时保留 Haneoka 署名。

## 上游选择

`UPSTREAM_MODE`：

- `gateway`：只打自建网关
- `openplatform`：只打开放平台
- `hybrid`：优先网关；网络错误、429、5xx 时回退开放平台

不回退的情况：400、401、403、404。404 是“确实没有”，回退会掩盖真实结果。

熔断：网关连续 5 次可重试失败后打开 30 秒；打开期间 hybrid 直接走开放平台
（`upstream.circuitSkips` 计数），冷却后放一个探针请求，成功即恢复。

`Save` 永远只走开放平台。

### 客户端限速

每个上游客户端自带一个令牌桶（`golang.org/x/time/rate`，burst 固定为 1），在拿到
并发信号量之后、发请求之前 `Wait`：

- `UPSTREAM_RPS`：两个上游共用的默认值，`0` 关闭限速（默认关闭）。
- `GATEWAY_RPS` / `OPEN_PLATFORM_RPS`：按上游覆盖；留空继承 `UPSTREAM_RPS`，
  显式 `0` 表示该上游不限速。
- 非数字或负值在 `config.Load` 直接报错，不会静默退化成“无限速”。

burst 为 1 意味着请求间隔不小于 `1/RPS`；等待受 `ctx` 控制，ctx 取消时返回
`timeout` 类上游错误。限速与 `UPSTREAM_MAX_CONCURRENCY` 叠加：信号量限制同时在途
请求数，令牌桶限制平均速率。

## 容量模型

`moenotes-api` 单账号：

- 1 个 in-flight RPC
- 最小间隔 1000ms
- 32 个排队位
- 10 秒总 deadline
- 约 **1 req/s/账号**

10k 注册 / 2k DAU 的估算：

| 项 | 估算 |
|---|---|
| 人均命令/天 | 5 |
| 总命令/天 | 10k |
| 平均 QPS | 0.12 |
| 峰值 QPS（10–20x） | 1.2–2.4 |
| 缓存命中目标 | 80% |
| 峰值上游 QPS | 0.24–0.48 |
| 突发 500 个不同 profile / 5 分钟 | 1.7 QPS |

建议：

- TW/JP 各 2–4 个账号，EN/KR 2 个；按 `/v1/status` 队列深度调整。
- profile TTL 10–30 分钟；名片 24 小时；榜线 15–30 秒；卡池 1 小时。
- 组卡是 CPU 密集型，不是上游瓶颈；异步任务 + 结果缓存。

## 存储

SQLite WAL，四张表：

- `bindings`：平台用户 ↔ 区服 ↔ 资料 ID；同服换绑推进代次
- `save_imports`：加密 `_player` + 摘要，记录下载目标与绑定代次
- `cache`：TTL 缓存（JSON/图片）
- `deck_jobs`：组卡任务

单实例足够 10k 用户；多实例时换 Postgres/Redis，并把 `cache` 换成共享缓存。

连接池：写连接固定 1 条（SQLite 单写者，避免 `database is locked`），读连接
4 条并行；`:memory:` 模式退化为单池。`store.Store` 已按领域拆成
`bindings.go` / `saves.go` / `cache_store.go` / `deck_jobs.go`，`service.Store`
是接口，换成 Postgres 时不需要改业务层。

存档在 SQLite 写操作外下载、解析、加密，随后用同一条写语句校验当前绑定的代次、区服和
下载目标。换绑后即使换回原对象，也不能使用旧代次；解绑级联删除快照。升级前无法确定
来源的快照保留原密文，不继承代次；未核实的旧展示字段清空，不影响公开资料查询。

## 安全与隐私

- cloud 只绑内网；`moenotes-api` 只绑 `127.0.0.1`。
- `CLOUD_API_KEY` 只给插件；`CLOUD_ADMIN_KEY` 只给运维。
- `MOENOTES_API_KEY`、`OPEN_PLATFORM_APP_KEY` 只在 cloud。
- 存档是敏感数据：AES-256-GCM 加密，只返回摘要；备份 `save.key`。
- 绑定验证不要求游戏密码；用公开 profile 的 `name` 做可选校验。
- 用户撤销授权后，`saves:read` 返回 404；cloud 返回明确错误。

## Haneoka 接入

`worker/` 已包含 worker 实现（Node，无 npm 依赖）；引擎与数据集不随仓库分发，
首次启动时下载并校验。接入/升级时：

1. 自托管 `https://bdon.moe/haneoka-team-engine/` 的 `runtime.json`、`solver.mjs`、
   `team-engine.wasm`、`LICENSE`、`NOTICE`。
2. 镜像 `storage.bdon.moe/moenotes/music-data`（intl）与 `/jp/music-data`。
3. 把 `_player` 转成 Haneoka account envelope（卡池、练度、技能、Snap）。
4. 在 worker 里运行搜索，限制时间预算，返回候选/已证明状态。
5. **AGPL-3.0-only + 署名**：界面保留
   `Team-building algorithm from Haneoka — https://haneoka.org`，并遵守源码提供义务。

## 可观测性

- `GET /healthz`：进程存活，不碰数据库。
- `GET /readyz`：`Ping` SQLite；docker compose 的 cloud healthcheck 用它。
- `GET /v1/status` / `/v1/admin/status`：缓存命中、组卡队列深度/在跑数/失败/耗时、上游
  请求/错误/429/回退/熔断状态。
- Cloud 的 `/metrics` 使用 `CLOUD_ADMIN_KEY`，输出缓存、上游、组卡、ranking 代理和
  readiness 指标。SQLite 不可用时仍可抓计数，`hotarubot_ready` 为 0。
- `moenotes-ranking`：`/healthz`、`/readyz`、`/v1/health`（事件/采样摘要）；选择启用
  独立 `/metrics` 监听后可按区服观测采样延迟、断档、成功/失败与写入行数。
- 插件可在回环地址导出渲染耗时、失败率和缓存命中率。抓取配置、告警和本地容量复测见
  [`deployment.md`](deployment.md#10-指标与告警) 与 [`capacity-test.md`](capacity-test.md)。

## 不在本仓库

- 榜线预测、订阅与回测（Later，达到门禁再启用）
- 订阅推送、管理后台
- t2i 渲染模板（沿用现有 AstrBot 渲染）
- 游戏素材与账号
