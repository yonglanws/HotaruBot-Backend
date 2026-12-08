# 榜线服务（`moenotes-ranking`）设计

> **状态**：P0 核心已落地（2026-12-09）：`cmd/moenotes-ranking` + `internal/ranking` 提供
> 5 张 P0 表、采样器与 `events`/`line`/`history`/`health` API（含 `admin/events/import`、
> `admin/tiers`、`admin/sampling`）；cloud 代理（§6.1）也已落地（X-02）。预测、订阅、
> 回测、Prometheus 指标仍是设计稿（P1/P2）。实现与本文的差异集中在 §8.1 末尾的
> “P0 落地差异”。
>
> **证据约定**：【事实】= 本次读到的代码/文档/数据；【推断】= 由现状推导、未实测；【建议】= 设计选择。JSON 里的数字均为**格式示例**；环境变量、DDL 默认值与标“建议默认值”的数字是设计参数，不是生产数据。
>
> **路径约定**：本文引用的“现有路径”均已核对存在；标 **【规划】** 的包、文件、表、端点
> 在 P0 中已按 §8.1 落地一部分，尚未落地的仍按本文新建。密钥只写环境变量名，不写值。
>
> **与现有 cloud 的关系**：cloud 的 `GET /v1/event/{region}/{eventId}/ranking` 继续保留，作为实时榜线的降级路径；`moenotes-ranking` 只新增“历史 + 预测 + 订阅”，不替换它。

---

## 1. 目标与非目标

### 1.1 目标

1. **当前线可查**：给定区服、活动、档位，返回最近一次采样的点数、1 小时增量、时速、采样时间与新鲜度。
2. **历史可回看**：按活动/档位返回从活动开始到现在的曲线，支持 5 分钟、1 小时、1 天粒度；缺口可见，不做静默插值。
3. **结活线可预测**：用“近期速度衰减 + 历史同进度曲线”给 p10/p50/p90 区间、置信度、预测时间；结束前 1 小时停止预测。
4. **订阅可提醒**：档线越过阈值、预测发布、临近结束三类提醒；群订阅与私聊订阅都支持。
5. **采样与查询解耦**：采样器直接打 `moenotes-api`，不经过 cloud 的 30 秒缓存；采样预算独立限速，不能挤占用户查询。
6. **可独立部署、可迁移**：单二进制 + SQLite 起步；同一套 Store 接口可换 Postgres/TimescaleDB。

### 1.2 非目标

| 非目标 | 原因 |
|---|---|
| 全玩家搜索、玩家轨迹、查房/查水表 | 需要存储玩家 ID/名字与更密的采样，隐私与预算成本都高；P2 再评估 |
| 秒级实时榜线 | 游戏账号约 1 req/s 共享（`deploy/moenotes-api/config.example.toml:13`、`docs/architecture.md:113-122`），15 秒已是最后冲刺期的上限 |
| 聚合 33kit/Moesekai/SekaRun 等外部预测源 | 这些是 PJSK 数据源，邦多利是否有对应源**未验证**（`docs/comparison-haruki.md:671`）；P0/P1 只做本地模型 |
| 替代 cloud 的实时榜线端点 | 现有插件与用户已经依赖 `GET /v1/event/{region}/{eventId}/ranking`；新服务只做增量 |
| 多租户 SaaS | 单 bot、单部署；订阅按 `platform/platformUserId/groupId` 隔离即可 |
| 默认存储玩家名/ID | 档线只需要点数；默认丢弃 `profile` 字段，避免把公开榜变成玩家数据库 |

### 1.3 用户故事

| # | 场景 | 期望行为 |
|---|---|---|
| US-1 | 玩家在群里发 `查线 42 1,10,100` | 1 秒内返回当前档线图；图中显示点数、1h 增量、时速、采样时间；服务不可用时自动退回实时榜线文本 |
| US-2 | 玩家发 `榜线历史 42 100 1h` | 返回 T100 从活动开始到现在的曲线；缺口标灰；超过 5000 点自动降采样并提示 |
| US-3 | 玩家发 `预测线 42 100` | 返回当前值、p50、p10–p90、置信度、预测时间；图片底部固定“仅供参考”；距结束不足 1 小时时明确拒绝 |
| US-4 | 玩家发 `榜线订阅 42 100 超过 5000000` | T100 首次达到 500 万时，在发起订阅的群/私聊提醒一次；`取消榜线订阅` 可取消 |
| US-5 | 运维看 `/v1/health` 与 `/metrics` | 能看到采样延迟、失败率、缺口、预测拒绝原因；gateway 挂掉时历史仍可读，标注 `stale` |
| US-6 | 插件作者接新指令 | 只调 cloud 的 `/v1/ranking/*`，不直连 ranking；cloud 负责鉴权、缓存、错误码归一 |

### 1.4 现状与差距【事实】

| 能力 | 现状 | 证据 |
|---|---|---|
| 实时榜线 | 有；`GET /v1/event/{region}/{eventID}/ranking?ranks=`，原样透传上游 JSON，默认 TTL 30 秒 | `internal/httpapi/server.go:36`、`internal/httpapi/handlers.go:100-117`、`internal/service/query.go:126-153`、`internal/config/config.go:81`、`docs/api.md:59-62` |
| 榜线缓存键 | `event:<region>:<eventID>:<ranks 逗号串>`；`ranks` **未排序**，`[10,1,100]` 与 `[1,10,100]` 会各打一次上游 | `internal/service/query.go:145`；对照 `/v1/profiles` 的 `sort.Strings`：`internal/service/query.go:81-82` |
| 历史 | 无；SQLite 只有 `bindings`/`save_imports`/`cache`/`deck_jobs` 四张表 | `internal/store/store.go:92-138` |
| 预测 | 无 | `README.md:153`、`docs/architecture.md:186-190` |
| 事件日历 | cloud 无活动列表端点；插件侧有 MasterData `MasterEvent` | 插件 `bdon/models.py:1520-1524`；样例 `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/tests/.data/masterdata/hk-tw-mo/MasterEvent.json` |
| 订阅 | 无 | `README.md:153`；`docs/comparison-haruki.md:75` 也确认 Haruki 没有活动/榜线订阅 |
| 指标 | cloud 有 `/v1/status`，本次未发现 Prometheus 导出 | `internal/service/service.go:102-175`、`docs/comparison-haruki.md:196` |
| 插件输出 | 只取前 20 条，纯文本「#名次 名字 点数」 | 插件 `main.py:2674-2689`、`main.py:2703-2717` |

**结论**：这不是“再加一个查询参数”能解决的差距。要做的是一条新的数据链路：采样器 → 存储 → 聚合/预测 → API → cloud 代理 → 插件渲染/订阅。

---

## 2. 数据源与采集

### 2.1 唯一数据源：现有 ranking 端点

采样器不发明新的游戏接口，只调用 cloud 已经在用的同一个上游：

| 路径 | 用途 | 证据 |
|---|---|---|
| `GET {MOENOTES_API_BASE}/v1/{region}/event/{eventID}/ranking/{ranks}` | 自建网关 | `internal/upstream/gateway.go:36-39` |
| `GET {OPEN_PLATFORM_BASE}/moenotes/{region}/event/{eventID}/ranking/{ranks}` | 开放平台兜底 | `internal/upstream/openplatform.go:40-43` |
| `GET /v1/event/{region}/{eventID}/ranking?ranks=` | cloud 对插件的公开契约 | `internal/httpapi/server.go:36`、`docs/api.md:59-62` |

**【建议】采样器只走 gateway，不走开放平台。** 理由：

- 开放平台配额默认 30/min、1000/day（`docs/deployment.md:60`），它是用户查询的兜底，不能被采样器消耗。
- 采样器与 cloud 共用同一个游戏账号的 1 req/s 预算（`deploy/moenotes-api/config.example.toml:13`），但采样器**不经过 cloud**，避免 cloud 的 30 秒 TTL 把采样粒度压平（`internal/config/config.go:81`）。如果运维给采样器单独配一个游戏账号，预算可以独立；P0 默认共享，按 0.25 rps 留余量。
- gateway 失败时采样暂停并记录缺口；用户查询仍由 cloud 的 hybrid 路由兜底（`internal/upstream/router.go:97-127`）。两者职责分开。

**复用现有代码**：`internal/upstream` 与 `moenotes-ranking` 在同一个 Go module（`go.mod:1-3`），可以直接复用：

```go
// 【规划】internal/ranking/collector/gateway.go
gw := upstream.NewGateway(cfg.GatewayBase, cfg.GatewayKey, 10, 1)
raw, err := gw.EventRanking(ctx, region, eventID, ranks)
```

`upstream.NewGateway` 已经处理 Bearer、超时、并发信号量、错误分类与 `Retry-After`（`internal/upstream/httpclient.go:31-120`）；`upstream.IsRetryable` 可判断是否重试（`internal/upstream/upstream.go:33-47`）。采样器只需要在外面加自己的令牌桶和解析逻辑。

### 2.2 响应解析

现有契约只保证 `ranking` 数组（`docs/api.md:61`），插件按以下字段读取（`main.py:2703-2717`）：

```json
{"ranking":[{"rank":1,"point":123456,"profile":{"name":"…"}}]}
```

采样器只取 `rank` 与 `point`：

- `rank` 必须是正整数；`point` 先按 `json.Number` 解析，整数直接用；若上游返回小数，四舍五入到整数并在 `ranking_samples.anomaly` 写 `rounded_point`。不静默截断。
- `profile` **默认丢弃**。如果未来要做玩家轨迹，再通过显式开关 `RANKING_STORE_PLAYER=true` 打开，并单独评估隐私。
- 响应里多出来的档位：只存返回的档位；请求了但没返回的档位记为 `missing`，**绝不拿相邻档位顶替**。moebot 的 `nearestRanking` 会把不存在的档位映射到最近一条；据 `notes/moebot-sekai.md:222-224` 记录的只读探测，`churn` 只有 TOP100 时 200+ 档会重复 #100（原实现 `moebot-sekai/internal/plugins/moesekai/commands/ranking.go:636-647`）；我们明确不这样做。

### 2.3 档位选择

**固定档位梯子**，每个区服一份，采样时一次请求带回所有档位：

| 区段 | 档位 | 数量 |
|---|---|---|
| 头部 | 1,2,3,4,5,6,7,8,9,10 | 10 |
| 次头部 | 20,30,40,50 | 4 |
| 百位 | 100,200,300,400,500 | 5 |
| 千位 | 1000,1500,2000,2500,3000,4000,5000 | 7 |
| 万位 | 10000,20000,30000,40000,50000,100000 | 6 |
| 尾部 | 200000,300000 | 2 |
| **合计** | | **34** |

理由：

1. **一次请求**：上游按 `ranks` 列表返回，34 档和 3 档都是一次 HTTP 请求；cloud 现有校验允许最多 100 个（`internal/service/query.go:137-139`），34 在契约内。
2. **头部密集**：1–10 全采，领奖台变化最有信息量，且不增加请求数。
3. **覆盖常见档位**：与 Haruki 的总榜常用档位基本对齐（`notes/haruki-cloud.md:453-457`），并补上 moebot 默认档位缺失的 200000/300000（`notes/moebot-sekai.md:400-409` 把这一点列为应规避项）。
4. **固定不随用户变**：不同用户请求不同档位会导致缓存分裂、曲线不可比；档位梯子是运维配置，不是请求参数。

**【建议】默认值**：`RANKING_TIERS=1,2,3,4,5,6,7,8,9,10,20,30,40,50,100,200,300,400,500,1000,1500,2000,2500,3000,4000,5000,10000,20000,30000,40000,50000,100000,200000,300000`。允许按区服覆盖（`ranking_tiers` 表），但**不要按用户请求动态改梯子**。

### 2.4 事件窗口与活动日历

采样器必须知道“什么时候采、什么时候停”。事件窗口来自 `ranking_events` 表，不靠猜。

**字段映射**（MasterEvent 样例已核对）：

| MasterEvent 字段 | `ranking_events` 字段 | 说明 |
|---|---|---|
| `_id` | `event_id` | 活动 ID |
| `_startAt` | `start_at` | 样例格式 `2026/09/30 18:00:00`；导入方必须转成 Unix 秒 |
| `_endAt` | `end_at` | 榜线结算时间 |
| `_displayEndAt` | `display_end_at` | 结果展示结束；只用于展示，不用于采样 |
| `_eventType` | `event_type` | 活动类型；历史相似度用 |
| `_isRankingDisabled` | `ranking_enabled` | 取反；样例活动 1 的 `_isRankingDisabled=true`，即 `ranking_enabled=false`，**不能默认所有活动都有榜** |
| `_nameTextId` | — | 是文案 ID，不是显示名；服务不解析 |

样例：`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/tests/.data/masterdata/hk-tw-mo/MasterEvent.json` 第一条 `_id=1`、`_startAt="2026/09/30 18:00:00"`、`_endAt="2026/10/08 20:59:59"`、`_isRankingDisabled=true`。插件已经把 `_isRankingDisabled` 取反映射成 `Event.ranking_score`（插件 `bdon/models.py:3205`），并且 `Event` 自带 `start_dt`/`end_dt`/`display_end_dt`/`name`/`event_type`（插件 `bdon/models.py:743-786`）。

