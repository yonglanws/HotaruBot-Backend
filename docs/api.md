# HotaruBot-Backend HTTP API 契约

- **服务入口**：`ournotes-cloud`（默认监听 `:8081`，仅限内网访问）
- **兼容前端**：`astrbot_plugin_bdon`（`v1.13.0`）
- **修订日期**：2026-12-26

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
| `400` | 参数或请求体不合法（`invalid_request` / `invalid_body`） |
| `401` | Bearer Token 缺失或无效 |
| `403` | 私有范围/属主核验未通过（`proof_required`），或管理员鉴权被禁用 |
| `404` | 资源不存在，或已核验属主但无可用存档 |
| `429` | 上游或配对服务限流、配对发起冷却（`binding_link_rate_limited`）、属主核验配额耗尽（`owner_verifier_rate_limited`）、组卡队列已满（`deck_queue_full`）或单发送者组卡任务过多（`deck_user_limit`）；其中 `deck_queue_full`（含 sim 容量或队列满）与 `deck_user_limit` 恒附带 `Retry-After: 5`，其余上游或配对限流在提供重试时间时附带 `Retry-After` |
| `499` | 调用方取消请求（`request_canceled`） |
| `500` | 未分类内部错误或 panic 恢复（`code="internal"`，message 固定为 `internal server error`，不泄露内部细节） |
| `502` | 上游协议/传输失败或存档格式异常（`invalid_save`） |
| `503` | 上游、Worker、Ranking、配对服务（`binding_links_disabled`）或属主核验不可用，以及本地缓存后台加载并发超限（`overloaded`：不同缓存键的并发后台加载 flight 数达到上限 `defaultMaxFlights`（默认 256）时拒绝新键加载，message 固定为 `service is busy; retry shortly`，不附带 `Retry-After`，稍后重试即可；缓存命中与加入已有加载不计入该上限） |
| `504` | 上游或内部请求超时（`request_timeout` / `ranking_timeout` / `save_timeout` / `binding_link_timeout`） |

`/v1/binding*`、`/v1/saves*`、`/v1/inventory*` 与 `/v1/deck*` 路径上的上游或内部依赖错误只返回按机器码映射的固定安全文案；原始上游错误文本仅用于内部日志（不含票据、确认码、令牌或存档内容）。

JSON 请求体（上限 1 MiB）必须是 JSON 对象，顶层字段不能显式写 `null`（例如 `{"defaultRegion":null}` 或 `{"prefix":null}` 返回 `400 invalid_body` 而不是清空偏好或触发清理）；JSON 数组/字符串/数字/null 及尾随数据同样拒绝。**例外**：`POST /v1/binding-links` 与 `POST /v1/binding-links/status` 使用独立的严格解码器 `decodeLinkBody`：body 上限为 **1 KiB（1024 字节）**，启用 `DisallowUnknownFields`（任何未知字段均拒绝），只允许单个 JSON 值且无尾随数据；违反返回 `400 invalid_body`。`POST /v1/binding-links` 的 body 必须是非 `null` 的空对象 `{}`（传 `null` 或任何额外键均返回 `400 invalid_body`）。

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

返回玩家自制名片原图（`image/png`），`page` 取值范围为 **`1..50`**（小于 1 或大于 50 返回 `400 invalid_request`）。HTTP 响应带 `Cache-Control: private, max-age=3600`（HTTP 缓存头 1 小时，区别于服务端后端缓存 TTL `CACHE_TTL_CARD` 默认 24h）。上游 HTTP 200 但不是 PNG 签名时返回 `502 invalid_response`，不会写入缓存（避免 24 小时缓存被错误/HTML 页面污染）。

### `GET /v1/profiles/{region}?accountIds=id1,id2`

批量查询玩家基础信息（含 `level`、`avatarId`、`playerId`）。`accountIds` **必填非空**（去空白、去空段、去重后至少 1 个；省略参数、空串或全为空段返回 `400 invalid_request`），最多 100 个不同 ID，原始 `accountIds` 不超过 4096 字节。后端会在入缓存键前对 `accountIds` 排序去重，并在解析到第 101 个不同 ID 时立即拒绝。

### `GET /v1/player/{region}/{playerId}/favorites`

返回玩家收藏统计（`{"totalFavorite": ...}`）。

### `GET /v1/event/{region}/{eventId}/ranking?ranks=1,10,100`

返回上游实时榜线 JSON（`{"ranking":[{"rank":1,"point":123,"profile":{...}}]}`）。`ranks` 最多 100 个正整数，原始参数不超过 4096 字节，默认 `1,10,100`；参数格式错误只返回固定文案，不回显输入。后端会在缓存前对 `ranks` 排序去重，调用方应按每条记录的 `rank` 字段匹配，不依赖数组顺序。

### `GET /v1/music/{region}/{musicID}/ranking`

返回上游歌曲分数排行榜的原始 JSON，不改变列表顺序或分数。`musicID` 必须为正整数。结果按区服和歌曲 ID 缓存，使用 `CACHE_TTL_EVENT`（默认 `30s`）。响应为 `{"players":[{"score":123,"playerData":{...},"highScoreDeck":{...}}]}`；各字段可因 protobuf 默认值而省略，空榜可能为 `{}`。上游不提供歌曲名次；前端参考 MoeNotes 按分数降序计算显示名次，同分共享名次。

### `GET /v1/challenge/{region}/{challengeMusicID}/ranking`

返回上游活动挑战歌曲分数排行榜的原始 JSON，结构与 `music/{musicID}/ranking` 相同（`{"players":[{"score":123,"playerData":{...},"highScoreDeck":{...}}]}`）。`challengeMusicID` 来自 `MasterChallengeMusic._id`（非 `musicId`），必须为正整数，使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存。

### `GET /v1/event/{region}/{eventID}/challenge-total-ranking`

