# HotaruBot-Backend 部署与运维指南

## 1. 环境准备

- **Docker / Docker Compose**（推荐生产部署方式）；或本机 **Go 1.27** + **Node.js >= 22**
- 一个专用的 Our Notes 游戏账号（勿使用主号）
- StarMoe Passport 账号（在 <https://bdon.moe/open-platform> 创建开放平台应用）
- **AstrBot `>= 4.5.0`**（前端插件 `astrbot_plugin_bdon` 运行宿主）

---

## 2. 分步部署

### 步骤 1：配置并启动 `moenotes-api`（游戏协议网关）

详细说明见 [deploy/moenotes-api/README.md](../deploy/moenotes-api/README.md)。核心流程：

```bash
cd deploy
[ -f .env ] || cp .env.example .env   # Compose 对整个 compose 文件做变量插值，首次需先创建；占位符在启动 cloud/worker 前替换
mkdir -p data/moenotes-api data/cloud data/haneoka accounts/international
cp moenotes-api/config.example.toml data/moenotes-api/config.toml
# 填写 api_key（至少 32 位随机字符）、区服、origin、client_version 与设备/SDK 参数

cat > accounts/international/worker.json <<'JSON'
{"user":"sdk-email@example.invalid","password":"OPERATOR_PASSWORD"}
JSON
chmod 600 accounts/international/worker.json
# 容器以 UID/GID 65532 运行，启动前让配置与只读账号目录归属该用户
sudo chown -R 65532:65532 data/moenotes-api accounts

docker compose up -d moenotes-api
docker compose exec moenotes-api moenotes-server check-config
docker compose restart moenotes-api
curl -s http://127.0.0.1:8080/healthz
```

> `/healthz` 仅表示进程存活，首次发起受保护查询后才会触发游戏登录。

### 步骤 2：创建 StarMoe 开放平台应用

1. 登录 <https://bdon.moe/open-platform> 创建应用。
2. 勾选权限：`moenotes:profiles`、`moenotes:profile-images`、`moenotes:rankings`、`moenotes:decks`、`moenotes:gacha`、`moenotes:announcements`、`saves:read`。
3. 记录 **Client ID** 与 **`sm_live_...` Secret**（Secret 只展示一次）。

> 配额提示：StarMoe Open Platform 默认按 Passport 开发者共享 `30 次/分钟`、`1000 次/天`（`OPEN_PLATFORM_PER_MINUTE` / `OPEN_PLATFORM_PER_DAY`），且 `save-links/status`、`saves/verify-owner` 与普通游戏查询共用这份配额。bot 的每次私有查询、组卡与配对轮询都会调用 `verify-owner`；面向多用户部署前请按规模调高 StarMoe 配额，或推动 StarMoe 将授权核验类端点从游戏查询配额中豁免，否则会出现 `429 owner_verifier_rate_limited` / `owner_verifier_unavailable`。

### 步骤 3：配置 `deploy/.env` 并启动 `ournotes-cloud` + `ournotes-deck-worker`（Compose 服务名 `haneoka-worker`）

```bash
cd deploy
# .env 已在步骤 1 创建；如跳过步骤 1，先执行 [ -f .env ] || cp .env.example .env
```

关键环境变量说明（完整模板见 [deploy/.env.example](../deploy/.env.example)）：

