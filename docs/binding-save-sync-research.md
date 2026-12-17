# 绑定系统与存档自动同步：Haruki / lunabot 调研与改造建议

> 日期：2026-12-15
> 目的：作为后续实现“存档自动更新同步”和调整绑定/数据链路的上下文文档。
> 参考仓库：
> - Haruki-Cloud：https://github.com/Team-Haruki/Haruki-Cloud （本地参考 checkout 约 `a08e0b2`）
> - lunabot：https://github.com/StarMoe-org/lunabot （本地参考 checkout 约 `838aa44`）
> - Haruki Toolbox API 文档：Haruki-Cloud 仓库 `docs/toolbox-api.cn.md`

---

## 0. 结论摘要

1. **Haruki 的关键不是“绑定页面”，而是“Toolbox 持有私有数据 + upload_time 版本化条件拉取”。**
   - Haruki-Cloud 只保存公开账号书签和 `Verified` 状态。
   - 私有数据（suite / mysekai）在独立服务 Haruki Toolbox 中；每次读取都带请求者的 `platform + platform_user_id` 做授权。
   - 数据带 `upload_time`；Cloud 用 `known_upload_time` 请求，未变化返回 304，不传正文；变化才拉新数据并重建缓存。
   - 缓存 key 包含 `upload_time`，所以数据更新会自动落到新 key，不需要用户手动“刷新存档”。

2. **lunabot 更简单，是单 Bot 本地模型。**
   - 绑定存本地 JSON；`/绑定 UID` 只探测公开 profile。
   - 归属验证靠让用户在游戏名片简介里写验证码。
   - Suite 数据按需请求外部 `suite_api_url`，用 `mode=latest/default/local/haruki` 选择来源，不持久化缓存。
   - 不适合直接照搬到多 Bot / Open Platform 场景。

3. **我们现在的绑定/授权模型比 Haruki/lunabot 更严格，不需要推倒重来。**
   - 一次性链接 + 6 位码 + MoeNotes 选存档 + `verify-owner` 已经等价于 Haruki 的“绑定 + Toolbox 验证”，但隐私和撤销语义更强。
   - 真正缺的是：**我们的云端把绑定时的存档快照当成永久数据源，没有按 StarMoe 当前存档版本重新校验。**

4. **建议改造方向：抄 Haruki 的版本化刷新，不抄它的绑定验证。**
   - StarMoe `verify-owner` 在现有响应中增加当前存档版本（例如 `saveVersion` / `sha256`）。
   - 云端 `save_imports` 保存 `source_version`，把它从“唯一数据源”改成“带版本的加密缓存”。
   - 每次私有访问拿到当前版本后比较：一致就复用快照；变化就 singleflight 自动重新下载、解析、加密、更新快照。
   - 插件在快照 stale 时自动导入；用户不需要“刷新存档”指令。

---

## 1. 我们当前的实现

### 1.1 绑定与授权链路

相关仓库与文件：

- StarMoe API（`starmoe-api`）：
  - `internal/auth/save_links.go`
  - `internal/store/save_links.go`
  - `internal/auth/save_authorizations.go`
  - `internal/store/save_authorizations.go`
  - `docs/open-platform.md`
- MoeNotes：
  - `src/components/account/SaveAuthorizations.tsx`
  - `src/lib/account/save-link.ts`
  - `src/lib/account/bootstrap.ts`
- HotaruBot 云端：
  - `internal/service/binding_links.go`
  - `internal/service/save_verifier.go`
  - `internal/service/starmoe_verifier.go`
  - `internal/store/binding_links.go`
- 插件：
  - `bdon/cloud.py`
  - `bdon/binding_ui.py`
  - `main.py` 的绑定与 `_ensure_save_imported` / `_get_save_summary`

当前一次性绑定流程：

1. Bot 在私聊中调用云端 `POST /v1/binding-links`。
2. 云端用 `HMAC-SHA256(OPEN_PLATFORM_APP_KEY, clientID + "\0" + platform + "\0" + sender)` 生成 app 级 subject 伪名。
3. 云端调用 StarMoe `POST /api/open/v1/save-links/start`，拿到 5 分钟 ticket 和 6 位确认码。
4. 用户在 MoeNotes 打开 `/account?invite=<clientID>#bind=<ticket>`，选择 1–5 个已上传存档并输入确认码。
5. MoeNotes 提交 `POST /api/me/save-links/approve`；StarMoe 原子写入 `save_authorizations` 和 `save_link_proofs`。
6. 云端轮询 `POST /api/open/v1/save-links/status`，对每个选中的存档调用 `POST /api/open/v1/saves/verify-owner`，然后自动绑定公开资料并尝试导入存档。
7. 下载接口：`GET /api/open/v1/saves/{saveServer}/{accountID}`，需要 `saves:read`，下载前重新检查 live grant / owner / lifecycle。

关键安全性质（不要破坏）：

- 票据只存哈希；6 位码错误 5 次锁定；TTL 300 秒。
- 原始聊天发送者 ID 不发送给 StarMoe；只发 64 位十六进制 HMAC subject。
- 授权绑定到应用、Passport 持有者、存档服务器、accountID 和存档生命周期。
- `verify-owner` 要求 live selected grant、当前上传生命周期和 proofVersion 一致。
- 撤销授权、持有人变化、删除后重新上传都会使旧 proof 失效。
- 手动“绑定资料 ID”仍然只是公开书签，不代表拥有存档。

### 1.2 当前存档数据路径与问题

StarMoe 侧：

- `moenotes_game_saves` 保存当前存档索引，包含 `sha256`、`size`、`uploaded_at`、`lifecycle` 等字段（`internal/store/saves.go`）。
- 同一持有人正常重新上传会保留 `lifecycle` 和已有授权；只有持有人变更、删除后重新上传等才轮换 lifecycle。
- Open Platform 的 `verify-owner` 目前返回：
  ```json
  {
    "verified": true,
    "downloadAccountId": "...",
    "proofVersion": "..."
  }
  ```
  没有返回当前存档的内容版本。
- 下载接口每次返回当前 gzip 存档文件，但没有 ETag / `upload_time` 头。

HotaruBot 云端：

