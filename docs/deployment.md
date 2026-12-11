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
mkdir -p data/moenotes-api data/cloud data/haneoka accounts/international
cp moenotes-api/config.example.toml data/moenotes-api/config.toml
# 填写 api_key（至少 32 位随机字符）、区服、origin、client_version 与设备/SDK 参数

cat > accounts/international/worker.json <<'JSON'
{"user":"sdk-email@example.invalid","password":"OPERATOR_PASSWORD"}
JSON
chmod 600 accounts/international/worker.json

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

### 步骤 3：配置 `deploy/.env` 并启动 `ournotes-cloud` + `haneoka-worker`

```bash
cd deploy
cp .env.example .env
```

关键环境变量说明（完整模板见 [deploy/.env.example](../deploy/.env.example)）：

| 分组 | 变量 | 说明 |
|---|---|---|
| 鉴权与存储 | `CLOUD_API_KEY` / `CLOUD_ADMIN_KEY` | 随机长字符串，分别用于 `/v1/*` 与 `/v1/admin/*`、`/metrics` |
| | `SAVE_ENCRYPTION_KEY` | 32 字节 base64 AES-256-GCM 密钥；留空则首次启动自动生成 `DATA_DIR/save.key` |
| 上游网关 | `MOENOTES_API_BASE` / `MOENOTES_API_KEY` | Compose 内为 `http://moenotes-api:8080`，Key 与 `config.toml` 一致 |
| 开放平台 | `OPEN_PLATFORM_APP_KEY` / `OPEN_PLATFORM_CLIENT_ID` | `sm_live_...` 与 Client ID |
| | `OPEN_PLATFORM_INVITE` | 建议设为 `https://bdon.moe/account`（`绑定存档` 引导页） |
| 路由与限流 | `UPSTREAM_MODE` | `hybrid`（推荐）/ `gateway` / `openplatform` |
| | `UPSTREAM_RPS` / `GATEWAY_RPS` / `OPEN_PLATFORM_RPS` | 客户端令牌桶速率（req/s，0 关闭；非数字或负值会阻止启动） |
| 组卡 Worker | `HANEOKA_WORKER_URL` / `HANEOKA_WORKER_TOKEN` | Compose 内为 `http://haneoka-worker:8082`，Token 与 worker 一致 |
| | `HANEOKA_WORKER_CONCURRENCY` | Worker 线程数（默认 `2`，每线程约 200–300 MB 内存） |
| | `DECK_MAX_CONCURRENT` / `DECK_QUEUE_SIZE` | cloud 发往 worker 的并发数与有界队列深度（建议前者 `<=` Worker 线程数） |
| | `DECK_JOB_TTL` / `DECK_JOB_KEEP` | 旧组卡任务清理周期与每绑定保留条数（默认 `168h` / `20`） |

调整挂载目录权限并启动：

```bash
sudo chown -R 65532:65532 data/cloud   # ournotes-cloud 容器 UID
sudo chown -R 1000:1000 data/haneoka   # haneoka-worker 容器 node UID
docker compose up -d --build

curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8081/readyz
curl -s http://127.0.0.1:8081/v1/status -H "Authorization: Bearer $CLOUD_API_KEY"
curl -s http://127.0.0.1:8082/healthz
```

> `haneoka-worker` 首次启动会下载并校验约 30 MB 引擎与数据集，完成后 `/healthz` 返回 200；若未启动 worker，cloud 仍可正常启动，组卡任务将返回 `unavailable`。

### 步骤 4：部署 `moenotes-ranking`（可选，榜线历史服务）

榜线历史服务是独立进程，负责按低频采样并保存历史曲线。支持 `RANKING_UPSTREAM_MODE=gateway`（默认，走 `moenotes-api`）、`openplatform`（走开放平台，默认间隔自动放宽为 `180s`/`90s`/`60s`、上限 `600s` 以保护日配额）与 `hybrid`。配置模板见 [deploy/ranking.env.example](../deploy/ranking.env.example)：

