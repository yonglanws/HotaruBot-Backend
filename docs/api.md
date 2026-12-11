# HotaruBot-Backend HTTP API 契约

- **服务入口**：`ournotes-cloud`（默认监听 `:8081`，仅限内网访问）
- **兼容前端**：`astrbot_plugin_bdon`（`v1.12.0`）
- **修订日期**：2026-12-10

---

## 1. 鉴权与通用规范

### 鉴权方式

| 路由前缀 | 鉴权要求 |
|---|---|
| `/healthz`、`/readyz` | 无需鉴权 |
| `/v1/*` | `Authorization: Bearer <CLOUD_API_KEY>` |
| `/v1/admin/*`、`/metrics` | `Authorization: Bearer <CLOUD_ADMIN_KEY>` |

### 错误格式与状态码

所有错误统一返回：

```json
{"error":{"code":"not_found","message":"..."}}
```

| 状态码 | 含义 |
|---|---|
| `400` | 参数或请求体不合法（`invalid_request`） |
| `401` | Bearer Token 缺失或无效 |
| `403` | 私有范围/属主核验未通过（`proof_required`），或管理员鉴权被禁用 |
| `404` | 资源不存在，或已核验属主但无可用存档 |
| `429` | 上游限流或组卡队列已满（`deck_queue_full`），可附带 `Retry-After` |
| `499` | 调用方取消请求（`request_canceled`） |
| `502` | 上游协议/传输失败或存档格式异常（`invalid_save`） |
| `503` | 上游、Worker、Ranking 服务或属主核验不可用 |
| `504` | 上游或内部请求超时（`request_timeout` / `ranking_timeout` / `save_timeout`） |

### 公开区服与 ID 规则

- `region` 仅支持 `tw`、`jp`、`en`、`kr`（大小写不敏感，服务端归一化为小写）。
- `profileId` 格式：`tw` 11 位且以 `2` 开头、`en` 以 `3` 开头、`kr` 以 `4` 开头；`jp` 为不超过 19 位的正整数。

---

## 2. 公开查询接口

### `GET /v1/profile/{region}/{profileId}`

查询玩家公开资料。明确的上游 404 会在进程内负缓存 20 秒。

```json
{
  "region": "tw",
  "profileId": "21111111111",
  "playerId": "player-uuid",
  "name": "玩家名",
  "rankExp": 1234,
  "lastUpdatedAt": 1700000000,
  "profileCard": {"name": "名片", "pages": 2, "thumbnailUrls": ["..."]},
  "favoriteMemberCard": {"cardId": 99, "awakeCount": 2, "cardRank": 3}
}
```

### `GET /v1/profile/{region}/{profileId}/card/{page}`

返回玩家自制名片原图（`image/png`），`page` 从 `1` 开始。

### `GET /v1/profiles/{region}?accountIds=id1,id2`

批量查询玩家基础信息（含 `level`、`avatarId`、`playerId`），最多 100 个 ID。后端会在入缓存键前对 `accountIds` 排序去重。

### `GET /v1/player/{region}/{playerId}/favorites`

返回玩家收藏统计（`{"totalFavorite": ...}`）。

### `GET /v1/event/{region}/{eventId}/ranking?ranks=1,10,100`

返回上游实时榜线 JSON（`{"ranking":[{"rank":1,"point":123,"profile":{...}}]}`）。`ranks` 最多 100 个正整数，默认 `1,10,100`；后端会在缓存前对 `ranks` 排序去重，调用方应按每条记录的 `rank` 字段匹配，不依赖数组顺序。

### `GET /v1/event/{region}/{eventId}/deck/{playerId}`

返回玩家活动卡组 JSON（`{"deck":{"name","totalPower","cards":[...]}}`）。注意此处 `playerId` 为 profile 返回中的 `playerId`（内部 UUID），非 `profileId`。

### `GET /v1/gacha/{region}/{gachaId}/rates`

返回上游卡池概率 JSON。

### `GET /v1/announcements/{region}?tab=ALL`

查询游戏公告，`tab` 可选 `ALL`、`OPENING_EVENTS`、`BUG`。