| 分组 | 变量 | 说明 |
|---|---|---|
| 鉴权与存储 | `CLOUD_API_KEY` / `CLOUD_ADMIN_KEY` | 随机长字符串，分别用于 `/v1/*` 与 `/v1/admin/*`、`/metrics` |
| | `CLOUD_BIND_ADDR` | Compose 发布 cloud `8081` 的宿主绑定地址，默认 `127.0.0.1`（仅同机）；跨机部署时填可信内网 IP 并配置防火墙，禁止公网或 `0.0.0.0` |
| | `SAVE_ENCRYPTION_KEY` | 32 字节 base64 AES-256-GCM 密钥；留空则首次启动自动生成 `DATA_DIR/save.key` |
| 上游网关 | `MOENOTES_API_BASE` / `MOENOTES_API_KEY` | Compose 内为 `http://moenotes-api:8080`，Key 与 `config.toml` 一致 |
| 开放平台 | `OPEN_PLATFORM_APP_KEY` / `OPEN_PLATFORM_CLIENT_ID` | `sm_live_...` 与 Client ID |
| | `OPEN_PLATFORM_INVITE` | 存档授权账号页，默认 `https://bdon.moe/account`（必须 HTTPS、不含查询串或片段；旧值 `https://bdon.moe/open-platform` 自动归一化）。如改为自定义域名/路径，必须同时把插件配置的 `invite_base` 设为同一地址，否则插件会拒绝云端返回的配对链接 |
| 属主核验 | `OWNER_VERIFIER_MODE` | `disabled`（未设置时 fail-closed 默认）/ `starmoe`（私聊一次性配对 + 存档归属核验；`.env.example` 已启用）/ `http` / `mock`（仅测试；还需显式 `OWNER_VERIFIER_MOCK_VERIFIED=1`，否则核验失败） |
| | `OWNER_VERIFIER_BASE` / `OWNER_VERIFIER_PATH` | 仅 `http` 模式使用；外部核验器地址与路径 |
| | `OWNER_VERIFIER_TOKEN` / `OWNER_VERIFIER_TIMEOUT` | `http` 模式鉴权与超时；`starmoe` 复用 `OPEN_PLATFORM_APP_KEY` 与 `UPSTREAM_TIMEOUT`。`http` 模式把 `OPEN_PLATFORM_CLIENT_ID` 作为核验请求的 `appId` 发送，因此启动时要求已配置 `OPEN_PLATFORM_CLIENT_ID` 与 `OWNER_VERIFIER_TOKEN`（或回退的 `OPEN_PLATFORM_APP_KEY`） |
| | `MAX_BINDINGS_PER_REGION` | 每个发送者每个区服最多绑定槽位（默认 `5`） |
| | `BINDING_LINK_COOLDOWN` | 同一发送者在上一个票据仍为 `pending` 时两次发起私聊配对的最小间隔（默认 `30s`）；间隔内返回 `429 binding_link_rate_limited` 且不替换现有有效票据；已完成的配对可直接发起下一次 |
| 路由与限流 | `UPSTREAM_MODE` | `hybrid`（推荐）/ `gateway` / `openplatform` |
| | `UPSTREAM_RPS` / `GATEWAY_RPS` / `OPEN_PLATFORM_RPS` | 客户端令牌桶速率（req/s，0 关闭；非数字、NaN/Inf 或负值会阻止启动） |
| 个人激奏排行 | `ARENA_LOOKUP_BASE` / `ARENA_LOOKUP_TIMEOUT` | 公开 Haneoka game-records API 基址（默认 `https://haneoka.org`，置空关闭个人排行查询并返回 `503 arena_lookup_disabled`）与超时（默认 `10s`）；仅用于 `/v1/arena/{region}/{seasonID}/player/{profileID}`，不需要密钥或游戏账号；客户端受 `UPSTREAM_MAX_CONCURRENCY` 并发上限与 `UPSTREAM_RPS` 可选令牌桶限制 |
| 组卡 Worker | `HANEOKA_WORKER_URL` / `HANEOKA_WORKER_TOKEN` | 兼容变量名（指向 ournotes-deck worker）；Compose 内为 `http://haneoka-worker:8082`，Token 与 worker 一致 |
| | `OURNOTES_DECK_RUNTIME_URL` | 可选；默认 `https://bdon.moe/ournotes-deck-engine/runtime.json`。Compose 将宿主机 `worker/engine/` 只读挂载到 `/app/engine`，容器内本地运行时填 `file:///app/engine/runtime.json`；本机二进制填 `file:///绝对路径/.../runtime.json` |
| | `MUSIC_DATA_INTL` / `MUSIC_DATA_JP` | 可选；数据集基址。线上发布快照可能缺少当前引擎所需的 1.3.1 表/新卡，建议执行 `cd worker && node scripts/build-live-dataset.mjs --out engine/dataset`，Compose 会将其只读挂载到 `/app/engine`，再用 `file:///app/engine/dataset/intl` 与 `file:///app/engine/dataset/jp` 指向本地合并数据集 |
| | `WORKER_CONCURRENCY` / `HANEOKA_WORKER_CONCURRENCY` | Worker 线程数（默认 `2`，每线程约 200–300 MB 内存）；Compose 优先 `WORKER_CONCURRENCY`，其次兼容旧名 `HANEOKA_WORKER_CONCURRENCY`（同时设置时以前者为准），也可直接用 `WORKER_CONCURRENCY` 覆盖 |
| | `WORKER_DATASETS` | worker 加载的数据集（`intl` / `jp`，逗号分隔，默认 `intl,jp`）；Compose 从 `deploy/.env` 读取，兼容旧变量名 `HANEOKA_WORKER_DATASETS`（`WORKER_DATASETS` 优先） |
| | `WORKER_*` 限额 | `WORKER_MAX_QUEUE` / `WORKER_MAX_QUEUE_BYTES` / `WORKER_MAX_BODY_BYTES` / `WORKER_REQUEST_TIMEOUT_MS` / `WORKER_JOB_GRACE_MS` / `WORKER_INIT_TIMEOUT_MS` / `WORKER_DOWNLOAD_TIMEOUT_MS` / `WORKER_META_RETRY_MS` 可选；Compose 从 `deploy/.env` 透传，留空使用 worker 默认值，十进制整数范围见 [`worker/README.md`](../worker/README.md)。`ALLOW_UNAUTHENTICATED=1` 仅供隔离本机调试，Compose 也会透传，生产保持 `0` |
| | `DECK_MAX_CONCURRENT` / `DECK_QUEUE_SIZE` | cloud 发往 worker 的并发数与有界队列深度（建议前者 `<=` Worker 线程数） |
| | `DECK_MAX_PENDING_PER_USER` | 单个发送者允许同时处于 `queued`/`running` 的组卡任务上限（默认 `4`）；超出返回 `429 deck_user_limit` |
| | `DECK_JOB_TTL` / `DECK_JOB_KEEP` | 旧组卡任务清理周期与每绑定保留条数（默认 `168h` / `20`；负数会阻止启动） |