返回上游活动挑战总分排行榜的原始 JSON，结构与单曲/挑战曲榜相同（`{"players":[...]}`）。`eventID` 必须为正整数，使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存。注意该路由仅国际服 1.1.0 协议（`tw`/`en`/`kr`）支持，`jp` 会由上游返回 `400 invalid_request`。

### `GET /v1/arena/{region}/{seasonID}/ranking/{rankingStart}/{rankingEnd}?bandId={bandID}`

返回公开激奏舞台排行榜的原始 JSON（`{"ranking":[{"profile":{...},"deck":{...},"rank":1,"point":123}],"maxRank":"100"}`），保留上游返回的 `rank`、`point`、`maxRank` 及列表顺序。`seasonID`、`rankingStart` 必须为正整数；`rankingEnd` 必须不小于 `rankingStart`，且二者差值小于 100。名次窗口以请求边界转发，展示须依据返回的 `rank`，不依据数组下标。`bandId` 可省略；提供时只接受单个非负整数，空值或重复参数返回 `400 invalid_request`。显式 `bandId=0` 与省略参数分别转发为上游 `/band/0` 与无 band 路径，缓存也分别存储。

`maxRank` 是十进制字符串；默认值字段和空 `ranking` 可能省略。已返回条目的 `point` 省略表示 protobuf 的零值；未返回某名次不表示该名次点数为零。cloud 不补行、不重新编号，也不从存档推算排名。

### `GET /v1/arena/{region}/{seasonID}/player/{profileID}?bandId={bandID}&window={n}`

按公开资料 ID 查询个人激奏舞台排名及附近名次窗口。`seasonID`、`bandId`、`profileID` 必填，`profileID` 按区服规则校验（`tw` 11 位且 `2` 开头，`en` 11 位且 `3` 开头，`kr` 11 位且 `4` 开头，`jp` 正整数）；`bandId` 必须为正整数；`window` 可选，默认 `5`，范围 `1..49`，表示前后各取多少名。成功响应使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存，缓存键包含区服、赛季、乐队、资料 ID 和 window。

响应为归一化后的 JSON（字段与公开 Arena 榜的 `ranking` 条目兼容）：

```json
{
  "region": "tw",
  "seasonId": 2,
  "bandId": 1,
  "profileId": "21111111111",
  "rank": 6111,
  "point": 2802,
  "maxRank": 42886,
  "observedAt": 1797472260,
  "windowStart": 6106,
  "windowEnd": 6116,
  "ranking": [
    {
      "rank": 6106,
      "point": 2803,
      "tied": false,
      "isSelf": false,
      "profile": {
        "id": "player-uuid",
        "profileId": "21111111111",
        "name": "玩家名",
        "rankExp": 10284600,
        "favoriteMemberCard": {"cardId": 87, "exp": 1006950, "awakeCount": 5, "cardRank": 2}
      },
      "deck": {
        "id": 1,
        "name": "乐队1",
        "totalPower": 1234567,
        "cards": [
          {"slot": 0, "memberCard": {"cardId": 55, "exp": 1006950, "awakeCount": 5, "cardRank": 1}, "supportCard": {"cardId": 80, "exp": 721000, "cardRank": 5}}
        ]
      }
    }
  ]
}
```

`ranking` 按名次升序排列，始终包含请求的本人条目（`isSelf: true`）；窗口按 `maxRank` 截断，不补行、不重排。每行 `cards` 最多 16 张，超出按上游异常响应拒绝。`observedAt` 为 Unix 秒。当上游因超时/不可用/限流失败且 30 分钟内存在该键的成功缓存时，响应会回退返回旧快照并附带 `"stale": true` 与 `"staleReason"`（不会覆盖新缓存）。该回退表为纯进程内存 FIFO：最多缓存最近 `arenaStaleMaxEntries`（**256**）个不同查询键，单条载荷上限 `arenaStaleMaxBytes`（**128 KiB**，`128 << 10`——超过 128 KiB 的成功响应不写入回退表），TTL `arenaStaleTTL`（30 分钟）；`arenaStaleEligible` 仅对 `arena_lookup_timeout`、`arena_lookup_unavailable`、`arena_lookup_rate_limited` 三种上游 code 触发（404、非上游错误或超限等不回退），过期槽位不在读路径删除以保持 map 与 FIFO 队列严格 1:1。该端点使用公开 Haneoka game-records API（`ARENA_LOOKUP_BASE`，默认 `https://haneoka.org`；置空可关闭）按 `profileId` 定位本人行并读取附近窗口，**不调用私有 `ArenaMyRank`**、不需要游戏账号会话，也不从存档推算排名。`ARENA_LOOKUP_BASE` 为空时返回 `503 arena_lookup_disabled`；本人未上榜返回 `404 arena_player_not_found`；上游不可用返回 `503 arena_lookup_unavailable`，上游限流返回 `429 arena_lookup_rate_limited`（可附 `Retry-After`），超时返回 `504 arena_lookup_timeout`，上游响应格式异常返回 `502 arena_lookup_invalid_response`；不向调用方透传上游错误文本。

歌曲/公开 Arena 排行接口都要求 `CLOUD_API_KEY` Bearer 鉴权（缺失或无效返回 `401`），通过现有 upstream Router 查询 gateway/Open Platform，不依赖 `RANKING_BASE`，不提供私有 `ArenaMyRank` 会话查询。区服归一化后校验为 `tw`、`jp`、`en` 或 `kr`；参数非法返回 `400 invalid_request`。成功且非空的原始 JSON 使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存；歌曲缓存键包含区服与 musicID，竞技场键包含区服、seasonID、起止名次和 bandId 是否提供及其值。上游错误不缓存，沿用通用的 `404`、`429`（可附 `Retry-After`）、`502`、`503`、`504` 错误映射；hybrid 模式的重试回退与熔断行为同其他公开查询。

### `GET /v1/arena/{region}/{seasonID}/music/{musicID}/deck-trend`

