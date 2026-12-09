# HTTP API

所有 `/v1` 接口需要：

```http
Authorization: Bearer <CLOUD_API_KEY>
```

`/v1/admin/*` 使用 `CLOUD_ADMIN_KEY`。`/healthz` 与 `/readyz` 不需要鉴权。

错误统一为：

```json
{"error":{"code":"not_found","message":"..."}}
```

| 状态 | 含义 |
|---|---|
| 400 | 参数/请求体不合法 |
| 401 | Bearer 缺失或错误 |
| 403 | 私有范围、属主证明或版本不匹配（`proof_required`）；也用于部分运维鉴权错误 |
| 404 | 公开资源不存在，或已经核验属主但没有可用存档 |
| 429 | 上游限流或组卡队列已满；已知等待时间带 `Retry-After` |
| 499 | 调用方取消请求（`request_canceled`） |
| 502 | 上游协议/传输失败 |
| 503 | 上游或属主核验服务不可用、未配置或游戏会话不可用 |
| 504 | 上游或请求超时（如本地请求的 `request_timeout`） |

## 查询

### `GET /v1/profile/{region}/{profileId}`

`region` 为 `tw` / `jp` / `en` / `kr`。国际服资料 ID 为 11 位（2/3/4 前缀），
日服为正整数。

```json
{
  "region": "tw",
  "profileId": "21119987976",
  "playerId": "player-uuid",
  "name": "玩家名",
  "rankExp": 1234,
  "lastUpdatedAt": 1700000000,
  "profileCard": {"name": "名片", "pages": 2, "thumbnailUrls": ["..."]},
  "favoriteMemberCard": {"cardId": 99, "awakeCount": 2, "cardRank": 3}
}
```

### `GET /v1/profile/{region}/{profileId}/card/{page}`

返回 `image/png`，`page` 从 1 开始。

### `GET /v1/profiles/{region}?accountIds=21119987976`

批量查询玩家基础信息（含 `level`、`avatarId`、`playerId`），最多 100 个 ID。

### `GET /v1/player/{region}/{playerId}/favorites`

返回玩家收藏统计（`{"totalFavorite": ...}`）。

### `GET /v1/event/{region}/{eventId}/ranking?ranks=1,10,100`

返回上游原始 JSON（`{"ranking":[{"rank":1,"point":123,"profile":{...}}]}`）。
`ranks` 最多 100 个正整数，默认 `1,10,100`。

`ranks` 在入缓存键之前会**排序去重**：`1,10,100`、`100,10,1` 和 `100,1,1,10` 共用
同一个缓存条目，也只打一次上游。上游返回的每条记录自带 `rank` 字段，调用方按 `rank`
取值即可，不要依赖返回顺序与请求顺序一致。

### `GET /v1/event/{region}/{eventId}/deck/{playerId}`

返回上游原始卡组 JSON（`{"deck":{"name","totalPower","cards":[...]}}`）。
`playerId` 是 profile 里的 `id`，不是 `profileId`。

### `GET /v1/gacha/{region}/{gachaId}/rates`

返回上游卡池概率 JSON。

### `GET /v1/announcements/{region}?tab=ALL`

`tab`：`ALL` / `OPENING_EVENTS` / `BUG`。

## 绑定（公开资料元数据）

绑定只是发送者保存的公开资料书签。填充 `playerId` / `displayName` 的公开资料查询、应用 Bearer、
Open Platform 开发者密钥或 `saves:read` 授权均不证明聊天发送者拥有存档。

受信客户端对新绑定使用 `X-BDON-Platform: bot:<28 位十六进制>`（稳定的适配器/Bot 命名空间）
和 `X-BDON-Sender`（稳定且非空，不得使用 `default`）。创建、删除必须携带区服头
`X-BDON-Region: tw|jp|en|kr`；列表带该头时只查该服，省略时只查该发送者的全部区服。
元数据不要求私聊或独立存档证明。使用任一 `X-BDON-*` 范围头时，不匹配的请求返回
403 `proof_required`，不会带出别的发送者或区服的绑定。