> 配置解析采用 fail-fast：所有时长变量必须是非负 duration（或纯秒数），`UPSTREAM_MAX_CONCURRENCY`、`MAX_BINDINGS_PER_REGION`、`DECK_MAX_CONCURRENT`、`DECK_QUEUE_SIZE`、`DECK_MAX_PENDING_PER_USER`、`DECK_JOB_KEEP` 必须是整数；格式错误、溢出、负数或超出上限（分别为 `1024`、`1000`、`1024`、`100000`、`10000`、`10000`）会阻止启动，而不是静默回退默认值或尝试分配超大通道/协程池（`DECK_QUEUE_SIZE=0` 仍表示使用默认队列容量）。密钥/Token 变量若仍是模板占位符（如 `change-me...`、`sm_live_xxxx...`），cloud、ranking 与 worker 均会拒绝启动；错误信息只包含变量名，不回显值。启用的上游模式对应的基址同样校验：`gateway`/`hybrid` 要求非空合法 http(s) 的 `MOENOTES_API_BASE`，`openplatform`/`hybrid` 要求非空合法 http(s) 且不含凭据的 `OPEN_PLATFORM_BASE`；未启用的一侧可为空，但任何非空基址（包括 `OPEN_PLATFORM_BASE` 在 gateway 模式被存档/配对路径使用、`RANKING_BASE`、`ARENA_LOOKUP_BASE`、`OWNER_VERIFIER_BASE`、`HANEOKA_WORKER_URL` 及 ranking 自己的 `RANKING_GATEWAY_BASE`/`RANKING_OPEN_PLATFORM_BASE`）都会拒绝查询串、片段、凭据或无主机名的值，避免运行时请求打到错误地址。