返回激奏舞台指定赛季与歌曲的卡组趋势原始 JSON。`seasonID`、`musicID` 必须为正整数，区服归一化后校验为 `tw`、`jp`、`en` 或 `kr`；参数非法返回 `400 invalid_request`。结果使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存，缓存键为 `arena-deck-trend:<region>:<seasonID>:<musicID>`。上游路径：gateway `/v1/{region}/arena/{seasonID}/music/{musicID}/deck-trend`，Open Platform `moenotes/{region}/arena/{seasonID}/music/{musicID}/deck-trend`。

### `GET /v1/circle/{region}/{circleID}`

查询圈子公开信息的原始 JSON。`circleID` 去除首尾空白后必须为 1–24 位 ASCII 数字，否则返回 `400 invalid_request`。结果使用 `CACHE_TTL_PROFILE`（默认 `10m`）缓存，缓存键为 `circle:<region>:<circleID>`。上游路径：gateway `/v1/{region}/circle/{circleID}`，Open Platform `moenotes/{region}/circle/{circleID}`。

### `GET /v1/circles/{region}/search?name={name}`

按名称搜索圈子的原始 JSON。`name` 去除首尾空白后必须非空、不超过 100 个字符，且不能包含 `/`、`\r` 或 `\n`，也不能是 `.` 或 `..`（避免形成上游 URL 点路径段），否则返回 `400 invalid_request`；转发上游时名称按 URL 路径段转义。结果使用 `CACHE_TTL_EVENT`（默认 `30s`）缓存，缓存键为 `circle-search:<region>:<name>`（去空白后的名称）。上游路径：gateway `/v1/{region}/circles/search/{escapedName}`，Open Platform `moenotes/{region}/circles/search/{escapedName}`。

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

> `OPEN_PLATFORM_INVITE` 应指向 MoeNotes 账号授权页，默认 `https://bdon.moe/account`；旧模板的 `https://bdon.moe/open-platform` 会按账号页归一化。启用 `OWNER_VERIFIER_MODE=starmoe` 时该地址必须为 HTTPS 且不含查询串或片段。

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
- **`step`**：`raw` / `5m` / `1h` / `1d`；`from`/`to` 接受 Unix 秒或 RFC3339；单次查询窗口上限 400 天。所有 `step` 都限制响应体积：每档最多 5000 点、所有档位合计最多 20000 点（每档上限随档位数收紧；超过时按等间隔抽稀并保留最新点，返回 `downsampled:true`）。服务端按 SQLite 行流式聚合/抽稀样本，并用 SQL 聚合 coverage 桶、流式扫描成功 poll 计算断档；`gaps` 最多返回前 4096 段，超出时返回 `gapsTruncated:true`，不会把长窗口的全部原始样本或 poll log 载入内存。
- **关键语义**：
  - `line.tiers[].missing=true` 表示暂无样本（`score: null`），不以邻近档位替代。
  - `stale=true` 条件：`now - lastSuccessAt > max(3 × interval, 180s)`。
  - `history.gaps` 仅统计 `ranking_poll_log` 中的采样断档。
  - `history.gapsTruncated=true` 表示断档段数超过 4096，已按时间顺序保留前 4096 段；`coverage` 仍按完整窗口计算。
- **错误映射**：`400` 只返回 `invalid_request`，`404` 只返回 `event_not_found`/`not_found`，`429` 返回 `rate_limited` 并保留 `Retry-After`；`503 database_unavailable` 映射为 `503 ranking_unavailable`；任何超时（含 ranking 内部 history 15 秒查询超时）映射为 `504 ranking_timeout`；其他 5xx、401/403 与传输失败映射为 `502 ranking_upstream`；空 2xx 响应或非法 JSON 映射为 `502 invalid_response`。代理统一使用固定安全文案，不转发 ranking 服务原始错误 code/message；响应体超过 8 MiB 返回 `502 ranking_response_too_large`。

---

## 4. 公开资料绑定（元数据）

绑定仅作为聊天发送者的公开资料书签，**不代表存档属主已核验**。受信前端对 `bot:` 命名空间必须携带以下范围头（任一冲突或越权返回 `403 proof_required`）：

```http
X-BDON-Platform: qq                 # 数值 QQ 发送者使用稳定平台键；旧客户端仍接受 bot:<28位十六进制>
X-BDON-Sender: <稳定非空发送者ID，不得为 default>
X-BDON-Region: tw|jp|en|kr
```

`X-BDON-Region` 不区分大小写，服务端在进入业务层前归一化为小写（`TW` 与 `tw` 等价）。