**【建议】事件日历由插件同步，不由 ranking 解析时间字符串。** 插件已经按区服时区解析了 `Event.start_dt`/`end_dt`（区服时区见 `bdon/constants.py:101-138`），它把 Unix 秒 POST 给 cloud，cloud 再转给 ranking：

```text
插件（管理员） 同步榜线活动
  → POST /v1/ranking/events/sync            （cloud，CLOUD_API_KEY）
  → POST /v1/admin/events/import            （ranking，RANKING_ADMIN_KEY）
```

> `/v1/ranking/events/sync` 是 **cloud-only** 路由：cloud 显式调用 ranking 的 `/v1/admin/events/import`，不是把 `/v1/ranking/` 前缀简单去掉；见 §6.1 的显式映射。

请求体：

```json
{
  "region": "tw",
  "source": "plugin-masterdata",
  "events": [
    {
      "eventId": 42,
      "name": "…",
      "eventType": 1,
      "startAt": 1790000000,
      "endAt": 1790600000,
      "displayEndAt": 1790800000,
      "rankingEnabled": true
    }
  ]
}
```

这样做的三个好处：

- 时区只在一个地方处理（插件已有区服时区表），ranking 不猜。
- 活动名由插件填；`MasterEvent._nameTextId` 不是显示名，ranking 不解析文案表。
- `rankingEnabled=false` 的活动直接跳过采样，避免为“无榜活动”制造空曲线。

**采样窗口**：`now >= start_at - 60s` 才开始，`now <= end_at + 120s` 停止；停止前补一次 final 样本，之后只读历史。`display_end_at` 不参与采样。

**没有 `start_dt`/`end_dt` 的活动**：不导入。`ranking_events.start_at`/`end_at` 是 `NOT NULL`，必须填真实 Unix 秒；没有 `end_at` 就无法判断采样窗口和预测目标，也不要用 0 当哨兵参与计算。

**没有事件行时**：不自动采样。管理员可以用 `POST /v1/admin/sampling/{region}/{eventID}` 手动启动；`line`/`history` 仍可按 eventID 查询已有样本，但 `predict` 拒绝（没有 `end_at` 就没有目标时间）。

### 2.5 轮询预算

**事实**：

- `moenotes-api` 单账号 `minimum_interval_ms=1000`、`queue_capacity=32`、`timeout_seconds=10`（`deploy/moenotes-api/config.example.toml:12-14`）。
- cloud 的 `Gateway`/`OpenPlatform` 构造时 `requestsPerSecond` 都传 `0`，limiter 实际为 nil（`internal/upstream/gateway.go:18`、`internal/upstream/openplatform.go:18`、`internal/upstream/httpclient.go:31-37`）。也就是说，cloud 目前没有客户端限速；每个上游客户端的并发上限由 `UPSTREAM_MAX_CONCURRENCY` 控制，默认 8、可配置（`internal/config/config.go:79`、`deploy/.env.example:13`、`internal/bootstrap/app.go:45-46`），实际值以部署配置为准。
- 因此采样器**必须自带限速**，不能依赖 cloud。

**【建议】参数**：

| 参数 | 默认值 | 作用 |
|---|---|---|
| `RANKING_MAX_RPS` | `0.25` | 全局令牌桶，采样器最多 1 请求/4 秒；给用户查询留约 75% 的 1 req/s |
| `RANKING_SAMPLE_WORKERS` | `2` | 并发 HTTP 调用数；gateway 本身串行，2 只是为了避免一个慢请求阻塞所有区服 |
| `RANKING_TIMEOUT` | `10s` | 与 `moenotes-api` 的 `timeout_seconds` 对齐 |
| `RANKING_RETRY_MAX` | `3` | 单次采样最多重试 3 次，指数退避 |

**预算表**（一次请求带回 34 档，所以“区服数 × 频率”就是 RPS）：

| 活跃区服数 | 常规 60s | 冲刺 30s | 最后 30 分钟 15s |
|---|---|---|---|
| 1 | 0.017 | 0.033 | 0.067 |
| 2 | 0.033 | 0.067 | 0.133 |
| 4 | 0.067 | 0.133 | 0.267（超过 0.25，令牌桶会跳过少量轮次） |

**重试规则**：

- 只对 `upstream.IsRetryable(err)` 为真的错误重试（transport、timeout、429、5xx）；400/401/403/404 不重试（`internal/upstream/upstream.go:33-47`）。
- 429 优先遵守 `Retry-After`（`internal/upstream/httpclient.go:101-120`）；没有 `Retry-After` 时用 60 秒。
- 重试不改变 `sampled_at` 的语义：成功的那次才写样本；失败不写假数据。

### 2.6 采样频率自适应

频率由“距结束时间”和“最近是否还在变化”共同决定：

```text
T = end_at - now

if T <= 30m:            interval = 15s
else if T <= 2h:        interval = 30s
else if T <= 6h:        interval = 60s
else if no_change >= 10: interval = min(300s, 60s × 2^floor(no_change/10))
else:                   interval = 60s

interval = clamp(interval, RANKING_MIN_INTERVAL=10s, RANKING_MAX_INTERVAL=300s)
interval = interval * jitter(0.9..1.1)
```

- `no_change`：连续多少次成功采样中**所有档位都没变化**；任意档位变化就清零。
- 最后 6 小时不允许“无变化退避”把间隔拉到 60 秒以上；冲刺期以时间相位为准。
- 每个区服启动时加 `regionIndex * 3s` 的相位偏移，避免 4 个区服同一秒打 gateway。
- 频率变化只改间隔，**不改档位梯子**；否则曲线不可比。

### 2.7 缺口处理

**原则：不补假数据，不静默插值，不让缺口变成 0。**

| 情况 | 行为 |
|---|---|
| 单次请求失败 | `consecutive_failures++`；`next_due = now + min(300s, 5s × 2^(failures-1))`；不写样本 |
| 连续失败 ≥ 3 | `/v1/health` 标记该 event `degraded`；`line` 返回 `stale:true`；`predict` 拒绝（`reason:"stale_data"`） |
| 请求成功但某档位缺失 | 该档位本次不写样本；`line` 返回 `missing:true`；不拿邻居顶替 |
| 两次成功 poll 间隔 > 3×interval | `history` 在 `gaps` 里返回 `{from,to}`（来自 `ranking_poll_log`）；`coverage` 下降 |
| 最近成功 poll 超过 3×interval | `stale=true`；`staleSeconds=now-last_success_at` |
| 分数回退（例如换人/封禁导致第 N 名分数变低） | **保留原始样本**，`anomaly="score_drop"`；预测的稳健拟合会降权，但不改写历史 |

`stale` 的定义：

```text
stale = (now - last_success_at) > max(3 × interval, 180s)
```

**`coverage`/`gaps` 只看成功 poll，不看档位行间距。** 不变档位只有每 30 分钟一条心跳，不会被误判为缺口；一次 poll 成功就说明采样器活着。来源是 `ranking_poll_log`，见 §4.5。

**预测的缺口门槛**：

- 最近 10 分钟没有成功 poll → 拒绝预测。
- 最近 6 小时 `coverage < 0.8` → 拒绝预测。
- 最近一次速度窗口内有效点对少于 3 对 → 先退化为“窗口内最早/最晚两点”的斜率；连两点都不可用则 `recentAvailable=false`，只用历史曲线；历史也不可用则拒绝预测（`insufficient_data`）。

### 2.8 保留策略

| 数据 | 表 | 保留 | 理由 |
|---|---|---|---|
| 原始样本 | `ranking_samples` | 60 天 | 覆盖一个 14 天活动 + 一个多月的复盘；再长用小时汇总 |
| 采样日志 | `ranking_poll_log` | 60 天（`RANKING_RETENTION_POLL_LOG`） | 计算 `coverage`/`gaps`；每次 poll 一行，体量小 |
| 小时汇总 | `ranking_tier_hourly` | 400 天 | 跨年相似活动匹配、长期曲线 |
| 日汇总 | `ranking_tier_daily` | 永久 | 体量极小，留作长期档案 |
| 预测记录 | `ranking_predictions` | 400 天 | 回测、展示“历史预测” |
| 回测结果 | `ranking_backtests` | 400 天 | 模型验收 |
| 通知 | `ranking_notifications` | 30 天 | 投递窗口 24 小时；30 天保留用于审计/排障，过期不投递 |
| 订阅 | `ranking_subscriptions` | 直到用户删除 | 用户资产 |

**容量估算【推断】**（假设 34 档、只写变化 + 每 30 分钟心跳）：

- 头部 10 档约每 2 分钟变一次：10 × 30 = 300 行/小时。
- 其余 24 档约每 10 分钟变一次：24 × 6 = 144 行/小时。
- 心跳：34 × 2 = 68 行/小时。
- 合计约 512 行/小时 ≈ 12,288 行/天；14 天活动约 17.2 万行；按每行含索引约 100 B 估算 ≈ **17 MB/活动**。
- 原始样本：单期 14 天约 17.2 万行 ≈ **17 MB/期**；60 天保留期内若有多期活动，按 4 期累计约 68 MB（上界按 **74 MB** 计）。
- 采样日志 `ranking_poll_log`：1 行/分钟 × 14 天采样窗口 ≈ 2.0 万行/活动，按 100 B ≈ **2 MB/活动**（活动在 `end_at + 120s` 停止采样，不能按 60 天保留期算采样行数）。
- 按“raw 60 天上界 74 MB + 单期 poll log 2 MB”≈ **76 MB/活动**；4 个区服各 1 个活跃活动 ≈ **304 MB**；8 个 ≈ **608 MB**。如果只算单期 raw（约 17 MB），raw+poll 约 19 MB。
- 小时汇总 34 × 24 × 400 ≈ 32.6 万行/活动；每行只有 5 个 score/samples 整数加时间与主键，按约 80 B/行估算 ≈ **26 MB**（若按 100 B 则 ≈33 MB）；日汇总可忽略。

如果头部变化更频繁（每 1 分钟），上限约 30 MB/活动（14 天），60 天约 130 MB；仍可接受，但需要每周 `PRAGMA wal_checkpoint(TRUNCATE)`、每月 `VACUUM`（或 `VACUUM INTO` 备份后重建）。

### 2.9 采样器状态机（伪代码）

调度器每 5 分钟重扫 `ranking_events`：未来活动在 `start_at - 60s` 入队；已结束活动在 `end_at + 120s` 写 final 后出队。单实例一个调度循环 + 2 个 HTTP worker，避免每活动一个 goroutine 导致预算失控。

```go
for {
    ev := nextDueEvent(now)          // ranking_events + ranking_sampler_state
    if ev == nil { sleep(1s); continue }

    if !limiter.Allow() { reschedule(ev, +interval); continue } // 不阻塞，跳过本轮

    start := time.Now()
    raw, err := gateway.EventRanking(ctx, ev.Region, ev.EventID, tiers)
    if err != nil {
        insertPollLog(ev, "error", time.Since(start), len(tiers), 0, errCode(err), interval) // coverage/gaps 的唯一来源
        onFailure(ev, err)           // backoff, metrics, no fake sample
        continue
    }

    points, parseErr := parseRanking(raw) // rank -> point; discard profile
    if parseErr != nil {
        insertPollLog(ev, "error", time.Since(start), len(tiers), 0, "parse", interval)
        onFailure(ev, parseErr)
        continue
    }
    insertPollLog(ev, "ok", time.Since(start), len(tiers), len(points), "", interval)
    changed := diffAndInsert(ev, points) // change-only + 30m heartbeat
    updateSamplerState(ev, success, changed)
    if dueRollup(now) { rollupHour(ev) } // 每 5 分钟一次，见 §7.5
    maybePredict(ev)                 // if enabled and due
    maybeNotify(ev)                  // subscriptions
}
```

---

## 3. 存储 schema

### 3.1 SQLite 形态（起步）

单文件 `ranking.db`，WAL，单写连接 + 4 读连接，沿用 cloud 的 `store.Open` 模式（`internal/store/store.go:39-57`）：

