# HotaruBot-Backend 架构说明

本文档说明 HotaruBot 后端各组件的职责划分、前后端协作边界以及关键运行时不变量。

## 1. 组件与职责

| 组件 | 运行形态 | 核心职责 |
|---|---|---|
| `astrbot_plugin_bdon` | 独立仓库（AstrBot 插件） | 聊天指令解析、本地 MasterData 同步、视图组装与图片渲染；通过 HTTP 调用 `ournotes-cloud` |
| `ournotes-cloud` | 本仓库 `cmd/ournotes-cloud`（Go） | 对外 `/v1/*` API、两级缓存、`singleflight`、绑定与存档加密存储、有界组卡队列、上游路由 |
| `moenotes-ranking` | 本仓库 `cmd/moenotes-ranking`（Go） | 独立进程与独立 `ranking.db`，按 0.25 rps 采样榜线并对外提供 `events` / `line` / `history` API |
| `ournotes-deck-worker` | 本仓库 `worker/`（Node.js >= 22） | 持有 ournotes-deck WASM 组卡引擎与 `intl`/`jp` 数据集，通过 `worker_threads` 执行搜索（Compose 服务名沿用 `haneoka-worker`） |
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
   - 前端从 AstrBot 事件提取发送者信息：数值 QQ 发送者统一使用 `X-BDON-Platform: qq` + QQ 号，不受 AstrBot 适配器实例或 `get_self_id()` 在群聊/私聊间变化影响；非 QQ 数值发送者仍使用旧 `bot:<28位hex>` 命名空间。
   - `ournotes-cloud` 的 `bdonScope` 中间件强制校验范围头一致性：导入、库存等私有接口只接受 `private`；`save-access`、`progression` 与 `/v1/deck/*` 额外接受 `group`（群聊仍按发送者本人校验属主与快照，`progression` 仅用于发送者本人的资料卡、卡箱、歌曲奖励与角色页展示）。`X-BDON-Region` 不区分大小写并在进入业务层前归一化为小写。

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

- **默认缓存 TTL**：`profile` 10m、`event` 30s、`gacha` 1h、`announcement` 10m、`card` 24h、组卡目录 1h（仅 `metadataReady:true` 的目录；worker 元数据降级响应不缓存）。
- **L2 写入上限**：单条 payload 超过 8 MiB 不缓存；事务内清过期行后最多保留 4096 行、总 payload 256 MiB，超出按最旧行淘汰。
- **404 负缓存**：公开 `profile` 明确返回 404 时在内存独立 map 缓存 20 秒（最多 1024 条，不落盘），防止不存在的 ID 反复冲击上游。
- **缓存键归一化**：批量查询 `accountIds` 与榜线 `ranks` 在生成缓存键前均会排序去重，确保不同参数顺序共用同一缓存条目。
- **独立取消**：共享回源请求不绑定首个调用方的取消信号；单个等待者超时退出不会中断其他等待者，只有所有等待者都离开时才取消未启动发布的回源（单次回源总上限 4 分钟）。
- **优雅关闭**：`Cache.Close` 拒绝新回源与新清理请求、取消所有在途共享回源，并等待在途回源与已开始的 `PurgePrefix`/`PurgeExpired` 退出（含负缓存查询在关闭后的拒绝）；`Service.Close` 先停组卡队列并等待任务/共享操作退出，再关闭 `Cache`，最后调用方才关闭 SQLite。`moenotes-ranking` 关闭时取消所有请求上下文并在关闭数据库前等待在途 HTTP 处理器（最多 15 秒，超时只记录告警）。

### 3.2 实时榜线与榜线历史

系统同时保留两条榜线链路，互不替代：

```text
历史曲线链路：
moenotes-ranking 采样器 ──(默认 gateway，支持 openplatform/hybrid，默认 0.25 rps)──▶ ranking.db（变化样本 + 30m 心跳 + poll_log）
前端插件 → cloud /v1/ranking/*（L1/L2 缓存 + 熔断代理）──▶ moenotes-ranking /v1/events/.../line|history

实时兜底链路：
前端插件 → cloud /v1/event/{region}/{id}/ranking（30s 缓存）──▶ 上游 Router
```

歌曲分数榜 `/v1/music/{region}/{musicID}/ranking` 与公开激奏竞技场榜 `/v1/arena/{region}/{seasonID}/ranking/{rankingStart}/{rankingEnd}` 也经同一 upstream Router 与 `CacheTTLEvent` 缓存。它们透传上游 JSON；竞技场请求的 `bandId` 缺省和显式 `0` 分开处理。