- 绑定成功时下载存档，解析 `_player`，AES-256-GCM 加密写入 `save_imports`（`internal/service/save.go`、`internal/store/saves.go`）。
- `save_imports` 保存 `sha256`、`summary_json`、`player_blob`、`imported_at`、`snapshot_version`、proof 信息等。
- `authorizeSave`（`internal/service/binding.go`）每次私有访问会调用 `ownerVerifier.VerifySaveOwner`，再查 `SaveVersions` 得到当前 snapshot version / eligible version。
- `SaveProgression` 只有 `refresh=true` 或 `snapshot.Version == 0` 时才重新导入；否则直接读旧快照。
- `ImportSave` 会重新下载并更新快照，但插件通常只在首次没有快照时调用。

插件：

- `_ensure_save_imported` 只在 `access.snapshot_version == 0` 时调用 `import_save`；已有快照就直接返回。
- `_get_save_summary` 调 `save_progression(refresh=False, auto_import=False)`。
- 插件内存里有 `save_cache_minutes`（默认 10 分钟）的摘要缓存，但底层快照不变，它只是延迟重读旧快照。
- 目前没有用户可用的“刷新存档”指令；重新走一次绑定链接也不是自动同步。

结果：

- StarMoe Box 重新上传新存档后，授权通常仍有效，但 HotaruBot 云端不会自动重新下载。
- 查询歌曲进度、组卡会一直使用绑定时的旧快照，直到调用 `POST /v1/saves/import` 或 `GET /v1/saves/progression/{id}?refresh=1`，或重新绑定导致 proofVersion 变化。
- 所以“刷新存档指令”本质上是在补数据链路缺失的版本校验。

---

## 2. Haruki-Cloud 的实现

### 2.1 架构拆分

Haruki 有两个角色：

- **Haruki-Cloud**：Bot 后端。负责聊天身份、公开资料绑定、命令路由、渲染、默认账号/可见性设置等。
- **Haruki Toolbox**：独立服务，负责：
  1. 持有用户私有游戏数据快照（suite、mysekai 等）；
  2. 对访问者做平台身份鉴权（`platform + platform_user_id`）；
  3. 维护游戏账号绑定关系，供快速验证使用。

Haruki-Cloud 不直接持有私有数据作为权威源；它把 Toolbox 当作私有数据与授权的唯一外部入口。

### 2.2 绑定系统

核心文件：

- `internal/pjsk/accountdata/binding_service.go`
- `internal/pjsk/accountdata/binding_properties.go`
- `internal/pjsk/accountdata/binding_helpers.go`
- `internal/pjsk/accountdata/profile_binding.go`
- `internal/pjsk/sekai/client_toolbox.go`

**绑定（Bind）**：

- `/绑定 UID` 调用 `BindingService.Bind`。
- `probeUID` 拿 UID 去所有支持的服务器（jp/cn/tw/kr/en）调用公开 profile 接口，确认该 UID 在哪些区服存在。
- 找到后写入 `game_account` 和 `user_binding`；如果已有绑定则复用。
- 绑定记录支持：
  - 多账号、`u1` / `u2` 选择器、UID 选择器、`@用户`；
  - 全局默认绑定和区服默认绑定；
  - 交换绑定顺序；
  - 每个绑定的可见性设置：UID、SK、profile、arrest、suite、mysekai。
- **绑定本身只是公开书签，不证明账号归属。**

**验证（Verified）**：

- `user_binding` 有 `Verified` 字段，初始为 false。
- `verifyBindingEntity` 调用 Toolbox：
  `GET /api/private/game-binding?platform=<platform>&platform_user_id=<platform_user_id>`
- Toolbox 从 `authorize_social_platform_infos` 中查找该平台身份下 `allow_fast_verification = true` 的关联账号，返回 `[{server, gameUserId}, ...]`。
- Haruki-Cloud 检查目标 `server + UID` 是否在返回列表里；在则把绑定标为 verified。
- Haruki 的帮助文案明确说明：这里只支持工具箱快速验证，不支持通过修改游戏内签名完成验证。
- Toolbox 还会检查封禁：被封禁返回 403 `ErrAccountOwnerBanned`，与“没有绑定”不同。

**私有数据鉴权**：

- 每次读取私有数据都带请求者的 `platform` 和 `platform_user_id`（不是目标用户的）。
- Toolbox 在服务端校验调用方是否有权访问目标游戏账号的数据。
- 错误语义：
  - 403 `invalid platform or platform_user_id` → 调用方无权；
  - 403 `account owner is banned` → 账号被封禁；
  - 404 `account binding not found` → 未绑定；
  - 404 `game data not found` → 未上传。

### 2.3 数据保存与获取

核心文件：

- `internal/pjsk/sekai/client_toolbox.go`
- `internal/pjsk/render/snapshot/provider_toolbox.go`
- `internal/pjsk/render/snapshot/built_snapshot_cache.go`
- `docs/toolbox-api.cn.md`

**Toolbox 数据接口**：

```text
GET /api/private/game-data/{server}/{data_type}/{user_id}
    ?platform={platform}
    &platform_user_id={platform_user_id}
    [&key={key}]
    [&profile={profile}]
    [&known_upload_time={unix_seconds}]
```

- `data_type`：`suite` 或 `mysekai`。
- 响应支持 zstd 压缩，Cloud 客户端自动解压。
- `key` 可只取某个顶级字段（例如 `upload_time`）。
- `profile=cloud` 可返回服务端定义的 Suite 精简视图。
- `known_upload_time` 是条件拉取：
  - 与当前存储一致 → `304 Not Modified`，不传正文；
  - 不一致 → `200` 返回新快照；
  - 同秒内更新有时间戳保护，避免漏更新。
- 旧版 Toolbox 不支持条件读取时，Cloud 用 `key=upload_time` 探测再全量拉取，语义一致。

**Haruki-Cloud 的缓存策略**：

- 原始 payload 缓存和构建后的 Snapshot 缓存都按 `region + UID + Suite 字段集/profile + upload_time` 作为 key 的一部分。
- 每次请求都会：
  1. 解析用户绑定；
  2. 用请求者平台身份向 Toolbox 发起授权读取（带 `known_upload_time`）；
  3. 如果 304，则复用之前构建的 Snapshot；
  4. 如果 200 新数据，则重新构建并写入新 key。
- TTL 只控制内存淘汰；正确性来自 `upload_time` 校验。
- 并发构建有 singleflight；缓存有容量/字节上限和过期清理。
- **没有用户手动刷新指令**：用户重新上传数据后，下一次查询自动检测到新的 `upload_time` 并更新。

---

## 3. lunabot 的实现

核心文件：

- `src/plugins/sekai/modules/profile.py`
- `src/plugins/sekai/gameapi.py`
- `helps/sekai.md`
- `example_config/sekai/gameapi.yaml`