为兼容旧客户端，未带这四个头的请求仍可创建、列出、删除非 `bot:` 命名空间的旧公开元数据；
不得据此触碰 `bot:` 行（按 ID 删除时与不存在一样返回 404），也不能访问下述私有接口。

### `POST /v1/bindings`

```json
{"platform":"bot:0123456789abcdef0123456789ab","platformUserId":"sender","region":"tw","profileId":"21119987976"}
```

`platform` / `platformUserId` 必须与范围头完全一致，规范化后的 `region` 必须等于区服头。会尽力
读取公开 profile 填充 `playerId` / `displayName`；404 会拒绝绑定，上游临时不可用时仍允许。相同
发送者同服换绑保留绑定 ID、推进内部代次，不继承旧目标的存档。导入不会改写公开字段。

### `GET /v1/bindings/{platform}/{userId}`

路径中的平台和发送者必须与范围头完全一致。路径尾段 `save-access` 保留给下述私有接口。

```json
{"bindings":[{"id":1,"platform":"bot:0123456789abcdef0123456789ab","platformUserId":"sender","region":"tw","profileId":"21119987976"}]}
```

### `DELETE /v1/bindings/{bindingId}`

按 ID 与平台、发送者、区服同时匹配；成功返回 204，级联删除该绑定的存档快照，使旧组卡任务不可见。
解绑不代表在 Open Platform 撤销授权。

## 私有接口：属主核验、存档及组卡任务

除应用 Bearer 外，下述 `save-access`、导入、库存、进度、组卡创建和查询需要：

```http
X-BDON-Platform: bot:0123456789abcdef0123456789ab
X-BDON-Sender: sender
X-BDON-Region: tw
X-BDON-Audience: private
```

`private` 是唯一允许的私有场景值，群聊/其他场景禁止。仅 `GET /v1/deck/jobs/{jobId}` 可以省略区服头，
由服务端从该发送者的任务元数据确定；若显式给出区服，必须精确匹配。缺失、冲突或错误的范围、绑定或
任务不匹配、没有属主证明及旧任务版本均返回相同的 403 `proof_required`，不确认对象是否存在。私有响应
带 `Cache-Control: no-store`。

应用身份由服务端配置 `OPEN_PLATFORM_CLIENT_ID`，不会采用请求头或 Bearer 的值作为应用标识。独立
核验器须证明应用、Bot 命名空间、发送者、区服、公开资料 ID 与实际下载账号的关联，并给出可撤销、
不可复用的证明版本。**目前没有文档支持的 StarMoe 终端用户回调，也没有生产核验器、签发接口或配置
旁路。部署默认只提供公开查询和绑定元数据，配置 Client ID、开发者密钥或邀请链接不解除私有限制。**

### `GET /v1/bindings/{bindingId}/save-access`

已核验时返回 200（不解密或下载存档）：

```json
{"bindingId":1,"region":"tw","profileId":"21119987976","generation":1,"snapshotVersion":0,"proofVersion":"example-revision"}
```

`bindingId`、`generation`、`snapshotVersion` 是整数；`proofVersion` 是非空、不透明且非密钥的字符串。
仅此接口以 `snapshotVersion: 0` 表示当前没有可用快照（包括只有旧版或旧证明的快照）。每次成功导入
推进快照版本。导入、库存、进度的成功响应具有同样的身份和版本字段；组卡任务有 `bindingId`、`region`
和三个版本字段，不带 `profileId`。发送私有结果前客户端可再次读取 `save-access` 并检查版本一致。

### `POST /v1/saves/import`

```json
{"bindingId":1}
```

核验通过后，后端才用 `saves:read` 从 StarMoe Open Platform 下载已验证账号的 gzip 存档，
核对 `_player._profileId`，加密落库，返回摘要：

