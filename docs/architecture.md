# HotaruBot-Backend 架构说明

本文档说明 HotaruBot 后端各组件的职责划分、前后端协作边界以及关键运行时不变量。

## 1. 组件与职责

| 组件 | 运行形态 | 核心职责 |
|---|---|---|
| `astrbot_plugin_bdon` | 独立仓库（AstrBot 插件） | 聊天指令解析、本地 MasterData 同步、视图组装与图片渲染；通过 HTTP 调用 `ournotes-cloud` |
| `ournotes-cloud` | 本仓库 `cmd/ournotes-cloud`（Go） | 对外 `/v1/*` API、两级缓存、`singleflight`、绑定与存档加密存储、有界组卡队列、上游路由 |
| `moenotes-ranking` | 本仓库 `cmd/moenotes-ranking`（Go） | 独立进程与独立 `ranking.db`，按 0.25 rps 采样榜线并对外提供 `events` / `line` / `history` API |
| `haneoka-worker` | 本仓库 `worker/`（Node.js >= 22） | 持有 WASM 组卡引擎与 `intl`/`jp` 数据集，通过 `worker_threads` 执行搜索 |
| `moenotes-api` | 外部自建容器 | 游戏协议网关，维护游戏账号会话（单账号约 `1 req/s`） |
| StarMoe Open Platform | 外部服务（`bdon.moe`） | 官方存档下载（`saves:read`）及公开查询兜底 |
| `astrbot-t2i` | AstrBot 渲染端 | 接收前端插件生成的 HTML 并截图 |

## 2. 前后端协作边界

1. **后端管数据与计算，前端管交互与像素**：
   - `ournotes-cloud` 对外只返回结构化 JSON（仅名片端点 `/v1/profile/{region}/{id}/card/{page}` 透传 `image/png`）。
   - 前端插件收到 JSON 后，结合本地同步的 MasterData（曲名、卡名、图标、素材地址）拼装 Jinja2 页面并截图发送。
2. **区服映射**：
   - 前端指令默认的 `cn`（繁中服 + 简体展示）与 `tw`/`hk` 在请求后端时统一归一化为 `tw`；后端只识别 `tw`、`jp`、`en`、`kr` 四个公开区服。
   - 存档与组卡数据集按 `jp` → `jp`，其余（`tw`/`en`/`kr`）→ `intl` 映射。
3. **身份与作用域传递**：
   - 前端从 AstrBot 事件提取适配器与发送者信息，通过 `X-BDON-Platform`（`bot:<28位hex>`）、`X-BDON-Sender`、`X-BDON-Region` 与 `X-BDON-Audience`（`public` / `private`）声明请求上下文。
   - `ournotes-cloud` 的 `bdonScope` 中间件强制校验范围头一致性，所有私有接口（存档、进度、组卡）拒绝非 `private` 场景。

## 3. 核心数据流

### 3.1 公开查询与两级缓存

```text
前端插件 → GET /v1/profile/{region}/{id}
  → 1. 查 L1 内存 LRU（上限 512 条 / 单条 2 MiB / 总计 64 MiB）
  → 2. 未命中则进入 singleflight（同 key 并发请求合并为一次回源）
  → 3. 重查 L1；仍未命中则查 L2 SQLite `cache` 表（命中则按剩余 TTL 回填 L1，不续期）
  → 4. 上游 Router（moenotes-api → 可重试失败时回退 Open Platform）
  → 5. 仅缓存成功且非空的响应，写入 L2 与 L1
```

- **默认缓存 TTL**：`profile` 10m、`event` 30s、`gacha` 1h、`announcement` 10m、`card` 24h、组卡目录 1h。
- **404 负缓存**：公开 `profile` 明确返回 404 时在内存独立 map 缓存 20 秒（最多 1024 条，不落盘），防止不存在的 ID 反复冲击上游。
- **缓存键归一化**：批量查询 `accountIds` 与榜线 `ranks` 在生成缓存键前均会排序去重，确保不同参数顺序共用同一缓存条目。
- **独立取消**：共享回源请求不绑定首个调用方的取消信号；单个等待者超时退出不会中断其他等待者，只有所有等待者都离开时才取消未启动发布的回源（单次回源总上限 4 分钟）。

### 3.2 实时榜线与榜线历史

系统同时保留两条榜线链路，互不替代：

```text
历史曲线链路：
moenotes-ranking 采样器 ──(仅走 gateway，默认 0.25 rps)──▶ ranking.db（变化样本 + 30m 心跳 + poll_log）
前端插件 → cloud /v1/ranking/*（L1/L2 缓存 + 熔断代理）──▶ moenotes-ranking /v1/events/.../line|history

实时兜底链路：
前端插件 → cloud /v1/event/{region}/{id}/ranking（30s 缓存）──▶ 上游 Router
```

- `moenotes-ranking` 每次轮询都会写入 `ranking_poll_log`，`history.gaps` 只反映采样器断档，不受“档位点数未变化”的心跳影响。
- `line` 接口对缺失档位明确返回 `missing: true`（`score: null`），不拿相邻档位顶替；前端在遇到 `missing: true` 或历史服务不可用（502/503/504）时，会在 2 秒预算内调用一次实时快照接口补齐当前展示。