**绑定**：

- 绑定数据存本地 JSON 文件（`profile_db`）：
  - `bind_list`：按区服和 QQ 号保存 UID 列表；
  - `main_bind_list`：每个区服的主账号。
- `/绑定 UID` 会对所有支持的区服调用公开 profile API，确认 UID 存在后写入绑定；支持多账号、主账号、交换顺序、每日绑定次数限制、黑名单。
- 绑定同样只是公开书签。

**验证**：

- `/pjsk验证` 让用户在当前绑定账号的游戏名片简介末尾写入验证码（如 `123/4`），然后重新拉取公开 profile，检查 `userProfile.word` 是否以验证码结尾。
- 验证结果存本地 `verify_accounts_<region>`。
- 这是单 Bot 本地信任模型，没有集中授权、应用密钥或跨 Bot 撤销。

**数据获取**：

- `suite_api_url` 是外部游戏数据 API；按需请求：
  `suite_api_url.format(uid=uid) + "?mode=" + mode`
- 支持 `mode`：
  - `latest`：同时看本地抓包和 Haruki 工具箱，取更新的一份；
  - `default`：本地找不到时回退 Haruki；
  - `local`：只用本地抓包；
  - `haruki`：只用 Haruki 工具箱。
- 支持 `filter` 只取必要字段。
- 不持久化缓存（代码里有缓存路径但已注释掉），每次查询实时拉取；界面显示 `upload_time`、数据来源和获取模式。

**评价**：

- 简单、适合单 Bot；但缺少多租户、应用级密钥、显式用户授权、撤销和生命周期绑定。
- 它的“按需拉取 + 用 upload_time/来源展示”思路可以借鉴，但绑定/验证模型不适合直接替换我们。

---

## 4. 对比

| 维度 | 我们当前 | Haruki-Cloud | lunabot |
|---|---|---|---|
| 公开绑定 | 手动资料 ID 书签，多槽位/主号/默认区服 | `/绑定 UID` 探测公开 profile，多绑定/默认/交换 | 本地 JSON，多账号/主号/每日限制 |
| 归属验证 | 一次性链接 + 6 位码 + MoeNotes 选存档 + `verify-owner` | 独立 `Verified`，调用 Toolbox 快速验证 | 游戏名片简介写验证码 |
| 私有数据权威源 | HotaruBot 云端 `save_imports` 加密快照 | Haruki Toolbox 快照 | 外部 `suite_api_url`，实时拉取 |
| 私有数据授权 | `verify-owner` + live grant/lifecycle + HMAC subject | Toolbox 按 `platform + platform_user_id` 校验 | 本地 Bot 身份，无集中授权 |
| 数据版本 | 无版本校验，快照永久复用 | `upload_time` + `known_upload_time` 304 | 按需拉取，展示 `upload_time` |
| 缓存 | SQLite 加密快照；插件 10 分钟摘要缓存 | 原始 payload + 构建快照，key 含 upload_time | 基本不持久缓存 |
| 刷新方式 | 手动 refresh API / 重新绑定 | 查询时自动校验版本，无刷新指令 | 每次查询实时拉取 |
| 多租户/多 Bot | 支持 Open Platform app + 用户授权 | Haruki 体系内多平台身份 | 单 Bot 本地模型 |

---

## 5. 差距分析

我们的绑定/授权模型已经覆盖了 Haruki 的“绑定 + 验证 + 私有数据鉴权”，而且更严格：

- Haruki 的 `Verified` 类似我们的 `verify-owner` proof；
- Haruki Toolbox 的 `platform + platform_user_id` 鉴权类似我们的 app + HMAC subject + live grant；
- 我们额外有显式存档选择、6 位确认码、撤销、lifecycle 绑定和 proofVersion。

真正缺失的是**数据新鲜度**：

- Haruki 把 `upload_time` 作为数据版本，每次读取都重新验证授权和版本；
- 我们只在绑定/首次导入时下载一次，之后 `snapshot_version > 0` 就直接复用旧快照；
- StarMoe 的 `moenotes_game_saves` 已经有 `sha256` / `uploaded_at`，但 `verify-owner` 没有把它们返回给云端；
- 因此云端无法知道“StarMoe 上的存档已经更新”，只能靠手动 refresh 或重新绑定。

---

## 6. 建议改造方案

### 6.1 保留不变

- 一次性绑定链接 + 6 位确认码 + MoeNotes 选存档；
- 手动资料 ID 绑定作为公开书签；
- `verify-owner` 的 live grant / lifecycle / proofVersion 校验；
- HMAC subject，不发送原始聊天发送者 ID；
- 撤销授权、生命周期变化、删除重传时旧 proof 失效；
- 存档明文只在内存解析，落库为 AES-256-GCM 密文；
- 不把密钥、ticket、code、`_player` 写日志。

### 6.2 StarMoe API 改动

在 `POST /api/open/v1/saves/verify-owner` 的响应中增加当前存档版本，例如：

```json
{
  "verified": true,
  "downloadAccountId": "20000000001",
  "proofVersion": "...",
  "saveVersion": "<sha256>",
  "uploadedAt": 1800000000000
}
```

- `saveVersion` 建议直接使用当前 `moenotes_game_saves.sha256`，或使用 `sha256 + uploadedAt` 组合。
- 该查询已经在 `liveSaveLink` 中 join `moenotes_game_saves`，可以直接从同一行取字段，不需要额外查询。
- `verify-owner` 本来就在每次私有访问时调用，增加字段不增加请求次数，也不额外消耗配额。
- 更新 `docs/open-platform.md` 和 StarMoe 测试。

可选增强：

- 给 `GET /api/open/v1/saves/{saveServer}/{accountID}` 增加 `ETag: "<sha256>"`，支持 `If-None-Match` 返回 304；
- 但有了 `verify-owner` 返回版本后，通常不需要再单独探测。

### 6.3 云端改动

1. **`save_imports` 增加来源版本字段**
   - 例如 `source_version TEXT` 或 `source_sha256 TEXT`、`source_uploaded_at INTEGER`。
   - 迁移只追加列，保持现有数据兼容。

2. **`SaveOwnerGrant` / verifier 增加版本**
   - `model.SaveOwnerGrant` 增加 `SaveVersion` / `UploadedAt`。
   - `starMoeSaveOwnerVerifier` 把 `verify-owner` 返回的版本带入 grant。
   - mock/http verifier 也要有对应字段或默认空值。