调整挂载目录权限并启动：

```bash
mkdir -p data/cloud data/haneoka data/ranking
sudo chown -R 65532:65532 data/cloud data/ranking   # cloud / ranking 容器 UID
sudo chown -R 1000:1000 data/haneoka                # haneoka-worker 容器 node UID
docker compose up -d --build

curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8081/readyz
curl -s http://127.0.0.1:8081/v1/status -H "Authorization: Bearer $CLOUD_API_KEY"
curl -s http://127.0.0.1:8082/healthz
```

> `ournotes-deck-worker`（Compose 服务名 `haneoka-worker`）首次启动会下载并校验 ournotes-deck 引擎（约 7.6 MB WASM + JS glue）与数据集/元数据，完成后 `/healthz` 返回 200；若使用旧版线上数据集，可能因缺少 1.3.1 master 表（`MasterArenaLeagueRegulation` / `MasterTryMusic` / `MasterTryMission`）或新卡而让所有组卡返回 `502 engine_error`，请按 `worker/README.md` 用 `scripts/build-live-dataset.mjs` 生成合并数据集并通过 `MUSIC_DATA_INTL` / `MUSIC_DATA_JP` 指向容器内 `file:///app/engine/dataset/{intl,jp}`（Compose 已把宿主 `worker/engine` 只读挂载到 `/app/engine`）；若未启动 worker，cloud 仍可正常启动，组卡任务将返回 `unavailable`。若默认的 `https://bdon.moe/ournotes-deck-engine/runtime.json` 尚未发布，可先执行 `cd worker && node scripts/build-ournotes-engine.mjs` 并设置 `OURNOTES_DECK_RUNTIME_URL`：Compose 内填 `file:///app/engine/runtime.json`（本机二进制填 `file:///绝对路径/.../runtime.json`），或发布到自有 HTTPS 静态托管。

### 步骤 4：部署 `moenotes-ranking`（可选，榜线历史服务）

榜线历史服务是独立进程，负责按低频采样并保存历史曲线。支持 `RANKING_UPSTREAM_MODE=gateway`（默认，走 `moenotes-api`）、`openplatform`（走开放平台，默认间隔自动放宽为 `180s`/`90s`/`60s`、上限 `600s` 以保护日配额）与 `hybrid`。镜像定义见仓库根 `Dockerfile.ranking`，Compose 已提供可选 `ranking` profile；独立进程配置模板见 [deploy/ranking.env.example](../deploy/ranking.env.example)。

**方式 A：Compose 内网（推荐，cloud 也在 Compose 中运行时）**

在 `deploy/.env` 中配置对齐的密钥与地址（同一组变量同时供 cloud 客户端与 ranking 服务读取）：

```ini
RANKING_BASE=http://moenotes-ranking:8083
RANKING_API_KEY=...                  # 非占位符随机值；与 ranking 服务一致
RANKING_ADMIN_KEY=...                # 非占位符随机值；与 ranking 服务一致
RANKING_CLIENT_TIMEOUT=5s
RANKING_CACHE_TTL_LINE=10s
RANKING_CACHE_TTL_HISTORY=60s
RANKING_CACHE_TTL_EVENTS=300s
# 可选：RANKING_UPSTREAM_MODE=gateway|openplatform|hybrid 等采样参数
```

```bash
cd deploy
mkdir -p data/ranking
sudo chown -R 65532:65532 data/ranking
docker compose --profile ranking up -d --build moenotes-ranking
docker compose up -d --force-recreate cloud   # 让 cloud 读取 RANKING_* 变更
```

