# 自建 `moenotes-api` 网关配置指南

本目录存放 `moenotes-api` 游戏协议网关的配置模板。它是整个架构中唯一直接与游戏 gRPC 服务器通信的组件，前端插件与 `ournotes-cloud` 均不直连游戏服务器。

---

## 1. 准备目录与权限

在 `deploy/` 目录下执行：

```bash
mkdir -p data/moenotes-api accounts/international
chmod 700 data/moenotes-api accounts accounts/international
# cloud / ranking / haneoka-worker 的数据目录另行创建并按各自容器 UID 授权：
# data/cloud、data/ranking -> 65532:65532；data/haneoka -> 1000:1000（见 docs/deployment.md）
```

> 准备配置文件与账号文件时可用当前用户写入；启动容器前必须把配置目录与账号目录交给容器 UID/GID 65532（见步骤 4），否则 `moenotes-api` 读不到 `config.toml` 或 `accounts/`。Windows / Docker Desktop 环境下建议使用 Docker Volume 或在容器内调整权限，NTFS ACL 无法直接映射 Unix `0600`。

---

## 2. 填写 `config.toml`

```bash
cp moenotes-api/config.example.toml data/moenotes-api/config.toml
```

必须填写的核心字段：

- `api_key`：至少 32 位随机 ASCII 字符串，需与 `deploy/.env` 中的 `MOENOTES_API_KEY` 一致。
- `[session]`：`region`（如 `hk-tw-mo` / `en` / `kr`；日服走 `[regions.jp]`）、`origin`、`allowed_origins`、`client_version`。
- `[login.context]` 与 `[login.sdk_http]`：设备与 SDK 参数（本仓库不提供游戏客户端参数，请从授权环境获取）。
- `[accounts]`：`directory` 路径与完成官方 SDK 协议确认后的 `sdk_ready = true`。

---

## 3. 添加区服专用账号

以国际/繁中服为例，写入 `accounts/international/worker.json`：

```json
{"user":"sdk-email@example.invalid","password":"OPERATOR_PASSWORD"}
```

- 文件权限设为 `0600`，普通文件（勿使用软链接）；启动容器前把配置目录与账号目录一并交给容器用户：`sudo chown -R 65532:65532 data/moenotes-api accounts`。
- 每个账号文件对应 1 个槽位；如需高于 `1 req/s` 的吞吐，可放置多个账号并设置 `strategy = "round_robin"`。
- **严禁使用个人主号，严禁将账号目录提交至版本库**。日服凭据配置请参考上游 `docs/jp-accounts.md`。

---

## 4. 校验并启动

```bash
# 在 deploy/ 目录执行。首次部署需先创建 Compose 环境文件（整个 compose 文件会做变量插值）
[ -f .env ] || cp .env.example .env

# 容器以 UID/GID 65532 运行；配置与账号目录须对该用户可读
sudo chown -R 65532:65532 data/moenotes-api accounts
docker compose up -d moenotes-api
docker compose exec moenotes-api moenotes-server check-config
docker compose restart moenotes-api
curl -s http://127.0.0.1:8080/healthz
```

> 启动 `cloud` / `haneoka-worker` 前必须把 `deploy/.env` 中的占位符替换为真实随机值/密钥（对应服务会拒绝占位符）。

`/healthz` 仅表示进程存活，首次受保护请求才会触发登录并建立游戏会话。可通过状态接口诊断槽位与错误：

```bash
curl -s http://127.0.0.1:8080/v1/status \
  -H "Authorization: Bearer $MOENOTES_API_KEY"
```

---

## 5. 容量与安全须知

- **单账号容量**：约 **1 req/s**（1 个并发 RPC、1000ms 最小间隔、32 排队位、10s deadline）。高并发场景优先靠 `ournotes-cloud` 缓存与 `UPSTREAM_RPS` 限流保护，仅在队列持续打满时增配账号。
- **无存档接口**：`moenotes-api` 不处理玩家存档，存档统一由 StarMoe Box 上传并经 StarMoe Open Platform 下载。
- **内网隔离**：仅绑定 `127.0.0.1:8080`（默认 compose 已限制），切勿暴露至公网；生产环境按镜像 digest 锁定版本（`deploy/docker-compose.yml` 已固定）。