- **`POST /v1/bindings`**：请求体 `{"platform","platformUserId","region","profileId"}`，可选 `"setPrimary": true`（布尔值，默认 `false`）在同一区服内把该绑定原子切换为主号；`region` 与范围头必须一致。创建前会**强制调用公开 `Profile` 接口做存在性校验（fail-closed）**以补全 `playerId` / `displayName`：**只有 `Profile` 查询成功才落库**，任何 `Profile` 错误（不仅是上游 404，还包括 StarMoe 把未公开/不存在资料映射的 502 business、429 限流、503、超时等）都会直接中止创建并原样返回对应 HTTP 错误，不会先建绑定再补元数据。同区同 `profileId` 幂等刷新公开元数据，保留 `bindingId`、`generation` 与已有存档快照；同区不同 `profileId` 新建槽位（受 `MAX_BINDINGS_PER_REGION` 限制），不替换旧槽位。`slotOrder` 恒为同区连续的 `1..N`（新增或解绑后自动重排），即用户槽位 `uN`。换绑需先 `DELETE /v1/bindings/{bindingId}` 再 `POST /v1/bindings`，新行不复用旧快照并需重新导入存档。
- **`PATCH /v1/bindings/{bindingId}/primary`**：需要与 `POST /v1/bindings` 相同的三组范围头（`X-BDON-Platform`、`X-BDON-Sender`、`X-BDON-Region`），请求体可为空或 `{}`；非空请求体仅接受 JSON 对象，声明长度或分块传输的空白/截断正文返回 `400 invalid_body`。只允许操作当前发送者在同一区服内的绑定：把该绑定设为该区服唯一主号（同区其他绑定清除主号标记，其他区服不受影响），返回更新后的完整绑定 JSON（含 `isPrimary: true`）。绑定不存在、属于他人或区服不匹配返回 `403 proof_required`；缺少/冲突的范围头返回 `403 proof_required`，`bindingId` 非法返回 `400 invalid_request`。范围头中的 `X-BDON-Region` 不区分大小写并会归一化为小写。`DELETE /v1/bindings/{bindingId}` 删除主号后会由剩余绑定中 `slotOrder` 最小者自动递补。
- **`GET /v1/bindings/{platform}/{userId}`**：可选 query 参数 `?region=tw|jp|en|kr` 用于区服过滤（非法区服值返回 `400 invalid_request`）。路径 `{platform}`/`{userId}` 在携带范围头时必须与 `X-BDON-Platform`/`X-BDON-Sender` 一致（不等返回 `403 proof_required`；未带范围头时 `platform` 为 `qq`/`bot:*` 同样拒绝）。过滤规则：`X-BDON-Region`（`scope.Region`）非空时恒按 `scope.Region` 过滤（即使不传 `?region`），此时若 `?region` 非空且与 `scope.Region` 不一致返回 `403 proof_required`；只有未带 `X-BDON-Region` 时才按 `?region` 过滤，两者均无才返回该发送者全部区服的绑定列表。另注：若路径形如 `/v1/bindings/<非正整数首段>/save-access`（如 `/v1/bindings/qq/save-access`），服务端 `dispatch()` 会将其分派为 `platform=<首段>`、`userId=save-access` 的本列表接口（首段为正整数时仍走按 ID 查 save-access 路由），并须通过 `metadataScope` 与上述 scope 匹配。
- **`DELETE /v1/bindings/{bindingId}`**：必须同时匹配平台、发送者与区服。成功删除对应公开绑定并级联删除本地存档快照；**不撤销 Open Platform 上的授权**，但会同时作废该发送者尚未完成的配对票据和完成回执；同一发送者正在进行的配对发起与解绑按发送者串行，解绑完成后不会再把待确认票据写回。
- **`GET /v1/preferences/{platform}/{userId}`**：读取该发送者的默认区服偏好，响应 `{"defaultRegion":"jp"}`；未设置时返回空字符串 `""`（不创建记录）。路径中的 `platform` / `userId` 必须与 `X-BDON-Platform` / `X-BDON-Sender` 范围头一致，否则返回 `403 proof_required`。`metadataScope` 接受 private/group/public audience，响应带 `Cache-Control: no-store`。
- **`PUT /v1/preferences/{platform}/{userId}`**：请求体 `{"defaultRegion":"jp"}`，允许 `tw` / `jp` / `en` / `kr` 或空字符串（清除偏好）；`defaultRegion` 会归一化为小写并返回 `{"defaultRegion":"jp"}`。路径与范围头校验同上；`GET /v1/bindings/{platform}/{userId}` 的响应也会附带 `defaultRegion`。`platform` 最长 32 字节、`userId` 最长 128 字节，非法区服或超长返回 `400 invalid_request`。

### 4.1 私聊一次性配对（MoeNotes 选存档 → 自动绑定）

仅在 `OWNER_VERIFIER_MODE=starmoe` 且配置 `OPEN_PLATFORM_CLIENT_ID`、`OPEN_PLATFORM_APP_KEY` 时启用。两个端点都要求 `Authorization: Bearer` 与**私聊专属**作用域头，**不接受也不要求 `X-BDON-Region`**：

```http
X-BDON-Platform: qq                 # 数值 QQ 发送者使用稳定平台键；旧客户端仍接受 bot:<28位十六进制>
X-BDON-Sender: <发送者ID>
X-BDON-Audience: private
```

响应均 `Cache-Control: no-store`；云端只落库票据 SHA-256 摘要与短期完成回执，不存储票据原文或六位确认码，也不记录它们的日志。

- **`POST /v1/binding-links`**：请求体必须是空对象 `{}`（≤1 KiB，禁止未知字段与尾随数据）。云端使用 `HMAC-SHA256(OPEN_PLATFORM_APP_KEY, clientID + "\0" + platform + "\0" + sender)` 生成稳定的 64 位小写十六进制聊天身份伪名 `subject`，不把 QQ 发送者 ID 发给 StarMoe，再请求 StarMoe 创建有效期 300 秒的一次性票据。响应：

  ```json
  {
    "invite": "https://bdon.moe/account?invite=app_xxx#bind=<43位base64url票据>",
    "ticket": "<同一票据>",
    "code": "084512",
    "expiresIn": 300
  }
  ```

  `code` 是六位十进制字符串（保留前导零）。面向 Web 页面或第三方前端的通用约束是将 `code` 与邀请页分开发给用户、不在公开视图共享或记录链接与码组合；**官方 BDON 插件在私聊会话中可将邀请链接与配对码合并为同一张私聊消息卡片发送**（票据位于邀请 URL 的 `#bind=` fragment 中，不会随 HTTP 请求或链接预览外发，卡片按钮 `data` 也不携带配对码，票据查询要求私聊作用域），群聊等非私聊场景不得公开合并下发配对码，应引导私聊操作。每个聊天发送者只保留一个有效票据，成功发起的新链接会替换旧票据；StarMoe 侧同一 `app+subject` 也只允许一个待确认票据。`POST /v1/binding-links` 对每个 `(platform, sender)` 在上一个票据仍为 `pending` 时施加最小发起间隔（`BINDING_LINK_COOLDOWN`，默认 30 秒）：间隔内返回 `429 binding_link_rate_limited` + `Retry-After`，不会请求 StarMoe，也不会替换当前有效票据或完成回执；上一个配对已完成或已过期时可直接发起新的配对。返回 `503 binding_links_disabled` 表示配对功能未启用或凭据不完整。账号页的手动 `saves:read` 授权不会生成一次性配对的 `save_link_proofs`，不能用于建立聊天身份与存档的绑定。