`moenotes-ranking` 的端口只发布到宿主 `127.0.0.1:8083`，cloud 通过容器内网 `http://moenotes-ranking:8083` 访问；Compose 不使用 `env_file: .env`，只显式映射 ranking 自己的 `RANKING_*` 变量并把 `MOENOTES_API_KEY` / `OPEN_PLATFORM_APP_KEY` 映射给 ranking 的上游 Key（不会把 `SAVE_ENCRYPTION_KEY`、`HANEOKA_WORKER_TOKEN` 等无关 cloud 密钥传入 ranking 容器），数据目录固定为 `/data`。如需 Prometheus 指标，在 `deploy/.env` 设置 `RANKING_METRICS_ADDR` 为容器内私有监听地址并确保只在内网抓取，不发布宿主端口。

**方式 B：独立二进制（同机或本机开发）**

```bash
# 以下命令从仓库根目录执行（若上一步仍在 deploy/ 内，先 cd ..）
# 首次运行先复制模板并替换其中的占位符密钥（RANKING_API_KEY / RANKING_ADMIN_KEY / RANKING_GATEWAY_KEY 等）
cp deploy/ranking.env.example deploy/ranking.env
mkdir -p data bin
go build -trimpath -ldflags="-s -w" -o bin/moenotes-ranking ./cmd/moenotes-ranking
# Windows 下输出 bin/moenotes-ranking.exe
set -a; . deploy/ranking.env; set +a
./bin/moenotes-ranking
```

`deploy/ranking.env.example` 默认监听 `127.0.0.1:8083`，只供本机进程/本机 cloud 访问；本机 cloud 设置 `RANKING_BASE=http://127.0.0.1:8083` 即可。**注意**：Compose 容器里的 `127.0.0.1` 指向容器自身，不能访问宿主回环上的 ranking；若 cloud 运行在 Compose 中，请使用方式 A（或把 ranking 以容器方式加入同一 Compose 内网），不要把宿主 `127.0.0.1:8083` 直接填进容器内的 `RANKING_BASE`。直接向可信内网暴露独立 ranking 时须显式绑定内网地址并配置防火墙，默认不要绑定 `0.0.0.0`。

- 默认采样限速 `RANKING_MAX_RPS=0.25`，在 `gateway` 模式下为共用游戏账号的用户实时查询留出约 75% 余量；若走 `openplatform` 且开启多区采样，建议保持 `180s`–`300s` 低频间隔。
- 管理员可在前端执行 `同步榜线活动` 导入活动日历，也可调用 `POST /v1/admin/sampling/{region}/{eventID}` 手动 `start`/`stop` 采样（`start` 可带 `intervalSeconds`，范围 0–86400，0 表示沿用当前/默认间隔；显式正数会持久覆盖后续自动采样间隔，失败退避仍生效）。

### 步骤 5：配置前端 AstrBot 插件并验证

在 AstrBot WebUI 的 `astrbot_plugin_bdon` 配置中填入：

- `cloud_base`：同机填 `http://127.0.0.1:8081`。Compose 默认只把 8081 发布到宿主回环地址 `127.0.0.1`，跨机部署需在 `deploy/.env` 设置 `CLOUD_BIND_ADDR=<可信内网 IP>` 并重建 cloud，同时用主机防火墙限制仅 AstrBot 主机可访问该端口（禁止公网或 `0.0.0.0` 暴露）
- `cloud_api_key`：与 `CLOUD_API_KEY` 一致
- `moenotes_client_id`：可选（后端已配置时自动获取）

重载插件后在聊天窗口发送以下指令验证基础链路：

```text
查档 21111111111
查榜 当期 1,10,100
名片原图 21111111111
公告
绑定
组卡活动
组卡歌曲 迷星
```

---

## 3. 本机开发与跨仓库验证

