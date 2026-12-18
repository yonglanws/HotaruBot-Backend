# HotaruBot-Backend

《BanG Dream! Our Notes》机器人后端服务群，配合前端 AstrBot 插件 HotaruBot-Frontend（`astrbot_plugin_bdon`，独立仓库）提供玩家资料、歌曲分数排行、激奏舞台排行、活动榜线与历史曲线、公告、卡组查询、存档管理与 ournotes-deck 智能组卡能力。

## 整体架构与前后端协作

前后端严格分离，通过内网 HTTP + JSON 契约通信：

- **前端（`astrbot_plugin_bdon`）**：负责聊天平台接入（QQ / OneBot）、指令解析、本地 MasterData 同步与检索、HTML/图片渲染（依赖 AstrBot `html_render` / `t2i`）。
- **后端（本仓库）**：负责上游网关保护（两级缓存 + `singleflight` + 熔断限流）、公开绑定与加密存档管理、榜线历史采样与 ournotes-deck 组卡计算。**后端不产出页面像素，除透传玩家名片 PNG 外只输出 JSON。**

```text
QQ / OneBot 用户
      │
      ▼
AstrBot + HotaruBot-Frontend（astrbot_plugin_bdon，独立仓库）
      │ 内网 HTTP + Bearer + X-BDON-* 作用域头
      ▼
ournotes-cloud（Go 主服务 :8081）
  ├─ L1 内存 LRU + L2 SQLite（缓存 / 绑定 / 加密存档 / 组卡任务）
  ├─ /v1/ranking/* ──▶ moenotes-ranking（Go 榜线历史服务 :8083 + ranking.db）
  ├─ /v1/deck/*    ──▶ ournotes-deck-worker（Node.js + WASM 组卡引擎 :8082，Compose 服务名沿用 haneoka-worker）
  └─ 上游 Router（gateway / openplatform / hybrid + 熔断）
       ├─ moenotes-api（自建游戏协议网关 :8080）
       └─ StarMoe Open Platform（bdon.moe，存档下载 + 查询兜底）
```

## 组件一览

| 组件 | 路径 / 形态 | 职责 |
|---|---|---|
| `ournotes-cloud` | `cmd/ournotes-cloud`（Go） | 统一对外 HTTP API、两级缓存、绑定/存档加密、有界组卡队列、上游路由 |
| `moenotes-ranking` | `cmd/moenotes-ranking`（Go，可选） | 独立榜线采样器与历史曲线只读 API（`events` / `line` / `history`） |
| `ournotes-deck-worker` | `worker/`（Node.js >= 22，可选） | 加载 ournotes-deck WASM 引擎与数据集，执行组卡搜索（Compose 服务名与 `HANEOKA_WORKER_*` 变量为兼容既有部署而保留） |
| `moenotes-api` | `deploy/moenotes-api/`（外部镜像） | 自建游戏协议网关；单游戏账号约 1 req/s |

## 仓库目录

```text
HotaruBot-Backend/
├── cmd/
│   ├── ournotes-cloud/      # 主服务入口
│   └── moenotes-ranking/    # 榜线历史服务入口
├── internal/
│   ├── bootstrap/           # 依赖装配、HTTP Server 与定时清理循环
│   ├── config/              # 环境变量配置加载与校验
│   ├── httpapi/             # 路由表、Bearer / Admin / X-BDON-* 中间件与错误映射
│   ├── service/             # 查询、绑定、存档加解密、榜线代理、组卡任务队列
│   ├── store/               # SQLite WAL 存储（bindings / save_imports / cache / deck_jobs）
│   ├── cache/               # L1 LRU + L2 SQLite + singleflight
│   ├── secret/              # 存档 AES-256-GCM 加解密
│   ├── upstream/            # moenotes-api / Open Platform 客户端、限速、熔断与路由
│   ├── ranking/             # 榜线采样器、SQLite 存储与 HTTP API
│   └── rankingclient/       # cloud → ranking 代理客户端与轻量熔断
├── worker/                  # ournotes-deck 组卡执行器（无第三方 npm 依赖）
├── deploy/                  # Docker Compose、环境变量示例、moenotes-api 与 Prometheus 配置
├── scripts/                 # check.sh / build.sh / dev.sh / loadtest.sh / check-plugin-contract.sh
└── docs/                    # 架构、API 契约、部署与专题参考文档
```