```json
{
  "bindingId":1,
  "region":"tw",
  "profileId":"21119987976",
  "generation":1,
  "snapshotVersion":1,
  "proofVersion":"example-revision",
  "name":"玩家名",
  "saveServer":"intl",
  "accountId":"51",
  "sha256":"...",
  "importedAt":"2026-12-07T10:00:00Z",
  "counts":{"_memberCards":123,"_supportCards":45},
  "memberCardCount":123,
  "supportCardCount":45,
  "memberCardIds":[101,102],
  "topLevelKeys":["_characters","_memberCards"]
}
```

`profileId` 是公开绑定目标，`accountId` 是核验器确认、且从下载内容再次核对的实际账号；两者不能互换。
下载内容缺少账号或账号不一致返回 502 `invalid_save`，不会覆盖旧快照。原始 `_player` 不返回，只以
AES-256-GCM 密文落库。下载期间换绑、解绑、证明失效或快照被并发替换时，旧请求无法写入当前绑定，
返回 `403 proof_required`；请重新检查 `save-access`。旧版缺失属主证明的密文不会在迁移时被解密或
补发证明；必须在获得有效证明后重新导入。

上游 429/超时分别返回 `429 save_rate_limited`（可带 `Retry-After`）/`504 save_timeout`。平台 404 返回
`404 save_unavailable`，不代表已确认不存在、无权或被撤销；其他不可取得的下载返回 502 或 503
`save_unavailable`。独立核验服务若明确不可用、限流或超时，分别返回 `503 proof_unavailable`、
`429 proof_rate_limited` 或 `504 proof_timeout`，均不会放行。

### `GET /v1/inventory/{bindingId}`

返回当前已核验快照的同一份摘要，不读取密文。已有证明但没有可用快照时返回 404 `not_found`。

### `GET /v1/saves/progression/{bindingId}?autoImport=1&refresh=0`

从加密存档解密提取角色经验、歌曲通关/FC/AP、高分评级、持有卡与激奏进度摘要（用于渲染 1160×688 资料卡与歌曲进度页），不返回原始 `_player`。`autoImport=1` 时若无合格快照会自动触发一次核验后的导入，`refresh=1` 时强制重新拉取；它们都不放宽核验。两者均未开启且没有可用快照时返回 404 `not_found`。

## 开放平台授权

### `GET /v1/openplatform/invite`

`Client ID` 为公开应用标识，Secret 不会返回。邀请链接用于授予开发者下载权限，不核验聊天发送者或存档属主。

```json
{
  "clientId": "app_...",
  "invite": "https://bdon.moe/open-platform?invite=app_..."
}
```

未配置 `OPEN_PLATFORM_CLIENT_ID` 时返回 503 `client_id_not_configured`。

## 组卡

### `GET /v1/deck/catalog/{region}`

返回 worker 当前数据集的目录（按 `region` 映射到 `intl` / `jp`，缓存 1 小时）：

```json
{
  "events":[{"id":4,"itemId":71,"startAt":"2026/10/28 12:00:00","endAt":"2026/11/07 14:59:59"}],
  "musics":[{"id":100001,"difficulties":["easy","normal","hard","expert"],"hasLuck":false,
             "title":{"ja":"迷星叫","zh-Hans":"迷星叫"},"phonetic":{"ja":"まよいうた"},
             "jacket":"jkt_001_100001","musicType":1}],
  "challengeMusics":[{"id":1,"eventId":1,"musicId":100109,"musicType":2,"missions":[0,0,0]}],
  "memberCards":[{"id":12,"characterId":1,"rarity":4,"cardType":5,"levelGroup":1}],
  "supportCards":[{"id":70,"characterIds":[1],"rarity":4,"cardType":5}],
  "characters":[{"id":1,"bandId":1,"name":{"zh-Hans":"高松灯"},"color":"#77BBDD"}],
  "bands":[{"id":1,"name":{"zh-Hans":"MyGO!!!!!"}}]
}
```

未配置 `HANEOKA_WORKER_URL` 时返回 503 `not_configured`。

### `POST /v1/deck/jobs`

```json
{
  "bindingId": 1,
  "eventId": 4,
  "songId": 100001,
  "difficulty": "expert",
  "goal": {
    "kind": "eventPoints",
    "consumption": 0,
    "aggregation": "expected",
    "k": 5,
    "timeLimitMs": 20000,
    "vipRank": 1
  }
}
```