本机无 Docker 运行 Go 服务与 Worker：

```bash
# 启动 cloud（CLOUD_API_KEY 必填；仅本地开发可显式用 ALLOW_DEV_API_KEY=1 允许开发回退密钥）
# 默认 UPSTREAM_MODE=hybrid 需要同时配置网关与开放平台凭据；仅本地联调可显式选 gateway 并设置 MOENOTES_API_KEY
# （需与本地 moenotes-api config.toml 的 api_key 一致；仅验证启动可先用随机非占位符值）。
export GOTOOLCHAIN=local
export UPSTREAM_MODE=gateway
export CLOUD_API_KEY="$(openssl rand -hex 24)"
export MOENOTES_API_KEY="$(openssl rand -hex 24)"
./.toolchain/go/bin/go.exe run ./cmd/ournotes-cloud

# 启动 worker（另一终端；组卡联调时在 cloud 侧设置
# HANEOKA_WORKER_URL=http://127.0.0.1:8082 与 HANEOKA_WORKER_TOKEN=dev-token）
cd worker
WORKER_TOKEN=dev-token DATA_DIR=./data node src/server.mjs
```

> `OWNER_VERIFIER_MODE` 默认 `disabled`（私聊读取/组卡私有接口会拒绝）；本地调试存档相关接口时需显式设置 `OWNER_VERIFIER_MODE=mock OWNER_VERIFIER_MOCK_VERIFIED=1`（无需配置 `OPEN_PLATFORM_CLIENT_ID`，mock 模式使用固定的本地 AppID `mock-local`），mock 仅限本地测试。生产环境禁止 `ALLOW_DEV_API_KEY=1` 与 mock 核验；切换到生产核验模式后旧 mock proof 不匹配，会被要求重新核验。

运行全量检查与前后端联合契约验证：

```bash
# 格式检查、go vet、go test 与 worker node --test（不改写文件）
bash scripts/check.sh

# 使用真实前端 CloudClient 联调本地临时 cloud + ranking
BDON_CONTRACT_PLUGIN_DIR=/absolute/path/to/astrbot_plugin_bdon bash scripts/check-plugin-contract.sh
```

---

## 4. 备份、升级与监控

### 备份关键文件

- `deploy/data/cloud/ournotes.db` 与 `deploy/data/cloud/save.key`（**必须同时备份**，丢失 `save.key` 将导致已存储的密文存档与摘要不可解密；但不要把 `.env`、`save.key` 与数据库放在同一个备份目录里长期留存）
- `$RANKING_DATA_DIR/ranking.db`（WAL 模式下请停机备份或使用 SQLite `VACUUM INTO`，勿单独拷贝 `-wal`/`-shm`）
- `deploy/data/moenotes-api/` 与 `deploy/accounts/`（单独加密保管）
- 备份建议：数据库与 `save.key` 分开保存（密钥单独加密/权限隔离），`.env` 不进入常规备份；每次部署后只保留最近少量备份并清理包含旧密钥/配置的备份目录。

### 升级策略

- `moenotes-api` 镜像在 `deploy/docker-compose.yml` 中按版本 + digest 固定，升级前查阅上游协议变更说明并显式更新 digest。
- 根 `Dockerfile`、`Dockerfile.ranking` 与 `worker/Dockerfile` 的基础镜像均按 digest 固定（alpine/golang/node），升级基础镜像需显式更新 digest 并跑完整 CI（含镜像构建与许可校验）。
- `ournotes-cloud`、`moenotes-ranking` 为单二进制，SQLite schema 仅做向后兼容追加，可直接滚动替换重启。

### Prometheus 监控与告警

