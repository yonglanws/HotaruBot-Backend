# ournotes-deck Worker

HotaruBot-Backend（`ournotes-cloud`）的组卡计算执行器，基于 Node.js 原生模块实现（无第三方 npm 依赖）。
它把加密存档解密出的 `_player` 包装为 `ournotes.account/1` 账号信封，构造
`ournotes-deck.recommendation-request/2` 请求，在 `worker_threads` 线程池中运行
[StarMoe-org/ournotes-deck](https://github.com/StarMoe-org/ournotes-deck) 的推荐 WASM 引擎
（`wasm/recommend`），并返回精简后的推荐队伍与来源署名。

```text
ournotes-cloud ──POST /v1/recommend──▶ ournotes-deck worker (Node.js + worker_threads)
                                          ├─ ournotes_recommend_wasm.js + .wasm
                                          └─ deck-data.json (intl / jp)
```

> 历史兼容说明：`ournotes-cloud` 的配置变量 `HANEOKA_WORKER_URL` / `HANEOKA_WORKER_TOKEN`
> 与 Compose 服务名 `haneoka-worker` 继续保留，避免破坏既有部署；引擎本身已替换为
> ournotes-deck。新变量 `OURNOTES_DECK_RUNTIME_URL` 用于指定引擎运行时清单。

---

## 1. HTTP 接口

`/healthz` 公开；所有 `/v1/*` 接口需要 `Authorization: Bearer <WORKER_TOKEN>`（除非设置了 `ALLOW_UNAUTHENTICATED=1`）。
已知路径使用非允许 HTTP 方法请求时返回 `405 method_not_allowed` 并附 `Allow` 头（非 `/v1/recommend` 路由携带请求体仍按请求边界返回 `413`）；未知路径返回 `404 not_found`。

### `GET /healthz`

池内至少有 1 个就绪线程时返回 `200 {"ok":true,"workers":N}`，否则返回 `503`。

### `GET /v1/status`

返回并发度、队列容量、已加载数据集元数据、内存占用、线程池状态（含 `queuedBytes` / `activeBytes` / `reservedBytes` / `bufferedBytes`）与引擎身份
（`name` / `version` / `commit` / `source` / `wasmSha256` 等）。队列与字节预算在读取请求体前预占，并同时计入排队、执行中和正在读取/解析的请求。`runtime` 字段仅返回去除 query 与 fragment 后的运行时地址（不回显签名 query 参数）。

### `GET /v1/catalog/{intl|jp}`

返回已加载数据集的完整目录：`events`、`musics`（含标题/假名/罗马字/jacket）、`challengeMusics`、`memberCards`、`supportCards`、`characters`、`bands`，以及 `metadataReady`（音乐元数据已加载为 `true`；降级目录为 `false`，云端不会缓存 `false` 的目录）。

### `POST /v1/recommend`

接收 `region`、`profileId`、`player`（`_player` 对象）、`eventId`、`songId`、`difficulty` 与 `goal`，返回精简结果（包含 `engine`、`dataset`、`attribution` 与 `result.teams` / `result.cards`）。

- **`goal.kind` 支持**：`eventPoints`（默认）、`eventItems`、`eventPointsSkip`、`score`、`skipScore`、`power`、`battle`、`mission`、`challenge`、`challengePoints`（`cp`）、`challengeSkip`。
- **常用可选参数**：`aggregation`（`expected` / `maximum`）、`metric`、`timeLimitMs`（1000–10000，默认 10000）、`rosterPreset`（`default` / `ownedMax` / `allMax`；`allMax` 无需 `player`，非卡项仍按账号覆盖情况声明）、`consumption`、`k`、`vipRank`、`accuracy` / `play`（含 `missEvery` / `frameRate` / `cumulativeTiming`）、`leader`、`includeMembers` / `excludeMembers`、`includeSnaps` / `excludeSnaps`、`noSnaps`、`bindings`、`minMissionMembers`、`musicIds` / `multiSong`、`room`、`rank` / `ranks`、`challengeMusicId`。
- **协议适配要点**：
  - 请求体读取受 `WORKER_REQUEST_TIMEOUT_MS`（默认 30 秒）总时限约束；超时返回 `408 request_timeout`、关闭连接并释放预占的队列与字节预算，防止慢速上传长期占用容量。
  - 账号信封 `coverage` 只包含 ournotes-deck 要求的七个键（含 `_player._bandItems`，不含旧的 `_player._memory` 汇总键）。
  - `challengeLive` / `challengeSkip` 只发送 `challengeMusicId`，不再同时发送 `musicId`（引擎将其视为互斥）；`challengeMusicId`/挑战跳过与 `goal.musicIds` 同时出现时直接返回 `invalid_request`，不会静默丢弃曲目。
  - `goal.play`：仅用于 live 目标（`skip` / `power` 携带非空 `play` / `accuracy` 直接返回 400）；带 `missEvery` 时发送 `kind: "pattern"`（显式 `greatFraction` / `justFraction` / `missEvery`）；非撃奏目标自动丢弃 `justFraction`；`cumulativeTiming`（`best`/`worst`）仅支持非撃奏 live 的 `score` + `maximum`；`multiSong: "mean"`（多曲）仅支持 live 的 `score` + `expected`；`kind: "stream"` 要求 `stream.frames` 为 i32 整数数组（长度 ≤200000），可选 `stream.judged` 为 4 元 i32 整数元组数组，拒绝其他字段。
  - 结果中的 `engine` 元数据来自运行时清单（`name` / `version` / `commit` / `source` / `wasmSha256`），`attribution` 为 ournotes-deck 署名。
  - `compactResult` 除基础队伍字段外透传 `interval` / `payoffInterval`、`orders` / `bestOrder`、`levels` / `eventRewards`、`aggregate` / `song`，以及结果级 `lowerBound` / `upperBound` / `aggregation` / `levels` / `play`，供插件展示证明状态、技能顺序与多曲明细。

---

## 2. 运行与冒烟调试

### 构建本地引擎包（可选，离线/自托管）

需要 Git、Rust/Cargo（`wasm32-unknown-unknown` target）与 `wasm-bindgen` CLI `0.2.127`：

```bash
cd worker
node scripts/build-ournotes-engine.mjs            # 默认输出 worker/engine/
# 或指定输出目录 / 复用已有源码 checkout：
node scripts/build-ournotes-engine.mjs --out /tmp/ournotes-engine --source /path/to/ournotes-deck
```

脚本固定拉取 `src/engine-pin.mjs` 中的 StarMoe-org/ournotes-deck commit（当前
`9b175a041b995f3856d7c76bd87228f63f0c5052`，`feat/moenotes-search-port` 分支，版本 `0.0.12`），
生成 `runtime.json`、`ournotes_recommend_wasm.js`、`ournotes_recommend_wasm_bg.wasm` 与两份上游许可证。
本地可用 `file://` URL 加载。`--out` 指定生成文件（`runtime.json`、JS/WASM、许可证）的输出目录（默认 `worker/engine/`）；环境变量 `OURNOTES_DECK_TARGET_DIR` 只覆盖 Cargo 构建目标目录（默认 `worker/.engine-target/`）。`OURNOTES_DATASET_STORAGE_BASE` / `OURNOTES_DATASET_SITE_BASE` 覆盖
`build-live-dataset.mjs` 拉取数据与站点的默认基址。

### 构建合并后的当前数据集（推荐）

`storage-next.bdon.moe/moenotes-assets/current` 上发布的 `nnnotes.deck-data/1` 快照（`music/{zh-cn,ja-jp}`）可能落后于游戏当前 MasterData：
引擎 `9b175a04` 需要 1.3.1 的 `MasterArenaLeagueRegulation` / `MasterTryMusic` / `MasterTryMission`
表，且旧快照不含新卡、新 Snap 与新曲目。直接用旧快照会导致 worker `/healthz` 正常但每次
`/v1/recommend` 都返回 503（`dataset_unavailable`），且不会反复杀死 worker 线程。

脚本会读取已发布快照，再合并 MoeNotes 的实时 MasterData overlay
（`https://bdon.moe/api/v1/meta/deck-master?server=tw|jp`）与缺失谱面 overlay
（`/api/v1/meta/deck-charts`），补齐缺失的 1.3.1 空表后输出自包含数据集；相对引用按重定向后的最终响应 URL 解析，重定向与 overlay 地址只能停留在已配置的数据集/站点根内：

```bash
cd worker
node scripts/build-live-dataset.mjs --out engine/dataset
# 输出 engine/dataset/{intl,jp}/{build.json,music-data.json,replay/manifest.json,deck-data.json}
```

然后用本地目录启动（`MUSIC_DATA_INTL` / `MUSIC_DATA_JP` 指向对应子目录即可，worker 仍会校验
`build.json` 与清单里的 bytes/sha256）：

```bash
cd worker
OURNOTES_DECK_RUNTIME_URL="file:///absolute/path/to/worker/engine/runtime.json" \
MUSIC_DATA_INTL="file:///absolute/path/to/worker/engine/dataset/intl" \
MUSIC_DATA_JP="file:///absolute/path/to/worker/engine/dataset/jp" \
WORKER_TOKEN=local-dev-token DATA_DIR=./data node src/server.mjs
```

> 需要更新数据集时重新运行 `build-live-dataset.mjs` 并替换部署目录下的 `engine/dataset/{intl,jp}`，
> 然后重建/重启 worker 容器（新 `datasetId` 会写入 `DATA_DIR` 缓存，旧缓存不再使用）。

### 启动 HTTP 服务（Node >= 22）

```bash
cd worker
WORKER_TOKEN=local-dev-token DATA_DIR=./data node src/server.mjs
```

默认从 `https://bdon.moe/ournotes-deck-engine/runtime.json` 下载引擎运行时清单；
也可用 `OURNOTES_DECK_RUNTIME_URL` 指向其他清单（支持 `file://`）。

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

首次启动会下载并逐文件校验 `sha256` 与字节数，校验不通过将拒绝启动。校验通过的引擎 JS/WASM、带哈希的 deck 数据集与音乐元数据文件会缓存在 `DATA_DIR`，重启时如清单仍可获取且哈希匹配则复用磁盘文件；同一进程内并发下载通过 `DATA_DIR/runtime-coalesce` 短暂互斥合并相同 URL 的请求（锁目录保存随机 owner token，心跳/释放前校验 token，过期回收先重命名为唯一路径并复核 token，不会误删新持有者的锁）。注意每次进程启动仍会重新获取运行时清单、`build.json`、replay manifest 与 `music-data.json` 清单（同一进程 10 秒内合并缓存，过期锁/临时文件会回收），上游清单不可用时启动会失败，并不会离线从磁盘推测清单：

- 引擎：`OURNOTES_DECK_RUNTIME_URL`（默认 `https://bdon.moe/ournotes-deck-engine/runtime.json`）
  → `ournotes_recommend_wasm.js` + `ournotes_recommend_wasm_bg.wasm`（均校验 bytes 与 sha256）
- 国际服数据集：`https://storage-next.bdon.moe/moenotes-assets/current/music/zh-cn/build.json` → `deck-data.json`
- 日服数据集：`https://storage-next.bdon.moe/moenotes-assets/current/music/ja-jp/build.json` → `deck-data.json`
- **注意**：线上发布的快照可能缺少当前引擎所需的 1.3.1 表/新卡；生产部署应使用
  `scripts/build-live-dataset.mjs` 合并实时 MasterData overlay 后的本地数据集
  （通过 `MUSIC_DATA_INTL` / `MUSIC_DATA_JP` 指向 `file://` 目录），否则 `/v1/recommend` 会返回
  `503 dataset_unavailable`。

本地 `file://` 清单与文件同样经过大小和 SHA-256 校验；引擎/数据集/replay manifest 缺少完整性字段会直接报 `format` 错误。旧版 `music-data` 的 `build.json` 若同时省略 `bytes` 与 `sha256` 时仍按遗留方式直接下载 `music-data.json`（不写缓存、不做哈希校验）；提供任一字段时两者必须成对。单个下载/数据文件上限为 64 MiB，`scripts/build-live-dataset.mjs` 与运行时共用同一上限，构建器输出先写临时目录并原子替换，避免生成运行时拒绝加载的数据集。
请求体与响应边界：`WORKER_MAX_*` 数值环境变量只接受十进制安全整数（拒绝十六进制/指数/空白/越界）；非 `/v1/recommend` 路由携带请求体时返回 `413 invalid_request` 并关闭连接；所有 JSON 响应（含错误、状态和目录）共享 8 MiB 上限，超过时返回 `502 response_too_large`（`/v1/recommend` 结果超限返回 `502 engine_error`）；请求体/响应下载的分块累积使用连续可增长缓冲区，不对每个微小网络分块保留数组项；超过 4 MiB 的请求体在读取/解析前即按 2 倍估算堆内存预占，读取完成后对超过 256 KiB 的 JSON 按结构 token 数估算解析后堆占用（64 B/token，含 `{}`/`[]`/`:`/`,`，最多 400 万 token，超过返回 `413`），与 2 倍原始字节估算取较大值计入排队字节预算（预算不足时在 JSON 解析前返回 `429 busy` 并关闭连接）；音乐元数据启动加载失败后按 `WORKER_META_RETRY_MS` 冷却，冷却期内目录接口返回 `metadataReady:false` 的降级目录（云端不缓存该降级响应，冷却后重试）；适配器拒绝超过 10,000 项的 `_memberCards`/`_supportCards`/`_characters`，卡牌元数据最多输出 1,000 个成员/支援卡条目，错误消息中的用户输入会截断。
校验通过的求解器 JS 字节直接以 `data:` URL 执行，磁盘缓存不参与加载，避免校验后替换缓存文件；同源重定向后的清单按最终响应 URL 解析相对引用。
若 `https://bdon.moe/ournotes-deck-engine/runtime.json` 尚未发布，可用 `node scripts/build-ournotes-engine.mjs` 构建本地包并设置 `OURNOTES_DECK_RUNTIME_URL`（或把 `worker/engine/` 发布到自有 HTTPS 静态托管）。

---

## 4. 环境变量

| 变量 | 默认值 | 说明 |
|---|---|---|
| `LISTEN_ADDR` | `:8082` | 监听地址 |
| `WORKER_TOKEN` | 空 | Bearer Token；为空时拒绝 `/v1/*`；模板占位符（如 `change-me...`、`sm_live_xxxx...`）会阻止启动 |
| `ALLOW_UNAUTHENTICATED` | `0` | 本地调试可设为 `1` 跳过 Bearer 校验 |
| `DATA_DIR` | `./data` | 引擎与数据集缓存目录 |
| `WORKER_DATASETS` | `intl,jp` | 加载的数据集；只跑国际/繁中服可设为 `intl` 节省内存。Compose 中通过 `deploy/.env` 设置（兼容旧变量名 `HANEOKA_WORKER_DATASETS`，`WORKER_DATASETS` 优先） |
| `WORKER_CONCURRENCY` | `2` | Worker 线程数（1–8）；每线程持有独立 WASM + 数据集，约占 `200–300 MB` 内存。Compose 优先读取 `WORKER_CONCURRENCY`，其次兼容 `HANEOKA_WORKER_CONCURRENCY`。启动阶段初始化失败后按固定 1 秒间隔最多重试 3 次（首次失败 + 3 次重启共 4 次）；全部重试耗尽后进程以非零退出码退出，供 Compose 等重启策略重新拉起；任一 Worker 就绪即就绪 |
| `WORKER_MAX_QUEUE` | `32` | 排队上限（1–100000） |
| `WORKER_MAX_QUEUE_BYTES` | `134217728` | 排队、执行中与上传/解析中请求体的总字节预算（1–1 GiB，默认 128 MiB）；超过 4 MiB 的请求体从读取首块起到解析前按 2 倍估算堆内存预占，读取完成后另按 JSON 结构 token 估算（64 B/token，含 `{}`/`[]`/`,`/`:`）取较大值 |
| `WORKER_META_RETRY_MS` | `30000` | 启动时音乐元数据加载失败后的重试冷却（毫秒，0–600000）；冷却期内 `/v1/catalog/:line` 返回 `metadataReady:false` 的降级目录，不重复触发上游下载；cloud 不会缓存降级目录 |
| `WORKER_JOB_GRACE_MS` | `2000` | 超过搜索预算后的硬终止宽限期（毫秒，0–120000，默认 2000） |
| `WORKER_MAX_OLD_GEN_MB` | `0` | 可选：每个 Worker 线程 V8 老生代堆上限（MiB，`0` 表示不设置 `resourceLimits`，1–65536） |
| `WORKER_MAX_BODY_BYTES` | `41943040` | 请求体大小上限（1–64 MiB；默认 40 MiB，高于云端 32 MiB 存档上限，给信封与请求字段留余量） |
| `WORKER_DOWNLOAD_TIMEOUT_MS` | `30000` | 启动下载引擎/数据集的超时（毫秒，1–600000） |
| `WORKER_INIT_TIMEOUT_MS` | `120000` | 单个 Worker 线程初始化的超时（毫秒，1–600000）；超时会终止线程并调度重启，避免静默初始化永久卡住就绪状态 |
| `WORKER_REQUEST_TIMEOUT_MS` | `30000` | 单个 HTTP 请求读取请求体的总时限（毫秒，1–600000）；超时返回 `408 request_timeout` 并释放预占容量 |
| `LOG_LEVEL` | `info` | 日志级别（`debug` / `info` / `warn` / `error`） |
| `OURNOTES_DECK_RUNTIME_URL` | `https://bdon.moe/ournotes-deck-engine/runtime.json` | ournotes-deck 引擎运行时清单；支持 `file://` |
| `MUSIC_DATA_INTL` | `https://storage-next.bdon.moe/moenotes-assets/current/music/zh-cn` | 国际服数据基址 |
| `MUSIC_DATA_JP` | `https://storage-next.bdon.moe/moenotes-assets/current/music/ja-jp` | 日服数据基址 |

上述 `WORKER_*` 限额在 Compose 的 `haneoka-worker` 服务中按同名变量转发；在 `deploy/.env` 留空时使用 worker 默认值。线程数优先读取 `WORKER_CONCURRENCY`，其次兼容 `HANEOKA_WORKER_CONCURRENCY`。

---

## 5. 许可证与署名

- 本目录封装代码采用 **MIT** 许可（见 `worker/LICENSE`，与仓库根 `LICENSE` 相同；容器镜像会同时携带）。
- 运行时使用的 [StarMoe-org/ournotes-deck](https://github.com/StarMoe-org/ournotes-deck) 引擎采用
  **MIT OR Apache-2.0** 双许可；上游许可证文本随仓库放在 `worker/LICENSE-MIT` 与
  `worker/LICENSE-APACHE`，运行时包也会复制两份许可证。
- 组卡结果固定附带来源署名（`ournotes-cloud` 与前端插件默认透传并展示）：

```text
Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck
```