### `GET /v1/openplatform/invite`

返回存档授权邀请链接（未配置 `OPEN_PLATFORM_CLIENT_ID` 时返回 `503 client_id_not_configured`）：

```json
{
  "clientId": "app_...",
  "invite": "https://bdon.moe/account?invite=app_..."
}
```

> `OPEN_PLATFORM_INVITE` 应设为 `https://bdon.moe/account`；留空时默认返回 Open Platform 控制台地址而非存档授权页。

---

## 3. 榜线历史代理（`moenotes-ranking`）

前端统一通过 `ournotes-cloud` 访问榜线历史，未配置 `RANKING_BASE` 时以下接口返回 `503 ranking_disabled`。

| 方法 | `ournotes-cloud` 路径 | 转发目标（`moenotes-ranking`） | 默认缓存 TTL |
|---|---|---|---|
| `GET` | `/v1/ranking/events/{region}?status=&limit=` | `/v1/events/{region}` | `300s` |
| `GET` | `/v1/ranking/events/{region}/{eventID}/line?ranks=` | `/v1/events/{region}/{eventID}/line` | `10s` |
| `GET` | `/v1/ranking/events/{region}/{eventID}/history?ranks=&from=&to=&step=` | `/v1/events/{region}/{eventID}/history` | `60s` |
| `POST` | `/v1/ranking/events/sync` | `/v1/admin/events/import`（使用 `RANKING_ADMIN_KEY`） | — |

- **`status`**：`upcoming` / `ongoing` / `ended` / `all`；`limit` 1–100（默认 20）。
- **`step`**：`raw` / `5m` / `1h` / `1d`；`from`/`to` 接受 Unix 秒或 RFC3339。
- **关键语义**：
  - `line.tiers[].missing=true` 表示暂无样本（`score: null`），不以邻近档位替代。
  - `stale=true` 条件：`now - lastSuccessAt > max(3 × interval, 180s)`。
  - `history.gaps` 仅统计 `ranking_poll_log` 中的采样断档。

---

## 4. 公开资料绑定（元数据）

绑定仅作为聊天发送者的公开资料书签，**不代表存档属主已核验**。受信前端对 `bot:` 命名空间必须携带以下范围头（任一冲突或越权返回 `403 proof_required`）：

```http
X-BDON-Platform: bot:<28位十六进制>
X-BDON-Sender: <稳定非空发送者ID，不得为 default>
X-BDON-Region: tw|jp|en|kr
```

- **`POST /v1/bindings`**：请求体 `{"platform","platformUserId","region","profileId"}`，`region` 与范围头必须一致。会尽力查询公开 profile 补全 `playerId` / `displayName`（上游 404 拒绝创建）。同服换绑保留 `bindingId`、推进 `generation`、不继承旧存档。
- **`GET /v1/bindings/{platform}/{userId}`**：`X-BDON-Region` 存在时按区服过滤，省略时返回该发送者全部区服的绑定列表。
- **`DELETE /v1/bindings/{bindingId}`**：必须同时匹配平台、发送者与区服。成功返回 `204`，并级联删除对应存档快照；不撤销 Open Platform 上的授权。

---

## 5. 私有接口：属主核验与加密存档

以下接口除 `Authorization: Bearer` 外，**必须**同时携带私聊作用域头（响应均带 `Cache-Control: no-store`）：

```http
X-BDON-Platform: bot:<28位十六进制>
X-BDON-Sender: <发送者ID>
X-BDON-Region: tw|jp|en|kr    # 仅 GET /v1/deck/jobs/{jobId} 可省略
X-BDON-Audience: private      # 群聊或非 private 一律返回 403 proof_required
```

> **重要**：所有私有接口均要求服务端配置独立属主核验器（`SaveOwnerVerifier`）。当前生产默认未接入核验器，以下接口会统一返回 `403 proof_required`。

### `GET /v1/bindings/{bindingId}/save-access`

校验当前属主状态但不读取或下载存档，返回当前版本锁：

```json
{"bindingId":1,"region":"tw","profileId":"21111111111","generation":1,"snapshotVersion":0,"proofVersion":"example-revision"}
```

