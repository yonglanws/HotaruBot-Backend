# 部署

## 0. 前置条件

- Docker / Docker Compose（或本机 Go 1.27）
- 一个专用的 Our Notes 游戏账号（不要用主号）
- StarMoe Passport 账号，可在 <https://bdon.moe/open-platform> 创建应用
- AstrBot 4.10.4+
- 手机上的官方 StarMoe Box（用于上传存档）

## 1. 自建 moenotes-api

```bash
cd deploy
mkdir -p data/moenotes-api data/cloud accounts/international
cp moenotes-api/config.example.toml data/moenotes-api/config.toml
```

编辑 `data/moenotes-api/config.toml`：

- `api_key`：至少 32 位随机 ASCII
- `[session] region`：`hk-tw-mo` / `en` / `kr`（日服走 `[regions.jp]`）
- `[session] origin` / `allowed_origins`：游戏 API 的精确 HTTPS origin
- `client_version`：当前客户端版本
- `[login.context]` / `[login.sdk_http]`：设备与 SDK 参数
- `[accounts] sdk_ready`：完成官方 SDK 同意/检查后设 `true`

放账号：

```bash
cat > accounts/international/worker.json <<'JSON'
{"user":"sdk-email@example.invalid","password":"OPERATOR_PASSWORD"}
JSON
chmod 600 accounts/international/worker.json
```

启动并校验：

```bash
docker compose up -d moenotes-api
docker compose exec moenotes-api moenotes-server check-config
docker compose restart moenotes-api
curl -s http://127.0.0.1:8080/healthz
```

第一次受保护查询才会触发登录；`/healthz` 不代表游戏会话可用。

## 2. 创建 StarMoe 开放平台应用

1. 打开 <https://bdon.moe/open-platform>，登录。
2. 创建应用，勾选：
   - `moenotes:profiles`
   - `moenotes:profile-images`
   - `moenotes:rankings`
   - `moenotes:decks`
   - `moenotes:gacha`
   - `moenotes:announcements`
   - `saves:read`
3. 记下 Client ID 和 `sm_live_...` Secret（只显示一次）。
4. 配额默认 30/min、1000/day；线上当前可能更高，以 `/api/open/catalog` 为准。

## 3. 配置并启动 cloud

```bash
cd deploy
cp .env.example .env
```

填：

- `CLOUD_API_KEY` / `CLOUD_ADMIN_KEY`：随机长字符串
- `MOENOTES_API_KEY`：与 `config.toml` 的 `api_key` 一致
- `OPEN_PLATFORM_APP_KEY`：`sm_live_...`
- `OPEN_PLATFORM_CLIENT_ID`：开放平台 Client ID
- `UPSTREAM_MODE=hybrid`（推荐）
- `UPSTREAM_RPS`：客户端令牌桶（req/s），默认 `0` 关闭。`moenotes-api` 单账号约
  1 req/s，建议设成低于它的值留余量；burst 为 1，请求间隔 = `1/UPSTREAM_RPS`。
  非数字或负值会让启动失败，而不是静默关闭限速。
- `GATEWAY_RPS` / `OPEN_PLATFORM_RPS`：按上游单独调参；留空继承 `UPSTREAM_RPS`，
  显式写 `0` 表示该上游不限速（两个上游配额不同，通常要分开设）。
- `HANEOKA_WORKER_URL=http://haneoka-worker:8082`（compose 内）
- `HANEOKA_WORKER_TOKEN`：随机长字符串，与 worker 的 `WORKER_TOKEN` 一致
- `HANEOKA_WORKER_CONCURRENCY=2`：worker 组卡线程数
- `DECK_MAX_CONCURRENT=2`：cloud 同时发往 worker 的组卡任务数；建议不大于
  `HANEOKA_WORKER_CONCURRENCY`，突发任务在 cloud 排队而不是被 worker 429
- `DECK_QUEUE_SIZE=16`：cloud 侧有界队列容量；满后 `POST /v1/deck/jobs` 返回
  429 `deck_queue_full`（默认 `max(16, DECK_MAX_CONCURRENT × 8)`）
- `DECK_JOB_TTL=168h` / `DECK_JOB_KEEP=20`：旧组卡任务保留时间与每绑定保留条数

启动：

```bash
mkdir -p data/cloud data/haneoka
sudo chown -R 65532:65532 data/cloud   # cloud 容器用户
sudo chown -R 1000:1000 data/haneoka   # worker 的 node 用户
docker compose up -d --build
curl -s http://127.0.0.1:8081/healthz
curl -s http://127.0.0.1:8081/readyz
curl -s http://127.0.0.1:8081/v1/status -H "Authorization: Bearer $CLOUD_API_KEY"
curl -s http://127.0.0.1:8082/healthz
```

`/healthz` 只表示进程存活；`/readyz` 会 `Ping` SQLite，compose 的 cloud
healthcheck 用的就是它。cloud 只等 worker 容器启动，不等它就绪（组卡是可选的，
worker 没起来时任务返回 `unavailable`）。

首次启动 worker 会下载并校验约 30 MB 的引擎与数据集（intl + jp），之后从
`deploy/data/haneoka` 复用。`/healthz` 返回 200 表示至少一个线程已加载完成。