```sql
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
PRAGMA busy_timeout=5000;
PRAGMA foreign_keys=ON;

CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);

-- 活动日历：由插件同步，时间一律 Unix 秒（UTC）
-- start_at/end_at 必须是真实 Unix 秒；无日期的活动不导入（见 §2.4）
CREATE TABLE IF NOT EXISTS ranking_events (
  region         TEXT    NOT NULL,
  event_id       INTEGER NOT NULL,
  name           TEXT    NOT NULL DEFAULT '',
  event_type     INTEGER NOT NULL DEFAULT 0,
  start_at       INTEGER NOT NULL,
  end_at         INTEGER NOT NULL,
  display_end_at INTEGER NOT NULL DEFAULT 0,
  ranking_enabled INTEGER NOT NULL DEFAULT 1,
  source         TEXT    NOT NULL DEFAULT 'plugin-masterdata',
  updated_at     INTEGER NOT NULL,
  PRIMARY KEY (region, event_id),
  CHECK (start_at > 0 AND end_at > start_at)
);
CREATE INDEX IF NOT EXISTS ranking_events_window
  ON ranking_events(region, end_at);

-- 每区服的档位梯子；默认 34 档，可覆盖
CREATE TABLE IF NOT EXISTS ranking_tiers (
  region  TEXT    NOT NULL,
  rank    INTEGER NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  PRIMARY KEY (region, rank)
);

-- 原始样本：只存 rank/point，不存玩家名/ID
CREATE TABLE IF NOT EXISTS ranking_samples (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  region     TEXT    NOT NULL,
  event_id   INTEGER NOT NULL,
  rank       INTEGER NOT NULL,
  score      INTEGER NOT NULL,
  sampled_at INTEGER NOT NULL,
  source     TEXT    NOT NULL DEFAULT 'gateway', -- gateway | heartbeat | manual | final
  anomaly    TEXT    NOT NULL DEFAULT ''         -- rounded_point | score_drop | ...
);
CREATE UNIQUE INDEX IF NOT EXISTS ranking_samples_key
  ON ranking_samples(region, event_id, rank, sampled_at);
CREATE INDEX IF NOT EXISTS ranking_samples_rank_time
  ON ranking_samples(region, event_id, rank, sampled_at DESC);

-- 小时汇总：图表与历史相似度都读它
CREATE TABLE IF NOT EXISTS ranking_tier_hourly (
  region      TEXT    NOT NULL,
  event_id    INTEGER NOT NULL,
  rank        INTEGER NOT NULL,
  hour_ts     INTEGER NOT NULL,
  score_first INTEGER NOT NULL,
  score_last  INTEGER NOT NULL,
  score_min   INTEGER NOT NULL,
  score_max   INTEGER NOT NULL,
  samples     INTEGER NOT NULL,
  PRIMARY KEY (region, event_id, rank, hour_ts)
);

-- 日汇总：长期档案
CREATE TABLE IF NOT EXISTS ranking_tier_daily (
  region      TEXT    NOT NULL,
  event_id    INTEGER NOT NULL,
  rank        INTEGER NOT NULL,
  day_ts      INTEGER NOT NULL,
  score_first INTEGER NOT NULL,
  score_last  INTEGER NOT NULL,
  score_min   INTEGER NOT NULL,
  score_max   INTEGER NOT NULL,
  samples     INTEGER NOT NULL,
  PRIMARY KEY (region, event_id, rank, day_ts)
);

-- 采样器状态：重启恢复、健康检查、当前状态（缺口由 ranking_poll_log 计算）
CREATE TABLE IF NOT EXISTS ranking_sampler_state (
  region               TEXT    NOT NULL,
  event_id             INTEGER NOT NULL,
  last_attempt_at      INTEGER NOT NULL DEFAULT 0,
  last_success_at      INTEGER NOT NULL DEFAULT 0,
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  next_due_at          INTEGER NOT NULL DEFAULT 0,
  interval_seconds     INTEGER NOT NULL DEFAULT 60,
  last_error           TEXT    NOT NULL DEFAULT '',
  PRIMARY KEY (region, event_id)
);

-- 采样日志：每次 poll 一行；coverage/gaps 的唯一来源
CREATE TABLE IF NOT EXISTS ranking_poll_log (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  region           TEXT    NOT NULL,
  event_id         INTEGER NOT NULL,
  polled_at        INTEGER NOT NULL,
  interval_seconds INTEGER NOT NULL,
  duration_ms      INTEGER NOT NULL DEFAULT 0,
  tiers_requested  INTEGER NOT NULL DEFAULT 0,
  tiers_returned   INTEGER NOT NULL DEFAULT 0,
  result           TEXT    NOT NULL, -- ok | error
  error_code       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS ranking_poll_log_event
  ON ranking_poll_log(region, event_id, polled_at);
CREATE INDEX IF NOT EXISTS ranking_poll_log_result
  ON ranking_poll_log(result, polled_at);

-- 预测记录：computed 全留，published 供 API 读
CREATE TABLE IF NOT EXISTS ranking_predictions (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  region        TEXT    NOT NULL,
  event_id      INTEGER NOT NULL,
  rank          INTEGER NOT NULL,
  model         TEXT    NOT NULL,
  model_version TEXT    NOT NULL,
  computed_at   INTEGER NOT NULL,
  published_at  INTEGER NOT NULL DEFAULT 0,
  target_at     INTEGER NOT NULL,
  current_score INTEGER NOT NULL,
  p10           INTEGER NOT NULL,
  p50           INTEGER NOT NULL,
  p90           INTEGER NOT NULL,
  confidence    TEXT    NOT NULL,
  features_json TEXT    NOT NULL DEFAULT '{}',
  UNIQUE(region, event_id, rank, model_version, computed_at)
);
CREATE INDEX IF NOT EXISTS ranking_predictions_lookup
  ON ranking_predictions(region, event_id, rank, published_at DESC);

-- 分位数校准：回测产出，预测时按 progress/rank 桶取
CREATE TABLE IF NOT EXISTS ranking_calibration (
  model_version   TEXT    NOT NULL,
  progress_bucket INTEGER NOT NULL, -- 0..9，每 10% 一桶
  rank_bucket     TEXT    NOT NULL, -- top10 | top100 | top1000 | rest
  q10             REAL    NOT NULL,
  q50             REAL    NOT NULL,
  q90             REAL    NOT NULL,
  n               INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (model_version, progress_bucket, rank_bucket)
);

-- 回测任务与结果
CREATE TABLE IF NOT EXISTS ranking_backtest_jobs (
  id          TEXT PRIMARY KEY,
  status      TEXT NOT NULL, -- queued | running | done | failed
  request_json TEXT NOT NULL,
  result_json TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS ranking_backtests (
  job_id      TEXT    NOT NULL,
  region      TEXT    NOT NULL,
  event_id    INTEGER NOT NULL,
  checkpoint  REAL    NOT NULL,
  rank_bucket TEXT    NOT NULL,
  n           INTEGER NOT NULL,
  mape        REAL    NOT NULL,
  hit5        REAL    NOT NULL,
  hit10       REAL    NOT NULL,
  coverage    REAL    NOT NULL,
  bias        REAL    NOT NULL,
  created_at  INTEGER NOT NULL,
  PRIMARY KEY (job_id, region, event_id, checkpoint, rank_bucket)
);
CREATE INDEX IF NOT EXISTS ranking_backtests_region
  ON ranking_backtests(region, created_at DESC);

-- 订阅：reply_to 存 AstrBot 的 unified_msg_origin，供主动推送
CREATE TABLE IF NOT EXISTS ranking_subscriptions (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  platform         TEXT    NOT NULL,
  platform_user_id TEXT    NOT NULL,
  group_id         TEXT    NOT NULL DEFAULT '',
  reply_to         TEXT    NOT NULL DEFAULT '',
  region           TEXT    NOT NULL,
  event_id         INTEGER NOT NULL,
  rank             INTEGER NOT NULL,
  kind             TEXT    NOT NULL, -- threshold | predict | end_soon
  threshold        INTEGER NOT NULL DEFAULT 0,
  enabled          INTEGER NOT NULL DEFAULT 1,
  created_at       INTEGER NOT NULL,
  UNIQUE(platform, platform_user_id, group_id, region, event_id, rank, kind, threshold)
);

-- 通知：dedupe_key 保证同一订阅同一事件只提醒一次
CREATE TABLE IF NOT EXISTS ranking_notifications (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  subscription_id INTEGER NOT NULL,
  region          TEXT    NOT NULL,
  event_id        INTEGER NOT NULL,
  rank            INTEGER NOT NULL,
  kind            TEXT    NOT NULL,
  dedupe_key      TEXT    NOT NULL,
  payload_json    TEXT    NOT NULL,
  created_at      INTEGER NOT NULL,
  delivered_at    INTEGER NOT NULL DEFAULT 0,
  UNIQUE(subscription_id, dedupe_key),
  FOREIGN KEY(subscription_id) REFERENCES ranking_subscriptions(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS ranking_notifications_pending
  ON ranking_notifications(delivered_at, id);
```

**索引说明**：

- `ranking_samples_key` 既防重复采样，也让 `ON CONFLICT DO NOTHING` 成为幂等写入。
- `ranking_samples_rank_time` 覆盖“某档位最近 N 条”和“某档位区间查询”。
- `ranking_predictions_lookup` 覆盖“最新已发布预测”；回测读 `published_at` 或 `computed_at` 都可。
- `ranking_notifications_pending` 让轮询只扫未送达的行。

### 3.2 Postgres/TimescaleDB 形态（未来）

同一套逻辑表名，类型与时间列改变：

| SQLite | Postgres/Timescale |
|---|---|
| `INTEGER PRIMARY KEY AUTOINCREMENT` | `BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY` |
| `INTEGER` Unix 秒 | `TIMESTAMPTZ` |
| `TEXT` | `TEXT` / `VARCHAR` 按需 |
| `REAL` | `DOUBLE PRECISION` |
| 手动小时汇总 | 连续聚合（continuous aggregate） |
| `DELETE ... WHERE sampled_at < ?` | `add_retention_policy` |
| `VACUUM INTO` | `pg_dump` |

**核心 DDL**：

```sql
CREATE TABLE ranking_samples (
  id         BIGINT GENERATED ALWAYS AS IDENTITY,
  region     TEXT        NOT NULL,
  event_id   BIGINT      NOT NULL,
  rank       INTEGER     NOT NULL,
  score      BIGINT      NOT NULL,
  sampled_at TIMESTAMPTZ NOT NULL,
  source     TEXT        NOT NULL DEFAULT 'gateway',
  anomaly    TEXT        NOT NULL DEFAULT '',
  PRIMARY KEY (id, sampled_at)
);
SELECT create_hypertable('ranking_samples', 'sampled_at',
                         chunk_time_interval => INTERVAL '1 day');
CREATE UNIQUE INDEX ranking_samples_key
  ON ranking_samples(region, event_id, rank, sampled_at);
CREATE INDEX ranking_samples_rank_time
  ON ranking_samples(region, event_id, rank, sampled_at DESC);

ALTER TABLE ranking_samples SET (
  timescaledb.compress,
  timescaledb.compress_segmentby = 'region,event_id,rank'
);
SELECT add_compression_policy('ranking_samples', INTERVAL '7 days');
SELECT add_retention_policy('ranking_samples', INTERVAL '60 days');

CREATE MATERIALIZED VIEW ranking_tier_hourly
WITH (timescaledb.continuous) AS
SELECT region, event_id, rank,
       time_bucket('1 hour', sampled_at) AS hour_ts,
       first(score, sampled_at) AS score_first,
       last(score, sampled_at)  AS score_last,
       min(score) AS score_min,
       max(score) AS score_max,
       count(*)   AS samples
FROM ranking_samples
GROUP BY region, event_id, rank, hour_ts
WITH NO DATA;

SELECT add_continuous_aggregate_policy('ranking_tier_hourly',
  start_offset => INTERVAL '3 hours',
  end_offset   => INTERVAL '1 hour',
  schedule_interval => INTERVAL '1 hour');

CREATE MATERIALIZED VIEW ranking_tier_daily
WITH (timescaledb.continuous) AS
SELECT region, event_id, rank,
       time_bucket('1 day', hour_ts) AS day_ts,
       first(score_first, hour_ts) AS score_first,
       last(score_last,  hour_ts) AS score_last,
       min(score_min) AS score_min,
       max(score_max) AS score_max,
       sum(samples)   AS samples
FROM ranking_tier_hourly
GROUP BY region, event_id, rank, day_ts
WITH NO DATA;

SELECT add_continuous_aggregate_policy('ranking_tier_daily',
  start_offset => INTERVAL '3 days',
  end_offset   => INTERVAL '1 day',
  schedule_interval => INTERVAL '1 day');

-- 采样日志：普通表即可；体量比样本小
CREATE TABLE ranking_poll_log (
  id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  region           TEXT        NOT NULL,
  event_id         BIGINT      NOT NULL,
  polled_at        TIMESTAMPTZ NOT NULL,
  interval_seconds INTEGER     NOT NULL,
  duration_ms      INTEGER     NOT NULL DEFAULT 0,
  tiers_requested  INTEGER     NOT NULL DEFAULT 0,
  tiers_returned   INTEGER     NOT NULL DEFAULT 0,
  result           TEXT        NOT NULL,
  error_code       TEXT        NOT NULL DEFAULT ''
);
CREATE INDEX ranking_poll_log_event
  ON ranking_poll_log(region, event_id, polled_at);
```

**迁移注意**：

- `ranking_samples` 的 unique index 必须包含时间列，否则 hypertable 不允许。
- 连续聚合的 `first/last` 是 Timescale 函数；SQLite 侧用 Go 在汇总作业里算，查询层保持同一列名。
- `ranking_events`/`ranking_subscriptions` 等普通表不压缩。
- `ranking_poll_log` 在 Postgres 用普通表 + `(region,event_id,polled_at)` 索引；如果多活动长期保留导致行数过大，再按 `polled_at` 建 hypertable 并加 60 天保留策略。
- 多实例时采样器需要选主（P2）；单实例 SQLite 阶段不需要。

### 3.3 Store 接口与迁移

沿用 cloud 的“业务层只依赖接口”做法（`internal/service/service.go:23-40`）：