- **`POST /v1/binding-links/status`**：请求体 `{"ticket":"<票据>"}`（≤1 KiB，仅允许 `ticket` 字段），仅能查询当前私聊发送者自己的票据。响应：

  ```json
  {"state":"pending"}
  {"state":"expired"}
  {
    "state": "completed",
    "results": [
      {"region":"tw","profileId":"21111111111","slotOrder":1,"isPrimary":true,"status":"imported"},
      {"region":"jp","profileId":"123456","slotOrder":1,"isPrimary":true,"status":"denied"},
      {"region":"tw","profileId":"21111111116","status":"limit","isPrimary":false}
    ]
  }
  ```

  用户在同一 StarMoe 通行证的 MoeNotes 账号页勾选自己的已上传存档并输入确认码后，云端向 StarMoe 核验每个已选存档的归属，再自动绑定公开资料并尝试导入存档；最多 5 个存档：
  - `imported`：绑定成功且当前存档已核验并加密导入；
  - `bound`：绑定与归属核验成功，但自动导入暂未成功（例如存档下载临时不可用或上传存档尚未就绪），后续查询可重试导入；
  - `limit`：该区服绑定槽位已达 `MAX_BINDINGS_PER_REGION`，未绑定；
  - `profile_not_found`：归属核验成功，但对应公开资料不存在或未公开，未创建绑定；用户此前在 MoeNotes 上的存档授权仍然保留，需要自行撤销或在资料可用后重试；
  - `denied`：归属核验失败或存档与核验目标不一致，未绑定；
  - `error`：保留给执行期内部错误（当前不会持久化）。

  完成回执在票据有效期内重复查询保持不变，不会重复导入；解绑或票据过期后返回 `expired`。不属于当前发送者的有效票据也返回 `expired`，不会访问上游。错误票据格式返回 `400 invalid_request`。上游不可用/限流/超时映射为 `502/503/504 binding_link_*`；发起过于频繁返回 `429 binding_link_rate_limited`（带 `Retry-After`），保留现有票据供稍后重试。同一持有人在绑定后重新上传存档时，`verify-owner` 返回的 `saveVersion` 会变化；无需重新绑定，下一次私聊查询/组卡会自动检测 stale 并重新导入。

  **批次内继续与单事务提交（M-02）与细分错误码补充**：`imported` / `bound` / `limit` / `profile_not_found` / `denied` 均为批次内逐项结果（外层 HTTP 均为 `200` 且票据 `state: "completed"`），其中 `profile_not_found`、`denied`、`limit` **不中断同批其余账号**——其余账号会继续完成归属核验、公开资料查询与存档导入。所有落库变更（绑定 upsert、proof 平台更新、存档快照写入）连同票据 `state='completed'` 与 `results` 回执都在**同一个 SQLite 事务**中最后一次性提交（`CompleteBindingLink`）；`profile_not_found`/`denied`/`limit` 项只写入 `results` 回执，不建绑定、不写存档。`profile_not_found` 除上游 404 / `profile_not_found` 外，还包含 StarMoe 对未公开/不存在资料返回的 **`502` 且 code 为 `upstream_business` 或 `business`**（`isUnpublishedProfileError`）。Profile 查询或存档链路出现**非**未公开语义的临时失败（超时、非 business 5xx、限流、网络错误）或归属核验非 403/404 的异常时，**中止整批**：事务不提交、不落任何绑定或回执，票据保持 `pending` 可安全重试。此时除 `502/503/504` 的 `binding_link_*` 外还可能返回：经 `privateDependencyError(err, "profile", ...)` 映射的 **`profile_unavailable`（默认 502/上游 503 时为 503）/ `profile_timeout`（504）/ `429 profile_rate_limited`**（429 在上游给出 `Retry-After` 时附带 `Retry-After` 头），归属核验限流的 **`429 owner_verifier_rate_limited`**（恒带 `Retry-After`），以及配对上游返回 429 时的 **`429 binding_link_rate_limited`**（此时 message 经 `safeUpstreamMessage` 统一为 `upstream request was rate limited; retry later`，区别于发起冷却文案 `binding link request is too frequent; retry later`）。

---

## 5. 私有接口：属主核验与加密存档

以下接口除 `Authorization: Bearer` 外，**必须**同时携带作用域头（响应均带 `Cache-Control: no-store`）：

```http
X-BDON-Platform: qq                 # 数值 QQ 发送者使用稳定平台键；旧客户端仍接受 bot:<28位十六进制>
X-BDON-Sender: <发送者ID>
X-BDON-Region: tw|jp|en|kr    # 仅 GET /v1/deck/jobs/{jobId} 可省略
X-BDON-Audience: private      # 导入/库存仅 private；save-access、progression 与组卡接口允许 private 或 group
```

- **私聊专属**：`POST /v1/saves/import`、`GET /v1/inventory/{bindingId}` 要求 `X-BDON-Audience: private`；群聊或 `public` 一律返回 `403 proof_required`。
- **组卡与本人存档页可用群聊**：`GET /v1/bindings/{bindingId}/save-access`、`GET /v1/saves/progression/{bindingId}`、`POST /v1/deck/jobs`、`GET /v1/deck/jobs/{jobId}` 接受 `private` 或 `group`，但始终按 `X-BDON-Sender` 本人校验属主与快照；群聊发起不会放宽存档归属，也不会让其他群成员读取其他玩家的摘要。群聊 `progression` 可供发送者本人资料卡（`/查资料`）、卡箱（`/查箱`）、歌曲奖励（`/歌曲奖励`）与角色页（`/查角色`）展示本人存档派生字段；插件在群聊使用 `refresh=0&autoImport=0` 只读现有快照，不触发下载/导入。