本机开发：

```bash
export GOTOOLCHAIN=local
export LISTEN_ADDR=127.0.0.1:8081
export DATA_DIR=./data/cloud
export MOENOTES_API_BASE=http://127.0.0.1:8080
export MOENOTES_API_KEY=...
export OPEN_PLATFORM_APP_KEY=sm_live_...
export OPEN_PLATFORM_CLIENT_ID=...
export HANEOKA_WORKER_URL=http://127.0.0.1:8082
export HANEOKA_WORKER_TOKEN=dev-token
./.toolchain/go/bin/go.exe run ./cmd/ournotes-cloud
```

本机跑组卡 worker（Node 22+，无 npm 依赖）：

```bash
cd worker
WORKER_TOKEN=dev-token DATA_DIR=./data node src/server.mjs
# 另一个终端启动 cloud 时设置：
#   HANEOKA_WORKER_URL=http://127.0.0.1:8082
#   HANEOKA_WORKER_TOKEN=dev-token
```

## 4. 安装 AstrBot 插件

插件已合并进 `astrbot_plugin_bdon`（在 `astrbot-work/plugins/` 里维护），不在本仓库。

在 WebUI 插件配置填：

- `cloud_base`：`http://127.0.0.1:8081`（跨机填内网 IP）
- `cloud_api_key`：`CLOUD_API_KEY`
- `region`：默认区服
- `moenotes_client_id`：开放平台 Client ID

重载插件，日志出现 `astrbot_plugin_bdon 插件就绪`。

## 5. 验证

```text
/查档 21119987976
/查榜 42 1,10,100
/名片 21119987976
/公告
/绑定 21119987976
/绑定存档
（在 bdon.moe 上传并授权）
/导入存档
/组卡活动
/组卡歌曲 迷星
/组卡 4 100001 ex 加成3 pt
/组卡结果 <任务ID>
/查卡组 42 <playerId>
```

## 6. 常见问题

**`/healthz` 200，但查询 503**
网关进程活着，但游戏会话未就绪。看：

```bash
curl -s http://127.0.0.1:8080/v1/status \
  -H "Authorization: Bearer $MOENOTES_API_KEY"
```

检查账号、SDK 同意、版本、设备冲突。

**401**
cloud 的 Bearer 错；不是游戏账号错。检查插件 `cloud_api_key` 和 `CLOUD_API_KEY`。

**存档 404**
用户没有上传/授权，或授权已撤销。重新走 `/绑定存档`。

**组卡 `unavailable`**
`HANEOKA_WORKER_URL` 为空。启动 `haneoka-worker` 并在 `.env` 填 URL 与 token。

**组卡任务 `failed`，错误是 `haneoka-...`**
Haneoka 拒绝了请求：活动/歌曲不在当前数据集、难度不存在、加成超出 0–10，
或存档缺少字段。先 `/组卡活动`、`/组卡歌曲 <关键词>` 确认 ID 与难度。

**worker `/healthz` 一直 503**
首次启动要下载约 30 MB 数据；看日志：

```bash
docker compose logs -f haneoka-worker
```

`integrity` 表示某个文件哈希与清单不符（CDN 缓存/代理篡改），删掉
`deploy/data/haneoka` 后重启；`network` 表示出站 HTTPS 失败。

**组卡很慢/内存高**
每个线程独立持有 WASM + 数据集（约 200–300 MB）。按机器内存调
`HANEOKA_WORKER_CONCURRENCY`；单线程串行搜索时，排队任务会等待。

**上传存档需要公网吗**
不需要。官方 Box 上传到 bdon.moe；cloud 只做出站 HTTPS。只有你自建
`starmoe-api` + 自编译 Box 时，手机才需要能访问你的 `apiBase`。

## 7. 备份

- `deploy/data/cloud/ournotes.db`（SQLite）
- `deploy/data/cloud/save.key`（丢失则无法解密已存存档）
- `deploy/data/moenotes-api/`（配置与会话状态）
- `deploy/accounts/`（游戏账号，单独加密备份）

## 8. 升级

- `moenotes-api` 固定镜像 digest；升级前读 release notes 与 `docs/api-stability.md`。
- cloud 是单二进制，直接替换镜像；SQLite schema 只做追加。
- Haneoka 引擎/数据版本与 worker 一起升级。

## 9. 榜线服务（可选，`moenotes-ranking`）

榜线历史是**独立进程**，不替换 cloud 的实时榜线端点。它提供
`events`/`line`/`history`/`health` 与管理导入；插件经 cloud 的 `/v1/ranking/*` 查询，
管理员可用 `同步榜线活动` 导入活动日历。

```bash
cd D:/Users/桌面/mzkbot/HotaruBot
./.toolchain/go/bin/go.exe -C . build -o bin/moenotes-ranking.exe ./cmd/moenotes-ranking

# 本机运行（Git Bash）
set -a; . deploy/ranking.env; set +a
./bin/moenotes-ranking.exe
```

cloud 侧（`deploy/.env`）指向它；两个 `RANKING_*_KEY` 必须与 `deploy/ranking.env`
里的同名变量一致：

