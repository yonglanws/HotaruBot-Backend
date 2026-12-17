# HotaruBot-Backend — Agent Guidelines

本文件是本仓库（`ournotes-cloud`）面向 AI 助手（Codex、Claude、Copilot 等）的唯一协作说明。
根目录的 [`CLAUDE.md`](CLAUDE.md) 只有一行指针，指向这里；要改规则请改本文件，不要复制到别处。

面向人的架构说明在 [`docs/`](docs/)，入口见文末[文档索引](#9-文档索引)。
**代码与文档冲突时以代码为准**，并在同一次改动里更新文档。

---

## 1. 项目定位与两个仓库的关系

HotaruBot-Backend 是《BanG Dream! Our Notes》（邦多利）的“Go 云端 + AstrBot 插件”组合中的云端：

| 部分 | 位置 | 技术 | 职责 |
|---|---|---|---|
| `ournotes-cloud` | **本仓库** | Go 1.27、标准库 `net/http`、`modernc.org/sqlite` | API、缓存、绑定、存档导入、组卡队列；只绑内网 |
| `ournotes-deck-worker` | 本仓库 `worker/` | Node.js >= 22、`worker_threads`、WASM | 加载 StarMoe-org/ournotes-deck 执行组卡搜索；可选，未配置时组卡返回 `unavailable`（Compose 服务名 `haneoka-worker` 与 `HANEOKA_WORKER_*` 变量为兼容既有部署保留） |
| `astrbot_plugin_bdon` | 独立 git 仓库（本机 checkout 见 §3.1 的 `$PLUGIN`） | Python、AstrBot Star、Jinja2 | 指令解析、MasterData、图片渲染、聊天投递 |
| `moenotes-api` | 不在本仓库 | 自建游戏协议网关 | 实时玩家资料、榜线、卡池、公告；单账号约 1 req/s |
| StarMoe Open Platform | 外部服务（bdon.moe） | HTTP API | 存档下载（`saves:read`）+ 查询兜底 |
| `astrbot-t2i` / AstrBot `html_render` | 不在本仓库 | 外部渲染服务 | 把插件生成的 HTML 截成图片 |

关系要点：

- **本仓库只对外提供 HTTP 契约**，契约在 [`docs/api.md`](docs/api.md)。插件优先通过
  `cloud_base` + `cloud_api_key` 调用 `/v1/*`；未配置 cloud 时，资料/进度/查卡组可直接走
  Open Platform（`moenotes_client_secret`），但榜线/公告/组卡/导入存档仍需要 cloud。
- 插件是独立仓库、独立版本（插件仓库 `metadata.yaml` 当前 `v1.12.0`）。**不要在本仓库里改插件代码，也不要把插件复制进来。**
- 云端不产出任何像素：榜线/公告/卡组是原始 JSON，名片图来自上游，组卡结果图由插件渲染。
- `worker/` 的引擎与数据集不随仓库分发，默认从 `bdon.moe/ournotes-deck-engine/runtime.json` 与 `storage.bdon.moe` 下载并校验；也可用 `worker/scripts/build-ournotes-engine.mjs` 构建固定 commit 的本地引擎包（`file://` 清单）。

```text
QQ / OneBot
      │
      ▼
AstrBot + astrbot_plugin_bdon
      │ 内网 HTTP + Bearer
      ▼
ournotes-cloud（本仓库）
  ├─ L1 内存 LRU + L2 SQLite + singleflight
  ├─ 上游 Router → moenotes-api / StarMoe Open Platform
  ├─ SQLite：bindings / save_imports / cache / deck_jobs
  └─ 有界队列 → ournotes-deck-worker（Node + WASM）
```

---

## 2. 目录地图与包职责

```text
HotaruBot/
├── cmd/ournotes-cloud/main.go     # cloud 入口：加载配置、装配、等信号
├── cmd/moenotes-ranking/main.go   # 榜线历史服务入口：采样器 + 只读 API
├── internal/
│   ├── bootstrap/app.go           # 组合根：store/key/router/service/httpapi + 维护循环
│   ├── config/config.go           # 环境变量（.env 优先）→ Config
│   ├── httpapi/                   # server.go 路由、handlers.go、errors.go、middleware.go
│   ├── service/                   # 业务层：query / binding / save / save_progression / deck
│   ├── store/                     # SQLite：store.go、bindings.go、saves.go、cache_store.go、deck_jobs.go
│   ├── cache/cache.go             # 两级 TTL 缓存 + singleflight
│   ├── ranking/                   # 榜线服务：store/config/sampler/api/parse（独立 SQLite）
│   ├── rankingclient/client.go    # cloud → ranking 客户端：Bearer、超时 504、轻量熔断
│   ├── secret/secret.go           # 存档 AES-256-GCM
│   ├── upstream/                  # httpclient / gateway / openplatform / router / circuit
│   └── model/model.go             # 领域模型、region 与 profile ID 规则
├── worker/                        # ournotes-deck worker（Node，无 npm 依赖）
│   ├── src/{server,pool,thread,engine,runtime,adapter,catalog,config,engine-pin}.mjs
│   ├── scripts/{smoke,build-ournotes-engine,benchmark}.mjs
│   └── test/{adapter,cancellation,runtime}.test.mjs
├── deploy/                        # docker-compose、.env.example、ranking.env.example、moenotes-api 配置模板
├── docs/                          # api / architecture / deployment / 对标、设计、审计
├── scripts/                       # check.sh、build.sh、dev.sh
├── .github/workflows/ci.yml       # Go + worker 两段 CI
└── .toolchain/go/bin/go.exe       # Windows 本机 Go 1.27.4
```

| 包 | 职责 | 关键入口 |
|---|---|---|
| `internal/bootstrap` | 打开 SQLite、加载/生成存档密钥、构造上游 Router 与 Service、启动 HTTP；维护循环清理过期缓存与旧组卡任务 | `bootstrap.New`、`App.Run`（`internal/bootstrap/app.go:33`、`:76`、`:118`） |
| `internal/config` | 全部配置来自环境变量，`.env` 先加载；校验 `UPSTREAM_MODE` 与必填密钥 | `config.Load`（`internal/config/config.go:62`） |
| `internal/httpapi` | 路由、Bearer/Admin 鉴权、JSON 错误映射、请求日志、panic 恢复 | `httpapi.New`（`internal/httpapi/server.go:16`） |
| `internal/service` | 参数校验、region 归一化、缓存键、上游调用、存档导入/派生、组卡任务与 worker 池 | `service.New`（`internal/service/service.go:66`） |
| `internal/store` | SQLite 读写池、绑定/存档/缓存/组卡/配对表、按领域拆分的 CRUD | `store.Open`（`internal/store/store.go:28`） |
| `internal/cache` | L1 LRU（512 条 / 单条 2 MiB / 总 64 MiB）+ L2 SQLite + 按 key singleflight | `Cache.FetchJSON`（`internal/cache/cache.go:125`） |
| `internal/ranking` | 榜线历史：独立 SQLite（5 张 P0 表）、gateway 采样器、`events`/`line`/`history`/`health` API | `ranking.Open`、`NewSampler`、`NewServer`（`internal/ranking/store.go`、`sampler.go`、`api.go`） |
| `internal/rankingclient` | cloud → ranking 的 JSON 客户端：Bearer、超时→504、错误归一、3 次失败/30s 熔断 | `rankingclient.New`、`Client.Get`、`Client.PostAdmin`（`internal/rankingclient/client.go`） |
| `internal/secret` | AES-256-GCM 加密存档；密钥来自 `SAVE_ENCRYPTION_KEY` 或 `DATA_DIR/save.key` | `secret.New`（`internal/secret/secret.go:22`） |
| `internal/upstream` | 网关 / 开放平台两个 Provider、hybrid 路由、熔断、错误分类 | `upstream.NewRouter`（`internal/upstream/router.go:39`） |
| `internal/model` | `Binding`、`Profile`、`InventorySummary`、`SaveProgression`、`DeckJob`；region 与 ID 校验 | `model.NormalizeRegion`（`internal/model/model.go:163`） |

请求路径（查档为例）：

```text
插件 → GET /v1/profile/{region}/{id}
  → httpapi.handleProfile → service.Profile
  → L1 命中？返回
  → singleflight 合并同 key
      → 重查 L1（等待期间可能已被填充）
      → L2 命中？回填 L1（保留剩余 TTL）并返回
      → 上游 Router → moenotes-api；可重试失败时回退开放平台
      → 写 L2 + L1
```

路由全集见 `internal/httpapi/server.go:26-55`。公开探针只有 `GET /healthz`、`GET /readyz`；
其余 `/v1/*` 需要 `Authorization: Bearer <CLOUD_API_KEY>`，`/v1/admin/*` 需要 `CLOUD_ADMIN_KEY`。

---

## 3. 构建 / 测试 / 格式化

### 3.1 Windows 本机（真实可跑）

本机 Go 在 `.toolchain/go/bin/go.exe`（`go1.27.4 windows/amd64`）。用 `-C` 指定仓库根目录，
避免依赖当前 shell 的 cwd。先按自己的 checkout 设置两个变量（下面的命令都沿用它们）：

```bash
# 本机 checkout 路径；换机器时改成自己的路径。
REPO="D:/Users/桌面/mzkbot/HotaruBot"
PLUGIN="D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon"
```

```bash
# 全量测试
$REPO/.toolchain/go/bin/go.exe -C $REPO test ./...

# 静态检查 / 格式化 / 构建
$REPO/.toolchain/go/bin/go.exe -C $REPO vet ./...
$REPO/.toolchain/go/bin/go.exe -C $REPO fmt ./...
$REPO/.toolchain/go/bin/go.exe -C $REPO build ./...

# 本机运行（需要先设置 MOENOTES_API_BASE、MOENOTES_API_KEY 等）
$REPO/.toolchain/go/bin/go.exe -C $REPO run ./cmd/ournotes-cloud
```

Git Bash 下的一键脚本（内部已 `export GOTOOLCHAIN=local`，并在 `./.toolchain/go/bin/go.exe`
不存在时回退到 `go`）：

```bash
cd $REPO
bash scripts/check.sh     # go fmt + go vet + go test -count=1 + worker node --test
bash scripts/build.sh     # CGO_ENABLED=0 构建 bin/ournotes-cloud[.exe]
bash scripts/dev.sh       # go run ./cmd/ournotes-cloud
```

### 3.2 CI（Linux）

`.github/workflows/ci.yml` 有两个 job：

- `go-cloud`：`go vet ./...` → `gofmt -l .`（有输出即失败）→ `go test -race -count=1 ./...`。
- `deck-worker`：Node 22，`working-directory: worker`，`node --test "test/*.test.mjs"`。

### 3.3 worker 与插件

```bash
# worker（Node >= 22；无 npm 依赖，无需 npm install）
cd $REPO/worker
node --test "test/*.test.mjs"      # 等价于 npm test

# 插件（在插件仓库里跑，不在本仓库）
cd $PLUGIN
python -m pytest tests -q
```

### 3.4 基线

2026-12-09 在本机实际执行的结果：

- `go test ./...`：全部包通过（`cmd/`、`internal/bootstrap`、`internal/config`、`internal/model` 无测试文件）。
- `go vet ./...`、`go fmt ./...`、`go build ./...`：通过，`go fmt` 未改动文件。
- `bash scripts/check.sh`：输出 `all checks passed`；其中 worker `34` 项通过。
- 插件 `python -m pytest tests -q`：本次复核时 `432 passed`（测试数随插件工作树变化，以实际输出为准）。
- `go test -race` 在**本机 Windows** 失败：`-race requires cgo; enable cgo by setting CGO_ENABLED=1`
  （本机没有可用的 C 工具链）。`-race` 只在 Linux CI 上跑，见 §7。

---

## 4. 架构不变量

这些是“改代码时不能悄悄破坏”的约束。每条都给出处；新增代码应沿用同样的形状。

### 4.1 两级缓存与 TTL

- **L1**：进程内 LRU，最多 `512` 条、单条 `2 MiB`、总计 `64 MiB`（`internal/cache/cache.go:14-21`）。
  超过预算按 LRU 淘汰（`:423-428`）。
- **L2**：SQLite `cache` 表（`payload`、`content_type`、`fetched_at`、`expires_at`，
  `internal/store/store.go:114-121`）。`CacheGet` 先判过期，过期即视为未命中
  （`internal/store/cache_store.go:10-27`）。
- **只缓存成功且非空的结果**：loader 返回错误不写 L2/L1；`ttl <= 0` 或空 payload 不写
  （`internal/cache/cache.go`）。唯一例外是 profile 的确定性 404：`FetchJSONWithNegative`
  在独立的进程内 map（最多 1024 条、每项 20 秒、惰性过期、不写 L2）里记住 20 秒，命中
  不计入 `misses`；401/403/429/5xx 与传输错误仍不缓存（`internal/service/query.go`）。
- **L2 → L1 不延长 TTL**：从 SQLite 读到时按 `expiresAt` 的剩余时间回填，避免热点 key
  每次读取都把 TTL 重置成完整值（`internal/cache/cache.go:333-335`）。
- **TTL 默认值**：profile `10m`、event `30s`、gacha `1h`、announcement `10m`、card `24h`
  （`internal/config/config.go:98-102`）；组卡目录固定 `1h`（`internal/service/deck.go:25`）。
- **缓存键**：`cache.Key(parts...)` 用 `:` 拼接（`internal/cache/cache.go:119-121`）。
  查询键必须带 region 与规范化后的 ID；批量 `accountIds` 先排序去重再入键，保证
  `[a,b]` 与 `[b,a]` 共用一个条目（`internal/service/query.go:91`）。
  榜线 `ranks` 同样先排序去重（`canonicalRanks`，`internal/service/query.go`），
  保证 `[10,1,100]`、`[1,10,100]`、`[1,1,10,100]` 只打一次上游；排序后的切片同时
  传给上游，所以响应与缓存键一致，且不会改动调用方传入的切片。
- 运维接口：`GET /v1/status` 的 `cache.*` 是命中统计；`POST /v1/admin/cache/purge`
  支持按前缀清理，空 prefix 清过期项（`docs/api.md:279-322`）。

### 4.2 singleflight

- 同 key 的并发未命中由 `golang.org/x/sync/singleflight` 合并；等待者拿到结果后**先重查 L1**，
  因为前一个 loader 可能已经填充（`internal/cache/cache.go:216-233`、`:322-324`）。
- 存档导入另有 `importGroup`，键为 `import:<bindingId>`，避免同一绑定被并发导入
  （`internal/service/save.go:156-165`）。
- 不要把“每个用户一份”的数据放进共享缓存键；共享数据（榜线、公告、卡池、组卡目录）
  必须所有用户读同一份。

### 4.3 有界组卡队列

- `Service.New` 创建 `deckQueue chan deckTask`，容量 `DECK_QUEUE_SIZE`；`<=0` 时取
  `max(16, DECK_MAX_CONCURRENT*8)`（`internal/service/service.go:66-84`）。
- `DECK_MAX_CONCURRENT` 个 `deckWorker` 消费队列（`internal/service/service.go:87-90`）。
- 入队用非阻塞 `select`；队列满时把任务标记为 `failed`，并返回
  `429 deck_queue_full` + `Retry-After: 5`。同一发送者运行中/排队中任务达到
  `DECK_MAX_PENDING_PER_USER`（默认 4）时，提前返回 `429 deck_user_limit` + `Retry-After: 5`。
- 每个任务 10 分钟上限（`internal/service/deck.go:162`）；worker 调用超时 180 秒
  （`internal/service/service.go:82`）。
- 进程重启时 `FailStaleDeckJobs` 把遗留的 `queued/running` 关闭为 `failed`
  （`internal/bootstrap/app.go:50-54`、`internal/service/deck.go:113-116`）。
- 维护循环每 10 分钟清过期缓存，每 6 个 tick（约 1 小时）按 `DECK_JOB_TTL` /
  `DECK_JOB_KEEP` 清旧任务：超过 TTL 的终态任务一律删除，并按每绑定最多保留 `keep` 条封顶；解绑时同一事务删除该绑定的 `deck_jobs`，最后一个绑定解绑后清理 `user_preferences`（`internal/bootstrap/app.go:118-147`、`internal/store/bindings.go`）。
- 组卡前置条件：绑定存在且该绑定已导入存档（`internal/service/deck.go:48-57`）。

### 4.4 上游熔断与回退

- `UPSTREAM_MODE` 只有三种：`gateway`（只打自建网关）、`openplatform`（只打开放平台）、
  `hybrid`（优先网关，失败回退）。非法值启动即报错（`internal/config/config.go:105-109`）。
- 可重试状态：`0`（传输/超时）、`429`、`500`、`502`、`503`、`504`；`400/401/403/404`
  不回退，因为 404 是“确实没有”，回退会掩盖真实结果（`internal/upstream/upstream.go:35-47`、
  `internal/upstream/router.go:115-127`）。
- 熔断：连续 `5` 次可重试失败后打开 `30s`；打开期间 hybrid 直接走开放平台并累加
  `circuitSkips`；冷却后放一个半开探针，成功即关闭（`internal/upstream/circuit.go:8-11`、
  `:46-103`、`internal/upstream/router.go:104-108`）。
- **`Save` 永远只走开放平台**：网关契约里没有存档接口，网关实现直接返回
  `unsupported`（`internal/upstream/router.go:177-185`、`internal/upstream/gateway.go:66-68`）。
- 熔断/回退计数通过 `/v1/status` 的 `upstream.*` 暴露（`internal/service/service.go:102-115`）。

### 4.4.1 上游客户端限速

- `NewGateway` / `NewOpenPlatform` 的最后一个参数是 `requestsPerSecond`；`>0` 时构造
  `rate.Limiter`（burst 固定 `1`），`0` 时 limiter 为 nil（`internal/upstream/httpclient.go:31-48`）。
- limiter 在拿到并发信号量之后、发请求之前 `Wait(ctx)`；ctx 取消返回 `timeout` 类上游错误。
- 配置：`UPSTREAM_RPS`（共用默认）+ `GATEWAY_RPS` / `OPEN_PLATFORM_RPS`（按上游覆盖，
  留空继承、显式 `0` 关闭）。三者都由 `overrideRPS` 解析，**非数字或负值启动即报错**，
  不会静默退化成无限速（`internal/config/config.go`）。
- 改限速相关配置要同步 `deploy/.env.example` 与 `docs/deployment.md`。

### 4.4.2 榜线服务与 cloud 代理（`internal/ranking`、`internal/rankingclient`）

- 独立进程 `cmd/moenotes-ranking`，独立 SQLite `ranking.db`；**不要**把它塞进 cloud 的
  `internal/store`（cloud 的写池只有 1 条连接，见 §4.8）。
- 采样支持 `RANKING_UPSTREAM_MODE=gateway|openplatform|hybrid`（默认 `gateway`）；`openplatform` 模式下默认采样间隔自动放宽为 `180s`/`90s`/`60s`（上限 `600s`）以保护开放平台日配额；令牌桶默认 `0.25 rps`（`RANKING_MAX_RPS`）。
- 只写变化 + 每 30 分钟心跳（`RANKING_HEARTBEAT`）；每次 poll 必写 `ranking_poll_log`，
  `history.gaps` 只从 poll log 计算，档位心跳不算断档。
- `line` 缺失档位返回 `missing:true`，**不拿相邻档位顶替**；样本只存 rank/score，
  不存玩家名/ID。
- 失败退避：可重试错误按 `5s × 2^(n-1)`、上限 300 秒；`RANKING_RETRY_MAX` 只控制单次
  采样内部的重试次数。频率自适应见 `docs/ranking-service.md` §2.6。
- 时间一律 Unix 秒；`from`/`to` 接受 RFC3339，但入库只用 Unix 秒。
- **cloud 代理**：`/v1/ranking/events/{region}`、`.../line`、`.../history`、
  `/v1/ranking/events/sync`；`RANKING_BASE` 为空返回 503 `ranking_disabled`，旧的
  `/v1/event/{region}/{eventID}/ranking` 行为不变。
- **超时必须显式 504**：`rankingclient` 把 `context.DeadlineExceeded` / `net.Error.Timeout()`
  构造成 `upstream.Error{Status:504, Code:"ranking_timeout"}`；直接透传 `HTTPClient` 的
  `Status:0` 会被 `writeError` 映射成 502。
- 503 `database_unavailable` 归一为 `ranking_unavailable`；其他 5xx/凭据错误映射 502
  `ranking_upstream`；404/400 不计入熔断。连续 3 次可重试失败冷却 30 秒。
- 缓存键是 `ranking:events|line|history:...`，`ranks` 先排序去重；TTL 来自
  `RANKING_CACHE_TTL_*`。改配置同步 `deploy/.env.example`、`deploy/ranking.env.example`
  与 `docs/deployment.md`；改 API 同步 `docs/api.md` 与 `docs/ranking-service.md`。
- **个人激奏排行**：`GET /v1/arena/{region}/{seasonID}/player/{profileID}?bandId=&window=` 由
  `internal/service/arena_lookup.go` + `internal/upstream/haneoka.go` 实现；Haneoka 公开
  game-records API（`ARENA_LOOKUP_BASE`，默认 `https://haneoka.org`，置空关闭）按公开
  `profileId` 定位本人行并读取附近窗口，归一化为公开 Arena 榜兼容的 `ranking` 条目；
  **不调用私有 `ArenaMyRank`、不读存档、不需要游戏账号**，缓存键
  `arena-player:<region>:<season>:<band>:<profile>:<window>`、TTL `CACHE_TTL_EVENT`。
  错误固定映射为 `arena_player_not_found` / `arena_lookup_disabled` /
  `arena_lookup_unavailable` / `arena_lookup_invalid_response`，不透传上游错误正文。
  改配置同步 `deploy/.env.example` 与 `docs/deployment.md`；改 API 同步 `docs/api.md`。

### 4.5 存档 AES-256-GCM 与明文生命周期

- **明文原始存档只在内存解析，绝不落盘、绝不写日志；落盘的是 AES-256-GCM 密文。**
  这是本仓库和插件共同遵守的边界。
- 密钥：`SAVE_ENCRYPTION_KEY` 是 base64 编码的 32 字节；为空时在 `DATA_DIR/save.key`
  生成并以 `0600` 写入；长度不是 32 字节直接报错（`internal/secret/secret.go:22-67`）。
- 加密格式：`nonce || ciphertext+tag`（GCM Seal 把 nonce 放在前面），解密时切出 nonce
  （`internal/secret/secret.go:69-87`）。
- 导入链路：开放平台取 gzip → `extractPlayer` 在内存解压/解析 `_player`
  （8 MiB gzip / 32 MiB JSON 上限）→ 生成摘要 → 把 `_player` 重新序列化后加密
  → 写 `save_imports.player_blob`（`internal/service/save.go:22-26`、`:32-69`、`:71-114`、
  `internal/store/store.go:104-113`）。
- 版本化自动同步：`verify-owner` 返回当前 `saveVersion`（上传 JSON 的 SHA-256）与
  `uploadedAt`；`save_imports` 的 `source_version` / `source_uploaded_at` 记录快照来源版本。
  下载内容解压后的 SHA-256 必须等于 `saveVersion`。`authorizeSave` 比较当前版本与快照来源
  版本并标记 stale；`save-access` 只报告 `stale`，`inventory` / `progression(autoImport=1)`
  / 组卡创建在 stale 时经 singleflight 自动重新下载、加密并 CAS 更新；读取路径与旧组卡任务
  拒绝 stale；版本一致时不重复下载。
- 派生的 `save_imports.summary_json` 同样使用当前密钥加密存储（`enc:v1:` 前缀），启动时 `EncryptPlaintextSummaries` 迁移历史明文摘要；对外只返回 `InventorySummary` 或 `SaveProgression`，从不返回 `_player`
  （`internal/model/model.go:86-102`、`internal/service/save.go:116-154`）。
- 身份：数值 QQ 发送者使用规范平台键 `qq`（`model.CanonicalQQPlatform`）+ QQ 号，跨 AstrBot 适配器实例/`get_self_id()` 变化保持稳定；旧 `bot:<28位hex>` 平台仍被 `RequestScope.Valid()` 接受。schema v6 把旧适配器哈希下同 QQ 的绑定/偏好合并去重到 `qq`，`bindings.proof_platform` 保留旧证明 subject 平台，重新配对成功后更新。
- 作用域：`save-access`、`progression` 与 `/v1/deck/*` 允许 `X-BDON-Audience: private|group`（群聊仍按发送者本人属主核验与快照校验；群聊 `progression` 仅用于本人 `/查资料` 资料卡）；`import`/`inventory` 与私聊配对 `/v1/binding-links*` 只允许 `private`（配对不接受 `X-BDON-Region`）；`internal/httpapi/middleware.go` 的 `bindingLinkScope`/`deckScope`/`deckJobLookup` 与 `internal/service/binding.go` 的 `authorizeDeckSave`。
- 私聊配对：`POST /v1/binding-links` 与 `/status` 仅在 `OWNER_VERIFIER_MODE=starmoe` 且配置开放平台 Client ID/Secret 时启用；同一发送者在上一个票据仍为 `pending` 时受 `BINDING_LINK_COOLDOWN`（默认 30s）限制，间隔内返回 `429 binding_link_rate_limited` + `Retry-After` 且不请求上游、不替换当前票据/回执；配对已完成或已过期时可直接发起下一次配对。云端用 `HMAC-SHA256(OPEN_PLATFORM_APP_KEY, clientID + "\0" + platform + "\0" + sender)` 生成 `subject`，只把 64 位十六进制伪名发给 StarMoe，不传原始发送者 ID。`binding_links` 表仅保存票据 SHA-256 摘要、完成回执和发起时间戳；票据/六位确认码绝不写日志。**先核验归属、再下载存档**，同一票据重复查询复用完成回执；导入已验证的存档时复用本次请求刚取得的 grant（`importApprovedSave`），不重复调用 `verify-owner`；解绑会原子清理该发送者的票据/回执，防止延迟状态轮询恢复已解绑绑定。配置 `OWNER_VERIFIER_MODE=starmoe` 时 `OPEN_PLATFORM_INVITE` 必须是 HTTPS 账号页且不含凭据/查询串/片段；旧模板 `https://bdon.moe/open-platform` 自动归一化为 `https://bdon.moe/account`。轮换 `OPEN_PLATFORM_APP_KEY` 会改变 `subject`，用户需重新配对。账号页手动 `saves:read` 授权不产生 `save_link_proofs`，不能用于建立聊天身份绑定。
- 槽位序号：同一发送者同一区服的 `slot_order` 在插入/删除事务内重排为连续的 `1..N`，恒等于用户槽位 `u1..uN`；首绑或主号被删时由剩余最小 `slot_order` 递补主号。同区同 `profileId` 是幂等元数据刷新（保留 ID/generation/存档），不同 `profileId` 新建槽位；换绑必须先 DELETE 再 POST。
- 组卡需要 `_player` 时，`playerObject` 从库里解密到内存，再随请求体发给 worker
  （`internal/service/save.go:167-184`、`internal/service/deck.go:166-183`）。
- 日志里不要出现存档内容、账号、Bearer、密钥；只记录 `request_id`、`upstream`、
  `status`、`code` 这类元数据（`internal/httpapi/errors.go:55-64`）。
- 备份：部署机上的 `deploy/data/cloud/ournotes.db` 与 `deploy/data/cloud/save.key` 必须一起备份，
  丢 key 等于已存存档不可解密（`docs/deployment.md:204-209`）。

### 4.6 ournotes-deck 引擎、许可与署名

- 引擎是 **StarMoe-org/ournotes-deck**（`wasm/recommend`），固定 commit 见
  `worker/src/engine-pin.mjs`（当前 `9b175a041b995f3856d7c76bd87228f63f0c5052`，
  `feat/moenotes-search-port` 分支，版本 `0.0.12`）；采用 **MIT OR Apache-2.0** 双许可。
- 本仓库不提交 WASM 二进制；worker 启动时按 `OURNOTES_DECK_RUNTIME_URL`（默认
  `https://bdon.moe/ournotes-deck-engine/runtime.json`）下载并校验 `js`/`wasm` 的 bytes 与
  sha256，数据集同样校验（`worker/src/runtime.mjs`）。本地可用
  `node scripts/build-ournotes-engine.mjs` 构建并用 `file://` 清单加载。
- 线上 `storage.bdon.moe` 的 `deck-data` 快照可能落后于当前引擎：`9b175a04` 需要 1.3.1 的 `MasterArenaLeagueRegulation` / `MasterTryMusic` / `MasterTryMission` 表与新卡；旧快照会让 `/v1/recommend` 返回 `502 engine_error`。生产用 `node scripts/build-live-dataset.mjs --out engine/dataset` 合并 MoeNotes 实时 MasterData/chart overlay，并以 `MUSIC_DATA_INTL` / `MUSIC_DATA_JP` 指向 `file:///app/engine/dataset/{intl,jp}`。
- 固定署名文本：`Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck`
  （`worker/src/engine-pin.mjs`、`worker/src/adapter.mjs`、`worker/NOTICE`）。
- worker 在结果里返回 `attribution` 与 `engine`（`name` / `version` / `commit` / `source` /
  `wasmSha256`）；cloud 原样存进 `result`；插件在图片和文本里都保留
  （插件仓库 `bdon/deck.py` 的 `DECK_ATTRIBUTION` / `_deck_attribution`）。
- 上游许可证文本在 `worker/LICENSE-MIT` 与 `worker/LICENSE-APACHE`；改结果结构时不要删掉署名与
  `engine` 元数据。

### 4.7 region 归一化与 ID

- 公开 region 只有 `tw`、`jp`、`en`、`kr`；`NormalizeRegion` 先 `lower + trim` 再校验
  （`internal/model/model.go:153-166`）。所有入口都要先归一化，缓存键用归一化后的值。
- 存档服务器：`jp` → `jp`，其余（`tw`/`en`/`kr`）→ `intl`（`internal/model/model.go:218-224`）。
- profile ID 形状：`tw` 11 位且以 `2` 开头，`en` 11 位且以 `3` 开头，`kr` 11 位且以 `4`
  开头，`jp` 为不超过 19 位的正整数（且不超过 int64 上限）；不校验“是否存在”，存在性交给上游
  404（`internal/model/model.go:170-198`）。
- `InferRegion` 只对 11 位国际服 ID 生效（`internal/model/model.go:201-216`）。
- 插件侧的 region 前缀（`cn`/`tw`/`hk`/`jp`/`kr`/`en` 等）是**插件自己的输入语法**，
  映射到 `tw`/`jp`/`kr`/`en` 后再调 cloud；不要在本仓库里加 `cn` 之类的前缀。

### 4.8 SQLite 连接池与 `:memory:`

- 文件模式：写池固定 `1` 条连接（SQLite 单写者，避免 `database is locked`），读池 `4` 条
  （`internal/store/store.go:40-58`）。
- DSN 固定 `_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)`
  （`internal/store/store.go:35-39`）。
- `:memory:` 或 `mode=memory` 时读池与写池是**同一个** `*sql.DB`（单池），因为内存库按连接
  隔离，开第二个池会看到空库（`internal/store/store.go:28-58`）。
- 表：`bindings`、`save_imports`、`cache`、`deck_jobs`、`binding_links`（另有 `user_preferences`）；`save_imports` 对 `bindings`
  有 `ON DELETE CASCADE`（`internal/store/store.go:91-141`）。
- 业务测试通常用 `t.TempDir()` 下的文件库；`internal/store/memory_regression_test.go` 单独
  覆盖 `:memory:` 与 `mode=memory`，验证共用连接池并能读回写入的绑定。改 `Open` 的内存库路径时
  保留该回归，必要时补新用例。

### 4.9 错误映射与探针

- `writeError` 的映射：`ValidationError` → 400 `invalid_request`；`store.ErrNotFound` → 404；
  `ErrSaveFormat` → 502 `invalid_save`；`OwnerVerifierRateLimitError` → 429
  `owner_verifier_rate_limited` + `Retry-After`；`upstream.Error` 按状态映射（400/404/429/503/504，其余 502）；
  未知错误 → 500 `internal server error`，细节只进日志（`internal/httpapi/errors.go`）。
- `GET /healthz` 不碰数据库，固定 `{"status":"ok"}`。
- `GET /readyz` 只 `Ping` SQLite；失败返回 503 `{"error":{"code":"not_ready","message":"database is not ready"}}`，
  **不把底层错误文本返回给调用方**（`internal/httpapi/handlers.go:15-26`）。
- 绑定/存档/库存/组卡路径（`/v1/binding*`、`/v1/saves*`、`/v1/inventory*`、`/v1/deck*`）
  的上游错误只返回按状态/机器码映射的固定安全文案（`safeUpstreamMessage`），不返回
  `upstreamErr.Message`；其他公开查询路径仍会透传 `upstreamErr.Message`。因此上游客户端
  不能把密钥、请求头或存档内容拼进错误消息。

---

## 5. 修改指南

### 5.1 加一个查询端点

1. **模型**：需要新响应结构时加在 `internal/model/model.go`；只读字段用 `json` tag，数字优先
   用 `FlexibleInt64`（上游可能把 int64 序列化成字符串）。
2. **上游**：在 `internal/upstream/upstream.go` 的 `Provider` 接口加方法；同时实现
   `gateway.go` 与 `openplatform.go`，并在 `router.go` 里加 `route(...)` 包装。不要绕过 Router
   直接调某个 Provider。
3. **业务**：在 `internal/service/query.go`（或同领域文件）加方法：
   - 先 `model.NormalizeRegion` / `normalizeProfile`；
   - 校验参数并返回 `*ValidationError`；
   - 用 `cache.Key(...)` 构造稳定键；
   - 用 `s.cache.FetchJSON` / `FetchBytes` 包住上游调用；
   - TTL 从 `s.cfg.CacheTTL*` 取，不要写死。
4. **HTTP**：在 `internal/httpapi/handlers.go` 加 handler，在 `internal/httpapi/server.go:26-55`
   注册路由（`GET /v1/...`）。参数解析用现有的 `parsePositiveInt64` / `parseNonNegativeInt64`。
5. **测试**：在 `internal/service/service_test.go` 或 `internal/httpapi/server_test.go` 加用例；
   上游用 `httptest.NewServer` 或假 Provider。
6. **文档**：更新 [`docs/api.md`](docs/api.md)（路径、参数、响应、错误码）；如果用户可见，
   更新 [`README.md`](README.md) 的指令/API 摘要；涉及容量或缓存语义时更新
   [`docs/architecture.md`](docs/architecture.md)。
7. **插件**：如果插件要调用，在插件仓库的 `bdon/cloud.py` 加客户端方法，并更新插件的
   `README.md` 与 `CHANGELOG.md`。不要在云端仓库改插件。

### 5.2 改缓存或 TTL

- 只改 `internal/cache/cache.go` 的预算时，保留“L1 有界 + L2 持久 + 只缓存成功结果 +
  L2→L1 保留剩余 TTL”这四条；否则 `/v1/status` 的统计会失真。
- 新 TTL 要同时改：`internal/config/config.go`（字段 + `envDuration` 默认值）、
  `deploy/.env.example`（注释与示例）、[`docs/architecture.md`](docs/architecture.md)
  的 TTL 说明、必要时 [`docs/api.md`](docs/api.md) 的运维说明。
- 新缓存键统一用 `cache.Key`：第一段是领域名（`profile`、`profiles`、`favorites`、`card`、
  `event`、`deck`、`gacha`、`announcements`、`deck-catalog`），后续段按领域定。查询类的
  第二段是归一化 region；`deck-catalog` 的第二段是数据集线 `intl`/`jp`，不是 region
  （`internal/service/deck.go:247-260`）。批量键要先排序去重。
- 清理用 `POST /v1/admin/cache/purge` 的 prefix；加新前缀时确认 `PurgePrefix` 能匹配到。
- 名片图走 `FetchBytes`，单条超过 2 MiB 的 payload 不会进 L1，只会进 L2
  （`internal/cache/cache.go:388`）。

### 5.3 改组卡队列或并发

- 默认容量在 `internal/service/service.go:71-74`；并发 worker 数在 `:87-90`。
- 队列满的语义（429 + `Retry-After` + 任务标记 failed）在 `internal/service/deck.go:88-102`，
  改之前先看 `internal/service/deck_queue_test.go`。
- 新配置要同步：`internal/config/config.go`、`deploy/.env.example`、
  [`docs/deployment.md`](docs/deployment.md)（`DECK_MAX_CONCURRENT` / `DECK_QUEUE_SIZE` /
  `DECK_JOB_TTL` / `DECK_JOB_KEEP` 的说明）、[`docs/api.md`](docs/api.md)（429 语义）、
  [`docs/architecture.md`](docs/architecture.md)（组卡数据流）。
- 云端并发建议不大于 worker 的 `WORKER_CONCURRENCY`，让突发在 cloud 排队而不是被 worker 429
  （`docs/deployment.md:79-83`）。

### 5.4 改配置项

1. 在 `internal/config/config.go` 的 `Config` 加字段，并在 `Load` 里用 `env("NAME", default)` /
   `envInt` / `envDuration` 读取；启动校验放在 `Load` 末尾。
2. 在 `deploy/.env.example` 加同名变量与注释；不要写真实值。
3. 在 [`docs/deployment.md`](docs/deployment.md) 的配置清单加说明；涉及运行时行为时更新
   [`docs/architecture.md`](docs/architecture.md)。
4. 如果插件也要读同一个值，那是插件的配置项，不要通过 cloud 下发；两边各自在
   `_conf_schema.json` / `config.go` 维护。
5. 任何配置值都不得出现在日志、错误响应或文档示例里（示例只写变量名或占位符）。

### 5.5 改上游契约

- 先改 `internal/upstream/upstream.go` 的 `Provider`，再改两个实现与 `Router`；补
  `internal/upstream/upstream_test.go` 的熔断/回退用例。
- 上游错误统一用 `*upstream.Error{Status, Code, Message, RetryAfter, Upstream}`；可重试判定
  只认 `IsRetryable`（`internal/upstream/upstream.go:35-47`），不要在业务层另写一套。
- `Save` 永远走开放平台；如果未来网关支持存档，先改契约文档和 `docs/architecture.md`
  的“存档上传属于 starmoe-api”说明，再改代码。

### 5.6 改存档或组卡结果结构

- 存档摘要字段：`internal/model/model.go` 的 `InventorySummary` / `SaveProgression`；
  派生逻辑在 `internal/service/save_progression.go`。不要新增返回 `_player` 的接口。
- 组卡结果：cloud 只解析外层 `status` 并原样保存 `result`
  （`internal/service/deck.go:213-236`），字段形状由 `worker/src/adapter.mjs` 决定；
  改形状要同时改 worker、`docs/api.md`、插件的 `bdon/deck.py`（`build_deck_view` /
  `format_deck_text`）和 `bdon/templates/deck_result.html`。
- 任何组卡结果都必须保留 `attribution`。

---

## 6. 安全规则

### 6.1 密钥只写环境变量名

文档、提交信息、issue/PR、测试、聊天（群聊/私聊）、截图、CI 日志、工单里
**只允许出现变量名**，不允许出现值：

| 变量 | 用途 | 谁持有 |
|---|---|---|
| `CLOUD_API_KEY` | 插件调用 `/v1/*` 的 Bearer | cloud + 插件配置 |
| `CLOUD_ADMIN_KEY` | `/v1/admin/*` | 仅运维 |
| `MOENOTES_API_KEY` | 自建网关 Bearer | 仅 cloud |
| `OPEN_PLATFORM_APP_KEY` | 开放平台 Secret | 仅 cloud |
| `OPEN_PLATFORM_CLIENT_ID` | 公开 Client ID（可出现在邀请链接） | cloud + 插件 |
| `SAVE_ENCRYPTION_KEY` | base64 32 字节 AES 密钥 | 仅 cloud / 备份 |
| `HANEOKA_WORKER_TOKEN` | cloud → worker 的 Bearer | cloud + worker |

- `deploy/.env` 已被 `.gitignore` 忽略（`.gitignore:12`）；`.gitignore` 还忽略了
  `deploy/data/`、`deploy/accounts/` 和 `deploy/moenotes-api/config.toml`（部署时从
  `deploy/moenotes-api/config.example.toml` 复制），这些都不应提交。
- `config.Load` 在 `CLOUD_API_KEY` 为空时默认 fail-closed 拒绝启动
  （`internal/config/config.go`）；仅在显式设置 `ALLOW_DEV_API_KEY=1` 时才允许使用本地开发回退密钥并打 warning（不再记录密钥值）。生产必须显式设置 `CLOUD_API_KEY`。
- 不要在 `docs/`、`README.md`、测试夹具里写任何真实 key；示例用 `change-me` 或 `$VAR`。
- **密钥泄露处置**：一旦密钥出现在聊天、日志、截图、issue 或提交里，视为已泄露：
  1. 到签发方吊销并重新签发——`OPEN_PLATFORM_APP_KEY` 在 bdon.moe/open-platform；
     `MOENOTES_API_KEY` 在 `moenotes-api` 配置里重新生成；`CLOUD_API_KEY`、
     `CLOUD_ADMIN_KEY`、`HANEOKA_WORKER_TOKEN` 重新生成随机值。
  2. 更新部署环境的同名变量并重启对应服务，确认旧值已失效；不要只改文档。
  3. 工作区里的 `deploy/.env` 顶部注释（`deploy/.env:3-4`）已记录 `OPEN_PLATFORM_APP_KEY`
     曾被贴进聊天（2026-12-07），生产前必须吊销并重新签发。
  4. `SAVE_ENCRYPTION_KEY` 不能直接轮换：导入时用当前 key 加密（`internal/service/save.go:93`），
     读取时用当前 key 解密（`:143`、`:173`），启动时按 `SAVE_ENCRYPTION_KEY` 构造 box
     （`internal/secret/secret.go:22-57`），解密失败直接报错（`:82-85`）。轮换必须三选一：
     保留旧 key（不轮换）；停服后做离线迁移（用旧 key 解密所有 `save_imports.player_blob`，
     用新 key 重新加密后再切换）；或先切换 key，再让用户重新导入存档（显式 `导入存档` 会用
     新 key 覆盖旧密文；旧密文在重新导入前不可读）。
     **不要“先用旧 key 重新导入、再切换 key”**：刚导入的存档仍由旧 key 加密，切换后同样
     无法解密。

### 6.2 日志脱敏

- 允许记录：`request_id`、`upstream` 名、HTTP 状态、机器码、计数、耗时。
- 禁止记录：`Authorization`、任何 key/token、存档 `_player` 内容、账号密码、完整请求体。
- `config.Load` 已移除开发密钥明文日志；任何 key/token 均不得写入日志。
- `httpapi` 的请求日志只记方法/路径/状态/耗时/request_id（`internal/httpapi/middleware.go:45-57`）；
  新增日志沿用这个粒度。
- 公开查询路径的上游错误消息仍可能进入响应；绑定/存档/组卡路径已改为固定安全文案。
  上游客户端拼错误时一律不能带敏感信息；不确定时用固定消息 + 日志里的 `cause`。

### 6.3 探针与错误响应

- `/readyz` 失败只返回 `database is not ready`，底层 `Ping` 错误只写日志
  （`internal/httpapi/handlers.go:19-25`）。
- 未知错误统一 500 `internal server error`；不要把 `err.Error()` 直接写进响应
  （`internal/httpapi/errors.go:63-64`）。
- `ValidationError` 的消息是给调用方看的参数说明，可以具体；但不要回显用户输入之外的内部 ID。

### 6.4 存档与隐私

- 明文 `_player` 只在内存；落库是密文；API 只返回摘要/派生。组卡结果可在群聊展示（公开可见）；群聊 `查资料` 可展示发送者本人绑定的存档派生资料卡字段（`progression`），但导入与库存仍仅私聊。
- 解绑只删 `bindings` 行（`ON DELETE CASCADE` 会带走 `save_imports`），不会调用上游撤销授权；
  用户要在 bdon.moe 账号页撤销（插件 README 也这样说明）。
- 测试里不要用真实存档；用构造的最小 JSON 或测试夹具。

---

## 7. 常见坑

### 7.1 Windows 上的 cgo 与 `-race`

本机 Go 是 `windows/amd64`，默认 `CGO_ENABLED=0`。执行：

```bash
$REPO/.toolchain/go/bin/go.exe -C $REPO test -race ./...
```

会直接失败：

```text
go: -race requires cgo; enable cgo by setting CGO_ENABLED=1
```

这不是代码问题。`-race` 只在 Linux CI 上跑；本机用普通 `go test ./...`。如果确实要在本机跑
race，需要先装 MinGW/GCC 并设 `CGO_ENABLED=1`，但项目不要求这样做。

### 7.2 插件是独立仓库

- 插件路径：`$PLUGIN`。它有自己的 `.git`、版本号
  （`metadata.yaml`）和 `CHANGELOG.md`。
- 本仓库的 `git status` 不应出现插件文件；插件改动不应出现在本仓库提交里。
- 按当前任务约定：插件**只本地修改与测试，不 commit、不部署**。云端改动也不要顺手去改插件
  的生产配置。
- 插件调用的是 HTTP 契约；云端改字段时先改 `docs/api.md`，再同步插件客户端。

### 7.3 字体子集重建（插件侧，但云端改契约时会碰到）

- 插件把 Noto Sans SC 可变字体子集以 base64 内嵌到每个页面；t2i 渲染的是脱离文档，读不到
  磁盘字体（插件仓库 `bdon/render.py:41-53`、`:56-77`、`:489-507`）。
- 模板或 MasterData 出现新字符后，在插件仓库执行：

  ```bash
  cd $PLUGIN
  python tests/build_font.py
  ```

  它会重写 `res/noto-subset.woff2`（被 `.gitignore` 忽略）和 `res/noto-subset.b64.txt`
  （**必须提交**，渲染器读的是它）。
- 源字体查找顺序：`$NOTO_SANS_SC` → `res/NotoSansSC-VF.ttf`（若存在）→ Windows/Linux 字体目录
  （`tests/build_font.py:40-48`）。本机 `C:/Windows/Fonts/NotoSansSC-VF.ttf` 存在。
- 不要手工编辑 base64 文件；只通过脚本重建。
- 图标同理：`res/icons/*.webp` 由 `python tests/build_icons.py` 从 PNG 源生成，插件运行时
  优先读 WebP；改 PNG 后要重新生成，否则页面仍用旧图标。

### 7.4 asset URL 形状（插件侧）

- 发布形状：`{base}/{region}/{language}/{key}/{label}.webp`（`bdon/assets.py:1-8`）。
- 繁中服是素材服务的默认 region，**URL 里没有 region 段**；`jp`/`kr`/`en` 有
  （`asset_prefix`，`bdon/constants.py:101-138`）。
- 语言段：繁中服按指令脚本选 `zh-Hans`（`cn`）或 `zh-Hant`（`tw`/`hk`）；`jp` 用 `ja`，
  `kr` 用 `ko`，`en` 用 `en`（`bdon/assets.py:55-67`）。
- `key` 去掉 `.png` 和 `_atlas` 后缀；`label` 默认是 `{最后一段}.webp`；每个路径段都
  `quote(..., safe="")`（`bdon/assets.py:69-85`）。
- `derivative()` 会把文件名重复成目录：`{key}/{name}.webp`（`bdon/assets.py:111-133`）。
- 素材服务只提供 webp；插件用 Pillow 转 PNG（未安装则直接发 webp）。渲染机必须能访问
  `assets.bdon.moe`（插件 README“渲染”一节）。
- `is_public_http_url` 会拒绝非 http(s)、localhost、回环/私网地址字面量，防止把插件变成 SSRF
  探测器（`bdon/assets.py:30-52`）。

### 7.5 其他容易踩的点

- **不要在本机仓库根跑 `gofmt -l .`**：仓库根含 `.toolchain/`，gofmt 会递归进 Go 自带源码
  和 testdata，本机实测输出 773 行、438 行 stderr（testdata 解析错误）、exit 2，全部来自
  `.toolchain/`（`grep -vc '^\.toolchain'` 为 0），与仓库代码无关。用 `go fmt ./...`（无输出即已格式化）
  或给 `gofmt -l` 显式文件列表并排除 `.toolchain/`。CI 的 `gofmt -l .` 在干净 checkout 上
  运行，没有 `.toolchain/`，不要把这个命令直接搬回本机。
- **`:memory:` 必须共用读写池**：内存 SQLite 按连接隔离，读写必须用同一个 `*sql.DB`
  （`internal/store/store.go:28-58`）。`TestCloudMemoryStoreBindingRoundTripSharesPool` 已验证
  `:memory:` 与 `mode=memory`；不要另开第二个池去读同一个内存库。
- **L2 TTL 被延长**：从 SQLite 回填 L1 时必须用剩余时间；用完整 TTL 会让热点 key 永不过期。
- **空结果不缓存**：loader 返回空 payload 时不会写 L2/L1，这是故意的；不要为了“缓存未找到”
  改成缓存空值（会把 404 永久化）。唯一的 404 例外是 profile 的 `FetchJSONWithNegative`
  进程内负缓存：只记确定性 404、最多 1024 条、20 秒过期、不写 L2，`PurgePrefix` 会按前缀
  一并清理；其他错误与 401/403/429/5xx 不缓存。
- **`Save` 不走网关**：网关的 `Save` 是 `501 unsupported`；走错会得到 502/501。
- **队列满不是 500**：它是 429 + `Retry-After`，任务已标记 `failed`；客户端应提示稍后重试。
- **设计与审计文档**（`docs/comparison-haruki.md`、`docs/ranking-service.md`、
  `docs/rendering.md`、`docs/roadmap.md`）已纳入版本控制，但仍是分析与计划，不是架构契约；
  与代码冲突时以代码为准，并在同一次改动里更新文档。
- **榜线服务不要复用 cloud 的 `internal/store`**：它有独立的 `ranking.db` 与迁移
  （`internal/ranking/store.go`）。`history` 的 `1h`/`1d` 当前直接从 `ranking_samples`
  聚合，没有 `ranking_tier_hourly`/`daily` 表；P1 引入汇总表时再切换。
- **模块路径**是 `hotarubot-backend/ournotes-cloud`（产品名 HotaruBot-Backend；旧路径
  `hotarubot/ournotes-cloud` 不再使用）；新增包按 `internal/<domain>` 放，不要引入
  循环依赖（`service` 依赖 `store`/`cache`/`secret`/`upstream`/`model`，反向不依赖）。

---

## 8. 提交前验证清单

先按 §3.1 设置 `REPO` / `PLUGIN`，然后在仓库根目录执行：

- [ ] `$REPO/.toolchain/go/bin/go.exe -C $REPO test ./...`
- [ ] `$REPO/.toolchain/go/bin/go.exe -C $REPO vet ./...`
- [ ] `$REPO/.toolchain/go/bin/go.exe -C $REPO build ./...`
- [ ] `$REPO/.toolchain/go/bin/go.exe -C $REPO fmt ./...`
      无输出（有输出说明有文件被格式化，提交格式化结果）；不要在本机用 `gofmt -l .`（见 §7.5）
- [ ] 改了 `worker/`：`cd $REPO/worker && node --test "test/*.test.mjs"`
- [ ] 改了 `internal/ranking` 或 `cmd/moenotes-ranking`：`go test ./internal/ranking` 通过；
      配置/API 变更同步 `deploy/ranking.env.example`、`docs/api.md`、`docs/deployment.md`
- [ ] 改了 API 契约：插件仓库 `python -m pytest tests -q` 仍通过，且 `docs/api.md` 已更新
- [ ] 改了缓存/队列/配置：`deploy/.env.example`、`docs/architecture.md`、`docs/deployment.md`
      已同步
- [ ] 没有新增密钥值、存档明文、真实账号；日志只含元数据
- [ ] 文档里引用的路径都存在；命令都实际跑过
- [ ] 提交信息用 Conventional Commits（本仓库历史中可见 `feat:`、`refactor:`、`perf:`、
      `docs:`、`chore:`、`ci:`；见 `git log --oneline`）

`bash scripts/check.sh` 可以一次跑完 Go fmt/vet/test 与 worker 测试，但它**不跑**插件测试，
也不跑 `-race`。

---

## 9. 文档索引

| 文档 | 用途 |
|---|---|
| [`README.md`](README.md) | 项目定位、快速开始、指令表、关键约束 |
| [`docs/api.md`](docs/api.md) | HTTP 契约：鉴权、错误码、每个端点的请求/响应 |
| [`docs/architecture.md`](docs/architecture.md) | 组件、数据流、缓存/上游/容量模型、存储与安全 |
| [`docs/deployment.md`](docs/deployment.md) | 自建网关、开放平台、compose、本机开发、备份/升级 |
| [`deploy/moenotes-api/README.md`](deploy/moenotes-api/README.md) | 自建 `moenotes-api` 的配置与账号 |
| [`worker/README.md`](worker/README.md) | worker 接口、`goal.kind`、环境变量、许可与署名 |
| [`worker/NOTICE`](worker/NOTICE) | ournotes-deck 引擎的许可、来源与署名说明 |
| [`docs/worker-benchmark.md`](docs/worker-benchmark.md) | 组卡引擎性能测试、旧 Haneoka 对比口径与替换标注 |
| [`docs/comparison-haruki.md`](docs/comparison-haruki.md) | 与 Haruki/lunabot/moebot 的对标分析 |
| [`docs/ranking-service.md`](docs/ranking-service.md) | `moenotes-ranking` 榜线服务设计（P0 已落地，P1/P2 仍为设计） |
| [`docs/rendering.md`](docs/rendering.md) | 插件渲染系统审计与优化建议 |
| [`docs/roadmap.md`](docs/roadmap.md) | Now/Next/Later 路线图、里程碑、验收标准与风险 |
| [`LICENSE`](LICENSE) | 本仓库 MIT；ournotes-deck 引擎另行遵守 MIT OR Apache-2.0（`worker/LICENSE-*`） |

插件仓库的协作说明在
`$PLUGIN/AGENTS.md`；插件的人类文档在
`$PLUGIN/README.md`。