> **重要**：所有私有接口均要求服务端配置 `SaveOwnerVerifier`。默认 `OWNER_VERIFIER_MODE=disabled` 时返回 `503 owner_verifier_unavailable`，拒绝私有存档访问；配置 `OWNER_VERIFIER_MODE=starmoe` 后，核验器调用 StarMoe `POST /api/open/v1/saves/verify-owner`，要求当前 `app+subject` 持有该游戏账号当前生命周期且仍有效的明确授权，拒绝时返回 `403 proof_required`。`subject` 由聊天平台标识与发送者 ID 经应用密钥 HMAC 得出；轮换 `OPEN_PLATFORM_APP_KEY` 会改变 `subject`，用户需重新配对。StarMoe 授权撤销、存档持有人变更或删除重传都会使旧核验失效。

### `GET /v1/bindings/{bindingId}/save-access`

校验当前属主状态但不读取或下载存档，返回当前版本锁（私聊或群聊组卡均可调用，群聊仍按发送者本人核验）：

```json
{"bindingId":1,"region":"tw","profileId":"21111111111","generation":1,"snapshotVersion":2,"proofVersion":"example-revision","stale":false,"saveVersion":"<64位十六进制sha256>"}
```

`snapshotVersion: 0` 表示当前尚无有效快照。`saveVersion` 是 StarMoe `verify-owner` 返回的当前存档内容哈希（旧版核验来源不返回时省略）。同一持有人正常重新上传后授权与 `proofVersion` 不变，但 `saveVersion` 变化；此时 `stale: true` 表示本地加密快照已过期，调用方应先导入再读取（`save-access` 本身不下载）。注意：当核验来源未返回 `saveVersion` 时，服务端 `grant.SaveVersion` 为空，`stale` 恒为 `false` 且响应省略 `saveVersion`——此时 `stale: false` 不代表上游存档未重新上传，调用方需显式请求强制刷新（如 `GET /v1/saves/progression/{bindingId}?refresh=1`）以获得自动过期检测。StarMoe 上游主干自 PR #6（merge `21164e4`，2026-12-15）起已在 `verify-owner` 返回 `saveVersion`/`uploadedAt`，确认线上 StarMoe 构建包含该提交即可启用自动过期检测。

### `POST /v1/saves/import`

请求体 `{"bindingId": 1}`。核验通过后从 Open Platform 下载 gzip 存档、核对 `_player._profileId` 与 `verify-owner` 的 `downloadAccountId` 一致、核对解压后 JSON 的 SHA-256 与 `saveVersion` 一致（若核验来源返回版本）、AES-256-GCM 加密入库并推进 `snapshotVersion`，返回 `InventorySummary`（含 `counts`、`memberCardIds`、`topLevelKeys` 等），绝不返回 `_player` 原文。`save_imports.source_version` 记录本次导入对应的来源版本；版本未变时不会自动重复下载。存档 gzip 与 Open Platform 下载上限 8 MiB、解压 JSON 上限 32 MiB；解码前先扫描原始字符串长度并校验嵌套深度/节点数/集合项数/字符串与数字长度，根节点必须为 JSON 对象（`null`/数组拒绝），超限或结构异常返回 `502 invalid_save`；加密前重新序列化 `_player` 不启用 HTML 转义并再次检查 32 MiB 序列化上限。同一进程内下载、解密与解析共享 8 槽并发上限，导入 singleflight 操作上限 90 秒；并发等待或上游超时按 `save_timeout` / `request_timeout` 返回。

### `GET /v1/inventory/{bindingId}`

返回当前已核验快照的 `InventorySummary`（不读取密文）；无可用快照返回 `404 not_found`。若来源版本已变化（stale），会先自动重新下载并更新快照，再返回新摘要。

### `GET /v1/saves/progression/{bindingId}?autoImport=1&refresh=0`

在内存中解密存档并提取角色经验、歌曲通关/FC/AP、高分评级、激奏进度与当前编队摘要（`deck`：`name`、`memberCardIds`、`supportCardIds`、`leaderMemberCardId`、`source`，供前端渲染 1160×688 资料卡、歌曲进度页及活动卡组接口不可用时的当前编队兜底）；输出集合有上限：歌曲进度/高分/评级各最多 5000 条、角色经验最多 500 条、持有卡牌最多 2000 条、激奏档位与类别各最多 256 个、编队成员/支援卡各最多 5 个，超出部分截断以保证内存与响应有界。接受私聊或群聊作用域，群聊仍按发送者本人属主核验与快照校验。`autoImport=1` 时，无可用快照**或**来源版本已变化（stale）会自动触发导入；`refresh=1` 强制重新拉取。`autoImport=0` 且快照 stale 时拒绝返回旧数据（`403 proof_required`），需更新快照后重试。**非 `private` 作用域（如群聊 `X-BDON-Audience: group`）服务端硬约束**：`SaveProgression` 要求 `scope.Private()` 才允许刷新/导入类行为，只要 `refresh=1` **或** `autoImport=1` 任一开启即返回 `403 proof_required`（即非 private 只读必须同时 `refresh=0&autoImport=0`）。

---

## 6. 组卡接口（ournotes-deck）

### `GET /v1/deck/catalog/{region}`

代理 `ournotes-deck-worker` 的 `/v1/catalog/{intl|jp}`，返回 `events`、`musics`、`challengeMusics`、`memberCards`、`supportCards`、`characters`、`bands` 与 `metadataReady`。`metadataReady:true` 的完整目录缓存 1 小时；`metadataReady:false` 的降级目录按原样返回但不写 L1/L2（旧 worker 未携带该字段时沿用缓存），使 worker 在 `WORKER_META_RETRY_MS` 冷却后重试元数据的结果能被后续请求立即看到。未配置 `HANEOKA_WORKER_URL`（兼容变量名，指向 ournotes-deck worker）时返回 `503 not_configured`。