## 快速开始

### 1. 准备上游凭据

1. **自建 `moenotes-api`**：参考 [deploy/moenotes-api/README.md](deploy/moenotes-api/README.md) 配置 `config.toml` 与专用游戏账号。
2. **创建开放平台应用**：在 <https://bdon.moe/open-platform> 创建应用（勾选 `moenotes:*` 与 `saves:read` 权限），获取 `Client ID` 与 `sm_live_...` Secret。

### 2. 启动后端服务

```bash
cd deploy
cp .env.example .env
# 编辑 .env，填写 CLOUD_API_KEY、CLOUD_ADMIN_KEY、MOENOTES_API_KEY、
# OPEN_PLATFORM_APP_KEY、OPEN_PLATFORM_CLIENT_ID、HANEOKA_WORKER_TOKEN 等
# 模板中的 change-me / sm_live_xxxx 占位符会在启动时被拒绝，必须替换为真实随机值
# 组卡引擎默认使用 https://bdon.moe/ournotes-deck-engine/runtime.json，可用
# OURNOTES_DECK_RUNTIME_URL 覆盖；本地可用 worker/scripts/build-ournotes-engine.mjs 构建
# 设置 OPEN_PLATFORM_INVITE=https://bdon.moe/account（旧模板的控制台地址会归一化）
# 私聊配对与存档属主核验：模板已设 OWNER_VERIFIER_MODE=starmoe（需 OPEN_PLATFORM_CLIENT_ID 与 OPEN_PLATFORM_APP_KEY）

# 容器数据目录与属主：cloud/ranking 以 UID 65532 运行，worker 以 UID 1000 运行
# （Linux/Docker 主机；Windows / Docker Desktop 请使用 Docker Volume 或容器内调整权限）
mkdir -p data/cloud data/haneoka data/ranking
sudo chown -R 65532:65532 data/cloud data/ranking
sudo chown -R 1000:1000 data/haneoka

docker compose up -d --build
curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8081/readyz
```

> 若需启用榜线历史曲线，可使用可选 Compose profile（`docker compose --profile ranking up -d --build`），详见 [docs/deployment.md](docs/deployment.md) 步骤 4；独立运行 `moenotes-ranking` 时配置 `deploy/ranking.env`。

### 3. 连接前端插件

在 AstrBot WebUI 的 `astrbot_plugin_bdon` 配置中填写：

- `cloud_base`：同机部署填 `http://127.0.0.1:8081`。Compose 默认只把 8081 发布到宿主回环地址 `127.0.0.1`，**跨机直连不生效**；确需跨机时在 `deploy/.env` 设置 `CLOUD_BIND_ADDR=<可信内网 IP>`、重启 cloud，并配置主机防火墙只允许 AstrBot 主机访问该端口（不要在公网或 `0.0.0.0` 上暴露）。
- `cloud_api_key`：与后端 `.env` 中的 `CLOUD_API_KEY` 一致
- `moenotes_client_id`：可选（后端已配置 `OPEN_PLATFORM_CLIENT_ID` 时前端可自动获取邀请链接）

## 歌曲排位、激奏舞台排行与个人排行

前端插件的 `查排位 <歌名或歌曲ID>` 调用歌曲分数榜；`查激奏舞台排行 [赛季ID] [起始名次-结束名次] [bandId=N]` 调用公开 Arena 榜；`查排行 [区服] 激奏 我`（或 `uN` / 资料 ID）调用个人 Arena 排行与附近名次窗口。这些查询需要 cloud，不依赖可选的榜线历史服务。