3. **`authorizeSave` 比较版本**
   - 每次 `authorizeSave` 调用 `verify-owner` 后，拿当前版本和 `save_imports.source_version` 比较。
   - 一致：`snapshot.Version` 正常可用，复用加密快照。
   - 变化：标记 snapshot 为 stale（例如 eligible version 视为 0 或增加 `Stale bool`）。
   - 仍然保留现有的 proofVersion / lifecycle / binding generation 检查。

4. **自动重新导入**
   - 在 `SaveProgression`、`ImportSave`、组卡前准备等需要数据快照的路径上：
     - 如果 stale，调用现有 `importSaveSingleflight` 重新下载、解析、校验 `_profileId`、加密、CAS 更新 `save_imports`；
     - 如果只是查询 `save-access`，可以只返回 stale 标记，由插件决定是否导入。
   - 保持 singleflight，避免并发查询重复下载。
   - 保持 `UpsertSaveImport` 的 expectedVersion CAS，旧请求不能覆盖新快照。

5. **`SaveAccess` 暴露版本/stale**
   - `SaveAccess` 增加 `sourceVersion` 或 `stale` 字段。
   - 插件缓存 key 已包含 `SaveAccess`；版本变化后 key 自然变化。
   - 这样插件 10 分钟摘要缓存不会继续命中旧数据。

6. **错误与撤销语义**
   - 用户撤销授权、存档持有人变更、删除重传：`verify-owner` 返回 404，云端按现有逻辑返回 `proof_required`，不重新导入。
   - 同一持有人正常重新上传：授权/proof 保留，`saveVersion` 变化，触发自动重新导入。
   - 下载后仍校验 `_profileId == downloadAccountId`，防止目标被替换。

### 6.4 插件改动

- `_ensure_save_imported` 从“只在 `snapshot_version == 0` 导入”改为“`snapshot_version == 0` 或 `access.stale` 时导入”。
- 如果云端选择在 `SaveProgression` 内部自动刷新，插件甚至不需要改调用逻辑，只需接受新的 snapshot version。
- 移除对“刷新存档”用户指令的依赖；不需要新增指令。
- 摘要缓存 key 继续使用 `SaveAccess`，或显式加入 source version。

### 6.5 验收标准

- StarMoe Box 重新上传同一账号存档后，用户下一次查询歌曲进度 / 组卡时自动使用新存档，无需任何刷新指令。
- 存档版本未变化时，不重复下载存档；版本变化时只下载一次，并发请求由 singleflight 合并。
- 撤销授权或生命周期变化后，不再返回旧快照，而是 `proof_required` / 未授权提示。
- 下载内容与 `verify-owner` 的 `downloadAccountId` 不一致时拒绝导入。
- 现有绑定/撤销/解绑/多槽位行为不变。
- 日志、错误响应、数据库不出现 ticket、code、密钥或 `_player` 明文。

---

## 7. 待确认问题

1. `saveVersion` 用 `sha256` 还是 `sha256 + uploadedAt`？建议用 `sha256`（内容变化才变），`uploadedAt` 可作为诊断字段。
2. 自动刷新是放在 `authorizeSave` 之后懒加载（推荐），还是提供后台任务？
   - 懒加载实现简单，符合 Haruki 的按需模型，不浪费配额。
3. `SaveAccess` 是否需要显式 `stale` 字段，还是只用 `snapshotVersion` 递增即可？
4. 是否需要给下载接口补 ETag / `If-None-Match`？
5. 是否要顺带补齐 Haruki 风格的可见性开关（UID/SK/profile/suite 隐藏）？
   - 这属于绑定展示功能，不是自动同步的前置条件，可后置。

---

## 8. 参考文件索引

### Haruki-Cloud

- `internal/pjsk/accountdata/binding_service.go`：Bind / probeUID / 绑定列表
- `internal/pjsk/accountdata/binding_properties.go`：verifyBindingEntity / 快速验证
- `internal/pjsk/accountdata/profile_binding.go`：绑定命令分发与文本
- `internal/pjsk/sekai/client_toolbox.go`：Toolbox 客户端、`known_upload_time`、快速验证
- `internal/pjsk/render/snapshot/provider_toolbox.go`：快照 provider、版本校验
- `internal/pjsk/render/snapshot/built_snapshot_cache.go`：按 upload_time 的构建缓存
- `docs/toolbox-api.cn.md`：Toolbox API 契约

### lunabot

- `src/plugins/sekai/modules/profile.py`：绑定/验证/抓包数据获取
- `src/plugins/sekai/gameapi.py`：gameapi 配置与请求
- `helps/sekai.md`：抓包模式说明
- `example_config/sekai/gameapi.yaml`：`suite_api_url` 配置

### 我们

- StarMoe API：
  - `internal/auth/save_links.go`
  - `internal/store/save_links.go`
  - `internal/auth/save_authorizations.go`
  - `internal/store/saves.go`
  - `docs/open-platform.md`
- HotaruBot：
  - `internal/service/binding_links.go`
  - `internal/service/save.go`
  - `internal/service/binding.go`
  - `internal/service/save_verifier.go`
  - `internal/service/starmoe_verifier.go`
  - `internal/store/saves.go`
- MoeNotes：
  - `src/components/account/SaveAuthorizations.tsx`
  - `src/lib/account/save-link.ts`
  - `src/lib/account/bootstrap.ts`
- 插件：
  - `bdon/cloud.py`
  - `main.py`（`_ensure_save_imported` / `_get_save_summary`）

### 相关 PR 状态

- StarMoe API 一次性绑定：PR #6，分支 `feat/moenotes-save-links`
- MoeNotes 绑定页面：PR #147，分支 `feat/save-link-binding`
- HotaruBot 云端与插件绑定改动：本地未提交（按当前工作区约定未创建 PR）

---

## 9. 实现状态（2026-12-15）

已按 §6 实施版本化自动同步：

- **StarMoe API**：`POST /api/open/v1/saves/verify-owner` 增加 `saveVersion`（上传 `_player` JSON 的 SHA-256）与 `uploadedAt`（Unix 毫秒）；`docs/open-platform.md` 与测试已更新，覆盖同持有人重新上传时 proof 不变、存档版本与时间变化。
- **HotaruBot 云端**：
  - `save_imports` 迁移到 v4，新增 `source_version` / `source_uploaded_at`；`SaveOwnerGrant`、`SaveSnapshot` 携带版本，`SaveAccess` 增加 `stale` / `saveVersion`。
  - 下载后校验解压 JSON 的 SHA-256 与 `verify-owner` 的 `saveVersion` 一致；`UpsertSaveImport` 记录来源版本并拒绝不一致写入。
  - `authorizeSave` 比较来源版本与当前版本并标记 stale；`SaveAccess` 只报告 stale，`Inventory`、`SaveProgression(autoImport=1)`、`CreateDeckJob`（私聊/群聊）在 stale 时通过现有 singleflight 自动重新下载、加密并 CAS 更新快照；读取路径与旧组卡任务拒绝 stale 数据。
  - 新增 `internal/service/save_sync_test.go`、verifier 与 store/http 测试，更新 `docs/api.md`、`docs/architecture.md`。