```go
// 【规划】internal/ranking/store/store.go
type Store interface {
    Migrate(ctx context.Context) error
    UpsertEvents(ctx context.Context, events []Event) error
    ListEvents(ctx context.Context, region, status string, limit int) ([]Event, error)
    ActiveEvents(ctx context.Context, now time.Time) ([]Event, error)

    InsertSamples(ctx context.Context, samples []Sample) (int, error)
    LatestSamples(ctx context.Context, region string, eventID int64, ranks []int, at time.Time) ([]Sample, error)
    RangeSamples(ctx context.Context, q RangeQuery) ([]Series, error)

    InsertPoll(ctx context.Context, poll Poll) error
    PollLog(ctx context.Context, region string, eventID int64, from, to time.Time) ([]Poll, error)

    UpsertHourly(ctx context.Context, rows []Hourly) error
    UpsertDaily(ctx context.Context, rows []Daily) error
    DeleteBefore(ctx context.Context, table string, cutoff time.Time) (int64, error)

    SavePrediction(ctx context.Context, p Prediction) error
    LatestPublished(ctx context.Context, region string, eventID int64, ranks []int) ([]Prediction, error)
    Calibration(ctx context.Context, modelVersion string, progressBucket int, rankBucket string) (Calibration, bool, error)
}
```

SQLite 与 Postgres 各实现一份；`cmd/moenotes-ranking`（【规划】）只依赖接口。迁移用 `schema_migrations` 的版本号，启动时拒绝“数据库版本高于二进制版本”。

---

## 4. 服务 API

### 4.1 约定

- Base URL：`http://moenotes-ranking:8083`（端口 8083 是【建议】；现有 8080/8081/8082 已占用，见 `deploy/docker-compose.yml:12,28,60`）。cloud 代理时统一加 `/v1/ranking` 前缀，见 §6.1。
- 鉴权：`/v1/*` 需要 `Authorization: Bearer <RANKING_API_KEY>`；`/v1/admin/*` 需要 `RANKING_ADMIN_KEY`；`/healthz`、`/readyz` 不需要。
- 错误统一为 `{"error":{"code":"…","message":"…"}}`，与 cloud 一致（`docs/api.md:11-15`）。
- 时间一律 Unix 秒（UTC）；`at`/`from`/`to` 也接受 RFC3339。
- `ranks`：逗号分隔正整数，服务端 **排序 + 去重**；最多 100 个；默认 `1,10,100`。
- 缓存头：`line` `max-age=10`；`history`/`predict` `max-age=60`；`events` `max-age=300`；订阅/通知 `no-store`。

### 4.2 端点总表

| 方法 | 路径 | 用途 | 鉴权 | 缓存 |
|---|---|---|---|---|
| GET | `/v1/events/{region}` | 活动日历 | API key | 300s |
| GET | `/v1/events/{region}/{eventID}/line` | 当前线 | API key | 10s |
| GET | `/v1/events/{region}/{eventID}/history` | 历史曲线 | API key | 60s |
| GET | `/v1/events/{region}/{eventID}/predict` | 结活线预测 | API key | 60s |
| POST | `/v1/subscriptions` | 创建订阅 | API key | — |
| GET | `/v1/subscriptions` | 列出订阅 | API key | — |
| DELETE | `/v1/subscriptions/{id}` | 删除订阅 | API key | — |
| GET | `/v1/notifications` | 拉取未送达通知 | API key | — |
| POST | `/v1/notifications/ack` | 确认送达 | API key | — |
| GET | `/healthz` | 进程存活 | 无 | — |
| GET | `/readyz` | DB 就绪 | 无 | — |
| GET | `/v1/health` | 采样/预测摘要 | API key | — |
| GET | `/metrics` | Prometheus 文本 | 独立监听 | — |
| POST | `/v1/admin/events/import` | 导入/更新活动 | Admin key | — |
| PUT | `/v1/admin/tiers/{region}` | 覆盖档位梯子 | Admin key | — |
| POST | `/v1/admin/sampling/{region}/{eventID}` | 手动开始/停止采样 | Admin key | — |
| POST | `/v1/admin/backtest` | 创建回测任务 | Admin key | — |
| GET | `/v1/admin/backtest/{jobID}` | 回测结果 | Admin key | — |
| POST | `/v1/admin/backup` | `VACUUM INTO` 备份 | Admin key | — |

> `POST /v1/ranking/events/sync` 是 **cloud-only** 路由，不在本表；ranking 直连只暴露 `/v1/admin/events/import`。cloud 的显式映射见 §6.1。

### 4.3 活动日历

`GET /v1/events/tw?status=ongoing&limit=20`

```json
{
  "region": "tw",
  "events": [
    {
      "eventId": 42,
      "name": "",
      "eventType": 1,
      "startAt": 1790000000,
      "endAt": 1790600000,
      "displayEndAt": 1790800000,
      "status": "ongoing",
      "rankingEnabled": true,
      "hasSamples": true,
      "lastSampleAt": 1790123456
    }
  ]
}
```

- `status`：`upcoming` / `ongoing` / `ended` / `all`，默认 `all`。
- `limit`：默认 20，最大 100；cloud 缓存键包含 `limit`（§6.1）。
- `name` 可能为空；插件用自己的 MasterData 按 `eventId` 补名字。
- `hasSamples`/`lastSampleAt` 来自 `ranking_sampler_state`，不是逐行扫样本。

### 4.4 当前线

`GET /v1/events/tw/42/line?ranks=1,10,100`

```json
{
  "region": "tw",
  "eventId": 42,
  "eventName": "",
  "windowKnown": true,
  "startAt": 1790000000,
  "endAt": 1790600000,
  "sampledAt": 1790123456,
  "stale": false,
  "staleSeconds": 12,
  "tiers": [
    {
      "rank": 1,
      "score": 12345678,
      "prevScore": 12300000,
      "prevScoreAt": 1790119856,
      "delta": 45678,
      "speedPerHour": 45678,
      "sampledAt": 1790123456
    },
    {
      "rank": 100,
      "score": 1234567,
      "prevScore": 1230000,
      "prevScoreAt": 1790119856,
      "delta": 4567,
      "speedPerHour": 4567,
      "sampledAt": 1790123456
    },
    {"rank": 300000, "score": null, "missing": true}
  ]
}
```

字段语义：

- `sampledAt`：本次返回的最新样本时间；不同档位可能不同，所以每个档位也带 `sampledAt`。
- `prevScoreAt`：`sampledAt - 3600s` 附近、该档位最近一条样本的时间；不是“上一次轮询”。若 1 小时窗口内没有更早样本，`prevScore`/`prevScoreAt`/`delta`/`speedPerHour` 都为 `null`（冷启动阶段常见）。
- `delta = score - prevScore`；`speedPerHour = delta × 3600 / (sampledAt - prevScoreAt)`。
- `missing:true`：该档位没有样本；**不返回邻居的点数**。`line` 只读已采样档位，不会为了一个未在梯子里的档位临时打上游；请求 42 名但梯子没有 42，就返回 `missing`。
- `stale`：见 §2.7；`windowKnown:false` 表示没有 `ranking_events` 行，只有样本。

### 4.5 历史

`GET /v1/events/tw/42/history?ranks=100&from=1790000000&to=1790123456&step=1h`

```json
{
  "region": "tw",
  "eventId": 42,
  "step": "1h",
  "from": 1790000000,
  "to": 1790123456,
  "coverage": 0.98,
  "downsampled": false,
  "series": [
    {
      "rank": 100,
      "points": [
        {"t": 1790000000, "score": 1000000},
        {"t": 1790003600, "score": 1005000}
      ]
    }
  ],
  "gaps": [],
  "gapsAvailable": true
}
```

- `step`：`raw` / `5m` / `1h` / `1d`，默认 `1h`。`raw`/`5m` 读 `ranking_samples`，`1h` 读 `ranking_tier_hourly`，`1d` 读 `ranking_tier_daily`。
- `raw` 每档最多返回 5000 点；超过时按等间隔抽稀并置 `downsampled:true`。图表用 `1h`，不要用 `raw`。
- `coverage`：窗口内“有成功 poll 的 5 分钟桶数 / 总 5 分钟桶数”；来自 `ranking_poll_log`，与档位是否变化无关。
- `gaps`：`ranking_poll_log` 中相邻成功 poll 间隔 > 3×interval 的区间；`from`/`to` 都是 Unix 秒。`gaps` 只表示**采样器断档**，不表示某档位没返回；档位缺失由 `line.missing` 或 `series` 里该档位点少体现。
- 超过 `ranking_poll_log` 保留期（默认 60 天，`RANKING_RETENTION_POLL_LOG`）的活动没有 poll log：`gaps` 返回空数组并置 `gapsAvailable:false`，不要把它当成“无缺口”。
- 窗口内完全没有成功 poll：`coverage=0`，`gaps` 返回整个窗口 `[{from,to}]`。

### 4.6 预测

`GET /v1/events/tw/42/predict?ranks=100`

```json
{
  "region": "tw",
  "eventId": 42,
  "allowed": true,
  "reason": "",
  "model": "baseline-v1",
  "modelVersion": "2026-12-01",
  "issuedAt": 1790123456,
  "targetAt": 1790600000,
  "missingRanks": [],
  "tiers": [
    {
      "rank": 100,
      "current": 1000000,
      "p10": 1050000,
      "p50": 1213180,
      "p90": 1430000,
      "confidence": "medium",
      "basis": {
        "speedPerHour": 20000,
        "progress": 0.62,
        "histCandidates": 4,
        "coverage": 0.98,
        "rankProxy": 100
      }
    }
  ],
  "disclaimer": "预测基于历史采样与近期速度，仅供参考，不构成冲榜建议。"
}
```

拒绝时（HTTP 200，`allowed:false`）：

```json
{
  "region": "tw",
  "eventId": 42,
  "allowed": false,
  "reason": "too_close_to_end",
  "model": "baseline-v1",
  "modelVersion": "2026-12-01",
  "issuedAt": 1790123456,
  "targetAt": 1790600000,
  "missingRanks": [],
  "tiers": [],
  "disclaimer": "预测基于历史采样与近期速度，仅供参考，不构成冲榜建议。"
}
```

`reason` 枚举（只用于 HTTP 200 的 `allowed:false`；未知 eventID 返回 404 `event_not_found`，不放在这里）：

| reason | 含义 |
|---|---|
| `""` | 允许预测 |
| `prediction_disabled` | 服务配置关闭（回测未达标） |
| `event_not_started` | `now < start_at` |
| `event_ended` | `now > end_at`；`tiers` 里只返回 `current`，不返回 p10/p50/p90 |
| `too_close_to_end` | `now > end_at - RANKING_PREDICT_STOP_BEFORE_END`（默认 1h） |
| `insufficient_data` | 开赛不足 2h，或有效样本 < 10 |
| `stale_data` | 最近 10 分钟无成功 poll，或最近 6h coverage < 0.8 |

某个档位没有足够样本时，不放进 `tiers`，而是放进 `missingRanks`；其他档位照常返回。全部档位都缺时，`allowed:false`、`reason:"insufficient_data"`。

### 4.7 订阅与通知

创建：

`POST /v1/subscriptions`

```json
{
  "platform": "qq",
  "platformUserId": "12345",
  "groupId": "67890",
  "replyTo": "qq:group:67890",
  "region": "tw",
  "eventId": 42,
  "rank": 100,
  "kind": "threshold",
  "threshold": 5000000
}
```

响应 `201`：

```json
{"id": 7, "kind": "threshold", "rank": 100, "threshold": 5000000, "enabled": true}
```

`kind`：

| kind | 触发 | `threshold` |
|---|---|---|
| `threshold` | 该档位点数首次 ≥ threshold | 必填，正整数 |
| `predict` | 新的已发布预测出现（每小时最多一次） | 忽略 |
| `end_soon` | `end_at - 3600s` 附近 | 忽略 |

列出：

`GET /v1/subscriptions?platform=qq&platformUserId=12345`

```json
{"subscriptions":[{"id":7,"region":"tw","eventId":42,"rank":100,"kind":"threshold","threshold":5000000,"enabled":true}]}
```

查询参数统一用 `platformUserId`，与创建体的 `platformUserId` 一致；不要混用 `userId`。

删除：`DELETE /v1/subscriptions/7` → `204`。

拉取通知：

`GET /v1/notifications?platform=qq&afterId=0&limit=50`

```json
{
  "notifications": [
    {
      "id": 31,
      "subscriptionId": 7,
      "region": "tw",
      "eventId": 42,
      "rank": 100,
      "kind": "threshold",
      "createdAt": 1790123456,
      "replyTo": "qq:group:67890",
      "payload": {"score": 5001234, "threshold": 5000000, "sampledAt": 1790123456}
    }
  ],
  "nextAfterId": 31
}
```

确认：

`POST /v1/notifications/ack`

```json
{"ids":[31]}
```

响应 `{"acked":1}`。

**去重**：`ranking_notifications` 的 `UNIQUE(subscription_id, dedupe_key)` 保证同一订阅同一触发只提醒一次；`dedupe_key` 形如 `threshold:5000000`、`predict:2026-12-09T20`、`end_soon`。**投递窗口是 24 小时**：超过 24 小时未送达的通知标记过期并 ack，不再投递；`ranking_notifications` 保留 30 天仅用于审计/排障，不代表可以补发 30 天前的消息。

**生成时机**：`maybeNotify` 在每次成功采样后和每次预测发布后执行；SQL 查该 `(region,event_id,rank)` 下 `enabled=1` 的订阅，按 `kind` 评估，命中则 `INSERT ... ON CONFLICT(subscription_id,dedupe_key) DO NOTHING`。评估失败只记日志，不影响采样主流程。

### 4.8 健康与指标

`GET /v1/health`

