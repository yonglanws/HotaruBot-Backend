# HTTP API

所有 `/v1` 接口需要：

```http
Authorization: Bearer <CLOUD_API_KEY>
```

`/v1/admin/*` 使用 `CLOUD_ADMIN_KEY`。`/healthz` 不需要鉴权。

错误统一为：

```json
{"error":{"code":"not_found","message":"..."}}
```

| 状态 | 含义 |
|---|---|
| 400 | 参数/请求体不合法 |
| 401 | Bearer 缺失或错误 |
| 404 | 玩家/绑定/存档/任务不存在 |
| 429 | 上游限流；带 `Retry-After` |
| 502 | 上游协议/传输失败 |
| 503 | 上游维护/未配置/游戏会话不可用 |
| 504 | 上游超时 |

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

### `GET /v1/event/{region}/{eventId}/ranking?ranks=1,10,100`

返回上游原始 JSON（`{"ranking":[{"rank":1,"point":123,"profile":{...}}]}`）。
`ranks` 最多 100 个正整数，默认 `1,10,100`。

### `GET /v1/event/{region}/{eventId}/deck/{playerId}`

返回上游原始卡组 JSON（`{"deck":{"name","totalPower","cards":[...]}}`）。
`playerId` 是 profile 里的 `id`，不是 `profileId`。

### `GET /v1/gacha/{region}/{gachaId}/rates`

返回上游卡池概率 JSON。

### `GET /v1/announcements/{region}?tab=ALL`

`tab`：`ALL` / `OPENING_EVENTS` / `BUG`。

## 绑定

### `POST /v1/bindings`

```json
{"platform":"qq","platformUserId":"12345","region":"tw","profileId":"21119987976"}
```

会尽力读取公开 profile 填充 `playerId`/`displayName`；404 会拒绝绑定，
上游临时不可用时仍允许绑定（后续查询可补齐）。

### `GET /v1/bindings/{platform}/{userId}`

```json
{"bindings":[{"id":1,"platform":"qq","platformUserId":"12345","region":"tw","profileId":"21119987976"}]}
```

### `DELETE /v1/bindings/{bindingId}`

204；同时删除该绑定的存档快照。

## 存档 / 卡池

### `POST /v1/saves/import`

```json
{"bindingId":1}
```

后端用 `saves:read` 从 StarMoe Open Platform 下载 gzip 存档，解析 `_player`，
加密落库，返回摘要：

```json
{
  "region":"tw",
  "profileId":"21119987976",
  "name":"玩家名",
  "saveServer":"intl",
  "accountId":"21119987976",
  "sha256":"...",
  "importedAt":"2026-12-07T10:00:00Z",
  "counts":{"_memberCards":123,"_supportCards":45},
  "memberCardCount":123,
  "supportCardCount":45,
  "memberCardIds":[101,102],
  "topLevelKeys":["_characters","_memberCards"]
}
```

原始 `_player` 不返回；它用 AES-256-GCM 加密存储，仅组卡 worker 内部读取。

### `GET /v1/inventory/{bindingId}`

返回同一份摘要。

## 开放平台授权

### `GET /v1/openplatform/invite`

返回存档授权邀请链接；Client ID 只出现在 URL 里，Secret 不会返回。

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
{"id":"...","status":"queued","bindingId":1,"region":"tw","eventId":4}
```

`HANEOKA_WORKER_URL` 为空时直接返回 `status: "unavailable"`。
配置后，后端会 `POST {HANEOKA_WORKER_URL}/v1/recommend`，请求体包含
`region/profileId/eventId/songId/difficulty/goal/player`，`player` 是解密后的
`_player` 对象。

### `GET /v1/deck/jobs/{jobId}`

返回 `queued` / `running` / `done` / `failed` / `unavailable`。`done` 时
`result` 是 worker 的精简结果：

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

`failed` 时带 `error`；如果 worker 已返回结构化错误，`result.errors` 里也有
原始 `haneoka-...` 诊断。

## 运维

### `GET /v1/status`

```json
{
  "upstreamMode":"hybrid",
  "gatewayConfigured":true,
  "openPlatformConfigured":true,
  "haneokaConfigured":true,
  "cacheEntries":42,
  "bindings":1,
  "saveImports":1
}
```

### `GET /v1/admin/status`

同上，使用 `CLOUD_ADMIN_KEY`。

### `POST /v1/admin/cache/purge`

```json
{"prefix":"profile:"}
```

`prefix` 为空时清理过期项；返回 `{"deleted":N}`。