- **插件（仅本地修改与测试，未提交/部署）**：`SaveAccess` 解析 `stale` / `saveVersion`；`_ensure_save_imported`、`_binding_save_states`、私聊组卡路径在 stale 时自动导入；群聊 stale 提示先私聊导入；`tests/test_owner.py` 已补测试。
- **未做**：可选下载接口 `ETag` / `If-None-Match`（`verify-owner` 已返回版本，云端在版本一致时不会下载）；绑定页面与一次性链接协议未改。

---

## 10. Haruki-Cloud 绑定专项复查（2026-12-15 续）

> 复查对象：Haruki-Cloud 最新 `main`（`a4c37ec`，2026-12-12）。重点核对绑定数据模型、槽位/默认账号、归属验证、可见性、命令交互和防滥用。
>
> 结论：Haruki 的绑定是“单 Bot 多游戏账号公开书签 + Toolbox 快速验证”，我们的“一次性链接 + MoeNotes 选存档 + 实时 `verify-owner`”在授权、撤销和生命周期上更严格，**不需要改绑定协议**。值得借鉴的是槽位次序模型、请求防抖/限流和错误/文案边界；另外本次复查在我们的绑定实现里发现了几处具体不一致，列在 §10.2。

### 10.1 数据模型与交互对照

| 维度 | Haruki-Cloud | HotaruBot 当前 | 判断 |
|---|---|---|---|
| 用户身份 | `users(platform, user_id)` → 内部 6 位 `haruki_user_id`；绑定/默认/权限都挂在内部 ID 上（`internal/identity/resolver.go`） | `bindings` 直接以 `(platform, platform_user_id)` 定位；受信插件使用 `bot:<28hex>` 命名空间 | 当前够用；内部 ID 只有在未来需要跨平台合并/迁移身份时才有必要引入 |
| 绑定实体 | `game_accounts`（server + game_user_id、可复用、封禁标记） + `user_bindings`（用户↔账号、`display_order`、可见性、`verified`） + `user_default_bindings`（全局默认 + 区服默认） | 单表 `bindings`（region、profileId、playerId、displayName、`slot_order`、`is_primary`、`generation`） + `user_preferences.default_region` | 我们的单表更贴合“公开书签 + 存档 proof 绑定”；`generation` 负责让旧快照/旧组卡任务失效，Haruki 没有对应概念 |
| 默认账号 | 首次绑定自动补全局默认与区服默认；解绑后同 scope 自动递补；支持显式清除默认，查询时无默认则回退该区服第一个绑定 | 每区 `is_primary` 由部分唯一索引保证至多一个；首绑自动主号，解绑主号自动递补 `slot_order` 最小者；跨区用 `default_region` 偏好 | 有效语义等价：Haruki 的“默认绑定” ≈ 我们的“主号 + 默认区服”；我们刻意不允许“有绑定但无主号” |
| 归属验证 | `user_bindings.verified` 布尔值，由 Toolbox 快速验证结果写入；只有部分功能（如自定义资料卡背景）要求该标记 | 不持久化 `verified`；每次私有访问实时 `verify-owner` 校验 live grant / lifecycle / `proofVersion` / `saveVersion`；插件用 `save-access` 派生存档状态标签 | **保持我们的实现**：持久化布尔标记无法覆盖撤销、持有人变更和重新上传 |
| 隐私/可见性 | 每个绑定可按暴露方式设置 `uid_visible` / `sk_visible` / `profile_visible` / `arrest_visible`，另有 `suite_visible` / `mysekai_visible`；新绑定默认隐藏 UID；被隐藏时 `@` 查询回复明确拒绝（`internal/pjsk/accountdata/visibility.go`、`profile_settings.go`） | 绑定只对发起发送者可见，不支持 `@` 查询他人绑定；公开资料本身仍可按 profile ID 查询 | 目前不需要照搬。若未来增加 `@群友` 查询，应同时引入分项可见性并默认隐藏 UID，而不是直接暴露绑定 |
| 账号选择器 | `u[i]`、原始游戏 UID、`@qq` 三类通用选择器（`binding_helpers.go:77`） | `u1..uN` 槽位、资料 ID；不支持 `@qq` | 我们的隐私边界下不引入 `@` 是合理的；`uN` 的实现有明确缺陷，见 §10.2-A/F |
| 绑定防滥用 | `game_accounts.is_banned` 阻止绑定被封禁账号；同一用户累计 3 次尝试绑定封禁账号会触发封禁（`binding_service.go:25, 117-175, 327-352`） | 每区最多 `MAX_BINDINGS_PER_REGION`（默认 5）个槽位；没有封禁游戏账号检查 | 是否需要本地封禁检查取决于 StarMoe 的封禁语义；当前绑定只是公开书签，私有访问仍需 proof，优先级低 |
| 绑定探测 | `Bind` 依次探测所有区服，汇总各区 not_found/maintenance/error；多区命中取第一个并提示（`binding_service.go:354-420`） | 前缀/ID 规则确定区服后查询公开 profile，404 拒绝创建 | 我们的 ID 规则更明确、请求更少，无需改为全服探测 |

### 10.2 具体发现与建议（按优先级）

#### A. 槽位序号不一致（真实 UX 缺陷，优先修）

**Haruki 做法**：持久化 `display_order` 只作为排序/交换的内部键；用户看到的 `Index` 总是“同区排序后第几个”（`binding_helpers.go:26-75`、`binding_order.go:54-175`）。解绑后即使内部序号出现空洞，显示编号和选择器仍一致；另有 `绑定交换`/`交换绑定` 命令用于交换两个槽位的顺序。

**我们当前的问题**：