个人激奏排行 `/v1/arena/{region}/{seasonID}/player/{profileID}?bandId=&window=` 是独立的公开查询路径：`internal/upstream` 的 `Haneoka` 客户端调用 Haneoka game-records 公开 API（`ARENA_LOOKUP_BASE`，默认 `https://haneoka.org`，置空关闭），先用 `search?profileId=` 定位当前乐队榜单行，再用 `ranking?start=` 读取附近窗口；`internal/service/arena_lookup.go` 严格校验响应并把行归一化为与公开 Arena 榜兼容的 `ranking` 条目。它不调用私有 `ArenaMyRank`、不读取存档、不需要游戏账号，也不使用游戏 upstream 的熔断/回退；结果按 `arena-player:<region>:<season>:<band>:<profile>:<window>` 缓存 `CacheTTLEvent`（默认 30s）。Haneoka 错误被映射为固定机器码（`arena_player_not_found`、`arena_lookup_disabled`、`arena_lookup_unavailable`、`arena_lookup_invalid_response` 等），不透传上游错误正文。

- `moenotes-ranking` 每次轮询都会写入 `ranking_poll_log`，`history.gaps` 只反映采样器断档，不受“档位点数未变化”的心跳影响。
- `line` 接口对缺失档位明确返回 `missing: true`（`score: null`），不拿相邻档位顶替；前端在遇到 `missing: true` 或历史服务不可用（502/503/504）时，会在 2 秒预算内调用一次实时快照接口补齐当前展示。

### 3.3 绑定、属主核验与存档生命周期

1. **公开书签（`bindings`）**：仅记录 `platform + sender + region ↔ profileId`。数值 QQ 发送者统一归并到 `platform='qq'`；schema v6 会把旧适配器哈希命名空间下的同 QQ 绑定/偏好合并去重到 `qq`，并在 `bindings.proof_platform` 保留旧 StarMoe 证明的 subject 平台，使已导入存档无需重新配对即可继续使用；重新配对成功后 `proof_platform` 切换到当前平台。同区同 `profileId` 幂等刷新公开元数据，保留绑定 ID、`generation` 与已有存档快照；同区不同 `profileId` 新建槽位（受 `MAX_BINDINGS_PER_REGION` 限制），不替换旧槽位。`slot_order` 在插入/解绑事务内重排为连续的 `1..N`，与用户槽位 `u1..uN` 保持一致；解绑主号时由剩余最小槽位递补，级联删除本地存档快照与旧组卡任务可见性，同时清理该发送者的配对票据/回执，但不撤销 Open Platform 授权。换绑需先删除旧绑定再新建，新绑定不复用旧快照并需重新导入存档。
2. **私聊配对与独立属主核验（`SaveOwnerVerifier`）**：`OWNER_VERIFIER_MODE=starmoe` 时，私聊 `POST /v1/binding-links` 在上一个票据仍为 `pending` 时按 `(platform, sender)` 施加最小发起间隔（`BINDING_LINK_COOLDOWN`，默认 30 秒；已完成的配对不阻塞下一次发起），间隔内返回 `429 binding_link_rate_limited` + `Retry-After` 且不请求上游、不替换现有票据/回执；成功后由云端的 `HMAC-SHA256(OPEN_PLATFORM_APP_KEY, clientID + "\0" + platform + "\0" + sender)` 生成聊天身份伪名 `subject`，向 StarMoe 申请 300 秒一次性票据与六位确认码，并返回 `/account?invite=<clientID>#bind=<ticket>`；云端只保存票据摘要、完成回执和发起时间戳。用户在 MoeNotes 登录自己的通行证，选择已上传的存档并输入确认码后，StarMoe 把 `app+subject` 与所选存档当前生命周期原子绑定。托管端每次查询状态时向 StarMoe 拉取结果，逐个核对公开资料、实时 `verify-owner` 证明与存档内 `_profileId`，再自动绑定并尝试加密导入；导入直接复用本次请求刚取得的 grant，不再重复调用 `verify-owner`；最多 5 个存档，各区服受 `MAX_BINDINGS_PER_REGION` 限制。确认码和票据不落日志，也不传递原始 QQ 发送者 ID。账号页手动 `saves:read` 授权不产生 `save_link_proofs`，不能建立聊天身份绑定。
   默认 `OWNER_VERIFIER_MODE=disabled` 时所有私有接口 fail-closed 返回 `503 owner_verifier_unavailable`；只开放公开功能。轮换 `OPEN_PLATFORM_APP_KEY` 会改变 `subject`，用户需要重新配对；授权撤销、持有人变更或删除重传使旧证明立即失效。`verify-owner` 返回 429 时映射为 `429 owner_verifier_rate_limited` + `Retry-After`，不伪装成核验服务不可用。`http` 模式只接受不超过 1 MiB 的 200 响应，超出按核验服务不可用处理。绑定/存档/组卡路径的依赖错误只向客户端返回固定安全文案，原始上游错误文本不进入响应。