| 服务 | 指标端点 | 访问限制 |
|---|---|---|
| `ournotes-cloud` | `GET /metrics`（与 API 同端口） | 内网 + `Authorization: Bearer <CLOUD_ADMIN_KEY>` |
| `moenotes-ranking` | `GET /metrics`（独立 `RANKING_METRICS_ADDR`） | 默认关闭；仅绑定回环或内网地址 |
| `astrbot_plugin_bdon` | `GET /metrics`（`render_metrics_enabled`） | 默认关闭；启用后仅监听 `127.0.0.1:9469` |

抓取模板与告警规则位于 [deploy/prometheus/prometheus.yml.example](../deploy/prometheus/prometheus.yml.example) 与 [deploy/prometheus/alerts.yml](../deploy/prometheus/alerts.yml)，可用 `promtool` 本地校对并通过 `bash scripts/loadtest.sh` 做容量压测。

---

## 5. 常见问题排查

| 现象 | 排查方向 |
|---|---|
| `/healthz` 返回 200 但查询返回 503 | 检查 `http://127.0.0.1:8080/v1/status`；确认游戏账号、SDK 同意状态与客户端版本号 |
| 接口返回 401 | 核对前端 `cloud_api_key` 与后端 `CLOUD_API_KEY` 是否一致 |
| 服务启动即报 `still contains a placeholder value` | 仍在使用模板占位符（如 `change-me...`、`sm_live_xxxx...`）；把对应变量替换为真实随机值/密钥后重启，不要复用示例值 |
| 私有接口返回 403 `proof_required` | 作用域头不匹配（导入/库存仅私聊；`save-access`/`progression`/组卡支持私聊或群聊，群聊仍核验发送者本人）、存档配对已过期/被撤销，或核验器拒绝当前聊天身份；确认已设 `OWNER_VERIFIER_MODE=starmoe`，并在私聊发送「绑定 MoeNotes」重新完成一次性配对（不要走账号页手动授权） |
| 私有接口返回 429 `owner_verifier_rate_limited` | StarMoe `verify-owner` 配额/限流耗尽；按 `Retry-After` 退避，检查 Open Platform 应用配额与调用放大 |
| `POST /v1/binding-links` 返回 `503 binding_links_disabled` | 未启用 `OWNER_VERIFIER_MODE=starmoe`，或缺少 `OPEN_PLATFORM_CLIENT_ID` / `OPEN_PLATFORM_APP_KEY` |
| `POST /v1/binding-links` 或 `/status` 返回 `503 binding_link_unavailable` / `429 binding_link_rate_limited` | 同一发送者在上一个待确认票据仍有效时发起过快（`BINDING_LINK_COOLDOWN`，默认 30s；已完成的配对不阻塞下一次发起），或 StarMoe Open Platform 配对接口不可用、配额不足或应用凭据错误；按 `Retry-After` 退避，冷却拒绝不会替换当前有效票据 |
| 活动编队接口返回 502 | StarMoe Open Platform `/moenotes/{region}/event/{eventId}/deck/{playerId}` 当前对有效请求直接返回 502（与 cloud 路径/参数形状无关；profile、ranking 等接口正常）。插件资料页会自动回退到本人存档中的当前编队，并对 502/503/504 做 180 秒全局退避；`查卡组` 查询本人时也会回退到存档当前编队。 |
| 组卡状态为 `unavailable` | 未设置 `HANOEKA_WORKER_URL` 或 ournotes-deck worker 未配置 |
| 组卡 `failed` 且提示 `deck engine ...` | 活动/歌曲不在当前数据集、难度不存在或加成参数越界；先用 `组卡活动` / `组卡歌曲` 核对 |
| `haneoka-worker`（ournotes-deck）`/healthz` 持续 503 | 查看 `docker compose logs -f haneoka-worker`；初始化失败后按固定 1 秒间隔重试（最多 3 次），耗尽后进程以非零退出码退出并由 Compose 的 `restart: unless-stopped` 拉起；若报 `integrity` 删掉 `deploy/data/haneoka` 重试；确认 `OURNOTES_DECK_RUNTIME_URL` 可访问 |