```bash
RANKING_BASE=http://127.0.0.1:8083      # compose 内用 http://moenotes-ranking:8083
# 另行注入 RANKING_API_KEY 与 RANKING_ADMIN_KEY。
RANKING_CLIENT_TIMEOUT=5s
RANKING_CACHE_TTL_LINE=10s
RANKING_CACHE_TTL_HISTORY=60s
RANKING_CACHE_TTL_EVENTS=300s
```

- 配置模板：`deploy/ranking.env.example`；复制成 `deploy/ranking.env`（已被
  `.gitignore` 忽略）。密钥只写变量名，不要贴进聊天或提交。
- 端口默认 `:8083`，只绑内网；`RANKING_API_KEY` 必填，`RANKING_ADMIN_KEY` 为空时
  管理端点返回 403。`RANKING_GATEWAY_KEY` 为空时服务仍可读历史，但采样器不启动。
- 数据文件：`$RANKING_DATA_DIR/ranking.db`（WAL）。备份与 cloud 一样要停机或
  用 `VACUUM INTO`；`ranking.db-wal` / `ranking.db-shm` 不要单独拷。
- 采样预算：默认 `RANKING_MAX_RPS=0.25`，与 cloud 共用同一个游戏账号的 1 req/s；
  采样器只走 gateway，不消耗开放平台配额。
- 活动日历：插件侧用 `POST /v1/ranking/events/sync`（`CLOUD_API_KEY`）→ cloud →
  ranking `POST /v1/admin/events/import`（`RANKING_ADMIN_KEY`）。时间一律 Unix 秒；
  没有 `startAt`/`endAt` 的活动不要导入，`rankingEnabled=false` 的活动不采样。
- 手动采样：`POST /v1/admin/sampling/{region}/{eventID}`，`{"action":"start"}` /
  `{"action":"stop"}`；`stop` 只停新采样，不删历史。
- 探针：`GET /healthz`（进程）、`GET /readyz`（SQLite）、`GET /v1/health`
  （采样摘要，需要 `RANKING_API_KEY`）。采样指标走独立监听，见下一节。

## 10. 指标与告警

| 服务 | 路径 | 访问限制 |
|---|---|---|
| cloud | `GET /metrics`（与 API 同监听） | 内网 + Bearer `CLOUD_ADMIN_KEY` |
| ranking | `GET /metrics`（独立 `RANKING_METRICS_ADDR`） | 默认关闭；仅绑回环地址或容器私网，不做公网端口映射 |
| AstrBot 插件 | `GET /metrics`（`render_metrics_enabled`，端口 `render_metrics_port`） | 默认关闭；启用后仅 `127.0.0.1`，在 AstrBot 同主机/网络命名空间抓取 |

参考 [`deploy/prometheus/prometheus.yml.example`](../deploy/prometheus/prometheus.yml.example)
复制抓取配置，按实际内网地址调整目标。cloud 的 Bearer 由只读凭据文件提供；不要内联
密钥。未开启的 exporter 从配置删除。没有运行中的外部监控依赖也可本地核验：

```bash
promtool check rules deploy/prometheus/alerts.yml
promtool check config --syntax-only deploy/prometheus/prometheus.yml.example
promtool test rules deploy/prometheus/alerts.test.yml
bash scripts/loadtest.sh
```

[`alerts.yml`](../deploy/prometheus/alerts.yml) 包含组卡队列 >80%、上游 429 >5%、回退
或熔断绕过 >20%、渲染失败 >5%、cloud 持续未就绪、榜线落后两周期，以及榜线上游错误、
库容量和抓取失败。规则使用分钟级持续窗口避免瞬时噪音；启用后按两周实测量校准。
合成 2× 峰值测试的结果和不可外推的项目见 [`capacity-test.md`](capacity-test.md)。

## 11. 跨仓库契约验证

在已安装插件 `requirements.txt`、`pytest` 和 `tzdata` 的本机 Python 3.12 环境运行。
若要同时跑可选的静态 WOFF2 字重测试，再安装 `fonttools` 与 `brotli`；缺少它们只跳过
该生成用例，不跳过用已随插件分发字体的渲染预算测试。

```bash
BDON_CONTRACT_PLUGIN_DIR=/absolute/path/to/astrbot_plugin_bdon bash scripts/check-plugin-contract.sh
```

脚本起临时 cloud 和 ranking，用真实 `CloudClient` 走 loopback 验证鉴权、存档导入/刷新、
日历导入、line/history 与旧端点降级，然后跑插件 pytest。它不启动 AstrBot、不加载部署密钥，
也不访问真实平台。只传入可信的插件检出路径；网络护栏用于防止测试误访问，并非安全沙箱。

公开可检出的插件提交可用 GitHub 的手动 `Plugin contract` 工作流；将仓库变量
`BDON_CONTRACT_PLUGIN_SHA` 固定到审过的完整 SHA。默认只读 token 不用于访问其他私库；
私库或尚未推送的提交继续用上面的本地命令。普通 cloud CI 仍独立执行 Linux Go race 与 Node 22。