```bash
# 编译或启动
./.toolchain/go/bin/go.exe build -o bin/moenotes-ranking ./cmd/moenotes-ranking
set -a; . deploy/ranking.env; set +a
./bin/moenotes-ranking
```

在 `deploy/.env` 中配置对齐的密钥与地址：

```ini
RANKING_BASE=http://127.0.0.1:8083   # 若同网络容器填 http://moenotes-ranking:8083
RANKING_API_KEY=...                  # 与 ranking.env 一致
RANKING_ADMIN_KEY=...                # 与 ranking.env 一致
RANKING_CLIENT_TIMEOUT=5s
RANKING_CACHE_TTL_LINE=10s
RANKING_CACHE_TTL_HISTORY=60s
RANKING_CACHE_TTL_EVENTS=300s
```

- 默认采样限速 `RANKING_MAX_RPS=0.25`，在 `gateway` 模式下为共用游戏账号的用户实时查询留出约 75% 余量；若走 `openplatform` 且开启多区采样，建议保持 `180s`–`300s` 低频间隔。
- 管理员可在前端执行 `同步榜线活动` 导入活动日历，也可调用 `POST /v1/admin/sampling/{region}/{eventID}` 手动 `start`/`stop` 采样。

### 步骤 5：配置前端 AstrBot 插件并验证

在 AstrBot WebUI 的 `astrbot_plugin_bdon` 配置中填入：

- `cloud_base`：`http://127.0.0.1:8081`（跨机填写内网地址）
- `cloud_api_key`：与 `CLOUD_API_KEY` 一致
- `moenotes_client_id`：可选（后端已配置时自动获取）

重载插件后在聊天窗口发送以下指令验证基础链路：

```text
查档 21111111111
查榜 当期 1,10,100
名片原图 21111111111
公告
绑定 21111111111
组卡活动
组卡歌曲 迷星
```

---

## 3. 本机开发与跨仓库验证

本机无 Docker 运行 Go 服务与 Worker：

```bash
# 启动 cloud
export GOTOOLCHAIN=local
./.toolchain/go/bin/go.exe run ./cmd/ournotes-cloud

# 启动 worker（另一终端）
cd worker
WORKER_TOKEN=dev-token DATA_DIR=./data node src/server.mjs
```

运行全量检查与前后端联合契约验证：

```bash
# 单元与格式化检查（go fmt + go vet + go test + worker node --test）
bash scripts/check.sh

# 使用真实前端 CloudClient 联调本地临时 cloud + ranking
BDON_CONTRACT_PLUGIN_DIR=/absolute/path/to/astrbot_plugin_bdon bash scripts/check-plugin-contract.sh
```

---

## 4. 备份、升级与监控

### 备份关键文件

- `deploy/data/cloud/ournotes.db` 与 `deploy/data/cloud/save.key`（**必须同时备份**，丢失 `save.key` 将导致已存储的密文存档不可解密）
- `$RANKING_DATA_DIR/ranking.db`（WAL 模式下请停机备份或使用 SQLite `VACUUM INTO`，勿单独拷贝 `-wal`/`-shm`）
- `deploy/data/moenotes-api/` 与 `deploy/accounts/`（单独加密保管）

### 升级策略

- `moenotes-api` 建议固定镜像 digest，升级前查阅上游协议变更说明。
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
| 私有接口返回 403 `proof_required` | 未在私聊发送，或当前后端未配置独立属主核验器（生产默认不启用私有存档接口） |
| 组卡状态为 `unavailable` | 未设置 `HANEOKA_WORKER_URL` 或 `haneoka-worker` 未配置 |
| 组卡 `failed` 且提示 `haneoka-...` | 活动/歌曲不在当前数据集、难度不存在或加成参数越界；先用 `组卡活动` / `组卡歌曲` 核对 |
| `haneoka-worker` `/healthz` 持续 503 | 查看 `docker compose logs -f haneoka-worker`；若报 `integrity` 删掉 `deploy/data/haneoka` 重试 |