### `POST /v1/deck/simulate` & `GET /v1/deck/simulate/{jobID}`

公开全图鉴理论顶配模拟接口（无需绑定或存档归属证明，仅需 `CLOUD_API_KEY` Bearer 鉴权）：

- `POST /v1/deck/simulate`：请求体 `{"region","eventId","songId","difficulty","goal"}`；服务端强制写入 `goal.rosterPreset = "allMax"`，由 `ournotes-deck-worker` 基于当前数据集全图鉴合成满级/满觉/满破虚拟卡池求解。任务仅保存在进程内有界内存表（最多 64 条、TTL 15 分钟），不写入 SQLite。**作用域头与调用方隔离（`simScopeFromHeaders`）**：四个 `X-BDON-*` 头（`Platform`/`Sender`/`Region`/`Audience`）**全部不携带**时按匿名调用放行（不附 scope 到上下文，所有匿名调用共享同一个配额桶 `callerKey=""`）；**只要任一 scope 头出现**即启用严格校验、绝不降级为匿名：① 每个已出现的 scope 头必须恰好 1 个值、非空、首尾无空白且不含逗号；② `X-BDON-Platform` 与 `X-BDON-Sender` 必须**同时存在且通过 `RequestScope.Valid()` 校验**（`Platform` 为 `qq` 或总长 32 位且 `bot:` 后 28 位为合法 hex 的 `bot:<hex>`；`Sender` 过 `ValidSenderID`：非空且不为 `default`、长度 ≤128、合法 UTF-8、首尾无空白、非 `.`/`..`、不含 `/`、`\`、`%`、`?`、`#`、逗号或控制字符），只带 `Region`/`Audience` 或只带 Platform/Sender 之一均会被拒；③ `X-BDON-Region` 若携带，handler 先经 `model.NormalizeRegion` 归一化为小写（大小写不敏感地接受 `tw`/`jp`/`en`/`kr`），非法区服返回 `403 proof_required`；`X-BDON-Audience` 若携带须精确为小写 `private`/`group`/`public`（无空白）。**任一条件不满足一律返回 `403 proof_required`（不是 `400`）**。校验通过且 `Sender` 非空时按 `callerKey = Platform + "\x00" + Sender`（不含 Region/Audience）隔离并发额度与任务查询：`GET /v1/deck/simulate/{jobID}` 校验规则为 `entry.callerKey != "" && entry.callerKey != callerKey` 时返回 `404 not_found`（已过期或不存在同样 `404`）——因此**匿名创建的任务（`entry.callerKey == ""`）任何持有 API Key 的调用方（含带合法 scope 头的调用方）均可凭 jobID 查询**，而 scoped 创建的任务不能被匿名或其他发送者读取。sim handler 内业务响应均带 `Cache-Control: no-store`。
- `GET /v1/deck/simulate/{jobID}`：返回与 `GET /v1/deck/jobs/{jobID}` 相同的 `DeckJob` JSON；过期、不存在或调用方不匹配返回 `404 not_found`。
- **sim 的 429 拒绝与配额细节（以下两种 429 均恒带 `Retry-After: 5`，且在 `/v1/deck*` 路径下经 `safeUpstreamMessage` 统一对外 `message`）**：① **单调用方活跃额度 `429 deck_user_limit`**（对外 message 固定为 `too many active deck jobs; try again shortly`）：同一 `callerKey`（有合法 scope 头时为 `Platform + "\x00" + Sender` 组合，匿名统一为空串桶——**所有匿名调用共享同一个每用户配额，并非各自独立 4 个**）当前 `queued`/`running` 的 sim 任务数达到 `DECK_MAX_PENDING_PER_USER`（默认 **4**）时拒绝创建，且在写入内存表之前拦截、不产生新条目。② **sim 内存表满 `429 deck_queue_full`**（内部 message 为 `deck simulation capacity is full; try again shortly`，经 `safeUpstreamMessage` 对外统一为 `deck queue is full; try again shortly`）：sim 内存表固定最多 `maxSimDeckJobs` = **64 条**（终态项不占每用户活跃配额但占 64 总槽位，过期项按 15 分钟 TTL 清理），插入新条目时只会逐出最老的**非活跃终态**条目、绝不逐出 `queued`/`running` 任务；只有 64 个槽位全被活跃任务占满无法逐出时才返回 `429 deck_queue_full`（发生在写入内存表前）。另：未配置 `HANEOKA_WORKER_URL` 时不返回 429，而是创建并返回 HTTP `202` 且 `status: "unavailable"` 的任务（该 unavailable 条目同样写入 64 槽内存表）。
- **排队满被拒任务的 Goal 不保留 15 分钟（仅 sim 内存任务）**：sim 任务先写入 64 槽内存表后再投递共享执行队列 `deckQueue`（容量取 `DECK_QUEUE_SIZE`，默认 0 即未显式设置时取 `max(16, DECK_MAX_CONCURRENT*8)`，默认 `DECK_MAX_CONCURRENT=2` 时为 **16**）。若此刻 `deckQueue` 已满无法入队，服务端会在拒绝分支里立即用 `updateSimJob` 把该内存条目改为 `status: "failed"`、`error: "deck queue is full; try again shortly"` 并**当场置空 `Goal`（`j.Goal = nil`）**，随后向客户端返回 **HTTP `429 deck_queue_full` + `Retry-After: 5`**（429 错误响应体不含 jobID）。因此该任务的 **Goal 不会保留 15 分钟**——后续 15 分钟 TTL 内内存表中保留的只是一个不含 Goal 的失败条目壳，防止突发被拒流量把大 Goal 载荷钉在内存里。因用户额度满或 64 槽全活跃被拒的任务则在写表前拦截，不产生条目。**与 DB 持久任务区分**：`POST /v1/deck/jobs` 队列满时只是把 SQLite 行更新为 `failed`（`FailDeckJob`），**不清除数据库 `goal` 列**，仍按 `DECK_JOB_TTL`（默认 7 天）清理。