3. **密文生命周期与版本化自动同步**：
   - 在事务外从 Open Platform 拉取 gzip 存档（上限 8 MiB）并在内存解压解析 `_player`（JSON 上限 32 MiB），校验存档内 `_profileId` 与核验账号一致，并校验解压后 JSON 的 SHA-256 与 `verify-owner` 返回的 `saveVersion` 一致（若核验来源提供版本）。
   - 使用 AES-256-GCM（`nonce || ciphertext+tag`）加密 `_player` 后按 `generation` 与预期 `snapshotVersion` 条件写入 `save_imports`，同时记录来源版本 `source_version` / `source_uploaded_at`；派生的 `summary_json` 也使用同一密钥加密存储（`enc:v1:` 前缀），启动时在单事务内按批（每批 128 行）迁移历史明文摘要行。
   - `verify-owner` 每次私有访问都会返回当前存档版本；与快照的来源版本不一致时标记 stale。`save-access` 只报告 `stale`，`inventory` / `progression(autoImport=1)` / 组卡创建会自动通过 singleflight 重新下载、校验、加密并 CAS 更新快照；读取路径拒绝 stale 快照，旧版本上创建的组卡任务也会失效。版本未变化时不重复下载（与 Haruki Toolbox 的 `upload_time` 条件刷新思路一致）。
   - **原始明文永不落盘、不写日志、不进共享缓存**；进度查询或组卡计算仅在内存中临时解密，且响应全部携带 `Cache-Control: no-store`。
   - **资源边界**：存档 gzip 与 Open Platform 下载上限 8 MiB，解压 JSON 上限 32 MiB；解码前先扫描原始字节校验字符串长度（1 MiB）与未闭合字符串，再做 token 流结构校验（深度 48、节点 100 万、数组 10 万项、对象 4096 字段、字符串 1 MiB、数字 128 字节），根节点必须是 JSON 对象（`null`/数组拒绝）。加密前重新序列化 `_player` 时关闭 HTML 转义并校验序列化结果仍不超过 32 MiB（组卡请求上限 33 MiB），避免转义膨胀导致落盘密文之后无法读取；下载/解密/解码/加密封存共用 8 槽全局信号量，导入 singleflight 上限 90 秒。

### 3.4 异步组卡队列与 `ournotes-deck-worker`

```text
前端 POST /v1/deck/jobs
  → 校验私聊/群聊组卡作用域、属主核验与快照存在性（不读 BLOB）
  → 检查单发送者运行中/排队中任务上限 DECK_MAX_PENDING_PER_USER（满则返回 429 deck_user_limit）
  → 条件写入 deck_jobs，固定当前 generation / snapshotVersion / proofVersion
  → 推入有界通道 deckQueue（容量 DECK_QUEUE_SIZE，满则标记 failed 并返回 429 deck_queue_full）
  → 后台 DECK_MAX_CONCURRENT 个 goroutine 领取任务
       → 重校验版本 → 读取并解密 _player → 再次校验后 POST {HANEOKA_WORKER_URL}/v1/recommend（变量名兼容保留）
       → worker 使用 worker_threads 调用 ournotes-deck WASM（cloud 单任务总预算 10 分钟；worker 搜索 timeLimitMs 上限 120 秒，另有默认 15 秒硬终止宽限；cloud 单次 HTTP 调用超时 180 秒）
       → 写回精简结果前再次比对快照与证明版本，失效则丢弃
```