| 查询 | HTTP 接口 |
|---|---|
| 歌曲分数排行 | `GET /v1/music/{region}/{musicID}/ranking` |
| 激奏舞台排行 | `GET /v1/arena/{region}/{seasonID}/ranking/{rankingStart}/{rankingEnd}?bandId={bandID}` |
| 个人激奏排行 | `GET /v1/arena/{region}/{seasonID}/player/{profileID}?bandId={bandID}&window=5` |

歌曲/公开 Arena 榜需要 `CLOUD_API_KEY`，复用上游路由和 `CACHE_TTL_EVENT`（默认 30 秒）；后端原样返回 JSON，歌曲显示名次由前端按分数计算，Arena 展示上游原始名次与点数。个人激奏排行需要 `CLOUD_API_KEY`，由 cloud 调用公开 Haneoka game-records API（`ARENA_LOOKUP_BASE`，默认 `https://haneoka.org`；置空可关闭）按公开资料 ID 定位本人行并读取附近窗口，不调用私有 `ArenaMyRank`、不需要游戏账号或存档；响应归一化为与公开 Arena 榜兼容的 `ranking` 条目并缓存 `CACHE_TTL_EVENT`。完整参数和空榜语义见 [docs/api.md](docs/api.md)。

## 关键约束与安全边界

- **保护上游配额**：`moenotes-api` 单游戏账号仅支持约 `1 req/s`。共享数据（榜线、卡池、公告、组卡目录）全部经由 L1/L2 缓存与 `singleflight` 合并回源，可按需开启 `UPSTREAM_RPS` / `GATEWAY_RPS` 限流。
- **敏感存档保护**：原始 `_player` 仅在内存中解析与校验，以 AES-256-GCM 密文落入 SQLite，绝不落盘明文或打入日志。请务必同时备份 `ournotes.db` 与 `save.key`。
- **属主核验分离**：聊天公开绑定（`bindings`）与开放平台授权（`saves:read`）均不直接证明聊天发送者拥有该游戏存档。私有接口要求 `SaveOwnerVerifier`：`OWNER_VERIFIER_MODE=starmoe` 时，私聊发起一次性配对链接，用户在 MoeNotes 账号页选择自己的存档并输入确认码，云端按聊天身份伪名向 StarMoe 核验归属后自动绑定并导入；默认 `disabled` 或未配置凭据时，私有接口返回 `503 owner_verifier_unavailable` / `403 proof_required`，只开放公开查询。
- **组卡引擎许可与署名**：`worker/` 封装代码使用 MIT 许可（`worker/LICENSE`，与根 `LICENSE` 相同）；运行时使用的 [StarMoe-org/ournotes-deck](https://github.com/StarMoe-org/ournotes-deck) 引擎采用 **MIT OR Apache-2.0** 双许可（许可证文本见 `worker/LICENSE-MIT`、`worker/LICENSE-APACHE`），组卡结果固定附带来源署名：
  `Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck`

## 开发与校验

```bash
# 运行 Go 格式化检查、vet、单元测试与 worker 测试
bash scripts/check.sh

# 跨仓库联合验证（使用真实前端 CloudClient 联调本地临时 cloud + ranking）
BDON_CONTRACT_PLUGIN_DIR=/path/to/astrbot_plugin_bdon bash scripts/check-plugin-contract.sh
```

## 文档导航

| 文档 | 内容 |
|---|---|
| [docs/architecture.md](docs/architecture.md) | 系统组件、前后端分工、缓存/熔断/队列机制与安全模型 |
| [docs/api.md](docs/api.md) | `/v1/*` 完整 HTTP 契约、作用域请求头、错误码与指标说明 |
| [docs/deployment.md](docs/deployment.md) | 生产部署、环境变量、榜线服务接入、备份升级、监控与排障 |
| [worker/README.md](worker/README.md) | ournotes-deck 组卡 worker 接口、环境变量与本地调试 |
| [deploy/moenotes-api/README.md](deploy/moenotes-api/README.md) | 自建 `moenotes-api` 游戏协议网关配置指南 |

