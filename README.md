# HotaruBot-Backend

《BanG Dream! Our Notes》机器人后端服务群，配合前端 AstrBot 插件 HotaruBot-Frontend（`astrbot_plugin_bdon`，独立仓库）提供玩家资料、榜线与历史曲线、公告、卡组查询、存档管理与 Haneoka 智能组卡能力。

## 整体架构与前后端协作

前后端严格分离，通过内网 HTTP + JSON 契约通信：

- **前端（`astrbot_plugin_bdon`）**：负责聊天平台接入（QQ / OneBot）、指令解析、本地 MasterData 同步与检索、HTML/图片渲染（依赖 AstrBot `html_render` / `t2i`）。
- **后端（本仓库）**：负责上游网关保护（两级缓存 + `singleflight` + 熔断限流）、公开绑定与加密存档管理、榜线历史采样与 Haneoka 组卡计算。**后端不产出页面像素，除透传玩家名片 PNG 外只输出 JSON。**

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
  ├─ /v1/deck/*    ──▶ haneoka-worker（Node.js + WASM 组卡引擎 :8082）
  └─ 上游 Router（gateway / openplatform / hybrid + 熔断）
       ├─ moenotes-api（自建游戏协议网关 :8080）
       └─ StarMoe Open Platform（bdon.moe，存档下载 + 查询兜底）
```

## 组件一览

| 组件 | 路径 / 形态 | 职责 |
|---|---|---|
| `ournotes-cloud` | `cmd/ournotes-cloud`（Go） | 统一对外 HTTP API、两级缓存、绑定/存档加密、有界组卡队列、上游路由 |
| `moenotes-ranking` | `cmd/moenotes-ranking`（Go，可选） | 独立榜线采样器与历史曲线只读 API（`events` / `line` / `history`） |
| `haneoka-worker` | `worker/`（Node.js >= 22，可选） | 加载 Haneoka WASM 引擎与数据集，执行组卡搜索 |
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
├── worker/                  # Haneoka 组卡执行器（无第三方 npm 依赖）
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
# 建议设置 OPEN_PLATFORM_INVITE=https://bdon.moe/account

docker compose up -d --build
curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8081/readyz
```

> 若需启用榜线历史曲线，请另行参照 [docs/deployment.md](docs/deployment.md#3-部署-moenotes-ranking可选) 配置 `deploy/ranking.env` 并启动 `moenotes-ranking`。

### 3. 连接前端插件

在 AstrBot WebUI 的 `astrbot_plugin_bdon` 配置中填写：

- `cloud_base`：`http://127.0.0.1:8081`（跨机填写内网 IP）
- `cloud_api_key`：与后端 `.env` 中的 `CLOUD_API_KEY` 一致
- `moenotes_client_id`：可选（后端已配置 `OPEN_PLATFORM_CLIENT_ID` 时前端可自动获取邀请链接）

## 关键约束与安全边界

- **保护上游配额**：`moenotes-api` 单游戏账号仅支持约 `1 req/s`。共享数据（榜线、卡池、公告、组卡目录）全部经由 L1/L2 缓存与 `singleflight` 合并回源，可按需开启 `UPSTREAM_RPS` / `GATEWAY_RPS` 限流。
- **敏感存档保护**：原始 `_player` 仅在内存中解析与校验，以 AES-256-GCM 密文落入 SQLite，绝不落盘明文或打入日志。请务必同时备份 `ournotes.db` 与 `save.key`。
- **属主核验分离**：聊天公开绑定（`bindings`）与开放平台授权（`saves:read`）均不直接证明聊天发送者拥有该游戏存档。私有接口（存档导入、库存、进度、组卡）要求独立服务端核验器 `SaveOwnerVerifier`；当前生产未接入独立核验源时，私有接口默认返回 `403 proof_required`，仅开放公开查询功能。
- **Haneoka 许可与署名**：`worker/` 封装代码使用 MIT 许可；运行时下载校验的 WASM 引擎采用 **AGPL-3.0-only + 第 7(b) 条署名条款**，任何展示组卡结果的界面必须保留：
  `Team-building algorithm from Haneoka — https://haneoka.org`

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
| [worker/README.md](worker/README.md) | Haneoka 组卡 worker 接口、环境变量与本地调试 |
| [deploy/moenotes-api/README.md](deploy/moenotes-api/README.md) | 自建 `moenotes-api` 游戏协议网关配置指南 |

<details>
<summary>其他专题设计与参考文档</summary>

- [docs/ranking-service.md](docs/ranking-service.md) — 榜线历史服务详细设计
- [docs/rendering.md](docs/rendering.md) — 渲染规范与前端联动说明
- [docs/capacity-test.md](docs/capacity-test.md) — 本地 2× 峰值容量测试记录
- [docs/comparison-haruki.md](docs/comparison-haruki.md) — 功能对标参考
- [docs/architecture-audit.md](docs/architecture-audit.md) — 架构安全与一致性审计记录
- [docs/roadmap.md](docs/roadmap.md) — 演进路线图

</details>