- **启动与清理**：`ournotes-cloud` 启动时将遗留的 `queued`/`running` 任务收尾为 `failed`，若该更新失败则启动报错退出而不是带着未知状态运行；后台维护循环每 10 分钟清理过期缓存与过期配对票据/回执，每小时清理超过 `DECK_JOB_TTL` 的终态任务并按每绑定最多保留 `DECK_JOB_KEEP` 条封顶；解绑时同一事务删除该绑定的 `deck_jobs`，全部绑定解绑后清理 `user_preferences`。
- **作用域**：组卡请求可由私聊或群聊（`X-BDON-Audience: group`）发起；群聊结果由插件发到群内。导入与库存仍仅限私聊；`save-access`、`progression`（供发送者本人资料卡、卡箱、歌曲奖励与角色页展示，插件群聊只读现有快照）与组卡支持私聊或群聊，群聊仍按发送者本人校验属主与快照。
- **引擎与署名**：worker 从 `OURNOTES_DECK_RUNTIME_URL`（默认 `https://bdon.moe/ournotes-deck-engine/runtime.json`）下载并校验 StarMoe-org/ournotes-deck WASM（固定 commit 见 `worker/src/engine-pin.mjs`），返回中固定附带 `attribution: "Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck"` 与 `engine` 元数据，透传至前端结果图与文本展示。

## 4. 上游路由、限速与熔断

- **`UPSTREAM_MODE`**：支持 `gateway`（只走 `moenotes-api`）、`openplatform`（只走开放平台）、`hybrid`（默认，网关优先 + 失败回退）。
- **回退策略**：仅对传输失败/超时、`429`、`500`、`502`、`503`、`504` 回退；`400`/`401`/`403`/`404` 不回退。
- **熔断器**：网关连续 `5` 次可重试失败后打开 `30s`，期间 `hybrid` 直接走开放平台并计入 `circuitSkips`；冷却期满后放行单个半开探针，成功即关闭。
- **客户端令牌桶**：`UPSTREAM_RPS`、`GATEWAY_RPS`、`OPEN_PLATFORM_RPS` 为每个上游提供独立令牌桶（burst 固定为 1），与信号量 `UPSTREAM_MAX_CONCURRENCY` 叠加，避免突发流量压垮单账号 1 req/s 网关。
- **Haneoka 个人激奏查询**：公开 Haneoka 客户端同样使用 `UPSTREAM_MAX_CONCURRENCY` 信号量与 `UPSTREAM_RPS` 可选令牌桶，避免不同 `profileId`/`window` 的缓存未命中并发打满第三方 API。
- **榜线代理熔断与错误净化**：`rankingclient` 对 `moenotes-ranking` 连续 3 次可重试失败后熔断 30 秒；超时显式映射为 `504 ranking_timeout`，空 2xx 响应为 `502 invalid_response`，503 `database_unavailable` 为 `503 ranking_unavailable`，其他 5xx/401/403/传输失败为 `502 ranking_upstream`；400/404/429 只保留白名单机器码并使用固定安全文案，不透传上游原始错误文本。

## 5. 存储与连接池

- **主库（`ournotes.db`）**：SQLite WAL 模式，包含 `bindings`、`save_imports`、`cache`、`deck_jobs`、`binding_links`、`user_preferences` 等表。文件模式下固定 **1 条写连接 + 4 条读连接**，避免 `database is locked`；`:memory:` 模式共用单连接池。`service.Store` 为接口抽象，未来切换 Postgres/Redis 时无需改动业务层。
- **榜线库（`ranking.db`）**：由 `moenotes-ranking` 独立持有，避免与主库争用单写锁；`ournotes.db` 的 `PRAGMA user_version` 高于二进制支持的 6 时拒绝启动。

## 6. 可观测性

- **HTTP 边界**：`ournotes-cloud` 与 `moenotes-ranking` 的 API server 均设置 `ReadHeaderTimeout`、`ReadTimeout`、`WriteTimeout`、`IdleTimeout` 与 `MaxHeaderBytes=64 KiB`；JSON 请求体由 `http.MaxBytesReader` 限制（cloud 普通请求 1 MiB、绑定配对 1 KiB，ranking 1 MiB）。
- **健康探针**：`GET /healthz`（进程存活）、`GET /readyz`（SQLite `Ping`）。
- **状态摘要**：`GET /v1/status` / `GET /v1/admin/status` 暴露缓存命中、队列深度、上游请求/熔断计数。
- **Prometheus 指标**：
  - `ournotes-cloud`：`GET /metrics`（`CLOUD_ADMIN_KEY` 鉴权）输出缓存、上游、组卡、榜线代理与就绪指标。
  - `moenotes-ranking`：通过独立的 `RANKING_METRICS_ADDR` 暴露采样延迟、断档与写入计数。
  - 前端插件：可选在 `127.0.0.1:9469/metrics` 暴露本地渲染耗时与缓存指标。
