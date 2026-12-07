# ournotes-haneoka-worker

`ournotes-cloud` 的组卡执行器。它把存档 `_player` 转成 Haneoka 账号信封，调用
Haneoka WASM 引擎搜索最优队伍，并返回精简后的结果。

```text
ournotes-cloud ──POST /v1/recommend──▶ haneoka-worker (Node + worker_threads)
                                          ├─ solver.mjs / team-engine.wasm
                                          └─ deck-data.json (intl / jp)
```

## 接口

所有 `/v1` 需要 `Authorization: Bearer <WORKER_TOKEN>`；`/healthz` 公开。

### `POST /v1/recommend`

```json
{
  "region": "tw",
  "profileId": "29746438291",
  "player": { "_memberCards": [], "_supportCards": [], "_characters": [] },
  "eventId": 4,
  "songId": 100001,
  "difficulty": "expert",
  "goal": {
    "kind": "eventPoints",
    "aggregation": "expected",
    "consumption": 0,
    "k": 5,
    "timeLimitMs": 20000,
    "vipRank": 1
  }
}
```

`goal.kind`：

| kind | 说明 |
|---|---|
| `eventPoints` | 活动 PT（默认） |
| `eventItems` | 活动徽章 |
| `eventPointsSkip` | 跳过券的期望 PT |
| `score` | 自由 Live 得分 |
| `skipScore` | 跳过券得分 |
| `power` | 纯综合力（不需要 `songId`） |
| `battle` | 撃奏 Live；可带 `metric`（score/eventPoints/eventItems/challengePoints） |
| `mission` | 单人 Mission；可带 `metric` |
| `challenge` | 挑战曲冲榜（挑战 Live 得分） |
| `challengePoints` / `cp` | 每局挑战点数（普通 Live，非挑战 Live） |
| `challengeSkip` | 挑战 Skip（消耗 CP） |

`goal.metric` 可把 `battle` / `mission` / `challenge` 切换为活动奖励目标；
不写时按分数。`challenge` / `challengeSkip` 需要 `goal.challengeMusicId`
（MasterChallengeMusic id）；不写时按活动与 `songId` 自动解析。

可选字段：`aggregation`（expected/maximum）、`timeLimitMs`（1–120 秒）、
`accuracy`/`play`（great/good/bad/miss/just、missEvery、frameRate、cumulativeTiming）、
`leader`、`includeMembers`、`excludeMembers`、`includeSnaps`、`excludeSnaps`、
`noSnaps`、`bindings`（成员—支援绑定）、`minMissionMembers`、`musicIds`（多曲）、
`multiSong`（individual/mean）、`room`（mode/players/othersAverageScore）、
`rank`/`ranks`（激奏名次）、`challengeMusicId`、`powerSong`/`eventParameter`、
`seedJson`。

返回精简结果（节选）：

```json
{
  "status": "ok",
  "engine": { "name": "Haneoka", "commit": "...", "patchSha256": "..." },
  "dataset": { "line": "intl", "region": "tw", "sha256": "..." },
  "attribution": "Team-building algorithm from Haneoka — https://haneoka.org",
  "result": {
    "phase": "done",
    "exitReason": "complete",
    "proven": true,
    "goalKind": "challengeLive",
    "metric": { "kind": "score" },
    "cards": {
      "members": {
        "12": { "id": 12, "characterId": 12, "level": 1, "rank": 1, "awakeCount": 1, "liveSkillLevel": 1, "performanceSkillLevel": 1 }
      },
      "supports": {
        "70": { "id": 70, "characterIds": [6, 7], "rank": 1 }
      }
    },
    "teams": [
      {
        "rank": 1,
        "power": 57447,
        "score": 234665,
        "payoff": 31,
        "bonusPercent": 110,
        "members": [12, 15, 11, 13, 14],
        "snaps": [70, 51, 61, null, 1]
      }
    ]
  }
}
```

### `GET /v1/catalog/{intl|jp}`

返回当前数据集的 `events` / `musics` / `challengeMusics` / `memberCards` /
`supportCards` / `characters` / `bands`。`musics` 含标题、假名、罗马字与 jacket；
`challengeMusics` 含属性与三段激奏任务；`memberCards` 含等级组。

### `GET /v1/status`

数据集哈希、引擎 commit、池状态。

## 运行

```bash
cd worker
WORKER_TOKEN=change-me DATA_DIR=./data node src/server.mjs
```

不启动 HTTP 服务、直接用一份存档跑一次：

```bash
DATA_DIR=./data node scripts/smoke.mjs /path/to/player.json tw 1 100001 expert eventPoints
```

`player.json` 可以是存档里的 `_player` 对象，也可以是整份存档（会自动取 `_player`）。

首次启动会从以下地址下载并校验：

- `https://bdon.moe/haneoka-team-engine/runtime.json` → `solver.mjs` + `team-engine.wasm`
- `https://storage.bdon.moe/moenotes/music-data/build.json` → replay manifest → `deck-data.json`
- 日服：`https://storage.bdon.moe/moenotes/jp/music-data/...`

每个文件都校验 `sha256` 和字节数；校验失败会拒绝启动。缓存落在 `DATA_DIR`，
重启不会重复下载。

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `LISTEN_ADDR` | `:8082` | 监听地址 |
| `WORKER_TOKEN` | 空 | Bearer token；为空时拒绝所有 `/v1` |
| `ALLOW_UNAUTHENTICATED` | `0` | 本地调试可设为 `1` |
| `DATA_DIR` | `./data` | 运行时与数据集缓存 |
| `WORKER_DATASETS` | `intl,jp` | 加载哪些数据集；只跑繁中/国际服可设 `intl` 省内存 |
| `WORKER_CONCURRENCY` | `2` | 线程数；每线程约 200–300 MB |
| `WORKER_MAX_QUEUE` | `32` | 排队上限 |
| `WORKER_JOB_GRACE_MS` | `15000` | 超过引擎时间预算后的硬超时 |
| `WORKER_MAX_BODY_BYTES` | `33554432` | 请求体上限（存档 `_player` 可能数 MB） |
| `HANEOKA_RUNTIME_URL` | `https://bdon.moe/haneoka-team-engine/runtime.json` | 引擎描述文件 |
| `MUSIC_DATA_INTL` | `https://storage.bdon.moe/moenotes/music-data` | 国际服数据 |
| `MUSIC_DATA_JP` | `https://storage.bdon.moe/moenotes/jp/music-data` | 日服数据 |

## 许可证与署名

本目录的包装代码是 MIT。运行时下载的 Haneoka 引擎是 **AGPL-3.0-only**，
并带 section 7(b) 署名条款。任何向用户展示组卡结果的界面都必须显示：

> Team-building algorithm from Haneoka — https://haneoka.org

`ournotes-cloud` 与 AstrBot 插件已包含该署名。引擎源码与许可证：
<https://haneoka.org>、`runtime.json` 中的 `model.source`。