- 云端用 `max(slot_order) + 1` 生成新槽位，解绑不重排（`internal/store/bindings.go:98-125`）。例如依次绑定 A/B/C（1/2/3），解绑 B，再绑定 D，云端返回 A=1、C=3、D=4。
- 插件列表按同区排序后的位置展示和解析槽位（`bdon/binding_ui.py:192,224` → A=u1、C=u2、D=u3；`main.py:2760` → `u2` 选 C）；但绑定成功提示、按钮、绑定链接回执直接使用云端原始 `slotOrder`（`bdon/binding_ui.py:80,515,520,530`），会说“槽位 u4”，并生成不存在的 `切换账号 u4` 按钮。
- 文档 `docs/api.md:138`、`docs/architecture.md:65` 仍写“同服换绑保留 `bindingId`、推进 `generation`”，与当前多槽位实现不一致（见 §10.2-G）。

**建议**：

1. 确定唯一不变量：**`uN` 永远等于同区按排序键排列后的第 N 个绑定**。二选一：
   - 云端在插入/删除时事务内把 `slot_order` 重排为连续的 1..N（最简单，`slotOrder` 继续直接作为用户槽位号）；或
   - 保留稀疏 `slot_order` 作为内部排序键，同时在 API 返回 `displayIndex`（同区位置），插件和回执一律使用 `displayIndex`，不再把原始 `slot_order` 拼给用户。
2. 如希望用户调整顺序，可后续增加 `交换槽位 u1 u2`（Haruki 的 `Swap` 思路）；不增加也不影响修复一致性。
3. 补测试：绑定 3 个 → 解绑中间槽位 → 再绑定 → 列表/成功提示/绑定链接结果/按钮参数中的 `uN` 全部一致；主号递补仍按原顺序。

#### B. 绑定链接启动的防抖/限流与重复请求

**Haruki 做法**（`api/bot/pjsk/dedup.go`）：

- 每用户**所有命令共享** 3 秒冷却（从回复完成后开始计时），另有 5 分钟事件级在途去重租约；
- Redis Lua 原子地完成“限流检查 + 事件锁 + owner token”；回复完成后释放锁并建立冷却；
- 被限流的请求不会刷新事件锁；Redis 不可用时 fail-open；清理队列饱和时做一次 owner 校验兜底；
- 认证侧每 `bot_id` 每分钟 10 次限流，并可在登录失败过多时封禁来源 IP（`api/bot/auth/session_v3.go`、`docs/build-policy.cn.md`）。

**我们当前的问题**：

- `POST /v1/binding-links` 没有每发送者冷却或复用（§9 中记为第 6 项）；每次调用都会请求 StarMoe 并为该发送者替换已有 pending 票据（`BeginBindingLink` 也覆盖旧 ticket），用户连续发送「绑定 MoeNotes」会浪费上游调用并让旧链接失效。
- 插件只有 `查资料`/`名片原图` 的按用户冷却（`main.py:3592,4286`，默认 10 秒）；没有事件级去重，也没有绑定链接/组卡等重命令的通用冷却。
- 云端组卡队列只有全局容量限制，没有单发送者并发/排队上限；重复 OneBot 事件或连续点击可能重复入队。

**建议**：

1. **云端**：对 `POST /v1/binding-links` 增加按 `(platform, sender)` 的最小发起间隔（例如 30 秒），间隔内返回 `429 binding_link_rate_limited` + `Retry-After`，且**拒绝时不替换现有有效票据**。注意云端只保存票据摘要和完成回执，不保存票据/确认码原文，因此不能从数据库“重发同一确认码”；想要“重发当前链接”应放在插件侧内存任务，或重新向 StarMoe 申请（受冷却约束）。
2. **插件**：同一发送者已有进行中的配对任务时，重复触发直接重发当前提示（链接仍在内存任务/提示中）而不是再次调云端；为配对、组卡等重命令增加事件/发送者级冷却，失败时 fail-open；保留现有 6→15 秒状态轮询退避和 singleflight。
3. **云端组卡**：增加单发送者运行中/排队任务上限（SQLite 计数即可，单实例不需要 Redis），满时返回 `429` 或队列满语义。
4. 只有在多个 AstrBot 实例会同时消费同一群消息时，才需要 Haruki 那套多 Bot 响应选举；当前单实例架构不必上。

#### C. 绑定相关错误文案、参数回显与日志边界

**Haruki 做法**：用户文案统一放 `internal/i18n`；错误统一类型化 `usererror`；默认不回显用户输入（查询词、参数值、解析出的 ID 等只出现在 `_no_echo` 变体，只有客户端显式 `enableParamEcho=true` 才回显）；错误回复前过滤非目录行和敏感 URL，并有绑定/别名 golden 回复测试（`docs/i18n.md`、`api/bot/pjsk/error_reply.go`、`api/bot/pjsk/dedup.go` 相关测试）。

**我们当前的问题**：

- 云端 `writeError` 会把上游 `upstream.Error.Message` 原样返回给调用方（`internal/httpapi/errors.go`）；插件部分分支又把 `exc` 拼进用户回复（`main.py:2588-2603`）。上游/内部错误文本可能直接出现在聊天中，也不利于稳定文案。
- 绑定相关提示分散在插件多个分支，已有测试覆盖主要路径，但缺少对完整回复文本的 golden 级约束；上一轮已修过 `profile_not_found` 与验证码错误文案，仍需防止漂移。

**建议**：

1. 绑定相关失败按机器码映射固定安全文案（例如 `binding_links_disabled` / `binding_link_rate_limited` / `proof_required` / `owner_verifier_unavailable`），上游原因只写结构化日志（`request_id` + 元数据，不带票据/确认码）。
2. 任何错误分支都不回显票据、确认码、原始聊天发送者 ID；资料 ID 可显示但要校验格式后再拼；`format_binding_results` 继续只接受白名单状态和合法区服/资料 ID。
3. 为绑定/解绑/切换主号/绑定链接结果加 golden 回复快照测试（覆盖 `imported`/`bound`/`limit`/`profile_not_found`/`denied` 和 slot 号）。

#### D. 绑定列表逐槽位探测存档状态的请求放大

**Haruki 做法**：`List` 只读本地 `user_bindings` / `user_default_bindings` 的元数据（包括持久化 `verified`、可见性、默认标记），列表请求本身不访问 Toolbox/上游。

**我们当前的问题**：插件在私聊 `绑定列表` / 绑定成功 / 无参数 `绑定` 时调用 `_binding_save_states`，对每个槽位发 `GET /v1/bindings/{id}/save-access`（并发上限 4，`main.py:2647-2715`）；每个请求都会触发一次 StarMoe `verify-owner`。满槽位（4 区 × 5 = 20 个）时一次列表展示会产生最多 20 次核验请求，可能被上游限流，也拖慢面板。

