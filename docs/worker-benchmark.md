# ournotes-deck Worker 性能测试与标注（2026-12-15）

本文记录 HotaruBot 组卡 worker 从旧 Haneoka 引擎切换到
[StarMoe-org/ournotes-deck](https://github.com/StarMoe-org/ournotes-deck) 后的实测性能、
与旧引擎的对比口径，以及本次替换带来的行为变化。测试只使用本地夹具（合成的最大化养成账号 +
冻结数据集），不包含真实玩家存档或线上流量。

## 1. 测试口径

| 项目 | 值 |
|---|---|
| 引擎 | `StarMoe-org/ournotes-deck`，commit `9b175a041b995f3856d7c76bd87228f63f0c5052`（`feat/moenotes-search-port` 分支，版本 `0.0.12`） |
| WASM | `wasm/recommend` 构建，`ournotes_recommend_wasm_bg.wasm` 7,551,610 bytes，sha256 `de9f80fa7041efba257e473516607229e539cf83da485d7dab01fe33fc73c457` |
| 运行时 | Node.js v24.18.0（Windows amd64）；Rust 1.98.1；wasm-bindgen 0.2.127 |
| 数据集 | `nnnotes.deck-data/1`，sha256 `3d112f2dcf7933a2380a08db2074afa88dd9cb7f81b606d922854764665ee405`（6,651,205 bytes；89 张成员卡、92 张支援卡、404 张谱面；region `tw`） |
| 账号 | `small19x6`（19 成员 / 6 支援）与 `full89x92`（89 / 92），理论最大化养成夹具 |
| 请求 | `k=5`，`timeLimitMs=15000`；除特别注明外每个用例在同一进程内运行 2 次，第 1 次含懒加载 `DeckSolver` 构造，第 2 次为热态 |
| 测量 | 通过 worker 真实 `createEngine()` / `recommend()` 路径；`engineMs` 为引擎返回的 `result.elapsedMs`，墙钟含适配层与结果精简；内存为进程 RSS（Node 24） |

对比用的旧引擎为本地缓存的 Haneoka 运行时（commit `6de572be31b0fd8e4ab50825bd92c81ac625bc78`，
`team-engine.wasm` 11,254,815 bytes），使用相同的 worker 适配层、相同数据集与账号。
对比仅用于说明替换前后量级，**不是等质量加速比**，原因见 §3。

## 2. ournotes-deck 实测结果

### 2.1 搜索延迟与结果（单线程进程）

| 用例 | 账号 | 冷/热 ms | `engineMs` | 证明状态 | Top1（power / score / payoff） | 响应 bytes |
|---|---|---:|---:|---|---|---:|
| `power` | small19x6 | 4.3 / 2.0 | 1.6 | proven, complete | 1,165,781 / — / — | 4,675 |
| `freeLive score` | small19x6 | 1,283.3 / 1,037.6 | 989.4 | proven, complete | 1,192,461 / 7,301,196 / — | 4,810 |
| `battleLive score` | small19x6 | 6,738.4 / 6,740.7 | 6,551.7 | proven, complete | 1,192,461 / 30,324,873 / — | 4,874 |
| `missionLive score` | small19x6 | 6,844.4 / 6,908.0 | 6,721.8 | proven, complete | 1,192,461 / 30,324,873 / — | 4,824 |
| `eventItems` | small19x6 | 1,226.4 / 1,194.0 | 1,146.5 | proven, complete | 1,207,425 / 7,003,363 / 106 | 5,077 |
| `eventPointsSkip` | small19x6 | 2.9 / — | 2.4 | proven, complete | 979,264 / 2,620,002 / 47 | 4,903 |
| `challengeLive score` | small19x6 | 960.4 / — | 948.7 | proven, complete | 1,192,461 / 7,366,564 / — | 4,850 |
| `challengeSkip` | small19x6 | 2.6 / — | 2.3 | proven, complete | 1,181,299 / 3,015,670 / 7,600 | 4,955 |
| `power` | full89x92 | 34.7 / 33.1 | 32.7 | proven, complete | 1,302,626 / — / — | 16,410 |
| `freeLive score` | full89x92 | 1,793.9 / 1,788.4 | 1,739.6 | proven, complete | 1,396,691 / 9,955,051 / — | 16,555 |
| `freeLive maximum` | full89x92 | 2,893.0 / 2,935.6 | 2,886.1 | proven, complete | 1,387,848 / 10,252,505 / — | 16,561 |
| `battleLive score` | full89x92 | 2,770.5 / 2,678.5 | 2,451.0 | proven, complete | 1,374,744 / 69,389,303 / — | 16,609 |
| `eventItems` | full89x92 | 1,650.9 / 1,650.1 | 1,601.6 | proven, complete | 1,389,362 / 8,614,333 / 570 | 16,817 |
| `eventPointsSkip` | full89x92 | 23.9 / 24.0 | 23.6 | proven, complete | 1,206,482 / 3,227,969 / 118 | 16,672 |

在 15 秒预算内未证明最优（`exitReason: "timeLimit"`，返回合法且精确评估的当前 Top-K，但排名未证明）的用例：

| 用例 | 账号 | 墙钟 ms | Top1（power / score / payoff） |
|---|---|---:|---|
| `eventPoints` | small19x6 | 15,049.5 | 1,192,929 / 7,007,674 / 115 |
| `challengePoints` | small19x6 | 15,050.9 | 1,207,425 / 7,003,363 / 40 |
| `battleLive + eventPoints` | small19x6 | 15,184.9 | 1,192,929 / 24,473,210 / 2,310 |
| `eventPoints` | full89x92 | 15,056.5 | 1,457,513 / 9,035,638 / 354 |

**标注：**

- `power`、`eventPointsSkip`、`challengeSkip` 走规范成员集合 / 跳过路径，毫秒级完成；普通 Live
  （`freeLive` / `challengeLive`）约 1–2 秒；撃奏 `battleLive` / `missionLive` 在 small 夹具上约
  6.7–6.9 秒、full 夹具约 2.7 秒（full 夹具上界更紧，剪枝更快）。
- `eventPoints` / `challengePoints` / 带活动奖励的 `battleLive` 在 15 秒预算内未证明最优；这是
  精确 Top-K 搜索的预算问题，不是错误。云端的单次任务预算为 10 分钟、插件默认
  `timeLimitMs=20000`，需要时客户端可传更大的 `timeLimitMs`（上限 120000）。
- 每次请求的 `engineMs` 已包含搜索本身；适配层 + JSON 序列化 + `compactResult` 约增加
  50–60 ms（见 §2.3）。`compactResult` 丢弃了 120 种出场顺序数组和 `telemetry`，响应体积保持在
  小账号约 4.7–5.1 KB、full 账号约 16.4–16.9 KB。

### 2.2 启动与内存

| 项目 | 实测 |
|---|---|
| `createEngine` 加载 runtime + 数据集 + 目录（缓存命中） | 约 56 ms |
| HTTP worker 双线程就绪（本地 `file://` 运行时与数据集） | 159.7 ms |
| 首请求懒创建 `DeckSolver` 的开销 | 约 240 ms（small free 冷 1,283 ms vs 热 1,038 ms） |
| 单线程进程加载后 RSS | 114.5 MB |
| 单线程进程完成 full 用例后 RSS | 209.9–213.1 MB |
| 双线程 HTTP worker 完成 small 用例后 RSS（`/v1/status`） | 约 244 MB（255,848,448 bytes） |

**标注：** worker 默认 `WORKER_CONCURRENCY=2`，每个线程持有独立 WASM 实例与数据集。
`docs/deployment.md` 与 `.env.example` 的容量建议按每线程约 200–300 MB 估算；实际内存随账号卡池与
并发请求数变化。`DeckSolver` 目前是首请求懒创建（沿用旧引擎行为），首请求会额外付出一次
数据集解析成本；若对冷启动延迟敏感，可预热一次 `power` 请求。

### 2.3 HTTP 端到端（2 线程 worker，small19x6 freeLive）

| 场景 | 墙钟 ms | `engineMs` | 结果 |
|---|---:|---:|---|
| 首请求（含冷启动/懒加载） | 1,320.6 | 1,077.8 | proven, complete, 4,811 bytes |
| 顺序第 2 次 | 1,057.5 | 1,004.4 | proven, complete |
| 顺序第 3 次 | 1,061.1 | 1,003.9 | proven, complete |
| 2 并发请求 A | 1,047.9 | 995.3 | proven, complete |
| 2 并发请求 B | 1,095.8 | 993.0 | proven, complete |

**标注：** 2 个线程各自执行一次请求时没有排队，墙钟约等于 `engineMs` + 50–60 ms HTTP/JSON 开销；
`/v1/status` 返回的 `engine` 字段已包含 `name` / `version` / `commit` / `source` / `wasmSha256`。
响应中的 `attribution` 为：

```text
Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck
```

## 3. 与旧 Haneoka 引擎的对比（同输入、同数据集、同适配层）

| 用例 | 账号 | ournotes-deck 热 ms | Haneoka 热 ms | 备注 |
|---|---|---:|---:|---|
| `freeLive score` | small19x6 | 1,037.6 | 24.6 | Top1 精确期望相同：`876143616/120 = 7301196.8`（新引擎 `score` 显示为向下取整 7,301,196） |
| `battleLive score` | small19x6 | 6,740.7 | 146.4 | 模型不同：新 30,324,873 vs 旧 25,436,287.4 |
| `missionLive score` | small19x6 | 6,908.0 | 147.6 | 同上 |
| `power` | small19x6 | 2.0 | 3.2 | 综合力一致 1,165,781 |
| `eventItems` | small19x6 | 1,194.0 | 29.7 | Top1 payoff 一致 106 |
| `freeLive score` | full89x92 | 1,788.4 | 342.9 | Top1 精确期望一致（9,955,051.2，新引擎显示 9,955,051） |
| `freeLive maximum` | full89x92 | 2,935.6 | 350.1 | Top1 score 一致 10,252,505 |
| `battleLive score` | full89x92 | 2,678.5 | 150.9 | 模型不同：新 69,389,303 vs 旧 61,466,866.97 |
| `power` | full89x92 | 33.1 | 9.7 | 一致 1,302,626 |
| `eventItems` | full89x92 | 1,650.1 | 127.9 | payoff 一致 570 |
| `eventPointsSkip` | full89x92 | 24.0 | 17.7 | payoff 一致 118 |
| `eventPoints` | full89x92 | 15,000（timeLimit，未证明） | 367.2（proven） | Top1 不同：新 incumbent payoff 354 vs 旧 439 |

**标注（重要）：**

1. **Top-K 语义不同，延迟不能直接当作等质量加速比。** 旧 Haneoka 引擎对同一组 5 名成员最多返回
   一支队伍（实测 `includeMembers:[87,51,53,55,86]` 时 Haneoka 只返回 1 队，ournotes-deck 返回 5 支
   不同 Snap 配对的队伍；`noSnaps:true` 时 Haneoka 也会把不同队长视为同一成员集合而只保留一队）。
   ournotes-deck 把“队长 + 4 名成员 + 各自配对的 Snap”作为完整队伍身份，因此搜索域更大、结果更细，
   `proven` 证明的是它自己的 Top-K 语义。
2. **模型版本不同。** ournotes-deck 按客户端 1.3.1 建模（含 MultiLive 撃奏区间计分等）；旧 Haneoka
   补丁引擎在这些用例上的 Battle/Mission 分数与新引擎相差约 13%–19%。Free 的 Top1 精确期望一致，
   但 `score` 显示口径不同（新引擎向下取整，旧引擎带小数）。
3. **在本次夹具上旧 Haneoka 更快**（尤其带 Snap 的 Live/PT 搜索），这是用精确 Top-K 语义与
   MIT/Apache 双许可替换 AGPL 引擎后的实测权衡。`eventPoints` 在 full 夹具上 15 秒未证明而旧引擎
   367 ms 完成，但两者 Top1 队伍与 payoff 不同；不要把旧引擎的证明状态或速度直接迁移到新引擎。
   上线前应使用生产数据集与真实账号分布复测；对 PT/活动目标可适当提高 `timeLimitMs` 或降低
   `WORKER_CONCURRENCY` 以外的并发压力。
4. **内存**：旧 Haneoka 单线程进程完成 full 用例后 RSS 约 237–253 MB；ournotes-deck 约
   210–213 MB（WASM 体积更小）。

## 4. 替换后的行为与标注变化

- 引擎来源、许可证与署名从 Haneoka（AGPL-3.0-only + §7(b)）改为
  StarMoe-org/ournotes-deck（MIT OR Apache-2.0）；`worker/NOTICE`、`worker/LICENSE-MIT`、
  `worker/LICENSE-APACHE` 与运行时包内许可证同步更新。
- 每个组卡结果的 `attribution` 变为
  `Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck`；
  `engine` 元数据来自运行时清单，新增 `version` / `wasmSha256`，不再有 Haneoka 的 `patchSha256`。
- worker 通过 `OURNOTES_DECK_RUNTIME_URL`（默认
  `https://bdon.moe/ournotes-deck-engine/runtime.json`）加载引擎，清单与数据集文件继续校验
  bytes + SHA-256；本地可用 `node scripts/build-ournotes-engine.mjs` 构建并用 `file://` 加载。
- 云端配置变量 `HANEOKA_WORKER_URL` / `HANEOKA_WORKER_TOKEN` 与 Compose 服务名
  `haneoka-worker` 为兼容既有部署而保留；云端错误文案已改为 deck worker/engine，并新增对
  ournotes-deck `status: "failed"` 的处理。
- 适配层修复了与新引擎协议不一致的字段：账号 `coverage` 七键、`challengeLive`/`challengeSkip`
  不再同时发送 `musicId`、`power` 不再发送 `difficulty`、`play` 的 pattern/非撃奏 `justFraction`
  规则、`cumulativeTiming: "nominal"` 不再下发。

## 5. 复现

```bash
cd worker
# 1. 构建固定 commit 的引擎包（输出 worker/engine/runtime.json）
node scripts/build-ournotes-engine.mjs

# 2. 用任意 nnnotes.deck-data/1 与 _player 存档 JSON 运行基准
OURNOTES_DECK_RUNTIME_URL="file:///absolute/path/to/worker/engine/runtime.json" \
node scripts/benchmark.mjs \
  --account /path/to/account.json \
  --dataset /path/to/deck-data.json \
  --song-id 100119 --event-id 7 --challenge-music-id 1 \
  --time-limit-ms 15000 --repeat 2 --out report.json
```

`scripts/benchmark.mjs` 会在临时目录构造 `build.json` / replay manifest / `deck-data.json`，走真实的
`loadRuntime` + `loadDataset` + `createEngine` 路径；`--runtime-url` 也可指向旧引擎清单做历史对比。
测试夹具不随仓库分发；结果随账号卡池、数据集与机器核心数变化。