### `POST /v1/deck/jobs`

需要私聊或群聊（`group`）作用域与当前已核验的存档快照（`snapshotVersion > 0`）；若来源版本已变化，创建任务前会自动重新导入当前存档并固定新快照（群聊同样按发送者本人授权）。内置插件在群聊中遇到缺少或 stale 的本地快照时会先提示发送者私聊刷新存档，不主动在群聊触发下载；导入存档命令本身仍需私聊。群聊结果由前端发送到群内：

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
    "timeLimitMs": 10000,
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
| `skip` | 跳过演出（可带 `metric`：`eventItems` / `challengePoints` 等） | `songId` + 对应 `metric` |
| `freeLive` | 自由 Live（可带 `metric`） | `songId` |
| `missionLive` | 单人 Mission（可带 `metric`） | `songId` |
| `challengeLive` | 挑战 Live（可带 `metric`） | `challengeMusicId` |

`goal.rosterPreset` 用于普通组卡（`POST /v1/deck/jobs` 走 `clampDeckTimeLimit(goal, false)`）指定卡池口径：支持 `default`（省略或空串时的默认值）与 `ownedMax`（Worker `parseRosterPreset` 接受 `default`/`ownedMax`/`allMax`，sim 接口由服务端强制覆盖写入 `allMax`）；普通组卡 `goal` 同样执行下述 `timeLimitMs` 夹取与结构/体积上限。

`goal` 还可带 `play`（`greatFraction` / `justFraction` / `goodFraction` / `badFraction` / `missFraction` / `missEvery` / `frameRate` / `cumulativeTiming`；带 `missEvery` 时适配层会补 `kind: "pattern"`，非撃奏场地自动丢弃 `justFraction`）、`room`（`mode` / `players` / `othersAverageScore`）、`rank` / `ranks` 与卡牌约束（`leader` / `includeMembers` / `excludeMembers` / `includeSnaps` / `excludeSnaps` / `noSnaps` / `bindings` / `minMissionMembers`）。`timeLimitMs` 有效范围 **`1000`–`10000` ms（默认 `10000`）**，云端与 Worker 双重限制：**支持 JSON 数字，也支持数字字符串**（如 `"5000"`、`" 5000 "`、`"5e3"`、`"2.5"`；字符串先去首尾空白，先按十进制 `strconv.ParseInt` 解析、失败再按 `strconv.ParseFloat` 解析；`strconv.ErrRange` 溢出值被豁免、按 ±Inf 参与夹取）：越界值（含负无穷、正无穷、超大指数如 `"1e999"`）**不报错而是夹取到 `[1000, 10000]`**（低于 1000 夹为 `1000`，高于 10000 夹为 `10000`，区间内小数 `int(f)` 向零截断取整），随后服务端统一**重写为整数 JSON number** 写入 `goal.timeLimitMs`（省略该字段时补默认 `10000`）。仅当值是非数字字符串、空串、布尔值、NaN 文本或 `goal` 内该字段为 `null`（`goal` 内字段不触发顶层禁 `null` 检查）时返回 `400 invalid_request`（字段 `goal.timeLimitMs`）；若把请求体顶层的 `goal` 本身写成 `null`，则被 `decodeJSON` 顶层禁 `null` 规则拒为 `400 invalid_body`。**`goal` 结构与序列化体积上限**：`goal` 非空时必须为 JSON 对象（非对象返回 `400 invalid_request`，字段 `goal`），经 `validateDeckGoalJSON` token 流校验：嵌套深度 ≤ **32**、节点总数 ≤ **20000**、单数组元素 ≤ **5000**、单对象字段 ≤ **1000**、单字符串或键 ≤ **64 KiB**（`64 << 10`）、数字字面量长度 ≤ **128** 字节，且禁止尾随 JSON 数据（违反返回 `400 invalid_request`，字段 `goal`）；经规范化并重新序列化（不启用 HTML 转义，`marshalSaveJSON`）后的 **`goal` JSON 字节数上限为 256 KiB（`256 << 10`）**，超过返回 **`400 invalid_request`（字段 `goal`，message `is too large`）**——注意这区别于原始整个 HTTP 请求体超 1 MiB 时的 `400 invalid_body`。

成功入队返回 `202` 与任务元信息（`status: "queued"`）；队列满返回 `429 deck_queue_full` + `Retry-After: 5`；同一发送者运行中/排队中任务达到 `DECK_MAX_PENDING_PER_USER`（默认 `4`）时返回 `429 deck_user_limit` + `Retry-After: 5`；未配置 worker 返回 `status: "unavailable"`。

### `GET /v1/deck/jobs/{jobId}`

校验发送者、绑定代次、快照及证明版本一致后返回任务状态（`queued` / `running` / `done` / `failed` / `unavailable`）；支持私聊或群聊（`group`）作用域。版本不匹配、来源存档版本已变化（stale）、任务不存在/已清理或属于其他发送者时统一返回 `403 proof_required`（不向调用方暴露任务是否存在）；完成时 `result` 中固定携带 ournotes-deck 署名与引擎元数据（`engine.name` / `version` / `commit` / `source` / `wasmSha256`）：

```json
"attribution": "Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck"
```

`result.result` 保留证明与候选细节：`proven` / `exitReason` / `elapsedMs` / `lowerBound` / `upperBound` / `aggregation` / `goalKind` / `metric` / `levels` / `coverage` / `play`，以及 `teams[]` 的 `rank` / `rankCertified` / `power` / `score` / `payoff` / `payoffExact` / `interval` / `payoffInterval` / `bonusPercent` / `layout` / `song` / `aggregate` / `orders` / `bestOrder` / `levels` / `eventRewards`。插件据此展示“已证明最优 / 当前最优（未证明）”、上下界差距、技能发动顺序、编成差异与多曲明细；`cards` 提供每张卡的等级/卡阶/技能等级用于结果图。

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