`goal.kind`：

| kind | 说明 | 需要 |
|---|---|---|
| `eventPoints` | 活动 PT（默认） | `eventId` + `songId` |
| `eventItems` | 活动徽章 | `eventId` + `songId` |
| `eventPointsSkip` | 跳过券的期望 PT | `eventId` + `songId` |
| `score` | 自由 Live 得分 | `songId` |
| `skipScore` | 跳过券得分 | `songId` |
| `power` | 纯综合力 | 无 |
| `battle` | 撃奏 Live；`metric` 可为 score/eventPoints/eventItems/challengePoints | `songId` |
| `mission` | 单人 Mission；`metric` 同上 | `songId` |
| `challenge` | 挑战曲冲榜 | `eventId` + `songId` 或 `goal.challengeMusicId` |
| `challengePoints` / `cp` | 每局挑战点数（普通 Live） | `eventId` + `songId` |
| `challengeSkip` | 挑战 Skip（消耗 CP） | `challengeMusicId` + `consumption` |

可选：`aggregation`（expected/maximum）、`metric`、`timeLimitMs`（1000–120000）、
`accuracy`/`play`（great/good/bad/miss/just、`missEvery`、`frameRate`、
`cumulativeTiming`）、`leader`、`includeMembers`、`excludeMembers`、
`includeSnaps`、`excludeSnaps`、`noSnaps`、`bindings`（成员—支援绑定）、
`minMissionMembers`、`musicIds`（多曲，不能与 `songId` 同用）、`multiSong`
（individual/mean）、`room`（mode/players/othersAverageScore）、`rank`/`ranks`、
`challengeMusicId`、`powerSong`/`eventParameter`、`seedJson`。
`consumption` 为 0–10；挑战场景为 200/400/800/1600 CP。`k` 为 1–20。
`vipRank` 默认 1（存档不含 VIP 等级）。

返回 202 + 任务：

```json
{"id":"...","status":"queued","bindingId":1,"region":"tw","eventId":4,"generation":1,"snapshotVersion":1,"proofVersion":"example-revision"}
```

创建必须有当前已核验的快照；以当前绑定代次、快照版本和证明版本写入任务，队列入口不读 BLOB。
任务进入有界队列，由 `DECK_MAX_CONCURRENT` 个 worker 并发消费；队列容量为
`DECK_QUEUE_SIZE`（默认 `max(16, 并发数 × 8)`）。队列已满时返回
429 `deck_queue_full`，带 `Retry-After: 5`，任务标记为 `failed`。

`HANEOKA_WORKER_URL` 为空时直接返回 `status: "unavailable"`。
配置后，后端会 `POST {HANEOKA_WORKER_URL}/v1/recommend`，请求体包含
`region/profileId/eventId/songId/difficulty/goal/player`，`player` 是解密后的
`_player` 对象。

### `GET /v1/deck/jobs/{jobId}`

确认当前发送者、绑定代次、快照和证明版本与任务一致后，才返回
`queued` / `running` / `done` / `failed` / `unavailable`；否则统一返回 403 `proof_required`。
计算前与写入结果前均重校验，过期任务的结果不再保存或提供。`done` 的 `result` 是 worker 精简结果：

```json
{
  "status": "ok",
  "engine": {"name":"Haneoka","commit":"...","patchSha256":"..."},
  "dataset": {"line":"intl","region":"tw","sha256":"..."},
  "attribution": "Team-building algorithm from Haneoka — https://haneoka.org",
  "result": {
    "phase": "done",
    "exitReason": "complete",
    "proven": true,
    "elapsedMs": 117,
    "goalKind": "challengeLive",
    "metric": {"kind": "score"},
    "cards": {
      "members": {"12": {"id":12,"characterId":12,"level":1,"rank":1,"awakeCount":1,"liveSkillLevel":1,"performanceSkillLevel":1}},
      "supports": {"70": {"id":70,"characterIds":[6,7],"rank":1}}
    },
    "teams": [{
      "rank": 1, "power": 57447, "score": 234665, "payoff": 31,
      "bonusPercent": 110,
      "members": [12,15,11,13,14],
      "snaps": [70,51,61,null,1]
    }]
  }
}
```