`snapshotVersion: 0` 表示当前尚无有效快照。

### `POST /v1/saves/import`

请求体 `{"bindingId": 1}`。核验通过后从 Open Platform 下载 gzip 存档、核对 `_player._profileId`、AES-256-GCM 加密入库并推进 `snapshotVersion`，返回 `InventorySummary`（含 `counts`、`memberCardIds`、`topLevelKeys` 等），绝不返回 `_player` 原文。

### `GET /v1/inventory/{bindingId}`

返回当前已核验快照的 `InventorySummary`（不读取密文）；无可用快照返回 `404 not_found`。

### `GET /v1/saves/progression/{bindingId}?autoImport=1&refresh=0`

在内存中解密存档并提取角色经验、歌曲通关/FC/AP、高分评级与激奏进度摘要（供前端渲染 1160×688 资料卡与歌曲进度页）。`autoImport=1` 且无可用快照时自动触发导入；`refresh=1` 强制重新拉取。

---

## 6. 组卡接口（Haneoka）

### `GET /v1/deck/catalog/{region}`

代理 `haneoka-worker` 的 `/v1/catalog/{intl|jp}`（缓存 1 小时），返回 `events`、`musics`、`challengeMusics`、`memberCards`、`supportCards`、`characters`、`bands`。未配置 `HANEOKA_WORKER_URL` 时返回 `503 not_configured`。

### `POST /v1/deck/jobs`

需要私聊作用域与当前已核验的存档快照（`snapshotVersion > 0`）：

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

支持的 `goal.kind`：

| `kind` | 说明 | 核心参数 |
|---|---|---|
| `eventPoints` | 活动 PT（默认） | `eventId` + `songId` |
| `eventItems` | 活动徽章 | `eventId` + `songId` |
| `eventPointsSkip` | 跳过券期望 PT | `eventId` + `songId` |
| `score` | 自由 Live 得分 | `songId` |
| `skipScore` | 跳过券得分 | `songId` |
| `power` | 纯综合力 | 无需 `songId` |
| `battle` | 撃奏 Live（支持 `metric`） | `songId` |
| `mission` | 单人 Mission（支持 `metric`） | `songId` |
| `challenge` | 挑战曲冲榜 | `eventId` + `songId` 或 `challengeMusicId` |
| `challengePoints` / `cp` | 每局挑战点数 | `eventId` + `songId` |
| `challengeSkip` | 挑战 Skip（消耗 CP） | `challengeMusicId` + `consumption` |

成功入队返回 `202` 与任务元信息（`status: "queued"`）；队列满返回 `429 deck_queue_full` + `Retry-After: 5`；未配置 worker 返回 `status: "unavailable"`。

### `GET /v1/deck/jobs/{jobId}`

校验发送者、绑定代次、快照及证明版本一致后返回任务状态（`queued` / `running` / `done` / `failed` / `unavailable`），版本不匹配返回 `403 proof_required`。完成时 `result` 中固定携带 Haneoka 署名：

```json
"attribution": "Team-building algorithm from Haneoka — https://haneoka.org"
```

---

## 7. 运维与监控接口

| 方法 | 路径 | 鉴权 | 说明 |
|---|---|---|---|
| `GET` | `/healthz` | 无 | 进程存活探针（固定 `{"status":"ok"}`） |
| `GET` | `/readyz` | 无 | 就绪探针（`Ping` SQLite，异常返回 `503 not_ready`） |
| `GET` | `/v1/status` | `CLOUD_API_KEY` | 缓存命中、队列深度、绑定/存档数、上游请求与熔断状态 |
| `GET` | `/v1/admin/status` | `CLOUD_ADMIN_KEY` | 同 `/v1/status` |
| `POST` | `/v1/admin/cache/purge` | `CLOUD_ADMIN_KEY` | 请求体 `{"prefix":"..."}`；空前缀清理过期项，返回 `{"deleted":N}` |
| `GET` | `/metrics` | `CLOUD_ADMIN_KEY` | Prometheus 文本指标（`hotarubot_ready` / `cache` / `deck` / `upstream` / `ranking`） |