**建议**：

- 展示层允许短期缓存每个槽位的存档状态标签（例如插件内存 TTL 60–120 秒，绑定/解绑/主号切换时失效）；真正的私有数据访问仍必须实时 `verify-owner`，**不要缓存 proof 或跳过 live 校验**。
- 或提供一个批量只读探测接口，但云端仍逐个实时核验，收益有限；优先在插件侧降低重复探测。
- 已有并发上限与 `SAVE_STATE_UNAVAILABLE`/错误降级文案保留。

#### E. 自定义 MoeNotes 地址与绑定链接校验不一致

云端 `POST /v1/binding-links` 的 `OPEN_PLATFORM_INVITE` 允许任意满足条件的 HTTPS 基础地址（默认 `https://bdon.moe/account`，无查询串/片段，见 `internal/service/binding_links.go:50-58`），配置层还会把旧模板 `/open-platform` 归一化到 `/account`。但插件 `validate_binding_link` 把链接硬编码为 `https://bdon.moe/account?invite=...#bind=...`（`bdon/cloud.py:84-101`），同时插件配置又有 `invite_base`。

**影响**：只要部署方把 MoeNotes 账号页换到自定义域名（或本地自托管/测试环境），云端生成的合法链接会被插件判为 `protocol` 错误，用户只看到“一次性配对服务暂不可用”。

**建议**：由插件配置/云端的 invite 基础地址构造校验规则（校验 `https`、无凭据、无查询串/片段、路径匹配），仍严格校验 `#bind=<43 位 ticket>` 与响应中 `ticket` 完全一致；补自定义域名与非法链接的测试。

#### F. `解绑存档 <资料ID>` 跨区歧义会误删多个绑定

Haruki 的 `selectBindingByUID` 在命中多个绑定时返回歧义错误，要求调用方提供区服限定。我们的插件对 `切换账号 <资料ID>` 已经做了跨区歧义提示与区服按钮（`main.py:3091-3111`），但 `解绑存档 <资料ID>` 直接收集所有 `profileId` 相等的行并逐个删除（`main.py` 的 `_handle_unbind`，约 3230-3280），没有区服前缀时不询问。由于日服 ID 是任意正整数，同一个 11 位数字（如 `2` 开头）可以同时是合法 tw ID 和合法 jp ID；用户可能一次删掉两个区服的绑定及其存档快照。

**建议**：与 `切换账号` 保持一致：若匹配多个区服，先返回区服列表/按钮或要求加 `X 解绑存档 <ID>`；只有 `解绑存档 全部` 才执行跨区批量删除；补测试。

#### G. 绑定相关文档过期，需要同步修正

当前实现已经是“同区多槽位”：

- `POST /v1/bindings` 对同一 `(platform, user, region, profileId)` 是幂等元数据更新，**不推进 `generation`**；
- 不同 `profileId` 会新建槽位/新 `binding.id`（`generation=1`），旧槽位及其快照保持，直到用户显式解绑；
- 解绑旧槽位后重新绑定同资料 ID 才会得到新行并需要重新导入存档（`TestRebindingRequiresFreshSave` 已覆盖）。

但 `docs/api.md:138` 与 `docs/architecture.md:65` 仍写“同服换绑保留 `bindingId`、推进 `generation`、不继承旧存档”，容易让调用方误以为 `POST /v1/bindings` 可以替换已有槽位的 profile。建议更新为：

- 同区同 `profileId`：幂等刷新公开元数据，保留 `bindingId`/`generation`/存档；
- 同区不同 `profileId`：新增槽位（受 `MAX_BINDINGS_PER_REGION` 限制），不会替换旧槽位；
- 换绑需要先 `DELETE /v1/bindings/{bindingId}` 再 `POST /v1/bindings`，新行不复用旧快照；
- 同时明确 `slotOrder` 与用户槽位 `uN` 的关系（修完 §10.2-A 后应保持一致）。

#### H. 可选：槽位交换命令

如果用户需要把某个账号固定为 `u1`/排在前面，可借鉴 Haruki 的 `Swap` 增加 `交换槽位 u1 u2`；需要云端提供更新排序的接口（或插件通过现有接口无法原子交换，建议云端新增事务接口）。这不是当前一致性问题修复的前置条件，优先级低于 A。

#### I. 不建议照搬的部分

- **持久化 `verified` 标志**：Haruki 用它做快速验证缓存；我们的存档访问必须实时核验授权/生命周期，持久化状态会破坏撤销语义。
- **`@qq` 查询他人绑定与分项可见性**：我们当前绑定是发送者私有模型，没有这个暴露面；引入前必须先设计可见性默认值、拒绝文案和测试（Haruki 的 `visibility.go`/`profile_settings.go` 可作参考，但不要只抄开关不抄检查点）。
- **内部 6 位用户 ID / `game_accounts` 拆表**：当前单表 + 生成号已满足单 Bot 场景；除非未来需要跨平台身份合并或跨用户共享游戏账号资料。
- **封禁账号绑定阈值、groupguard 批量检查、Noise/构建许可**：依赖 Haruki 的 Toolbox 账号体系和多 Bot 生态，当前不需要。

### 10.3 后续测试清单（修复时补）

- [x] store：3 槽位 → 解绑中间 → 再绑定，`slotOrder`/显示序号连续且主号递补正确；
- [x] 插件：绑定列表、绑定成功提示、绑定链接结果、快捷按钮中的 `uN` 与 `uN` 解析一致；
- [x] 插件：绑定链接自定义 `OPEN_PLATFORM_INVITE` 基础地址可接受，非法 host/query/fragment 仍拒绝；
- [x] 插件：`解绑存档 <资料ID>` 跨区命中时提示区服，不静默删除多个；
- [x] 云端：绑定链接启动冷却返回 `429` + `Retry-After` 且不破坏现有 pending 票据；
- [x] 云端/插件：绑定相关错误不再透传上游任意文本，不出现票据/确认码；
- [x] 可选：绑定列表存档状态探测的短期缓存与失效。

### 10.4 本轮结论

绑定协议与权限模型保持不变；优先处理 **§10.2-A（槽位序号一致）**、**§10.2-B（绑定链接防抖/限流）**，并顺手修 **§10.2-E（自定义 invite 域名）**、**§10.2-F（解绑跨区歧义）** 和 **§10.2-G（文档过期）**。10.5 记录了实施结果。