```json
{
  "status": "ok",
  "version": "0.1.0",
  "database": "ok",
  "events": {"known": 7, "active": 1, "sampling": 1, "stale": 0, "degraded": 0},
  "sampler": {"lastSuccessAt": 1790123456, "consecutiveFailures": 0},
  "prediction": {"enabled": false, "model": "baseline-v1"},
  "uptimeSeconds": 86400
}
```

`GET /metrics`（Prometheus 文本）：

```text
# HELP ranking_sampler_lag_seconds Seconds since the last successful poll.
# TYPE ranking_sampler_lag_seconds gauge
ranking_sampler_lag_seconds{region="tw",event_id="42"} 12

# HELP ranking_polls_total Sampling polls.
# TYPE ranking_polls_total counter
ranking_polls_total{region="tw",result="ok"} 1024
ranking_polls_total{region="tw",result="error"} 3

# HELP ranking_upstream_requests_total Upstream ranking requests.
# TYPE ranking_upstream_requests_total counter
ranking_upstream_requests_total{region="tw",result="ok"} 1024
ranking_upstream_requests_total{region="tw",result="error"} 3

# HELP ranking_samples_written_total Sample rows written.
# TYPE ranking_samples_written_total counter
ranking_samples_written_total{region="tw",event_id="42",kind="change"} 9876
ranking_samples_written_total{region="tw",event_id="42",kind="heartbeat"} 288

# HELP ranking_predictions_total Prediction computations.
# TYPE ranking_predictions_total counter
ranking_predictions_total{region="tw",result="published"} 120
ranking_predictions_total{region="tw",result="suppressed"} 40
ranking_predictions_total{region="tw",result="refused"} 12

# HELP ranking_notifications_pending Undelivered notifications.
# TYPE ranking_notifications_pending gauge
ranking_notifications_pending 3

# HELP ranking_db_size_bytes SQLite file size.
# TYPE ranking_db_size_bytes gauge
ranking_db_size_bytes 1.2e+08
```

指标名建议固定；告警规则见 §7.4。

### 4.9 管理端点

导入活动：

`POST /v1/admin/events/import`（body 见 §2.4）→ `{"upserted": 7}`。

覆盖档位：

`PUT /v1/admin/tiers/tw`

```json
{"ranks":[1,2,3,4,5,6,7,8,9,10,20,30,40,50,100,200,300,400,500,1000,2000,3000,5000,10000,50000,100000]}
```

→ `{"region":"tw","ranks":26}`。下一次采样生效，不回溯历史。

手动采样：

`POST /v1/admin/sampling/tw/42`

```json
{"action":"start","intervalSeconds":60}
```

`action`：`start` / `stop`；`stop` 只停止新采样，不删历史。

回测：

`POST /v1/admin/backtest`

```json
{"region":"tw","eventIds":[1,2,3],"model":"baseline-v1","checkpoints":[0.25,0.5,0.75,0.9]}
```

→ `202 {"jobId":"bt-20261209-1","status":"queued"}`。

`GET /v1/admin/backtest/bt-20261209-1`

```json
{
  "jobId": "bt-20261209-1",
  "status": "done",
  "model": "baseline-v1",
  "metrics": [
    {"checkpoint": 0.5, "rankBucket": "top100", "n": 12, "mape": 0.061, "hit5": 0.42, "hit10": 0.83, "coverage": 0.79, "bias": 0.012}
  ]
}
```

备份：

`POST /v1/admin/backup` → `{"path":"/data/backup/ranking-20261209-030000.db","bytes":123456789}`。实现用 `VACUUM INTO`，不阻塞读。

---

## 5. 预测算法

### 5.1 特征

| 特征 | 定义 | 用途 |
|---|---|---|
| `S` | 当前档位点数（最近样本） | 基线 |
| `p` | 活动进度 `(now-start_at)/(end_at-start_at)`，clamp [0,1] | 历史同进度匹配、冷启动 |
| `T` | 距结束小时数 `(end_at-now)/3600` | 速度积分上限 |
| `v_recent` | 最近 60 分钟稳健速度（点/小时） | 近期外推 |
| `v_prev` | 前一个 60 分钟速度 | 衰减比 |
| `k` | `clamp(v_recent/v_prev, 0.5, 1.5)` | 速度衰减/加速 |
| `R_hist` | 历史活动同进度到终点的比值中位数 | 历史曲线 |
| `coverage` | 最近 6h 成功 poll 的 5 分钟桶占比 | 置信度与拒绝 |
| `recentAvailable` / `velocityQuality` | 是否有可用近期速度；high/low | 决定是否只用历史 |
| `rank_bucket` | top10/top100/top1000/rest | 分位数校准 |

### 5.2 基线公式

**第一步：稳健近期速度。**

取最近 60 分钟内的样本对 `(t_i, S_i)`，要求 `t_j - t_i ≥ 300s`，计算所有斜率：

```text
v_recent = median( (S_j - S_i) / (t_j - t_i) ) × 3600      [点/小时]
```

- 至少 3 对：用中位数，`velocityQuality=high`。
- 少于 3 对但至少有 2 个样本且跨度 ≥300s：用“窗口内最早/最晚两点”的斜率，标记 `velocityQuality=low`。
- 连两点都不可用：`v_recent=0`，`recentAvailable=false`。

**第二步：衰减比。**

```text
v_prev = 同样的估计量，窗口 [now-120m, now-60m]
k = clamp(v_recent / v_prev, 0.5, 1.5)      if v_prev > 0
k = 0.95                                     otherwise（温和衰减先验）
```

`k` 夹在 0.5–1.5 是为了防止一次爆发把外推放大到不合理的量级；代价是真实加速/减速超过这个范围时会被低估，回测会暴露这一点。

**第三步：近期外推。**

剩余 `T` 小时，速度按 `v(τ) = v_recent × k^(τ)` 衰减：

```text
Δ_recent = v_recent × (k^T - 1) / ln(k)     if k ≠ 1
Δ_recent = v_recent × T                      if k = 1
P_recent = S + max(0, Δ_recent)
```

**第四步：历史同进度曲线。**

候选历史活动 `h` 满足：

- 同区服、同 `event_type`；
- 已结束；
- 时长与当前活动相差 ≤25%；
- 有同档位样本（优先精确同档；没有则允许 `|r_h-r|/r ≤ 0.1`，并记 `rankProxy`）。

对每个 `h`，在进度 `p` 处线性插值 `S_h(p)`，取终点 `S_h(1)`：

```text
R_h = S_h(1) / S_h(p)          （要求 S_h(p) > 0）
P_hist = S × median(R_h)       （最多取 K=5 个最相近的活动）
```

候选少于 3 个时 `histAvailable=false`。

**第五步：融合。**

```text
w_recent = 0.6, w_hist = 0.4        （建议默认值，可配置）
P = max(S, w_recent × P_recent + w_hist × P_hist)
```

只有一边可用时，另一边权重置 0、可用边权重置 1。

**算术示例（非实测）**：`S=1,000,000`、`v_recent=20,000/h`、`k=0.9`、`T=48h`：

```text
Δ_recent = 20000 × (0.9^48 - 1) / ln(0.9) ≈ 188,634
P_recent ≈ 1,188,634
P_hist   = 1,000,000 × 1.25 = 1,250,000
P        = 0.6 × 1,188,634 + 0.4 × 1,250,000 ≈ 1,213,180
```

### 5.3 分位数区间

不假设正态分布，用回测残差的经验分位数：

```text
ratio = actual_final / predicted_p50
```

回测按 `progress_bucket`（0..9，每 10% 一桶）和 `rank_bucket`（top10/top100/top1000/rest）统计 `q10/q50/q90`，写入 `ranking_calibration`。预测时：

```text
p50 = P × q50
p10 = max(S, P × q10)
p90 = max(p50, P × q90)
```

- 没有校准数据时：`q10=0.75, q50=1.0, q90=1.25`，`confidence=low`。
- 保证 `p10 ≤ p50 ≤ p90` 且 `p10 ≥ S`。
- `confidence`：
  - `high`：`coverage ≥ 0.95`、有效采样 ≥ 2h、`histAvailable`、`velocityQuality=high`、`(p90-p10)/p50 ≤ 0.30`；
  - `medium`：`histAvailable` 且 `coverage ≥ 0.80`；
  - 其余 `low`。

### 5.4 冷启动

| 条件 | 行为 |
|---|---|
| `now < start_at + 2h` | 拒绝：`insufficient_data` |
| 有效样本 < 10 | 拒绝：`insufficient_data` |
| `2h ≤ elapsed < 6h` | 只用 `P_recent`；`confidence=low`；区间用 `±35%` 兜底 |
| `histAvailable=false` 且 `recentAvailable=true` | 只用 `P_recent`；`confidence=low` |
| `recentAvailable=false` 且 `histAvailable=true` | 只用 `P_hist`；`confidence=low` |
| `recentAvailable=false` 且 `histAvailable=false` | 拒绝：`insufficient_data` |
| `coverage < 0.8` 或最近 10 分钟无成功 poll | 拒绝：`stale_data` |
| `now > end_at - 1h` | 拒绝：`too_close_to_end` |
| `now > end_at` | 拒绝：`event_ended`；只返回最后样本作为最终值 |
| 某档位样本 < 2 | 该档位不返回预测；其他档位不受影响 |

**冷启动的产品行为**：不返回 0，不返回“猜一个数”；明确告诉用户“数据不足，先看当前线/历史”。冷启动阶段优先用 ±35% 的宽区间，即使已有校准数据也不套用（样本太少，校准不可信）。

### 5.5 回测与验收

**回测方式**：对每个已结束活动，在进度 `p ∈ {0.25, 0.5, 0.75, 0.9}`（可加每小时）截断样本，只用截断前的数据跑预测，和真实终值比较。

**指标**：

```text
MAPE     = mean( |P_i - A_i| / A_i )          （只统计 A_i > 0 的样本）
Hit@5%   = mean( 1[ |P_i - A_i| / A_i ≤ 0.05 ] )
Hit@10%  = mean( 1[ |P_i - A_i| / A_i ≤ 0.10 ] )
Bias     = mean( (P_i - A_i) / A_i )
Coverage = mean( 1[ p10_i ≤ A_i ≤ p90_i ] )
Pinball_q = mean( max(q × (A_i - Q_i^q), (q-1) × (A_i - Q_i^q)) )   q=0.1/0.5/0.9
```

以上 `P_i` 指 `p50_i`；`Q_i^q` 是 q 分位预测（q=0.1/0.5/0.9）。`Hit`/`Bias`/`MAPE` 用 p50，`Coverage` 用 p10–p90，`Pinball` 用对应分位。注意：这里的 `Coverage` 是**预测区间覆盖率**，不是 §4.5 的**采样 coverage**。

**验收门槛【建议】**（不是实测结果）：

| 指标 | 门槛 | 不达标的动作 |
|---|---|---|
| P50 MAPE（p≥0.5，rank≤1000） | ≤ 8% | 继续回测，不开启生产预测 |
| P50 MAPE（p≥0.5，rank>1000） | ≤ 12% | 同上 |
| Hit@10%（p≥0.5） | ≥ 80% | 同上 |
| p10–p90 Coverage | 70%–90%（目标 80%） | 调整校准分位数 |
| 单调性 | 100% 的 `p50 ≥ current` | 修 bug，不发布 |
| 样本量 | 至少 3 个已结束活动 | 不开启 |

**回测结果**写入 `ranking_backtests`，`GET /v1/admin/backtest/{jobID}` 返回；只有全部门槛通过，才把 `RANKING_PREDICT_ENABLED` 设为 `true`。

### 5.6 防抖与发布

预测每 `RANKING_PREDICT_INTERVAL`（默认 10 分钟）计算一次，但**不每次都发布**：

```text
if |p50_new - p50_published| / p50_published < 1%
   and |p90_new - p90_published| / p90_published < 2%
   and |p10_new - p10_published| / p10_published < 2%:
       不发布（记录 computed，published_at=0）
else:
       发布
```

- **方向翻转**（新 p50 高于旧值 1% 以上，或低于 1% 以上，且与上次方向相反）：要求连续 2 次计算结果同向，才发布。避免“涨-跌-涨”抖动。
- `issuedAt` 用 `published_at`，不是 `computed_at`；用户看到的是稳定值。
- 每次发布写 `ranking_predictions`，`published_at` 非 0；历史预测可用于“预测轨迹”图（P2）。
- 订阅 `predict` 只在发布时触发，且每小时最多一次（`dedupe_key=predict:<YYYY-MM-DDTHH>`）。

### 5.7 免责声明与产品规则

- API 固定返回 `disclaimer` 字段；插件必须在图片和文本里显示。
- 图片必须显示 `issuedAt`、`confidence`、`p10–p90`；不能只显示一个 p50。
- 结束前 1 小时拒绝预测（借鉴 Haruki 的 `ensureSKPredictionAllowed`，`Haruki-Cloud/internal/pjsk/render/sk/controller_line_requests.go:254-267`，文件共 267 行；`notes/haruki-cloud.md:420` 记的 254-268 末尾多算一行；lunabot 也把“冻结 ❄️”标在图上，`notes/lunabot.md:336-346`）。
- 无数据/数据过期时明确说“暂无预测”，不返回 0。
- 预测不构成冲榜建议；不在标题/图里使用“稳了”“必进”等词。