`failed` 时带固定的 `error`；worker 繁忙、超时或不可用给不同提示，不透传原始诊断、请求或存档。

## 运维

### `GET /healthz`

进程存活探针，不访问数据库，固定返回 `{"status":"ok"}`。

### `GET /readyz`

就绪探针，`Ping` 一次 SQLite。成功返回 200 `{"status":"ready"}`，
失败返回 503 `{"error":{"code":"not_ready",...}}`。容器 healthcheck 使用此接口。

### `GET /v1/status`

```json
{
  "upstreamMode":"hybrid",
  "gatewayConfigured":true,
  "openPlatformConfigured":true,
  "haneokaConfigured":true,
  "cacheEntries":42,
  "bindings":1,
  "saveImports":1,
  "deckQueueDepth":0,
  "deckQueueCap":16,
  "deckActive":0,
  "cache":{"memoryHits":120,"storeHits":8,"misses":3,"memoryEntries":31,"memoryBytes":184320},
  "upstream":{
    "gatewayRequests":128,
    "gatewayErrors":2,
    "openRequests":5,
    "openErrors":0,
    "fallbacks":1,
    "circuitSkips":0,
    "gatewayCircuitOpen":false
  }
}
```

`cacheEntries` 是 L2（SQLite）条目数，`cache.*` 是两级缓存命中统计
（L1 内存 LRU → L2 SQLite）。L1 最多 512 条、单条 2 MiB、总计 64 MiB。
`upstream.gatewayCircuitOpen` 为 true 时表示
网关熔断中（连续 5 次可重试失败，冷却 30 秒），此期间 hybrid 模式直接走
开放平台；`gatewayOpenUntil` 给出预计恢复时间。

### `GET /v1/admin/status`

同上，使用 `CLOUD_ADMIN_KEY`。

### `POST /v1/admin/cache/purge`

```json
{"prefix":"profile:"}
```

`prefix` 为空时清理过期项；返回 `{"deleted":N}`。

## 榜线历史（cloud 代理 + 独立服务）

`moenotes-ranking`（`cmd/moenotes-ranking`）是独立进程。插件只认识 cloud，因此读接口
统一走 cloud 的 `/v1/ranking/*`（X-02 已落地），由 cloud 显式转发到 ranking；
`RANKING_BASE` 为空时返回 503 `ranking_disabled`。插件侧 `查榜` / `榜线历史` 已接线（X-03），
管理员 `同步榜线活动` 通过 `/v1/ranking/events/sync` 导入日历（X-05）。
字段语义与完整示例见 [`ranking-service.md`](ranking-service.md) §4。

### cloud 代理（插件调用这一层）

`Authorization: Bearer <CLOUD_API_KEY>`；`/v1/ranking/events/sync` 也用同一个 key
（聊天侧由插件要求管理员），cloud 转发时改用 `RANKING_ADMIN_KEY`。

| 方法 | cloud 路径 | 转发到 ranking |
|---|---|---|
| GET | `/v1/ranking/events/{region}?status=&limit=` | `/v1/events/{region}` |
| GET | `/v1/ranking/events/{region}/{eventID}/line?ranks=` | `/v1/events/{region}/{eventID}/line` |
| GET | `/v1/ranking/events/{region}/{eventID}/history?ranks=&from=&to=&step=` | `/v1/events/{region}/{eventID}/history` |
| POST | `/v1/ranking/events/sync` | `/v1/admin/events/import`（`RANKING_ADMIN_KEY`） |

- 缓存键：`ranking:events:<region>:<status>:<limit>`、
  `ranking:line:<region>:<eventID>:<sorted-ranks>`、
  `ranking:history:<region>:<eventID>:<sorted-ranks>:<from>:<to>:<step>`；
  TTL 默认 10s/60s/300s。`ranks` 先排序去重。
