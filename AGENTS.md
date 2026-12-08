# HotaruBot Cloud — Agent Guidelines

本文件是本仓库（`ournotes-cloud`）面向 AI 助手（Codex、Claude、Copilot 等）的唯一协作说明。
根目录的 [`CLAUDE.md`](CLAUDE.md) 只有一行指针，指向这里；要改规则请改本文件，不要复制到别处。

面向人的架构说明在 [`docs/`](docs/)，入口见文末[文档索引](#9-文档索引)。
**代码与文档冲突时以代码为准**，并在同一次改动里更新文档。

---

## 1. 项目定位与两个仓库的关系

HotaruBot 是《BanG Dream! Our Notes》（邦多利）的“Go 云端 + AstrBot 插件”组合：

| 部分 | 位置 | 技术 | 职责 |
|---|---|---|---|
| `ournotes-cloud` | **本仓库** | Go 1.27、标准库 `net/http`、`modernc.org/sqlite` | API、缓存、绑定、存档导入、组卡队列；只绑内网 |
| `haneoka-worker` | 本仓库 `worker/` | Node.js >= 22、`worker_threads`、WASM | 组卡搜索；可选，未配置时组卡返回 `unavailable` |
| `astrbot_plugin_bdon` | `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon`（**独立 git 仓库，不在本仓库内**） | Python、AstrBot Star、Jinja2 | 指令解析、MasterData、图片渲染、聊天投递 |
| `moenotes-api` | 不在本仓库 | 自建游戏协议网关 | 实时玩家资料、榜线、卡池、公告；单账号约 1 req/s |
| StarMoe Open Platform | 外部服务（bdon.moe） | HTTP API | 存档下载（`saves:read`）+ 查询兜底 |
| `astrbot-t2i` / AstrBot `html_render` | 不在本仓库 | 外部渲染服务 | 把插件生成的 HTML 截成图片 |

关系要点：

- **本仓库只对外提供 HTTP 契约**，契约在 [`docs/api.md`](docs/api.md)。插件优先通过
  `cloud_base` + `cloud_api_key` 调用 `/v1/*`；未配置 cloud 时，资料/进度/查卡组可直接走
  Open Platform（`moenotes_client_secret`），但榜线/公告/组卡/导入存档仍需要 cloud。
- 插件是独立仓库、独立版本（插件仓库 `metadata.yaml` 当前 `v1.10.0`）。**不要在本仓库里改插件代码，也不要把插件复制进来。**
- 云端不产出任何像素：榜线/公告/卡组是原始 JSON，名片图来自上游，组卡结果图由插件渲染。
- `worker/` 的引擎与数据集不随仓库分发，运行时从 `bdon.moe` / `storage.bdon.moe` 下载并校验。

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
  └─ 有界队列 → haneoka-worker（Node + WASM）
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
├── worker/                        # Haneoka worker（Node，无 npm 依赖）
│   ├── src/{server,pool,thread,engine,runtime,adapter,catalog,config}.mjs
│   ├── scripts/smoke.mjs
│   └── test/{adapter,runtime}.test.mjs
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
| `internal/store` | SQLite 读写池、四张表、按领域拆分的 CRUD | `store.Open`（`internal/store/store.go:28`） |
| `internal/cache` | L1 LRU（512 条 / 单条 2 MiB / 总 64 MiB）+ L2 SQLite + 按 key singleflight | `Cache.FetchJSON`（`internal/cache/cache.go:88`） |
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
避免依赖当前 shell 的 cwd：

```bash
# 全量测试
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot test ./...

# 静态检查 / 格式化 / 构建
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot vet ./...
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot fmt ./...
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot build ./...

# 本机运行（需要先设置 MOENOTES_API_BASE、MOENOTES_API_KEY 等）
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot run ./cmd/ournotes-cloud
```

Git Bash 下的一键脚本（内部已 `export GOTOOLCHAIN=local`，并在 `./.toolchain/go/bin/go.exe`
不存在时回退到 `go`）：

```bash
cd D:/Users/桌面/mzkbot/HotaruBot
bash scripts/check.sh     # go fmt + go vet + go test -count=1 + worker node --test
bash scripts/build.sh     # CGO_ENABLED=0 构建 bin/ournotes-cloud[.exe]
bash scripts/dev.sh       # go run ./cmd/ournotes-cloud
```

### 3.2 CI（Linux）

`.github/workflows/ci.yml` 有两个 job：

- `go-cloud`：`go vet ./...` → `gofmt -l .`（有输出即失败）→ `go test -race -count=1 ./...`。
- `haneoka-worker`：Node 22，`working-directory: worker`，`node --test "test/*.test.mjs"`。

### 3.3 worker 与插件

```bash
# worker（Node >= 22；无 npm 依赖，无需 npm install）
cd D:/Users/桌面/mzkbot/HotaruBot/worker
node --test "test/*.test.mjs"      # 等价于 npm test

# 插件（在插件仓库里跑，不在本仓库）
cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
python -m pytest tests -q
```

### 3.4 基线

2026-12-09 在本机实际执行的结果：

- `go test ./...`：全部包通过（`cmd/`、`internal/bootstrap`、`internal/config`、`internal/model` 无测试文件）。
- `go vet ./...`、`go fmt ./...`、`go build ./...`：通过，`go fmt` 未改动文件。
- `bash scripts/check.sh`：输出 `all checks passed`；其中 worker `24` 项通过。
- 插件 `python -m pytest tests -q`：本次复核时 `144 passed`（测试数随插件工作树变化，以实际输出为准）。
- `go test -race` 在**本机 Windows** 失败：`-race requires cgo; enable cgo by setting CGO_ENABLED=1`
  （本机没有可用的 C 工具链）。`-race` 只在 Linux CI 上跑，见 §7。

---

## 4. 架构不变量

这些是“改代码时不能悄悄破坏”的约束。每条都给出处；新增代码应沿用同样的形状。

### 4.1 两级缓存与 TTL

- **L1**：进程内 LRU，最多 `512` 条、单条 `2 MiB`、总计 `64 MiB`（`internal/cache/cache.go:15-19`）。
  超过预算按 LRU 淘汰（`:197-205`）。
- **L2**：SQLite `cache` 表（`payload`、`content_type`、`fetched_at`、`expires_at`，
  `internal/store/store.go:114-121`）。`CacheGet` 先判过期，过期即视为未命中
  （`internal/store/cache_store.go:10-27`）。
- **只缓存成功且非空的结果**：loader 返回错误不写缓存；`ttl <= 0` 或空 payload 不写
  （`internal/cache/cache.go:128-135`）。
- **L2 → L1 不延长 TTL**：从 SQLite 读到时按 `expiresAt` 的剩余时间回填，避免热点 key
  每次读取都把 TTL 重置成完整值（`internal/cache/cache.go:120-125`）。
- **TTL 默认值**：profile `10m`、event `30s`、gacha `1h`、announcement `10m`、card `24h`
  （`internal/config/config.go:80-84`）；组卡目录固定 `1h`（`internal/service/deck.go:25`）。
- **缓存键**：`cache.Key(parts...)` 用 `:` 拼接（`internal/cache/cache.go:82-84`）。
  查询键必须带 region 与规范化后的 ID；批量 `accountIds` 先排序去重再入键，保证
  `[a,b]` 与 `[b,a]` 共用一个条目（`internal/service/query.go:79-82`）。
  榜线 `ranks` 同样先排序去重（`canonicalRanks`，`internal/service/query.go`），
  保证 `[10,1,100]`、`[1,10,100]`、`[1,1,10,100]` 只打一次上游；排序后的切片同时
  传给上游，所以响应与缓存键一致，且不会改动调用方传入的切片。
- 运维接口：`GET /v1/status` 的 `cache.*` 是命中统计；`POST /v1/admin/cache/purge`
  支持按前缀清理，空 prefix 清过期项（`docs/api.md:279-322`）。

### 4.2 singleflight

- 同 key 的并发未命中由 `golang.org/x/sync/singleflight` 合并；等待者拿到结果后**先重查 L1**，
  因为前一个 loader 可能已经填充（`internal/cache/cache.go:106-114`）。
- 存档导入另有 `importGroup`，键为 `import:<bindingId>`，避免同一绑定被并发导入
  （`internal/service/save.go:156-165`）。
- 不要把“每个用户一份”的数据放进共享缓存键；共享数据（榜线、公告、卡池、组卡目录）
  必须所有用户读同一份。

### 4.3 有界组卡队列

- `Service.New` 创建 `deckQueue chan deckTask`，容量 `DECK_QUEUE_SIZE`；`<=0` 时取
  `max(16, DECK_MAX_CONCURRENT*8)`（`internal/service/service.go:66-84`）。
- `DECK_MAX_CONCURRENT` 个 `deckWorker` 消费队列（`internal/service/service.go:87-90`）。
- 入队用非阻塞 `select`；队列满时把任务标记为 `failed`，并返回
  `429 deck_queue_full` + `Retry-After: 5`（`internal/service/deck.go:88-102`）。
- 每个任务 10 分钟上限（`internal/service/deck.go:162`）；worker 调用超时 180 秒
  （`internal/service/service.go:82`）。
- 进程重启时 `FailStaleDeckJobs` 把遗留的 `queued/running` 关闭为 `failed`
  （`internal/bootstrap/app.go:50-54`、`internal/service/deck.go:113-116`）。
- 维护循环每 10 分钟清过期缓存，每 6 个 tick（约 1 小时）按 `DECK_JOB_TTL` /
  `DECK_JOB_KEEP` 清旧任务（`internal/bootstrap/app.go:118-147`）。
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
- 采样只走 `upstream.Gateway`，不走 Open Platform；令牌桶默认 `0.25 rps`
  （`RANKING_MAX_RPS`），与 cloud 共用游戏账号时给用户查询留余量。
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
- 对外只返回 `InventorySummary` 或 `SaveProgression`，从不返回 `_player`
  （`internal/model/model.go:86-102`、`internal/service/save.go:116-154`）。
- 组卡需要 `_player` 时，`playerObject` 从库里解密到内存，再随请求体发给 worker
  （`internal/service/save.go:167-184`、`internal/service/deck.go:166-183`）。
- 日志里不要出现存档内容、账号、Bearer、密钥；只记录 `request_id`、`upstream`、
  `status`、`code` 这类元数据（`internal/httpapi/errors.go:55-64`）。
- 备份：部署机上的 `deploy/data/cloud/ournotes.db` 与 `deploy/data/cloud/save.key` 必须一起备份，
  丢 key 等于已存存档不可解密（`docs/deployment.md:204-209`）。

### 4.6 Haneoka 署名

- 引擎是 **AGPL-3.0-only + section 7(b) 署名**；本仓库不重新分发 WASM，worker 启动时下载并
  校验 `sha256`/字节数（`worker/README.md:127-134`、`worker/NOTICE:19-21`）；许可与署名条款
  见 `worker/README.md:153-161`。
- 固定署名文本：`Team-building algorithm from Haneoka — https://haneoka.org`
  （`worker/src/adapter.mjs:4`、`worker/NOTICE:1-24`）。
- worker 在成功结果里返回 `attribution`；cloud 原样存进 `result`；插件在图片和文本里都保留
  （插件仓库 `bdon/deck.py:135`、`bdon/deck.py:1236-1237`、`bdon/deck.py:1296`）。
- **任何展示组卡结果的界面都必须保留这行署名**；改结果结构时不要把它删掉。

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
- 四张表：`bindings`、`save_imports`、`cache`、`deck_jobs`；`save_imports` 对 `bindings`
  有 `ON DELETE CASCADE`（`internal/store/store.go:91-141`）。
- 涉及 SQLite 的测试都用 `t.TempDir()` 下的文件库（`internal/store/store_test.go:13`、`:54`、
  `internal/service/service_test.go:82-85`、`internal/httpapi/server_test.go:77-80`、`:165-168`），
  **没有任何测试覆盖 `:memory:` 分支**。改 `Open` 的内存库路径时，至少补一个 `:memory:`
  用例，确认读写用的是同一个 `*sql.DB`。

### 4.9 错误映射与探针

- `writeError` 的映射：`ValidationError` → 400 `invalid_request`；`store.ErrNotFound` → 404；
  `ErrSaveFormat` → 502 `invalid_save`；`upstream.Error` 按状态映射（404/429/503/504，其余 502）；
  未知错误 → 500 `internal server error`，细节只进日志（`internal/httpapi/errors.go:23-65`）。
- `GET /healthz` 不碰数据库，固定 `{"status":"ok"}`。
- `GET /readyz` 只 `Ping` SQLite；失败返回 503 `{"error":{"code":"not_ready","message":"database is not ready"}}`，
  **不把底层错误文本返回给调用方**（`internal/httpapi/handlers.go:15-26`）。
- 上游错误消息会透传给调用方（`upstreamErr.Message`），因此上游客户端不能把密钥、请求头或
  存档内容拼进错误消息。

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
  （`internal/cache/cache.go:162-165`）。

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
- `config.Load` 在 `CLOUD_API_KEY` 为空时会退化为开发密钥并打 warning
  （`internal/config/config.go:98-101`）；**这只用于本地开发**，生产必须显式设置。
  这条 warning 会把开发密钥的值写进日志，生产日志里出现它就说明配置缺失，应立即补齐并轮换。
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
- **已知例外**：`config.Load` 在 `CLOUD_API_KEY` 为空时会把开发密钥的值写进 warning
  （`internal/config/config.go:98-101`）。这条日志只应出现在本地开发；生产看到它说明
  `CLOUD_API_KEY` 没配，必须立即补齐并轮换。除这条开发密钥外，任何 key/token 都不得进日志。
- `httpapi` 的请求日志只记方法/路径/状态/耗时/request_id（`internal/httpapi/middleware.go:45-57`）；
  新增日志沿用这个粒度。
- 上游错误消息会进入响应（`internal/httpapi/errors.go:59-60`），所以上游客户端拼错误时不能带
  敏感信息；不确定时用固定消息 + 日志里的 `cause`。

### 6.3 探针与错误响应

- `/readyz` 失败只返回 `database is not ready`，底层 `Ping` 错误只写日志
  （`internal/httpapi/handlers.go:19-25`）。
- 未知错误统一 500 `internal server error`；不要把 `err.Error()` 直接写进响应
  （`internal/httpapi/errors.go:63-64`）。
- `ValidationError` 的消息是给调用方看的参数说明，可以具体；但不要回显用户输入之外的内部 ID。

### 6.4 存档与隐私

- 明文 `_player` 只在内存；落库是密文；API 只返回摘要/派生。
- 解绑只删 `bindings` 行（`ON DELETE CASCADE` 会带走 `save_imports`），不会调用上游撤销授权；
  用户要在 bdon.moe 账号页撤销（插件 README 也这样说明）。
- 测试里不要用真实存档；用构造的最小 JSON 或测试夹具。

---

## 7. 常见坑

### 7.1 Windows 上的 cgo 与 `-race`

本机 Go 是 `windows/amd64`，默认 `CGO_ENABLED=0`。执行：

```bash
D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot test -race ./...
```

会直接失败：

```text
go: -race requires cgo; enable cgo by setting CGO_ENABLED=1
```

这不是代码问题。`-race` 只在 Linux CI 上跑；本机用普通 `go test ./...`。如果确实要在本机跑
race，需要先装 MinGW/GCC 并设 `CGO_ENABLED=1`，但项目不要求这样做。

### 7.2 插件是独立仓库

- 插件路径：`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon`。它有自己的 `.git`、版本号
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
  cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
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
- **`:memory:` 没有测试覆盖**：内存 SQLite 按连接隔离，读写必须用同一个 `*sql.DB`
  （`internal/store/store.go:28-58`）。涉及 SQLite 的测试都用 `t.TempDir()` 下的文件库；如果要加
  `:memory:` 用例，不要另开第二个池去读同一个内存库。
- **L2 TTL 被延长**：从 SQLite 回填 L1 时必须用剩余时间；用完整 TTL 会让热点 key 永不过期。
- **空结果不缓存**：loader 返回空 payload 时不会写 L2/L1，这是故意的；不要为了“缓存未找到”
  改成缓存空值（会把 404 永久化）。
- **`Save` 不走网关**：网关的 `Save` 是 `501 unsupported`；走错会得到 502/501。
- **队列满不是 500**：它是 429 + `Retry-After`，任务已标记 `failed`；客户端应提示稍后重试。
- **设计与审计文档**（`docs/comparison-haruki.md`、`docs/ranking-service.md`、
  `docs/rendering.md`、`docs/roadmap.md`）已纳入版本控制，但仍是分析与计划，不是架构契约；
  与代码冲突时以代码为准，并在同一次改动里更新文档。
- **榜线服务不要复用 cloud 的 `internal/store`**：它有独立的 `ranking.db` 与迁移
  （`internal/ranking/store.go`）。`history` 的 `1h`/`1d` 当前直接从 `ranking_samples`
  聚合，没有 `ranking_tier_hourly`/`daily` 表；P1 引入汇总表时再切换。
- **模块路径**是 `hotarubot/ournotes-cloud`；新增包按 `internal/<domain>` 放，不要引入
  循环依赖（`service` 依赖 `store`/`cache`/`secret`/`upstream`/`model`，反向不依赖）。

---

## 8. 提交前验证清单

在仓库根目录执行：

- [ ] `D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot test ./...`
- [ ] `D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot vet ./...`
- [ ] `D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot build ./...`
- [ ] `D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe -C D:/Users/桌面/mzkbot/HotaruBot fmt ./...`
      无输出（有输出说明有文件被格式化，提交格式化结果）；不要在本机用 `gofmt -l .`（见 §7.5）
- [ ] 改了 `worker/`：`cd D:/Users/桌面/mzkbot/HotaruBot/worker && node --test "test/*.test.mjs"`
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
| [`worker/NOTICE`](worker/NOTICE) | Haneoka 引擎的许可与署名义务 |
| [`docs/comparison-haruki.md`](docs/comparison-haruki.md) | 与 Haruki/lunabot/moebot 的对标分析 |
| [`docs/ranking-service.md`](docs/ranking-service.md) | `moenotes-ranking` 榜线服务设计（P0 已落地，P1/P2 仍为设计） |
| [`docs/rendering.md`](docs/rendering.md) | 插件渲染系统审计与优化建议 |
| [`docs/roadmap.md`](docs/roadmap.md) | Now/Next/Later 路线图、里程碑、验收标准与风险 |
| [`LICENSE`](LICENSE) | 本仓库 MIT；Haneoka 引擎另行遵守 AGPL-3.0-only |

插件仓库的协作说明在
`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/AGENTS.md`；插件的人类文档在
`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/README.md`。