---

## 6. 与 cloud/插件集成

### 6.1 cloud 代理与缓存

**为什么由 cloud 代理**：插件只认识 cloud（`CLOUD_API_KEY`），不应该再持有 ranking 的密钥；cloud 还能统一做缓存、错误码和降级。

**配置【已落地 2026-12-09】**（`internal/config/config.go`，环境变量名如下）：

| 字段 | 环境变量 | 默认 | 说明 |
|---|---|---|---|
| `RankingBase` | `RANKING_BASE` | 空 | 空 = 功能关闭；compose 内为 `http://moenotes-ranking:8083` |
| `RankingAPIKey` | `RANKING_API_KEY` | 空 | cloud → ranking 的 Bearer |
| `RankingAdminKey` | `RANKING_ADMIN_KEY` | 空 | cloud → ranking 管理端点；只在 cloud 持有 |
| `RankingClientTimeout` | `RANKING_CLIENT_TIMEOUT` | `5s` | cloud → ranking 的超时；不要与 ranking 自身的 `RANKING_TIMEOUT`（10s，ranking→gateway）混用 |
| `RankingCacheTTLLine` | `RANKING_CACHE_TTL_LINE` | `10s` | 当前线 |
| `RankingCacheTTLHistory` | `RANKING_CACHE_TTL_HISTORY` | `60s` | 历史 |
| `RankingCacheTTLPredict` | `RANKING_CACHE_TTL_PREDICT` | `60s` | 预测 |
| `RankingCacheTTLEvents` | `RANKING_CACHE_TTL_EVENTS` | `300s` | 活动日历 |

**客户端【已落地 2026-12-09，位于 `internal/rankingclient`】**：返回 `json.RawMessage` 与 `*upstream.Error`。复用 `upstream.Error` 的好处是 `writeError` 的映射不用改（`internal/httpapi/errors.go:37-61`），但 **timeout 必须显式构造成 `Status:504`**，见下面的错误映射说明。

**路由【已落地 2026-12-09；P0 只代理 events/line/history/sync】**（`internal/httpapi/server.go` 追加）：

```text
GET    /v1/ranking/events/{region}
GET    /v1/ranking/events/{region}/{eventID}/line
GET    /v1/ranking/events/{region}/{eventID}/history
GET    /v1/ranking/events/{region}/{eventID}/predict
POST   /v1/ranking/events/sync
POST   /v1/ranking/subscriptions
GET    /v1/ranking/subscriptions
DELETE /v1/ranking/subscriptions/{id}
GET    /v1/ranking/notifications
POST   /v1/ranking/notifications/ack
```

> P0 的 ranking 服务还没有 `predict`/`subscriptions`/`notifications`；这些路由在 P1
> 落地后再补代理，现在不要提前暴露。

- 读接口用 `s.auth`（`CLOUD_API_KEY`），与现有 `/v1/*` 一致（`internal/httpapi/server.go:30-51`）。
- 转发是**显式映射**，不是简单去掉 `ranking/`：
  - `/v1/ranking/events/{region}` → `/v1/events/{region}`
  - `/v1/ranking/events/{region}/{eventID}/line|history|predict` → `/v1/events/{region}/{eventID}/line|history|predict`
  - `/v1/ranking/events/sync` → `/v1/admin/events/import`（用 `RANKING_ADMIN_KEY`；cloud-only 路由）
  - `/v1/ranking/subscriptions...` → `/v1/subscriptions...`
  - `/v1/ranking/notifications...` → `/v1/notifications...`
- `POST /v1/ranking/events/sync` 也用 `s.auth`，但聊天侧要求 `event.is_admin()`（插件 `main.py:726-727` 已有管理员判断）；如果希望更严格，改为 `s.adminAuth` 并给插件配置 `cloud_admin_key`。
- 现有 `GET /v1/event/{region}/{eventID}/ranking` **不改**，继续作为实时降级。

**缓存键**（用 `cache.Key`，`internal/cache/cache.go:82-84`）：

```text
ranking:events:<region>:<status>:<limit>
ranking:line:<region>:<eventID>:<sorted-ranks>
ranking:history:<region>:<eventID>:<sorted-ranks>:<from>:<to>:<step>
ranking:predict:<region>:<eventID>:<sorted-ranks>
```

**先排序再去重**。这既修正现有 `EventRanking` 的缓存键分裂（`internal/service/query.go:145`），也让 `/v1/ranking/*` 从一开始就是规范键。对照 `/v1/profiles` 的 `sort.Strings`（`internal/service/query.go:81-82`）。

**错误映射**：

| ranking 返回 | cloud 返回 |
|---|---|
| 404 `event_not_found` | 404 同 code |
| 200 `no_samples`（空 tiers/series） | 原样 200，插件显示“暂无采样” |
| 429 | 429 + `Retry-After` |
| 503 `database_unavailable` | 503 `ranking_unavailable` |
| 超时（客户端显式 `Status:504`） | 504 `ranking_timeout` |
| 其他 5xx | 502 `ranking_upstream` |

**timeout 必须显式构造 504**：`upstream.HTTPClient` 把 timeout 分类为 `Status:0`（`internal/upstream/httpclient.go:220-231`），而 `writeError` 对 `Status:0` 返回 502（`internal/httpapi/errors.go:52-53`）。ranking 客户端在 `context.DeadlineExceeded`/`net.Error.Timeout()` 时要构造 `upstream.Error{Status:504, Code:"ranking_timeout"}`；直接透传 `HTTPClient` 的 timeout 分类会得到 502，与映射表不符。

**降级**：`RANKING_BASE` 为空时，`/v1/ranking/*` 返回 503 `ranking_disabled`；ranking 超时返回 504 `ranking_timeout`，ranking 5xx/传输失败返回 502 `ranking_upstream` 或 503 `ranking_unavailable`。**cloud 不自己回退旧端点**；插件捕获 502/503/504 后调用现有 `/v1/event/{region}/{eventID}/ranking`（400/404 不 fallback，避免掩盖参数错误或活动不存在）。cloud 侧对 ranking 做一个轻量熔断（连续 3 次失败冷却 30 秒），避免每个用户请求都等 5 秒超时。

### 6.2 插件指令

**新增 kind 与触发词**（加到 `bdon/constants.py` 的 `COMMAND_ALIASES`，现有 ranking 别名在 `:466-472`；标签在 `:527`、`:552`）：

| 指令 | 别名 | kind | 参数 | 输出 |
|---|---|---|---|---|
| `查线` | `榜线`、`查榜`、`ranking`（已有） | `ranking` | `[活动ID\|当前] [名次]` | 图优先，文本兜底 |
| `榜线历史` | `查线历史`、`ranking-history` | `ranking_history` | `[活动ID\|当前] [名次] [1h\|5m\|1d]` | 图（曲线），文本兜底 |
| `预测线` | `榜线预测`、`sk预测`、`ranking-predict` | `ranking_predict` | `[活动ID\|当前] [名次]` | 图（区间），文本兜底 |
| `活动日历` | `榜线活动`、`ranking-events` | `ranking_events` | `[status]` | 文本列表 |
| `榜线订阅` | `订阅榜线`、`ranking-sub` | `ranking_subscribe` | `<活动ID> <名次> 超过 <点数>` | 文本 |
| `取消榜线订阅` | `取消订阅榜线` | `ranking_unsubscribe` | `<订阅ID>` | 文本 |
| `榜线订阅列表` | `我的榜线订阅` | `ranking_subs` | 无 | 文本 |
| `同步榜线活动` | `同步活动日历`（管理员） | `ranking_sync_events` | 无 | 文本 |

**正则冲突**：`_build_command_pattern` 按长度倒序（`main.py:182-186`），`榜线预测` 会排在 `榜线` 前面；`榜线` 以中文结尾，不加 ASCII 边界，所以 `榜线预测` 能正确优先。**不要**加裸 `sk`（`docs/comparison-haruki.md:437` 已警告它会误吞普通英文）。

**分发**：`_handle_cloud_query` 现在只处理 `ranking`/`announcements`/`event_deck`（`main.py:571`）；把 `ranking_history`/`ranking_predict`/`ranking_events` 加进这个集合，或新增 `_handle_ranking_query`。`ranking` 分支（`main.py:2674-2689`）改成：

```python
# 1) 先试 /v1/ranking/events/{region}/{event}/line
# 2) 失败（502/503/504）再退回现有 /v1/event/{region}/{event}/ranking；400/404 不 fallback
# 3) 图片渲染失败再退回 _format_ranking 文本
```

如果 `line` 对用户请求的档位返回 `missing`（例如用户查 42 名，而梯子没有 42），插件可以再用旧端点补一次实时值；这个实时值只用于本次展示，**不写入历史**。

`CloudClient` 已有 `get_json`/`post_json`（`bdon/cloud.py:187-191`）；订阅取消还需要新增 `delete_json` 或直接复用 `request("DELETE", ...)`。

**活动解析**：`当前` 由插件自己的 `Dataset.events` 按 `start_dt <= now <= end_dt` 选（`bdon/models.py:743-786`），多个进行中时取 `start_dt` 最新的一个；不依赖 ranking 的活动列表。MasterData 未同步时要求显式活动 ID。

**渲染**：

- 新增 `bdon/templates/ranking.html`（【规划】，同目录已有 22 个模板文件，含 `base.html`、`_macros.html`）。
- 用 `PageRenderer.render("ranking.html", context, width=1080)`（`bdon/render.py:489-506`）；模板可用 `num`/`pct` 过滤器（`bdon/render.py:101-102`）。
- 上下文建议：

```python
{
  "region_label": "繁中服",
  "event": {"id": 42, "name": "…"},
  "sampled_at": "2026-12-09 20:00",
  "stale": False,
  "tiers": [
    {"rank": 1, "score": 12345678, "delta": 45678, "speed": 45678,
     "p10": None, "p50": None, "p90": None}
  ],
  "disclaimer": "预测基于历史采样与近期速度，仅供参考，不构成冲榜建议。",
}
```

- 图片列：档位、点数、1h 增量、时速、预测 p50（如有）、区间（如有）。默认不显示玩家名——ranking 本来就不存。
- 渲染失败用现有模式降级文本：组卡在 `main.py:2844-2846` 已有“图失败转文本”的先例。

**订阅轮询**：

- 在 `initialize` 里新增 `self._ranking_task = asyncio.create_task(self._ranking_notify_loop())`（现有任务在 `main.py:388-408`），在 `terminate` 里取消（`main.py:410-458`）。
- 每 60 秒：`GET /v1/ranking/notifications?platform=qq&afterId=<cursor>&limit=20`。
- 对每条通知，用 `reply_to` 找到会话，发文本；成功后再 `POST /v1/ranking/notifications/ack`。
- 失败不 ack，下一轮重试；超过 24 小时的通知由服务端过期。
- **未验证**：AstrBot 4.10.4+ 的主动发送 API（`Context.send_message` 的 session 构造）本次没有在插件里用过；落地前需用 `reply_to`（`unified_msg_origin`）在测试环境确认。插件现有代码只提取过 `unified_msg_origin`（`main.py:1378-1387`），没有主动发送。

### 6.3 订阅推送的两种取舍

| 方案 | 优点 | 缺点 | 建议 |
|---|---|---|---|
| 插件轮询 cloud 拉通知（本文） | 不引入 webhook/公网回调；插件重启后 24 小时内未送达仍能补 | 最多 60 秒延迟；需要主动发送 API | P1 默认 |
| ranking → cloud → AstrBot webhook | 延迟低 | 需要公网/内网回调、鉴权、重试；AstrBot 侧要暴露 HTTP | P2 可选 |

Haruki 只有 `/烤森生日监听`，没有活动/榜线订阅（`notes/haruki-cloud.md:260-265`）；lunabot 有群订阅 + 用户 @ 订阅双层（`notes/lunabot.md:457-462`）。我们借鉴 lunabot 的“群决定发不发、用户决定 @ 谁”，但不照抄它的 FileDB/退群钩子；P2 增加 `DELETE /v1/subscriptions?platform=&groupId=` 批量删除，用于退群清理。

### 6.4 降级链

```text
插件 查线
  → cloud /v1/ranking/.../line
      → ranking 正常：返回归一化 JSON
      → ranking 503/超时/5xx：cloud 返回 502/503/504（不自己回退）
      → 插件捕获 502/503/504，回退 /v1/event/{region}/{event}/ranking（30s 缓存，原样 JSON）
      → 旧端点也失败：插件显示“榜线暂不可用”，不显示 0

插件 榜线历史 / 预测线
  → cloud /v1/ranking/.../history|predict
      → ranking 正常：图
      → ranking 503/超时：文本“历史/预测服务暂不可用；当前线仍可查”
      → 预测 allowed=false：显示 reason 的中文文案，不显示假数字

采样器
  → gateway 失败：退避 + 缺口；历史仍可读；预测拒绝 stale_data
  → SQLite 不可用：/readyz 503；cloud 停止调用；恢复备份后继续
```

---

## 7. 部署与运维

### 7.1 独立二进制/容器

- **形态**：同仓库第二个 `cmd`，`cmd/moenotes-ranking`（【规划】），复用 `internal/upstream`、`internal/model`；独立 SQLite 文件 `ranking.db`。
- **构建**【规划】（当前 `cmd/moenotes-ranking` 尚未创建，命令暂不可运行）：