- 错误映射：404 原样；429 + `Retry-After`；503 `database_unavailable` → 503
  `ranking_unavailable`；超时 → 504 `ranking_timeout`；其他 5xx / 凭据错误 → 502
  `ranking_upstream`；`RANKING_BASE` 空 → 503 `ranking_disabled`。
- 轻量熔断：连续 3 次可重试失败后冷却 30 秒，期间直接 503 `ranking_unavailable`。
- 旧 `GET /v1/event/{region}/{eventID}/ranking` 行为不变，仍是实时降级路径。

### ranking 直连（运维/调试）

- Base URL：`http://moenotes-ranking:8083`。
- 鉴权：`/v1/*` 用 `Authorization: Bearer <RANKING_API_KEY>`；`/v1/admin/*` 用
  `RANKING_ADMIN_KEY`；`/healthz`、`/readyz` 不需要鉴权。
- 错误格式与 cloud 一致：`{"error":{"code":"…","message":"…"}}`。
- 时间一律 Unix 秒（UTC）；`from`/`to` 也接受 RFC3339。
- `ranks` 逗号分隔，服务端排序去重，最多 100 个，默认 `1,10,100`。
- 缓存：`line` `max-age=10`，`history` `max-age=60`，`events` `max-age=300`。

| 方法 | 路径 | 用途 |
|---|---|---|
| GET | `/v1/events/{region}?status=&limit=` | 活动日历；`status` 为 `upcoming`/`ongoing`/`ended`/`all` |
| GET | `/v1/events/{region}/{eventID}/line?ranks=` | 当前线：点数、1h 增量、时速、`stale`、`missing` |
| GET | `/v1/events/{region}/{eventID}/history?ranks=&from=&to=&step=` | 历史曲线；`step` 为 `raw`/`5m`/`1h`/`1d` |
| GET | `/v1/health` | 事件/采样摘要 |
| GET | `/healthz` / `/readyz` | 进程 / SQLite 探针 |
| POST | `/v1/admin/events/import` | 导入活动日历（Unix 秒） |
| PUT | `/v1/admin/tiers/{region}` | 覆盖档位梯子 |
| POST | `/v1/admin/sampling/{region}/{eventID}` | 手动 `start`/`stop` 采样 |

关键语义：

- `line.tiers[].missing=true` 表示该档位没有样本，`score` 为 `null`；**不返回邻居点数**。
- `history.gaps` 只来自 `ranking_poll_log`（采样器断档），不受“档位没变化”的心跳影响；
  没有 poll log 时 `gapsAvailable=false`。
- `stale` 的判定是 `now - lastSuccessAt > max(3 × interval, 180s)`。
- 预测、订阅与回测尚未实现（Later）。

## Prometheus 指标

- Cloud `GET /metrics`：与 API 同一内网监听，使用 Bearer `CLOUD_ADMIN_KEY`（未配置为
  403，凭据错误为 401）。Prometheus 0.0.4 文本，不缓存。`hotarubot_ready` 与
  `/readyz` 用同一 SQLite 探测，失败为 `0`；进程计数仍可抓取。
- `hotarubot_cache_*` 包含 L1/L2 命中、miss、L1 条目与字节数；`hotarubot_deck_*` 包含
  队列深度/容量、运行中与失败数，以及执行时间 `sum/count`（不含排队）。
- `hotarubot_upstream_*` 按固定 provider/mode 标注调用、错误（含明确的 4xx）、HTTP 响应、429、
  回退与熔断。429 比率以收到的 HTTP 响应为分母，不把本机排队、限流等待或传输失败算作响应。
  `hotarubot_ranking_*` 记录 cloud 的历史代理调用、错误、熔断。HTTP 响应只按
  状态码聚合，不输出路径、活动或玩家 ID。
- ranking `GET /metrics` 只通过独立的 `RANKING_METRICS_ADDR` 提供，默认关闭；只能在
  内网开放。指标语义见 [`ranking-service.md`](ranking-service.md#48-健康与指标)。