### 10.5 实施跟进（2026-12-15）

已按 §10.3 清单落地：

- **A 槽位一致**：云端 `UpsertBinding` 插入前与 `DeleteBindingWithPromotion` 删除后在同一事务内调用 `renumberRegionBindings`，将同区 `slot_order` 重排为连续 `1..N`；主号仍按最小 `slot_order` 递补。schema v5 迁移顺带归一化旧库缺口，并为 `binding_links` 增加 `started_at`。插件无须再引入 `displayIndex`，列表、成功提示、绑定链接回执和按钮统一使用连续的 `slotOrder`/`uN`。
- **B 配对限流与重复请求**：云端新增 `BINDING_LINK_COOLDOWN`（默认 `30s`）和按 `(platform, sender)` 的进程内键控锁；间隔内返回 `429 binding_link_rate_limited` + `Retry-After`，不请求 StarMoe、不替换现有 pending 票据或完成回执。插件端同一发送者已有活跃配对任务时直接复用内存中的链接/验证码提示（含并发发起排队），429 映射为等待秒数提示。云端组卡新增单发送者 `queued`/`running` 上限 `DECK_MAX_PENDING_PER_USER`（默认 `4`），超出返回 `429 deck_user_limit` + `Retry-After`。
- **C 文案与日志边界**：云端 `/v1/binding*`、`/v1/saves*`、`/v1/inventory*`、`/v1/deck*` 的上游错误改为按状态/机器码映射的固定安全文案（原始原因不再进入响应）；插件 `_cloud_error_text` / `_profile_error_text` 不再拼接原始 `exc` 文本，并补 `binding_link_rate_limited` / `binding_links_disabled` 映射。
- **D 存档状态探测缓存**：插件 `_binding_save_states` 增加 60 秒的展示标签缓存（`UNAVAILABLE`/`ERROR` 不缓存），绑定成功、解绑成功、切换主号、绑定链接完成后失效；真实存档读取、导入与组卡仍每次实时核验。
- **E 自定义 invite 基址**：插件 `validate_binding_link` 按配置 `invite_base`（默认 `https://bdon.moe/account`）校验 `https`、host/port、路径、无凭据、无多余查询参数、精确 `#bind=<ticket>`；`CloudClient` 接收并保存该基址，主流程把配置传入。
- **F 解绑跨区歧义**：插件 `解绑存档 <资料ID>` 在未加区服前缀且命中多个区服时，返回区服/槽位提示与按钮，要求使用 `jp 解绑存档 ...` 或 `解绑存档 uN`；只有 `解绑存档 全部` 才跨区批量删除。
- **G 文档同步**：已更新 `docs/api.md`、`docs/architecture.md`、`docs/deployment.md`、`AGENTS.md`、`deploy/.env.example`，以及插件 `README.md` / `CHANGELOG.md`。
- **H 未做**：槽位交换命令（`交换槽位 u1 u2`）仍是可选项，本次未引入；封禁账号绑定阈值/`@qq` 可见性等按 §10.2-I 保持不照搬。
- **验证**：`go test ./...` 全通过；插件 `pytest tests -q` 为 `504 passed, 1 failed`，唯一失败仍是既有本地数据集缺失导致的 `test_commands.py::test_gacha_single_sync_and_chart_jacket_error_guards`（`get_dataset_force` 未触发），与本次绑定改动无关。

---

## 11. 绑定/第三方授权 UX 与 API 复查（2026-12-16）

### 11.1 关键发现

1. **插件仍在宣传已不可用的“旧版账号页授权”**：`bdon.moe/account` 的手动 `saves:read` 授权只写 `save_authorizations`，不会写 `save_link_proofs`；`verify-owner` 依赖后者，因此照旧文案操作会一直 `403 proof_required`。插件原引导、成功提示、`授权存档页` 按钮、`proof_required` 报错与帮助页都已改为只引导私聊 `绑定 MoeNotes` 一次性配对；`绑定 资料ID` 明确只保存公开书签。
2. **`verify-owner` / `save-links/status` 的配额放大**：
   - StarMoe Open Platform 默认配额为每个 Passport 开发者 `30 次/分钟`、`1000 次/天`，`save-links/status`、`saves/verify-owner` 与普通游戏查询共用这份配额。
   - 云端每个 `authorizeSave` 调用都会触发一次 `verify-owner`；旧插件一次 `查歌曲进度` 可触发 5–7 次，配对导入每个存档还会因 `importApprovedSave` 再核验 3 次；配对轮询旧节奏 5 分钟约 22 次 `status`。这会很快耗尽共享配额，并表现成 `owner_verifier_unavailable`。
   - 本轮已在 bot 侧降低放大：配对导入复用刚取得的 grant（`importApprovedSave` 不再重复 `verify-owner`）；`_get_save_summary` 用 `save_progression(autoImport=1)` 的响应构造访问凭证，缓存命中只做一次 `save-access`，缓存未命中只加一次 `progression`；去掉渲染前重复的 `save-access`，仅保留渲染后投递边界的一次复核；配对轮询改为 `4/6/10/15/20/30s` 退避；`verify-owner` 的 429 映射为 `429 owner_verifier_rate_limited` + `Retry-After`，不再伪装成 503。
   - **仍需 StarMoe 侧配合**：建议将 `save-links/status`、`saves/verify-owner`（至少前者）从游戏查询配额中豁免或提供独立配额；否则云端/插件再省请求，1000 次/天的共享额度也不足以支撑多用户。部署上也可调高 `OPEN_PLATFORM_PER_MINUTE` / `OPEN_PLATFORM_PER_DAY`。
3. **配对冷却与默认区服 UX**：云端冷却现在只在上一个票据仍为 `pending` 时生效，配对完成后可立即为另一个账号发起新配对；首次绑定且只绑定一个区服时，插件自动把该区服设为个人默认区服（Haruki 首次绑定自动设默认的等价体验）。
4. **状态文案与回执**：`存档未授权` → `存档未配对`，`已授权·待导入` → `已配对·待导入`；`bound` 回执提示稍后查询/组卡会自动重试导入，不再让用户去“绑定列表重试导入”。

### 11.2 未改 StarMoe 仓库

本轮没有修改 StarMoe / MoeNotes 仓库；配额豁免属于 StarMoe 配额契约变更（现有测试显式断言 `verify-owner` 404 扣配额），需要其维护者确认后单独改。MoeNotes 账号页仍保留面向普通第三方应用的“手动授权存档”区块；机器人用户应只走私聊一次性配对链接。