```bash
cd D:/Users/桌面/mzkbot/HotaruBot
GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe build -trimpath -ldflags="-s -w" -o bin/moenotes-ranking.exe ./cmd/moenotes-ranking
```

- **Dockerfile**【规划】：复制 `Dockerfile:6` 的构建方式，改 `-o /out/moenotes-ranking ./cmd/moenotes-ranking`，`EXPOSE 8083`，非 root 65532，`VOLUME ["/data"]`。
- **资源**【推断】：CPU 采样器几乎空闲；内存 <100 MB；磁盘见 §2.8；单实例足够 4 区服 × 1–2 活跃活动。

### 7.2 compose

追加到 `deploy/docker-compose.yml`（【规划】片段；当前 compose 只有 `moenotes-api`/`cloud`/`haneoka-worker`，见 `deploy/docker-compose.yml:6,21,48`）：

```yaml
  moenotes-ranking:
    build:
      context: ..
      dockerfile: Dockerfile.ranking
    restart: unless-stopped
    env_file: .env
    environment:
      RANKING_LISTEN_ADDR: ":8083"
      RANKING_DATA_DIR: /data
      RANKING_GATEWAY_BASE: http://moenotes-api:8080
    volumes:
      - ./data/ranking:/data
    depends_on:
      moenotes-api:
        condition: service_started
    healthcheck:
      test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8083/readyz"]
      interval: 15s
      timeout: 5s
      retries: 5
      start_period: 10s
    networks: [internal]
```

- 不发布宿主端口；cloud 通过 `http://moenotes-ranking:8083` 访问。
- 本机调试时临时加 `127.0.0.1:8083:8083`。
- `depends_on` 只等启动，不等就绪；与 cloud 对 worker 的处理一致（`deploy/docker-compose.yml:32-37`）。
- `RANKING_GATEWAY_KEY` 从 `.env` 读，值等于 `MOENOTES_API_KEY`；只写变量名，不写值。

### 7.3 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `RANKING_LISTEN_ADDR` | `:8083` | HTTP 监听 |
| `RANKING_DATA_DIR` | `./data` | 数据目录 |
| `RANKING_DB_PATH` | `$DATA_DIR/ranking.db` | SQLite 文件 |
| `RANKING_API_KEY` | 空 | cloud → ranking 读接口 |
| `RANKING_ADMIN_KEY` | 空 | 管理端点 |
| `RANKING_GATEWAY_BASE` | `http://127.0.0.1:8080` | moenotes-api |
| `RANKING_GATEWAY_KEY` | 空 | 与 `MOENOTES_API_KEY` 相同 |
| `RANKING_MAX_RPS` | `0.25` | 全局采样令牌桶 |
| `RANKING_SAMPLE_WORKERS` | `2` | 采样并发 |
| `RANKING_TIMEOUT` | `10s` | 上游超时（ranking→gateway）；cloud→ranking 用 `RANKING_CLIENT_TIMEOUT`，见 §6.1 |
| `RANKING_RETRY_MAX` | `3` | 单次采样最多重试次数 |
| `RANKING_SAMPLE_INTERVAL` | `60s` | 常规间隔 |
| `RANKING_SAMPLE_FAST_INTERVAL` | `30s` | 最后 2h |
| `RANKING_SAMPLE_FINAL_INTERVAL` | `15s` | 最后 30m |
| `RANKING_MIN_INTERVAL` | `10s` | 下限 |
| `RANKING_MAX_INTERVAL` | `300s` | 上限 |
| `RANKING_TIERS` | 见 §2.3 | 档位梯子 |
| `RANKING_RETENTION_RAW` | `1440h`（60 天） | 原始样本 |
| `RANKING_RETENTION_POLL_LOG` | `1440h`（60 天） | 采样日志 `ranking_poll_log`；与 raw 分开配置 |
| `RANKING_RETENTION_HOURLY` | `9600h`（400 天） | 小时汇总 |
| `RANKING_PREDICT_ENABLED` | `false` | 回测达标前关闭 |
| `RANKING_PREDICT_INTERVAL` | `10m` | 预测计算间隔 |
| `RANKING_PREDICT_STOP_BEFORE_END` | `1h` | 结束前停止预测 |
| `RANKING_PREDICT_MIN_ELAPSED` | `2h` | 开赛后最少时长 |
| `RANKING_MODEL_VERSION` | `baseline-v1` | 写入预测记录 |
| `RANKING_METRICS_ADDR` | `:9093` | Prometheus 独立监听（仅 compose 内网；不要映射宿主端口） |
| `RANKING_LOG_LEVEL` | `info` | 日志 |

**不写**：`RANKING_GATEWAY_KEY`、`RANKING_API_KEY`、`RANKING_ADMIN_KEY` 的值；只写变量名。

### 7.4 监控与告警

**抓取**：Prometheus 抓 `moenotes-ranking:9093/metrics`（仅内网）；不要通过公网暴露。

**告警规则（示例）**：

```yaml
groups:
  - name: ranking
    rules:
      - alert: RankingSamplerLag
        expr: ranking_sampler_lag_seconds > 3 * 60
        for: 5m
        labels: {severity: warning}
        annotations: {summary: "榜线采样延迟超过 3 分钟"}
      - alert: RankingUpstreamErrorRate
        expr: rate(ranking_upstream_requests_total{result="error"}[10m]) /
              rate(ranking_upstream_requests_total[10m]) > 0.2
        for: 10m
        labels: {severity: warning}
      - alert: RankingDBSize
        expr: ranking_db_size_bytes > 1.5e9
        for: 1h
        labels: {severity: warning}
      - alert: RankingReadyzFailing
        expr: up{job="moenotes-ranking"} == 0
        for: 3m
        labels: {severity: critical}
```

**日志**：结构化 `slog`，字段 `region`、`event_id`、`rank_count`、`duration_ms`、`result`、`error_code`；**不要**打印原始上游 JSON（可能含玩家名）。

### 7.5 备份/恢复/升级

- **备份**：`POST /v1/admin/backup` 用 `VACUUM INTO` 写 `/data/backup/ranking-<ts>.db`；运维把文件拷走。不要直接 `cp ranking.db`（WAL 未 checkpoint 时可能不一致）。
- **恢复**：停服务 → 用备份替换 `ranking.db` → 删除 `-wal`/`-shm` → 启动 → `GET /readyz`。
- **升级**：schema 只追加；启动时读 `schema_migrations`，数据库版本高于二进制版本则拒绝启动；低版本自动迁移。
- **压缩**：每周 `PRAGMA wal_checkpoint(TRUNCATE)`；每月 `VACUUM`（低峰期）。SQLite 文件超过 1.5 GB 时评估迁 Postgres。
- **保留作业**：每天 04:10 UTC 删除过期 raw/hourly/notification/poll_log（分别按 `RANKING_RETENTION_RAW`、`RANKING_RETENTION_HOURLY`、`RANKING_RETENTION_POLL_LOG`；通知固定 30 天）；每 5 分钟重算当前小时汇总（当前小时桶要跟着新样本走）；每天 00:10 重算前一天日汇总。

### 7.6 故障模式

| 故障 | 表现 | 处理 |
|---|---|---|
| gateway 429/5xx | 采样失败率上升，`stale` 变多 | 退避；不切开放平台；历史/预测继续读旧数据 |
| gateway 长时间挂 | 所有活跃活动 `stale` | 用户仍可查历史；`查线` 降级到 cloud 旧端点（cloud 会按 hybrid 回退开放平台，可能成功也可能同样失败）；明确提示 |
| SQLite `database is locked` | 写入失败 | 单写连接 + `busy_timeout=5000`；批量写；仍失败则 `/readyz` 503 |
| 磁盘满 | 写入失败、备份失败 | 告警 `ranking_db_size_bytes`；先删 60 天前 raw，再考虑迁库 |
| 预测跑飞（p50 远高于历史） | 用户看到离谱区间 | 回测门槛 + 防抖 + 结束前拒绝；`RANKING_PREDICT_ENABLED=false` 可一键关闭 |
| 事件日历缺失 | 不自动采样 | 管理员 `同步榜线活动` 或手动 `POST /v1/admin/sampling` |
| 插件主动发送 API 不可用 | 通知积压 | 30 天保留（24 小时投递窗口；过期不投递）；插件日志告警；不阻塞查询 |

---

## 8. 分期计划、工作量与风险

### 8.1 P0：可用的当前线与历史（10–14 人日）

| 编号 | 交付 | 依赖 | 估算 |
|---|---|---|---|
| P0-1 | `ranking_events`/`ranking_tiers`/`ranking_samples`/`ranking_sampler_state`/`ranking_poll_log` + 迁移 + 最小 `POST /v1/admin/events/import`（供手工导入，插件同步在 P1-1） | — | 2d |
| P0-2 | 采样器：复用 `upstream.Gateway`、固定梯子、令牌桶、退避、只写变化 + 心跳、每次 poll 写 `ranking_poll_log` | P0-1 | 3d |
| P0-3 | `line`/`history`/`events`/`health` API + 排序去重 + `missing` 语义 | P0-1/P0-2 | 2d |
| P0-4 | cloud 代理、配置、缓存、错误映射、`RANKING_BASE` 空时 503 | P0-3 | 2d |
| P0-5 | 插件 `查线`/`榜线历史` 文本输出 + 别名 + 旧端点降级 | P0-4 | 2d |
| P0-6 | 测试：假 gateway、固定时钟、临时 SQLite、并发/race | P0-2..P0-5 | 1–2d |

**P0 验收**：

- 3 次轮询（第 1 次变化、第 2 次不变、第 3 次变化）写入 2 条 change；把测试心跳间隔设为 0，断言第 2 次轮询额外写 1 条 heartbeat。
- `line` 对缺失档位返回 `missing:true`，不返回邻居点数。
- `ranking_poll_log` 记录每次成功/失败 poll；`history` 的 `gaps` 从 poll log 计算，不受档位心跳影响。
- `history` 的 `gaps` 能标出人为制造的成功 poll 断档（例如停采样 10 分钟）。
- 插件在 ranking 502/503/504 时回退旧端点，仍能出文本；cloud 不自己回退。
- `go test -count=1 ./...` 通过；新增包有测试。

**P0 落地差异（2026-12-09）**：

- 已落地 P0-1..P0-3 与 P0-6 的服务端部分（`internal/ranking`、`cmd/moenotes-ranking`）；
  P0-4/P0-5（cloud 代理、插件输出）属于路线图的 X-02/X-03，尚未开始。
- `history` 的 `1h`/`1d` 直接从 `ranking_samples` 聚合，未创建 `ranking_tier_hourly` /
  `ranking_tier_daily`；P1 引入汇总表后再切换。`5m` 同样按 300 秒桶聚合。
- `no_change` 退避计数只在内存中，重启归零；`interval_seconds` 与 `next_due_at`
  持久化在 `ranking_sampler_state`。
- 新增 `RANKING_HEARTBEAT`（默认 `30m`）：连续无变化时按该间隔写心跳。
- 手动采样用 `ranking_sampler_state.next_due_at` 实现；无日历行的事件由
  `ActiveEvents` 的 UNION 分支纳入采样，`stop` 把 `next_due_at` 推到远期。
- `/metrics` 未实现（X-08）；`admin/backtest`、`admin/backup` 未实现（P1/P2）。

### 8.2 P1：预测、日历、订阅、出图（12–18 人日）

| 编号 | 交付 | 依赖 | 估算 |
|---|---|---|---|
| P1-1 | 活动同步：插件管理员命令 → cloud → ranking `events/import`；`ranking_enabled` 映射 | P0-4 | 2d |
| P1-2 | 预测基线 + 校准表 + 回测任务/指标 | P0-3 | 4d |
| P1-3 | `predict` API + 防抖 + 拒绝原因 + 免责声明 | P1-2 | 1–2d |
| P1-4 | `bdon/templates/ranking.html` + 图/文降级 | P0-5 | 2d |
| P1-5 | 订阅表 + 通知生成 + 插件轮询/ack + 主动发送 | P1-3 | 3d |
| P1-6 | 用 ≥3 个已结束活动跑回测，出验收报告；达标才开 `RANKING_PREDICT_ENABLED` | P1-2 | 2d |

> P1-6 的 2 人日只算跑回测与写报告，不算等待活动结束的时间。如果服务刚上线，需要等 3 个活动周期；不要用未经验证的外部历史数据凑数。

**P1 验收**：

- 回测报告包含 MAPE/Hit@5/Hit@10/Coverage/Bias，按 rank bucket 与 checkpoint 分组。
- 结束前 1 小时 `predict` 返回 `allowed:false, reason:"too_close_to_end"`。
- `p50 ≥ current` 在回测中 100% 成立。
- 订阅阈值触发一次且只触发一次；重启后 24 小时内未送达仍能补；超过 24 小时标记过期、不再投递。
- 图片失败时文本仍显示当前线/预测/免责声明。

### 8.3 P2：规模化与增强（10–20 人日）

| 编号 | 交付 | 估算 |
|---|---|---|
| P2-1 | Postgres/Timescale Store + 连续聚合 + 保留策略 | 4d |
| P2-2 | 多实例采样选主（DB 租约或 advisory lock） | 3d |
| P2-3 | 玩家轨迹/查房/查水表（需要玩家 ID 存储与更密采样） | 4d |
| P2-4 | webhook 推送 / 管理页 / 预测轨迹图 | 3d |
| P2-5 | 归档、压缩、跨年历史清理 | 2d |