### 3.3 绑定、属主核验与存档生命周期

1. **公开书签（`bindings`）**：仅记录 `platform + sender + region ↔ profileId`。同服换绑保留绑定 ID 并推进内部 `generation`，不继承旧目标的存档；解绑级联删除本地存档快照与旧组卡任务可见性，但不撤销 Open Platform 授权。
2. **独立属主核验（`SaveOwnerVerifier`）**：`OPEN_PLATFORM_CLIENT_ID` 仅代表应用身份，`saves:read` 仅授予下载权限，两者均无法证明聊天用户拥有目标游戏账号。当前生产环境未配置可信终端用户回调/核验器，因此所有私有接口默认返回 `403 proof_required`，只开放公开功能；仅测试环境可通过注入核验器验证全链路。
3. **密文生命周期**：
   - 在事务外从 Open Platform 拉取 gzip 存档（上限 8 MiB）并在内存解压解析 `_player`（JSON 上限 32 MiB），校验存档内 `_profileId` 与核验账号一致。
   - 使用 AES-256-GCM（`nonce || ciphertext+tag`）加密 `_player` 后按 `generation` 与预期 `snapshotVersion` 条件写入 `save_imports`。
   - **原始明文永不落盘、不写日志、不进共享缓存**；进度查询或组卡计算仅在内存中临时解密，且响应全部携带 `Cache-Control: no-store`。

### 3.4 异步组卡队列与 `haneoka-worker`

```text
前端 POST /v1/deck/jobs
  → 校验私聊作用域、属主核验与快照存在性（不读 BLOB）
  → 条件写入 deck_jobs，固定当前 generation / snapshotVersion / proofVersion
  → 推入有界通道 deckQueue（容量 DECK_QUEUE_SIZE，满则标记 failed 并返回 429 deck_queue_full）
  → 后台 DECK_MAX_CONCURRENT 个 goroutine 领取任务
       → 重校验版本 → 读取并解密 _player → 再次校验后 POST {HANEOKA_WORKER_URL}/v1/recommend
       → worker 使用 worker_threads 调用 team-engine.wasm（单任务上限 10 分钟，单次 HTTP 调用 180 秒）
       → 写回精简结果前再次比对快照与证明版本，失效则丢弃
```

- **启动与清理**：`ournotes-cloud` 启动时将遗留的 `queued`/`running` 任务收尾为 `failed`；后台维护循环每 10 分钟清理过期缓存，每小时按 `DECK_JOB_TTL` / `DECK_JOB_KEEP` 清理历史任务。
- **署名约束**：`worker` 返回中固定附带 `attribution: "Team-building algorithm from Haneoka — https://haneoka.org"`，透传至前端结果图与文本展示。

## 4. 上游路由、限速与熔断

- **`UPSTREAM_MODE`**：支持 `gateway`（只走 `moenotes-api`）、`openplatform`（只走开放平台）、`hybrid`（默认，网关优先 + 失败回退）。
- **回退策略**：仅对传输失败/超时、`429`、`500`、`502`、`503`、`504` 回退；`400`/`401`/`403`/`404` 不回退。
- **熔断器**：网关连续 `5` 次可重试失败后打开 `30s`，期间 `hybrid` 直接走开放平台并计入 `circuitSkips`；冷却期满后放行单个半开探针，成功即关闭。
- **客户端令牌桶**：`UPSTREAM_RPS`、`GATEWAY_RPS`、`OPEN_PLATFORM_RPS` 为每个上游提供独立令牌桶（burst 固定为 1），与信号量 `UPSTREAM_MAX_CONCURRENCY` 叠加，避免突发流量压垮单账号 1 req/s 网关。
- **榜线代理熔断**：`rankingclient` 对 `moenotes-ranking` 连续 3 次可重试失败后熔断 30 秒，超时显式映射为 `504 ranking_timeout`。

## 5. 存储与连接池

- **主库（`ournotes.db`）**：SQLite WAL 模式，包含 `bindings`、`save_imports`、`cache`、`deck_jobs` 四张表。文件模式下固定 **1 条写连接 + 4 条读连接**，避免 `database is locked`；`:memory:` 模式共用单连接池。`service.Store` 为接口抽象，未来切换 Postgres/Redis 时无需改动业务层。
- **榜线库（`ranking.db`）**：由 `moenotes-ranking` 独立持有，避免与主库争用单写锁。

## 6. 可观测性

- **健康探针**：`GET /healthz`（进程存活）、`GET /readyz`（SQLite `Ping`）。
- **状态摘要**：`GET /v1/status` / `GET /v1/admin/status` 暴露缓存命中、队列深度、上游请求/熔断计数。
- **Prometheus 指标**：
  - `ournotes-cloud`：`GET /metrics`（`CLOUD_ADMIN_KEY` 鉴权）输出缓存、上游、组卡、榜线代理与就绪指标。
  - `moenotes-ranking`：通过独立的 `RANKING_METRICS_ADDR` 暴露采样延迟、断档与写入计数。
  - 前端插件：可选在 `127.0.0.1:9469/metrics` 暴露本地渲染耗时与缓存指标。
