# Haneoka Worker（`haneoka-worker`）

HotaruBot-Backend（`ournotes-cloud`）的组卡计算执行器，基于 Node.js 原生模块实现（无第三方 npm 依赖）。它负责将加密存档解密出的 `_player` 转换为 Haneoka 账号信封，在 `worker_threads` 线程池中运行 WASM 组卡引擎，并返回精简后的推荐队伍与 Haneoka 署名。

```text
ournotes-cloud ──POST /v1/recommend──▶ haneoka-worker (Node.js + worker_threads)
                                          ├─ solver.mjs / team-engine.wasm
                                          └─ deck-data.json (intl / jp)
```

---

## 1. HTTP 接口

`/healthz` 公开；所有 `/v1/*` 接口需要 `Authorization: Bearer <WORKER_TOKEN>`（除非设置了 `ALLOW_UNAUTHENTICATED=1`）。

### `GET /healthz`

池内至少有 1 个就绪线程时返回 `200 {"ok":true,"workers":N}`，否则返回 `503`。

### `GET /v1/status`

返回并发度、队列容量、已加载数据集元数据、内存占用及线程池状态。

### `GET /v1/catalog/{intl|jp}`

返回已加载数据集的完整目录：`events`、`musics`（含标题/假名/罗马字/jacket）、`challengeMusics`、`memberCards`、`supportCards`、`characters`、`bands`。

### `POST /v1/recommend`

接收 `region`、`profileId`、`player`（`_player` 对象）、`eventId`、`songId`、`difficulty` 与 `goal`，返回精简结果（包含 `engine`、`dataset`、`attribution` 与 `result.teams` / `result.cards`）。

- **`goal.kind` 支持**：`eventPoints`（默认）、`eventItems`、`eventPointsSkip`、`score`、`skipScore`、`power`、`battle`、`mission`、`challenge`、`challengePoints`（`cp`）、`challengeSkip`。
- **常用可选参数**：`aggregation`（`expected` / `maximum`）、`metric`、`timeLimitMs`（1000–120000）、`consumption`、`k`、`vipRank`、`accuracy` / `play`、`leader`、`includeMembers` / `excludeMembers`、`includeSnaps` / `excludeSnaps`、`noSnaps`、`bindings`、`musicIds` / `multiSong`、`room`、`rank` / `ranks`、`challengeMusicId`。

---

## 2. 运行与冒烟调试

### 启动 HTTP 服务（Node >= 22）

```bash
cd worker
WORKER_TOKEN=change-me DATA_DIR=./data node src/server.mjs
```

### 离线冒烟测试（直接用存档文件跑一次搜索）

```bash
cd worker
DATA_DIR=./data node scripts/smoke.mjs /path/to/player.json tw 1 100001 expert eventPoints
```

> `player.json` 可传入完整的存档 JSON（自动读取 `_player`）或直接传入 `_player` 对象。

### 运行单元测试

```bash
cd worker
node --test "test/*.test.mjs"
```

---

## 3. 引擎与数据集下载校验

首次启动会从以下地址下载并逐文件校验 `sha256` 与字节数，校验不通过将拒绝启动；校验通过后缓存在 `DATA_DIR`，重启不重复下载：

- 引擎：`https://bdon.moe/haneoka-team-engine/runtime.json` → `solver.mjs` + `team-engine.wasm`
- 国际服数据集：`https://storage.bdon.moe/moenotes/music-data/build.json` → `deck-data.json`
- 日服数据集：`https://storage.bdon.moe/moenotes/jp/music-data/build.json` → `deck-data.json`

---

## 4. 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LISTEN_ADDR` | `:8082` | 监听地址 |
| `WORKER_TOKEN` | 空 | Bearer Token；为空时拒绝 `/v1/*` |
| `ALLOW_UNAUTHENTICATED` | `0` | 本地调试可设为 `1` 跳过 Bearer 校验 |
| `DATA_DIR` | `./data` | 引擎与数据集缓存目录 |
| `WORKER_DATASETS` | `intl,jp` | 加载的数据集；只跑国际/繁中服可设为 `intl` 节省内存 |
| `WORKER_CONCURRENCY` | `2` | Worker 线程数；每线程持有独立 WASM + 数据集，约占 `200–300 MB` 内存 |
| `WORKER_MAX_QUEUE` | `32` | 排队上限 |
| `WORKER_JOB_GRACE_MS` | `15000` | 超过搜索预算后的硬终止宽限期（毫秒） |
| `WORKER_MAX_BODY_BYTES` | `33554432` | 请求体大小上限（32 MiB） |
| `WORKER_DOWNLOAD_TIMEOUT_MS` | `30000` | 启动下载引擎/数据集的超时（毫秒） |
| `LOG_LEVEL` | `info` | 日志级别（`debug` / `info` / `warn` / `error`） |
| `HANEOKA_RUNTIME_URL` | `https://bdon.moe/haneoka-team-engine/runtime.json` | 引擎清单地址 |
| `MUSIC_DATA_INTL` | `https://storage.bdon.moe/moenotes/music-data` | 国际服数据基址 |
| `MUSIC_DATA_JP` | `https://storage.bdon.moe/moenotes/jp/music-data` | 日服数据基址 |

---

## 5. 许可证与署名要求

- 本目录封装代码采用 **MIT** 许可。
- 运行时下载的 Haneoka 引擎采用 **AGPL-3.0-only** 许可并包含 **Section 7(b) 署名条款**。任何向终端用户展示组卡结果的页面或消息中**必须保留**以下署名（`ournotes-cloud` 与前端插件已默认透传）：

```text
Team-building algorithm from Haneoka — https://haneoka.org
```