**总量**：P0+P1 约 **22–32 人日**；加 P2 约 **32–52 人日**。估算假设 1 名熟悉本仓库的 Go 开发者，不含产品/美术/运维等待时间；是【推断】，不是实测。

### 8.4 风险

| # | 风险 | 概率 | 影响 | 缓解 |
|---|---|---|---|---|
| R1 | 上游不接受一次 34 档，或只返回部分档位 | 中 | 曲线缺档 | 先用 1 个测试活动探测；缺档按 `missing` 处理，不降级为邻居 |
| R2 | `point` 是小数/字符串/超大数 | 中 | 解析失败/精度丢失 | `json.Number` 解析；小数四舍五入 + `anomaly`；字符串按 `FlexibleInt64` 模式处理（`internal/model/model.go:12-30`） |
| R3 | 1 req/s 预算被采样挤占 | 中 | 用户查询 429 | 0.25 rps 令牌桶；gateway-only；最后冲刺期限流跳过并记录 |
| R4 | 活动时间/时区错误 | 中 | 采样窗口错、预测目标错 | 插件同步 Unix 秒；ranking 不解析本地时间字符串 |
| R5 | `_isRankingDisabled` 漏判 | 低 | 为无榜活动采空 | 插件 `ranking_score` 映射（`bdon/models.py:3205`）；导入时显式 `rankingEnabled` |
| R6 | 预测质量差 | 高 | 用户不信任 | 回测门槛；`RANKING_PREDICT_ENABLED=false` 默认；显示区间/置信度/免责声明 |
| R7 | SQLite 写放大/锁 | 中 | 采样丢点 | 单写连接、批量写、只写变化 + 心跳、小时汇总；超 1.5 GB 迁 Postgres |
| R8 | 玩家隐私 | 低 | 合规/舆情 | 默认不存 `profile`；只存档位点数；日志不打印原始 JSON |
| R9 | 游戏 ToS/账号风险 | 中 | 账号受限 | 专用账号、低频率、不自动游玩；遵守运营方条款 |
| R10 | AstrBot 主动发送 API 不兼容 | 中 | 订阅不可用 | P1 先在测试环境验证 `Context.send_message`；失败则退回“下次查询时提示未读” |

### 8.5 验收清单

- [ ] `GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe vet ./...` 通过。
- [ ] `GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe test -count=1 ./...` 通过。
- [ ] 新增 `internal/ranking/...` 测试覆盖：采样 diff、缺口、排序去重、预测单调、结束前拒绝、订阅去重。
- [ ] 用假 gateway 跑 3 个轮询，断言写入行数与 `missing` 语义。
- [ ] 插件降级测试：ranking 502/503/504 → 插件回退旧端点；旧端点也失败 → 明确错误；cloud 只返回 502/503/504，不自己回退。
- [ ] 插件 `COMMAND_RE` 测试：`榜线预测` 不被 `榜线` 抢；新别名全部命中。
- [ ] 回测报告 ≥3 活动，指标达标后才开预测。
- [ ] 图片/文本都显示 `issuedAt`、`confidence`、免责声明。

---

## 9. 附录

### 9.1 前辈实现对照：借鉴什么、不借鉴什么

| 维度 | Haruki-Cloud | lunabot | moebot-sekai | 本设计 |
|---|---|---|---|---|
| 榜线数据源 | 自建 Event-Tracker v2，Cloud 不存榜线（`notes/haruki-cloud.md:388`） | gameapi → 独立 `event_tracker` 写 SQLite（`notes/lunabot.md:309-320`） | 公开 `rks-n.exmeaning.com` v2 API（`notes/moebot-sekai.md:190-207`） | 直接打自建 `moenotes-api` 的 ranking 端点；自存历史 |
| 采样 | Tracker 负责；Cloud 不采样 | 60s 常规 + 10s 高精度；Top100 每次插，border 变化才写（`notes/lunabot.md:314-320`） | 不采样，实时读公开 API | 60s 常规，冲刺 30s/15s；只写变化 + 30m 心跳；0.25 rps |
| 存储 | 无 ranking 表（`notes/haruki-cloud.md:388`） | 每活动一个 SQLite：`ranking(uid,name,score,rank,ts)`，索引 `(rank,ts)`/`(uid)`（`notes/lunabot.md:322-331`） | 无历史 | 单库 `ranking_*` 表；raw/hourly/daily 三层；SQLite → Timescale |
| 预测 | 多外部源分列；结束前 1h 拒绝；缓存 7 天/失败 15 分钟（`notes/haruki-cloud.md:411-429`） | 33kit/Moesekai/SekaRun + 本地 KNN+FDA；显示预测时间/过期/冻结（`notes/lunabot.md:348-377`） | 单源 `rk.exmeaning.com`，仅 cn/jp（`notes/moebot-sekai.md:238-242`） | 本地 `baseline-v1`：近期速度衰减 + 历史同进度；p10/p50/p90；回测门槛；结束前 1h 拒绝 |
| 缺失档位 | 按名次请求 Tracker；缺失档位行为笔记未说明 | 按 `ranks` 精确取档；缺失行为笔记未说明 | `nearestRanking` 静默就近取档（`notes/moebot-sekai.md:222-224`） | `missing:true`，绝不顶替 |
| 降级 | Tracker 挂了就查不了（`notes/haruki-cloud.md:574`） | DB 读不到回退 gameapi（`notes/lunabot.md:335`） | 实时 API 失败则文本兜底 | 旧 `/v1/event/.../ranking` 兜底；历史/预测明确 503；不返回 0 |
| 订阅 | 只有烤森生日监听（`notes/haruki-cloud.md:260-265`） | 群订阅 + 用户 @ 订阅双层（`notes/lunabot.md:457-462`） | 本次盘点未见 | 群/私聊订阅；阈值/预测/临近结束；拉取式通知 |

**借鉴点**：

1. **lunabot 的“只写变化 + 心跳”**：把写入量从“每档每分钟”降到“变化时 + 30 分钟心跳”，是 SQLite 能扛住 4 区服的关键。
2. **lunabot 的“固定档位集合”**：档位是产品配置，不是用户输入；我们把它固化成 34 档梯子。
3. **Haruki 的“结束前 1 小时拒绝预测”**：诚实的产品行为，直接照搬规则，不照搬它的多源实现。
4. **Haruki 的“新鲜度提示不阻塞结果”**（`notes/haruki-cloud.md:461-462`）：我们用 `stale` 字段 + 图上角标实现，不让警告变成错误。
5. **moebot 的反面教材**：`nearestRanking` 会把 200 名显示成 100 名的分；我们明确 `missing`。

**差异**：

- Haruki 把榜线推给 Tracker，我们自建采样器；因为邦多利没有现成 Tracker，且我们的游戏账号预算只有 1 req/s。
- lunabot 用“每活动一个 SQLite + 跨进程共享文件”，我们用一个库 + 明确 Store 接口；避免 lunabot 的“v2 写了但 bot 读不到”的路径耦合（`notes/lunabot.md:396-400`）。
- moebot 实时读公开 API，不存历史；我们要历史与预测，必须自存。
- 我们不做外部预测源聚合，直到邦多利出现可验证的第三方源；P0/P1 只做本地模型。

### 9.2 现有路径核对（本次已读）

| 路径 | 证明什么 |
|---|---|
| `internal/service/query.go:126-153` | 现有 `EventRanking` 的实现、默认档位、100 上限 |
| `internal/service/query.go:145` | 缓存键未排序 |
| `internal/service/query.go:81-82` | `/v1/profiles` 已排序，可对照 |
| `internal/config/config.go:81` | `CACHE_TTL_EVENT` 默认 30 秒 |
| `internal/httpapi/server.go:36` | 现有路由 |
| `internal/httpapi/handlers.go:100-117` | 现有 handler |
| `internal/upstream/gateway.go:36-39` | gateway ranking 路径 |
| `internal/upstream/openplatform.go:40-43` | 开放平台 ranking 路径 |
| `internal/upstream/httpclient.go:31-120` | 限速/超时/错误分类/`Retry-After` |
| `internal/upstream/upstream.go:33-47` | `IsRetryable` 语义 |
| `internal/upstream/router.go:97-127` | hybrid 回退逻辑 |
| `internal/store/store.go:92-138` | 现有四张表；没有 ranking 表 |
| `internal/store/store.go:39-57` | WAL、单写/多读 |
| `internal/cache/cache.go:82-96` | `cache.Key` 与 `FetchJSON` |
| `docs/api.md:59-62` | 现有 ranking 契约与 JSON 形状 |
| `docs/architecture.md:113-122` | 1 req/s 容量模型 |
| `docs/architecture.md:186-190` | `moenotes-ranking` 被列为“不在本仓库” |
| `README.md:153` | 历史榜线服务是待办 |
| `deploy/moenotes-api/config.example.toml:12-16` | 1000ms 间隔、32 排队、10s 超时、15s 缓存 |
| `deploy/docker-compose.yml:6,21,48` | 现有三个服务与端口 8080/8081/8082 |
| `deploy/.env.example` | 现有环境变量命名风格 |
| 插件 `main.py:182-204` | 指令正则按长度倒序 |
| 插件 `main.py:2674-2689` | 现有 `ranking` 分支 |
| 插件 `main.py:2703-2717` | 现有文本格式化（rank/point/profile.name） |
| 插件 `main.py:388-408` / `:410-458` | 后台任务启动/取消模式 |
| 插件 `main.py:1378-1387` | `unified_msg_origin` 提取 |
| 插件 `bdon/cloud.py:241-246` | 现有 `event_ranking` 客户端 |
| 插件 `bdon/constants.py:466-472` | 现有 ranking 别名 |
| 插件 `bdon/constants.py:101-138` | 区服时区表 |
| 插件 `bdon/models.py:743-786` | `Event` 字段 |
| 插件 `bdon/models.py:1520-1524` | `MasterEvent` 构建 |
| 插件 `bdon/models.py:3205` | `ranking_score = not _isRankingDisabled` |
| 插件 `bdon/render.py:101-102` | `num`/`pct` 过滤器 |
| 插件 `bdon/render.py:489-506` | `PageRenderer.render` |
| 插件 `tests/.data/masterdata/hk-tw-mo/MasterEvent.json` | `_startAt`/`_endAt`/`_isRankingDisabled` 的真实样例 |
| `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/haruki-cloud.md` | Haruki 榜线/预测事实 |
| `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/lunabot.md` | lunabot 采集/存储/预测事实 |
| `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/moebot-sekai.md` | moebot 榜线/预测事实 |

### 9.3 未验证清单

以下条目在实现前不能当成事实：

1. **上游是否接受一次 34 档、是否按请求档位返回**：cloud 契约允许最多 100 个（`internal/service/query.go:137-139`），但没有实测 34 档的响应大小/延迟/429 行为。
2. **`point` 的实际类型**：现有文档与插件样例都是整数（`docs/api.md:61`、`main.py:2703-2717`），但没有覆盖小数/字符串。
3. **ranking 响应是否包含活动 `start_at`/`end_at`**：现有文档只展示 `ranking` 数组；本设计不依赖它，事件窗口由插件同步。
4. **`_isRankingDisabled` 在所有活动上的语义**：样例活动 1 为 `true`；是否所有无榜活动都置位，未穷举。
5. **生产环境 MasterEvent 的实际路径**：本文只引用了插件测试夹具的路径；生产路径由插件数据目录决定。
6. **AstrBot 主动发送 API**：`Context.send_message` 的 session 构造未在插件中验证；订阅推送 P1 前必须实测。
7. **预测准确度**：没有历史活动样本，本文的 MAPE/Hit 门槛是验收目标，不是实测结果。
8. **TimescaleDB 版本**：连续聚合/压缩策略的语法随版本变化；落地时以部署的 Timescale 版本文档为准。
9. **多实例 SQLite**：本文只支持单实例；多实例必须换 Postgres 或加选主。
10. **真实 t2i 渲染**：本次未运行；`ranking.html` 的实际像素/字体表现未验证。

### 9.4 本次验证记录

本次只对**现有仓库**做了基线检查，没有运行 `moenotes-ranking`（尚未实现）：

```text
cd D:/Users/桌面/mzkbot/HotaruBot
GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe vet ./...
# 退出码 0，无输出

GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe test -count=1 ./...
# 以下为一次运行的结果；耗时随机器浮动
# ok  internal/cache 0.023s
# ok  internal/httpapi 0.621s
# ok  internal/secret 0.037s
# ok  internal/service 0.659s
# ok  internal/store 0.201s
# ok  internal/upstream 0.094s
# no test files: cmd/ournotes-cloud, internal/bootstrap, internal/config, internal/model
```

**未运行**：`scripts/check.sh`（它会先执行 `go fmt ./...`，会改写工作树；本次是只读设计任务，故拆成 `go vet` + `go test -count=1`）、插件 pytest、真实 gateway 采样、t2i 渲染、TimescaleDB 迁移。本文没有把“未运行”写成“通过”。

---

**一句话**：先把“固定 34 档、60 秒、只写变化 + 心跳”的采样与 SQLite 历史做扎实，再用回测决定预测是否上线；cloud 只做代理与降级，插件只做展示与订阅。
