# HotaruBot 路线图（2026-12-09）

> 输入文档：[`comparison-haruki.md`](comparison-haruki.md)、[`ranking-service.md`](ranking-service.md)、[`rendering.md`](rendering.md)、[`AGENTS.md`](../AGENTS.md)，以及盘点笔记 `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/` 下的 `current-cloud.md`、`current-plugin.md`、`haruki-cloud.md`、`lunabot.md`、`moebot-sekai.md`。
>
> 审计基线：cloud `main`（`a74c7ed`）与插件 v1.10.1 的早期工作树。§1 保留当时的评分和实测；当前验收以 §2.3 的落地记录为准，不代表已发布或部署。
>
> **落地状态（2026-12-09）**：Now 的 N-01..N-09 已落地；Next 的 X-01..X-09 已实现并通过
> 本地验证。Staging 与真实上游、WASM、t2i 的联调仍待验证，见 §2.3 阶段出口。
>
> **后续优化（已本地验收）**：见[架构、绑定与绘图审计](architecture-audit.md)与
> [O-01–O-05 实施及验收记录](superpowers/plans/2026-12-09-architecture-optimization.md)。保留自建
> `moenotes-api`，不关停网关、不切换部署模式；原有 staging 门禁仍未通过。
>
> 标注约定：**【事实】** = 本次读到代码/文档或实际运行；**【推断】** = 由代码与运行形态推断，未实测；**【建议】** = 面向维护者的落地建议。工作量单位是**人日**，估算假设 1 名熟悉本仓库的开发者，不含等待活动周期、产品决策与美术时间；这是【推断】，不是实测。
>
> 安全声明：本文不出现任何密钥值，只写环境变量名；不描述原始存档落盘或写日志的路径，因为现有实现明确避免这两件事（`internal/service/save.go:168-184`、`internal/secret/secret.go:69-87`）。

---

## 1. 现状评分（历史审计基线）

### 1.1 评分口径

分数是 **1–5 的工程判断**，不是压测或基准测试结果。5 = 生产就绪且有证据；4 = 结构成熟、有已知缺口；3 = 可用但关键链路不完整；2 = 能跑但成本/正确性有明显问题；1 = 缺失。评分只用于排优先级，不作为对外承诺。

### 1.2 评分表

| 维度 | 分数 | 判断 | 主要依据 |
|---|---|---|---|
| 架构 | **4 / 5** | 分层、缓存、队列、熔断都已成型，降级语义清楚；扣分在单实例假设。客户端限速已在 Now 阶段补上（§2.5 N-02）。 | L1 LRU + L2 SQLite + singleflight（`internal/cache/cache.go:88-145`）；有界组卡队列（`internal/service/deck.go:88-102`）；熔断与回退（`internal/upstream/circuit.go:8-11`、`internal/upstream/router.go:104-127`）；`Gateway`/`OpenPlatform` 构造时 limiter 传 `0`（`internal/upstream/gateway.go:18`、`internal/upstream/openplatform.go:18`）；单实例说明见 `docs/architecture.md:150`。 |
| 功能 | **3 / 5** | 查询主干齐，真正的差距在数据链路：榜线只有快照、无历史/预测/订阅；绑定每个区服一条，缺列表/切换 UI。 | 29 个指令 kind、195 个触发词（Now 阶段后；`comparison-haruki.md` §1.1 记的是 27/181 的审计基线）；矩阵 11 条完全一致、8 条被标为需别名（其中 `活动`/`榜线` 已有，`个人信息`/`打歌进度`/`卡牌列表`/`查bpm` 已落地，实际剩余别名缺口 3 条：`sk线`/`挑战组卡`/`长草组卡`）、52 条需新实现、39 条不适用（§4.8）；榜线 `GET /v1/event/{region}/{eventID}/ranking` 只透传当前快照，TTL 30 秒（`docs/api.md:59-62`、`internal/config/config.go:81`）；SQLite 只有四张表（`internal/store/store.go:92-138`）；`README.md:153` 把历史榜线、`:154` 把订阅推送/管理后台/压测列为未完成。 |
| 绘图 | **2 / 5** | 能出图、模板多、测试在涨，但每页背 1.55 MB 字体、插件侧无结果缓存。Now 阶段已修掉图标重复、列表无上限与事件循环阻塞（见 §2.5）。 | 22 个模板、144 个插件测试；`res/noto-subset.b64.txt` 1,553,080 B，每页注入；`LIST_ITEM_LIMIT = 40` 已加（原先 2000 项 → 70.3 MiB HTML）；20 卡页 762 KiB → 128 KiB（`rendering.md` §0、§3、§2.5）。 |
| 运维 | **2.5 / 5** | 探针、状态、compose、CI 都有；缺指标导出、告警、压测，备份仍是手工步骤。 | `GET /healthz`、`GET /readyz`（`internal/httpapi/handlers.go:15-26`）；`/v1/status` 暴露缓存/队列/上游计数（`internal/service/service.go:102-115`）；compose 有 `moenotes-api`/`cloud`/`haneoka-worker`（`deploy/docker-compose.yml:6,21,48`）；CI 两个 job（`.github/workflows/ci.yml:11-38`）；备份清单在 `docs/deployment.md:204-209`；本次未发现 Prometheus 导出或告警配置。 |
| 兼容 | **3 / 5** | 11 条 Haruki 指令完全一致；Now 阶段补齐了别名、榜线参数与每指令 help，剩余差距是事件选择器与输出形态（图）。 | `comparison-haruki.md` §4.8、§5.3；插件已有 `REGIONS`/`REGION_ALIASES` 与 `cn/tw/hk` 脚本差异（`bdon/constants.py:101-160`）；P0 差距清单见 §6.1。 |

### 1.3 一句话判断

**主干可用、边界清晰；体验瓶颈已经从“查得到”转为“查得全、画得省、看得见”——Now 阶段应先修正确性与快赢，不要先堆榜线预测。**

### 1.4 本次基线（实际运行）

2026-12-09 在本机实际执行：

| 命令 | 结果 |
|---|---|
| `D:/Users/桌面/mzkbot/HotaruBot/.toolchain/go/bin/go.exe test ./...` | 通过：`internal/cache`、`internal/httpapi`、`internal/secret`、`internal/service`、`internal/store`、`internal/upstream` 均为 `ok`（部分为 `cached`）；`cmd/ournotes-cloud`、`internal/bootstrap`、`internal/config`、`internal/model` 无测试文件。 |
| `cd D:/Users/桌面/mzkbot/HotaruBot/worker && node --test "test/*.test.mjs"` | `tests 24`、`pass 24`、`fail 0`。 |
| `cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon && python -m pytest tests -q -p no:cacheprovider` | `90 passed in 4.66s`。 |

> 未运行：`go test -race`（本机 Windows 无 cgo，见 `AGENTS.md` §7.1）、真实 t2i 端到端渲染、压测、`bash scripts/check.sh` 全量脚本。上述结果不替代这些检查。

---

## 2. 路线图总览

### 2.1 阶段定义

| 阶段 | 时间盒 | 主题 | 进入条件 | 退出条件 |
|---|---|---|---|---|
| **Now** | 0–30 天 | 修正确性、补 Haruki 别名、渲染快赢 | 当前工作树测试全绿 | §2.2 阶段出口全部满足 |
| **Next** | 30–90 天 | 榜线历史链路、渲染缓存、可观测性 | Now 出口；D-01 选型确认 | §2.3 阶段出口全部满足 |
| **Later** | 90–180 天 | 预测/订阅/绑定列表/规模化，按门禁推进 | Next 出口；对应门禁通过 | 每项有明确的 go/no-go 记录 |

**总原则**：每阶段只开一条新数据链路。榜线历史没跑通之前，不做预测；预测没有回测之前，不做订阅；没有指标之前，不做多实例。下表的“目标与交付物”列同时写明目标（为什么做）与交付物（做什么）。

**优先级**：按阶段递减——Now = P0（不做会继续产生错误或成本）；Next = P1（决定体验上限）；Later = P2（门禁驱动，未触发就顺延）。同一阶段内按表中顺序执行。

> 两份输入文档的 P0/P1/P2 口径不同：`comparison-haruki.md` 的 P0 是 1–3 天快赢，`ranking-service.md` 的 P0 是 10–14 人日的数据链路。本路线图以阶段为准，不直接复用它们的编号。

### 2.2 Now（0–30 天）

目标：不改数据模型，先把“错、慢、不兼容”修掉。所有事项都能在现有仓库内完成；插件改动在插件仓库单独提交，不进入 cloud 仓库提交。

| ID | 事项 | 目标与交付物 | 依赖 | 主要风险 | 验收标准 | 工作量 |
|---|---|---|---|---|---|---|
| **N-01** | 榜线缓存键规范化 | 在 `internal/service/query.go:145` 的 `cache.Key` 之前对 `ranks` 排序；新增测试证明 `[10,1,100]` 与 `[1,10,100]` 共用一次上游调用。 | 无 | 排序改变传给上游的参数顺序；需确认上游按 rank 升序返回或由插件自行排序，用假 Provider/真实响应验证。 | `go test ./internal/service` 新增用例通过；同一组名次两种顺序的 fake upstream 调用计数为 1。 | 0.5 人日 |
| **N-02** | 上游客户端限速 | 新增 `UPSTREAM_RPS` 配置并接到 `NewGateway`/`NewOpenPlatform`（当前两处都传 `0`，见 `internal/upstream/gateway.go:18`、`internal/upstream/openplatform.go:18`）；同步 `deploy/.env.example`、`docs/deployment.md`。 | 无 | 限速过低拉长延迟；开放平台配额未知；需要按上游分别调参。 | 配置后 limiter 非 nil；假上游观测到请求间隔不小于 `1/UPSTREAM_RPS`；429 率在 X-08 压测中复核（N-02 先做单测与短时手工验证）。 | 1–1.5 人日 |
| **N-03** | Haruki 别名第一批 | 在 `bdon/constants.py` 定义 `HARUKI_ALIASES` 后执行 `COMMAND_ALIASES.update(HARUKI_ALIASES)`（或直接把新词并入 `COMMAND_ALIASES`）；`main.py:182-204` 的 `_build_command_pattern()` 只拼接 `COMMAND_ALIASES`/`ART_COMMANDS`/`SYNC_COMMANDS`，必须在模块级 `COMMAND_RE` 构建前完成合并。词条：`个人信息`、`打歌进度`、`卡牌列表`、`sk线`，以及 `挑战组卡`/`长草组卡`（后者依赖 N-06）；同步 `KIND_LABELS`/`KIND_COMMANDS`。 | N-06（仅组卡两条） | 裸 `sk` 不加；英文裸词可能误吞聊天；别名与现有触发词冲突；独立字典未合并进 `COMMAND_ALIASES` 时 `COMMAND_RE` 不会匹配。 | 合并后每个别名都能被 `COMMAND_RE` 匹配；任意触发词只归属一个 kind；`查榜`/`榜线`/`sk线` 路由正确；新增测试通过。 | 1–1.5 人日 |
| **N-04** | 榜线参数与默认档 | 新增 `bdon/params.py` 的 `parse_rank_spec()`，支持 `1,10,100`、`1-10`、`1k`、`1w`、`#1`；默认档位对齐 Haruki 常用档；后端仍最多 100 个。 | 无 | `1k`/`1w` 的语义需产品确认；非法输入要明确报错；后端上限不能放宽。 | `parse_rank_spec("1-10,20,1k")` 返回排序去重结果；超过 100 个被拒绝；默认档位在帮助与测试中一致。 | 1.5–2 人日 |
| **N-05** | 难度/区服语义纠错 | `ma`/`apd` 显式标记为 `unsupported` 并返回“邦多利只有 EZ/NM/HD/EX”；修复跨区服查资料/打歌进度时脚本被强制为简体的行为（`main.py` 现有分支，见 `current-plugin.md` §6.2 第 6 条）。 | 无 | 行为变更影响老用户；需要帮助文案说明。 | `查谱面 ... ma` 返回友好错误而非落到 EX；显式区服前缀优先，推断区服使用该区服脚本；回归测试通过。 | 1 人日 |
| **N-06** | 组卡变体 `挑战组卡`/`长草组卡` | 在 `bdon/deck.py` 增加 `DECK_VARIANTS`：`deck_challenge` 默认 `goal.kind=challenge`，`deck_power` 默认 `goal.kind=power`；在 `main.py` 分发中新增分支；worker 已支持这两个 goal（`worker/README.md:46-50`、`worker/src/adapter.mjs:73-80`）。 | worker 可用；`bdon/deck.py` 现有 goal 词表（`bdon/deck.py:25-66`） | `power` 不需要 `songId`（`worker/README.md:46`、`worker/src/adapter.mjs:470`、`bdon/deck.py:639`）；`challenge` 的 `challengeMusicId` 不写时可按活动 + 歌曲自动解析（`worker/README.md:54-55`、`bdon/deck.py:325-346`）。真正要处理的是：`挑战组卡` 既无歌曲又无唯一挑战曲时提示指定，`长草组卡` 无歌曲时不能误报“请提供歌曲”。 | `长草组卡` 无歌曲也能提交并得到 `goal.kind=power`；`挑战组卡` 带歌曲（或活动仅一首挑战曲）时能自动解析挑战曲，缺参时才提示；测试通过。 | 2 人日 |
| **N-07** | 渲染快赢 Q1/Q2/Q3/Q5/Q6 | 图标 data URI 去重并改 CSS class；列表硬上限 40 条 + “结果过多”提示；`PageRenderer.html()` 与 `build_sheet()` 改 `asyncio.to_thread`；字体缺失打 WARN；超时也走一次回退。Q4（R-07/R-10/R-11）已在 `rendering.md` §8 落地，不重复做。 | 无 | 模板改动可能造成视觉回归；列表上限改变 UX；Jinja 环境跨线程复用需验证，必要时每线程独立环境。 | `rendering.md` §6 的 A1 ≤2.0 MiB、A2 ≤40 条、A3 ≤150 KiB、A4 图标唯一、A5 同步阻塞 ≤5 ms、A7 超时回退 1 次、A8 字体缺失有 1 条 WARN；新增测试通过。 | 3 人日 |
| **N-08** | 每指令 help + 帮助图兼容组 | 新增 `HELP_TEXT`（`bdon/help.py` 或 `bdon/constants.py`），覆盖全部 27 个 kind；`KIND_COMMANDS` 只有 22 个键，`bind_save`/`unbind_save`/`gacha_sim`/`gacha_reset`/`jacket` 需要单独映射或豁免清单。在 `main.py` 解析出 kind 后拦截 `help`/`-h`/`-help`；`bdon/templates/help.html` 增加“Haruki 兼容写法”组。 | N-03 | 帮助文案与指令表双份真相；27 个 kind 与 22 个 `KIND_COMMANDS` 键口径不一致。 | 27 个 kind 全部有 help 或明确豁免；22 个 `KIND_COMMANDS` 键全部有 help；帮助图列出新增别名；`查卡 help` 返回文本而非图片；测试通过。 | 2 人日 |
| **N-09** | 回归固化与文档 | 补 N-01..N-08 的测试；跑 `bash scripts/check.sh` 与插件 pytest；更新 `README.md`、插件 `CHANGELOG.md`、`docs/api.md`/`docs/architecture.md` 中受影响的部分。 | N-01..N-08 | 跨仓库测试耦合；插件没有 CI。 | `bash scripts/check.sh` 输出 `all checks passed`；插件 `pytest` 不少于 89 项且全绿（含新增）；文档引用路径存在；无新增密钥值。 | 2 人日 |

### 2.5 Now 阶段落地记录（2026-12-09）

N-01..N-09 已全部完成；下表只记实际结果与证据，细节见各仓库 diff。

| ID | 结果 | 证据 |
|---|---|---|
| **N-01** | 完成 | `internal/service/query.go` 的 `canonicalRanks()`：排序去重且不改调用方切片；`TestEventRankingCanonicalizesRanks` 证明 `[10,1,100]` / `[1,10,100]` / `[100,1,1,10]` 只打一次上游 |
| **N-02** | 完成 | `UPSTREAM_RPS` + `GATEWAY_RPS` / `OPEN_PLATFORM_RPS`（留空继承、显式 `0` 关闭，非数字/负值启动即报错）；`internal/upstream` 新增 limiter 非 nil、请求间隔、ctx 取消三组测试；`internal/config` 新增 4 个用例；`deploy/.env.example`、`docs/deployment.md`、`docs/architecture.md` 已同步 |
| **N-03** | 完成 | `sk线`/`sk線` → `ranking`；`挑战组卡`/`长草组卡`（含繁体、`deck-challenge`/`deck-power`）→ 新 kind。触发词 181 → 195，kind 27 → 29；裸 `sk` 仍不注册 |
| **N-04** | 完成 | `bdon/params.py` 的 `parse_rank_spec()`：`1,10,100` / `1-10` / `1k` / `1w` / `#1` 混用、空格分隔、排序去重、上限 100；`查榜` 默认改用 Haruki 34 档，文本输出不再截断到 20 条 |
| **N-05** | 完成 | `ma`/`master`/`apd`/`append` → `unsupported`，`查谱面` 与组卡参数都返回“邦多利只有 EZ / NM / HD / EX”；跨区服推断改用该区服自己的脚本 |
| **N-06** | 完成 | `bdon/deck.py` 的 `DECK_VARIANTS`：`长草组卡` 无歌曲也能提交（`goal.kind=power`、`songId=0`，worker 对 power 不要求 songId）；`挑战组卡` 本期唯一挑战曲自动选中，多首才提示 |
| **N-07** | 完成 | Q1 图标改 CSS class + WebP（20 卡页 ≈762 KiB → **128 KiB**，A3/A4 达标）；Q2 列表硬上限 40 + “结果过多”提示（A1/A2）；Q3 Jinja 与 `build_sheet` 改 `asyncio.to_thread`（A5）；Q5 字体缺失 WARN（A8）；Q6 超时也走一次回退（A7） |
| **N-08** | 完成 | `bdon/help.py`：`<指令> help` / `-h` / `--help` / `?` 返回纯文本，29 个 kind 全覆盖；`help.html` 增加“Haruki 兼容写法”分组与“不适用玩法”说明 |
| **N-09** | 完成 | `bash scripts/check.sh` → `all checks passed`（Go fmt/vet/test + worker 24 项）；插件 `pytest` **144 passed**（原 90）；`README.md` / `CHANGELOG.md` / `metadata.yaml` / 两份 `AGENTS.md` / `docs/api.md` / `docs/architecture.md` / `docs/deployment.md` 已同步 |

Now 验收不包含榜线历史、事件选择器、渲染缓存和指标；这些交付物与本地验证见 §2.3。

**Now 阶段出口（30 天检查表）**：

- [x] N-01..N-09 全部完成（见 §2.5）。
- [x] `bash scripts/check.sh` 输出 `all checks passed`；插件 `python -m pytest tests -q -p no:cacheprovider` 144 passed。
- [x] 榜线同一组名次不同顺序只打一次上游（`TestEventRankingCanonicalizesRanks`）。
- [x] 列表页条目 ≤40；20 卡列表 HTML 128 KiB（≤150 KiB）；最坏请求体（含 1.5 MB 字体）< 2.0 MiB。
- [x] 8 条 Haruki 清单全部落地（含 `sk线` / `挑战组卡` / `长草组卡`）；`ma`/`apd` 有明确不支持提示。
- [x] 文档已更新；没有新增密钥、存档明文或真实账号。

### 2.3 Next（30–90 天）

目标：打通“榜线历史”这条新数据链路，并把渲染缓存、指标、压测补上。这是“像不像 Haruki”的关键阶段。

| ID | 事项 | 目标与交付物 | 依赖 | 主要风险 | 验收标准 | 工作量 |
|---|---|---|---|---|---|---|
| **X-01** | 榜线服务 P0 核心（独立 `cmd/moenotes-ranking`，**已完成 2026-12-09**） | 按 `ranking-service.md` §8.1 的 P0-1..P0-3 落地：`ranking_events`/`ranking_tiers`/`ranking_samples`/`ranking_sampler_state`/`ranking_poll_log` + 迁移 + 采样器 + `line`/`history`/`events`/`health` API；复用 `internal/upstream`、`internal/model`；独立 SQLite `ranking.db`。 | D-01 选型；gateway 凭据；`moenotes-api` 可用 | 上游不接受多档位、`point` 类型异常、采样挤占查询预算、SQLite 写放大（`ranking-service.md` §8.4 R1/R2/R3/R7）。 | §8.1 中采样/存储/查询部分的验收：3 次轮询写 2 条 change + 1 条 heartbeat；`missing` 不返回邻居点数；`poll_log` 能标出人为断档；新增包测试通过。 | 6–8 人日 |
| **X-02** | cloud 代理 `/v1/ranking/*`（**已完成 2026-12-09**） | 新增 ranking 客户端、`RANKING_BASE`/`RANKING_API_KEY` 等配置（`ranking-service.md` §6.1）、路由、缓存键、错误映射与轻量熔断；`RANKING_BASE` 为空时 503 `ranking_disabled`；旧 `/v1/event/.../ranking` 保持不变。 | X-01 | 超时被错误映射成 502（需显式 504）；鉴权与缓存键排序；新旧端点语义混淆。 | 404/429/503/504 映射符合 §6.1；`RANKING_BASE` 空时 503；旧端点行为不变；`docs/api.md` 已更新；测试通过。 | 2–3 人日 |
| **X-03** | 插件榜线文本输出（**已完成 2026-12-09**） | `bdon/cloud.py` 增加 ranking 客户端；`查线`/`榜线历史` 文本输出；ranking 502/503/504 时回退旧 `/v1/event/.../ranking`，400/404 不回退；cloud 不自己回退。 | X-02 | 指令冲突；回退循环；旧端点也失败时的错误文案。 | §8.1 插件验收：新端点失败回退旧端点仍能出文本；旧端点也失败给明确错误；`COMMAND_RE` 不抢词。 | 1–2 人日 |
| **X-04** | 榜线图 `ranking.html`（**已完成 2026-12-09**） | 新增 `bdon/templates/ranking.html`；图优先、文本兜底；默认隐藏玩家名；显示档位/点数/与上一档差值/采样时间。 | X-03；N-07 | 页面高度与数据量；字体成本；默认隐藏名字与现有用户习惯冲突。 | 图能出且文本兜底；默认不显示玩家名；`rendering.md` A1/A2 仍满足；测试通过。 | 2 人日 |
| **X-05** | 活动日历与导入（**已完成 2026-12-09**） | 插件管理员命令 → cloud → ranking `events/import`；`ranking_enabled` 映射；无日期活动不导入；时间统一 Unix 秒。 | X-01/X-02 | 时区/活动时间错误；`_isRankingDisabled` 漏判（`ranking-service.md` §8.4 R4/R5）。 | 活动列表可查；无日期活动被跳过；`rankingEnabled=false` 不被采样；测试通过。 | 2–3 人日 |
| **X-06** | 兼容行为第二批（**已完成 2026-12-09**） | 事件选择器 `当期/上期/下期/-1/+1`；确认 `查bpm` 别名（`活动` 已是现有触发词，补选择器即可）；统一“图优先、文本兜底”的输出规则；把新增行为写进帮助。 | N-03/N-04；X-05 | 选择器歧义；活动日历缺失时无法解析；别名指向不存在的能力。 | 选择器能解析到 event ID；非法输入友好报错；8 条清单全部有结论（`活动`/`榜线` 已有；6 条实际缺口均有落地或明确不做结论）；`sk线` 已落地；帮助与 README 同步。 | 2–3 人日 |
| **X-07** | 渲染中期：缓存/模板（**已完成 2026-12-09**） | 插件内渲染结果 LRU：键 = `template + 规范化 context + masterdata_version + 资源/字体版本`；TTL 按页面类型（静态页长、详情页随 masterdata 失效、榜线 30–60 秒）；字体子集按区服重建；PNG → WebP q90；统一两套后端的截图选项；补 R-14 测试。 | N-07；masterdata 版本号 | 缓存陈旧；内存占用；字体子集缺字；两套后端行为分叉。 | 静态页第二次请求 0 次 t2i 调用（A6）；`rendering.md` A10 测试数 ≥15；masterdata 版本变化后详情页缓存失效；WebP 输出可被下游解码。 | 6–8 人日 |
| **X-08** | 可观测性与容量（**已本地验收 2026-12-09**） | 新增指标导出（Prometheus 文本格式，路径在实现前定稿）；覆盖缓存命中/未命中、上游请求/错误/回退/熔断、组卡队列深度/失败、ranking 采样延迟/缺口、渲染失败（插件侧）；配置 §6.3 的告警，首批至少 3 条；写压测脚本并出报告。 | X-01/X-02 | 指标基数爆炸；告警噪音；压测环境与生产不一致。 | `/v1/status` 之外有可抓取指标；首批 3 条告警能触发；压测报告含 p50/p95/p99、错误率、429 率、队列深度；2× 预期峰值下无雪崩。 | 4–5 人日 |
| **X-09** | CI 与测试补强（**已本地验收 2026-12-09**） | 补 ranking 失败轮询/缺口、限速截止时间、`:memory:` 和干净检出的渲染体积预算回归；保留排序去重、采样与心跳测试；提供本地契约脚本及固定审阅提交的手动工作流。 | X-01..X-08 | 跨仓库用例必须离线、仅检出可信插件版本；测试运行时间变长。 | 本地 Go race、Node 22、插件 pytest 和实际 loopback HTTP 契约通过；远端工作流另验。 | 2–3 人日 |

> X-01..X-03 加 X-09 中的 P0 测试合计约 10–14 人日，与 `ranking-service.md` §8.1 的 P0 估算一致；X-04..X-08 属于 P1/运维增强，不计入这个数。

**X-01 落地记录（2026-12-09）**：P0-1..P0-3 的服务端部分完成。

- 代码：`cmd/moenotes-ranking` + `internal/ranking`（`store.go`、`config.go`、`sampler.go`、
  `api.go`、`parse.go`、`maintenance.go`）。
- 存储：5 张 P0 表（`ranking_events`/`ranking_tiers`/`ranking_samples`/`ranking_sampler_state`/
  `ranking_poll_log`）+ `schema_migrations`；独立 `ranking.db`，写池 1 条、读池 4 条。
- 采样：固定 34 档、`RANKING_MAX_RPS=0.25` 令牌桶、可重试错误退避、只写变化 + 30 分钟心跳、
  每次 poll 写 `ranking_poll_log`；手动 `start`/`stop` 走 `next_due_at`。
- API：`GET /v1/events/{region}`、`.../line`、`.../history`、`/v1/health`；管理
  `POST /v1/admin/events/import`、`PUT /v1/admin/tiers/{region}`、
  `POST /v1/admin/sampling/{region}/{eventID}`；Bearer 鉴权与统一错误格式。
- 验收：`TestSampleEventWritesChangeAndHeartbeat`（3 次轮询 → 2 change + 1 heartbeat）、
  `TestLineMissingDoesNotBorrowNeighbour`、`TestHistoryGapsFromPollLog`、
  `TestHistoryWithoutPollLogMarksGapsUnavailable`、`TestAdminSampling` 等通过；
  `go test ./internal/ranking` 与全量 `go test ./...` 通过。
- 未做：插件文本输出（X-03）、`/metrics`（X-08）、预测/订阅/回测（P1/P2）。
  配置模板在 `deploy/ranking.env.example`，运行说明在 `docs/deployment.md` §9。

**X-02 落地记录（2026-12-09）**：cloud 代理完成。

- 配置：`RANKING_BASE` / `RANKING_API_KEY` / `RANKING_ADMIN_KEY` /
  `RANKING_CLIENT_TIMEOUT` / `RANKING_CACHE_TTL_{LINE,HISTORY,PREDICT,EVENTS}`；
  `RANKING_BASE` 为空即关闭功能。
- 客户端：`internal/rankingclient`（Bearer、超时→504 `ranking_timeout`、
  503 `database_unavailable`→`ranking_unavailable`、连续 3 次失败冷却 30 秒）。
- 路由：`GET /v1/ranking/events/{region}`、`.../line`、`.../history`、
  `POST /v1/ranking/events/sync`；`RANKING_BASE` 空→503 `ranking_disabled`；
  旧 `/v1/event/.../ranking` 行为不变。
- 缓存：`ranking:events|line|history:...`，`ranks` 排序去重；TTL 10s/60s/300s。
- 验收：client/service/httpapi 测试覆盖 404/429/503/504 映射、熔断、缓存键、
  disabled 与 sync 使用 admin key；真实端到端 smoke（cloud → ranking → 读回）通过。
- 未做：预测/订阅代理（P1）、compose 服务、插件指令（X-03）。

**X-03 落地记录（2026-12-09）**：插件文本输出完成（插件仓库 v1.11.0）。

- `bdon/cloud.py`：`ranking_line` / `ranking_history` 调用 cloud `/v1/ranking/*`。
- `查榜`/`查线`：优先当前线（点数、1h 增量、时速、采样时间、`stale`、`missing`）；
  502/503/504/超时回退旧快照；400/404 不回退。
- 新增 `榜线历史`（5 个触发词，kind 30）：覆盖率、断档、首末点数与变化，粒度 5m/1h/1d。
- 计数：触发词 195 → 200，kind 29 → 30；help/README/CHANGELOG/metadata 同步。
- 测试：新增 16 项，全套 `160 passed`；`COMMAND_RE` 不抢 `查线`/`榜线`。
- 未做：榜线图（X-04）、`当前` 活动解析、预测/订阅（P1）。

**X-04 落地记录（2026-12-09）**：榜线图完成（插件仓库 v1.12.0）。

- 模板：`bdon/templates/ranking.html`，表格展示档位、点数、1h 增量、时速、相邻档差与
  每档采样时间；`missing` 档位显示“暂无采样”，`stale` 有警告条；活动窗口与采样时间按
  区服时区格式化。
- 输出：`查榜` 图优先，图片最多 40 档并提示缩小范围；渲染异常/为空时改发最多 100 档文本。
  当前线与快照共用模板；相邻档差是本档减上一展示档，遇缺档不跨档计算。
- 隐私：当前线和文本兜底不带玩家身份；快照图默认隐藏玩家名，`ranking_show_names` 只显示姓名，
  不显示玩家 ID。
- 验收：`test_ranking_image.py` 覆盖图文降级、隐藏身份、顺序与缺档；最坏的 100 档输入生成
  40 行，含字体和 JSON 的两条渲染路径最大约 1.56 MiB（A1/A2），并做了本地浏览器截图。
- 未做：榜线历史曲线图（仍是文本摘要）；预测/订阅（P1）。

**X-05 落地记录（2026-12-09）**：活动日历导入完成（插件仓库 v1.12.0）。

- 插件：管理员指令 `同步榜线活动`（`同步榜線活動` / `榜线同步` / `榜線同步` /
  `ranking-sync`），带区服前缀只同步该区服，不带前缀同步全部 4 个区服；
  `bdon/calendar.py` 把 `Event.start_dt`/`end_dt`/`display_end_dt` 按区服时区转成
  Unix 秒，`ranking_score`（`_isRankingDisabled` 取反）映射为 `rankingEnabled`；
  没有起止时间或窗口长度为 0 的活动跳过并计数。
- 链路：插件 → cloud `POST /v1/ranking/events/sync`（`CLOUD_API_KEY`）→ ranking
  `POST /v1/admin/events/import`（`RANKING_ADMIN_KEY`）。cloud 与 ranking 的校验
  保持原样：`startAt > 0`、`endAt > startAt`。
- 采样：`ActiveEvents` 已按 `ranking_enabled = 1` 过滤，导入 `rankingEnabled=false`
  的活动不会被采样。
- 验收：`tests/test_ranking_sync.py` 覆盖字段、时区、无效窗口、管理员检查及单区服/全服；
  帮助和非法后缀不触发导入。`TestPluginCloudContract/loopback` 用实际 Go handler 导入并
  读回日历，确认禁榜活动不进入采样资格集合。

**X-06 落地记录（2026-12-09）**：兼容行为第二批完成（插件仓库 v1.12.0）。

- 选择器：`当期` / `上期` / `下期`（含繁体）与 `-1` / `+1` 相对偏移；`当期` 优先取
  进行中的活动，没有进行中时取最近的未开始活动，再退到最近结束的活动。
- 覆盖：`查榜`、`榜线历史`、`查卡组`、`查活动`、`组卡` 及其变体共用同一区服日历规则；
  显式 ID 保留原有写法。越界或日历缺失时明确报错，不会把选择器当活动 ID 或歌曲 ID。
- 输出与帮助：榜线图优先、文本兜底；组卡保留文本兜底与 Haneoka 署名。
  `bdon/help.py`、`help.html`、插件 README 与 `DECK_USAGE` 都补充了写法。
- 验收：`tests/test_event_selector.py` 用固定时钟回归各指令和异常分支，
  `tests/test_help.py` 与 `tests/test_commands.py` 覆盖帮助和别名。§4.1 的 8 条清单已
  覆盖（2 条原有、6 条补齐），额外支持 `sk线`；不注册裸 `sk`。

**X-07 落地记录（2026-12-09）**：渲染中期优化完成（插件仓库 v1.12.0）。

- M1 渲染结果 LRU：最多 128 条/96 MiB，键包含规范化上下文、模板/截图选项、MasterData
  代次及实际字体/图标指纹；帮助/图鉴 1800s、榜线 30s、资料卡与详情/列表 600s，组卡与
  模拟抽卡不缓存。MasterData 热更新即使不改 `resource_version` 也让旧渲染失效。
- M2 名片底图 data URI 按内容摘要缓存（8 份、4 MiB、10 分钟），重复读取不再做 PIL 转码。
- M3 `tests/build_font.py --region/--static-weight/--out-dir`：实测 jp 可变子集 676,900 B
  （base64 902,536 B），jp 静态 400 子集 356,916 B（base64 475,888 B），全区服默认
  1,165,300 B（base64 1,553,736 B）。运行时优先读取 `res/noto-subset.<region>.b64.txt`；
  默认仍用可变字体保留真实字重；静态字重检测需 `fonttools` 与 `brotli`。
- M4 详情页与组卡结果从兼容的 PNG 截图转 WebP q90；缺编码器保留 PNG。M5 两套后端
  共用 `screenshot_options()`，回退保留请求 scale。
- M6 验收：`test_render_cache.py` 证实帮助与图鉴各自第二次请求在 100 ms 内、无额外
  t2i 调用（A6），真实 MasterData 更新使旧缓存失效，两种产物可由 Pillow 解码。
  渲染、预算与指标聚焦回归 66 项，超过 A10 的 15 项下限。

**X-08 本地落地记录（2026-12-09）**：cloud、ranking 与插件分别导出 Prometheus 指标。
Cloud 指标用管理 Bearer；ranking 用独立私网监听；插件 opt-in，仅回环监听。标签仅含固定
区服、provider、mode、status 或结果类别。`promtool` 验证 9 条告警能触发、正常时不触发；
内网抓取配置见 [`deployment.md`](deployment.md#10-指标与告警)。`bash scripts/loadtest.sh`
在 4.8 QPS 的本地合成负载下完成 288 请求，错误与 429 均为 0，p99 约 910 ms，4 次采样
均落库；刻意打满组卡队列时只拒绝溢出提交，查询不受影响，队列可排空。真实账号/WASM/t2i 与 staging
仍需独立受控复核；详见 [`capacity-test.md`](capacity-test.md)。

**X-09 本地落地记录（2026-12-09）**：

- 榜线回归：`TestSamplerHistoryFailedPollsDoNotBridgeGap` 验证失败轮询不能桥接断档；
  保留 change/heartbeat、缺档与 `TestRankingLineCachesCanonicalRanks` 测试。
- 限速/存储：`TestOpenPlatformLimiterRejectsDeadlineBeforeRequest` 验证超时无上游请求且槽位释放；
  `TestCloudMemoryStoreBindingRoundTripSharesPool` 覆盖两个内存库 DSN 的共用池和绑定读写。
- 渲染：`tests/test_render_budget.py` 的 40/100/500/2000 份合成命中走实际模板、内嵌字体
  与 JSON 序列化；最多 40 条，最大 1,726,030 B，20 卡页 88,593 B，同一图标只内嵌一次。
- 跨仓库：[`scripts/check-plugin-contract.sh`](../scripts/check-plugin-contract.sh) 中真实
  `CloudClient` 走临时 cloud/ranking HTTP 与 SQLite，验收鉴权、资料、存档导入/读/刷新、
  日历、当前线/历史、禁用与旧端点回退；只使用合成数据。插件 283 项通过，干净检出
  282 项通过、1 项因未下载样例 MasterData 跳过。
- CI：`scripts/check.sh`、Go 构建与 `go test -race -count=1 ./...` 本地通过（Windows 上
  临时为 race 使用 cgo/LLVM MinGW）；Node v22.23.5 worker 24/24。现有 Linux CI 保持不变；
  新增可选手动 `Plugin contract` 工作流，固定已审阅的插件 SHA，本次未触发远端工作流。

**Next 阶段出口（90 天检查表）**：

- [x] 本地榜线 P0 回归、`line`/`history`/`events` 合成联调通过。
- [x] 插件新端点图文输出、502/503/504 旧端点回退、400/404 不回退均有回归。
- [x] 帮助与图鉴渲染缓存命中，列表体积预算在干净检出可测。
- [x] 本地指标可以抓取，9 条告警通过测试，2× 峰值合成容量报告已记录。
- [x] 8 条 Haruki 清单全部有结论（2 条原有、6 条补齐）。
- [x] `docs/api.md`、`docs/architecture.md`、`docs/deployment.md`、插件 README/CHANGELOG 同步。
- [ ] staging 验证 `line`/`history`/`events`/`health`、真实账号采样与查询并行不超预算、
  WASM/t2i 长时负载和渲染事件循环延迟；本地合成测试不能代替这一门禁。

### 2.4 Later（90–180 天）

Later 不是日历承诺，而是**门禁驱动**：每项开始前先记录触发条件与 go/no-go，未触发就明确顺延。

| ID | 事项 | 目标与交付物 | 依赖 | 主要风险 | 验收标准 | 工作量 |
|---|---|---|---|---|---|---|
| **L-01** | 榜线预测 | 本地模型基线 + 校准表 + 回测任务；`predict` API + 防抖 + 拒绝原因 + 免责声明；插件输出 p10/p50/p90、置信度、`issuedAt`。 | 至少 3 个完整活动有连续采样；X-01；`ranking-service.md` §5.5/§5.6 | 预测准确率低、用户不信任；结束前预测误导。 | `ranking-service.md` §8.2 验收：回测报告含 MAPE/Hit@5/Hit@10/Coverage/Bias；`p50 ≥ current` 100% 成立；结束前 1 小时 `allowed:false`；默认关闭，达标才开。 | 8–12 人日（不含等待活动周期） |
| **L-02** | 榜线/活动订阅 | 订阅表 + 通知生成 + 插件轮询/ack + 主动发送；阈值、预测发布、临近结束三类提醒；群订阅与私聊订阅；去重与 24 小时补投。 | L-01（预测类）；X-01（档线类）；AstrBot 主动发送 API 验证 | 打扰/刷屏；隐私；发送 API 不兼容（`ranking-service.md` §8.4 R10）。 | 阈值只触发一次；重启后 24 小时内未送达可补；超过 24 小时标记过期不投递；群订阅需管理员开启；测试通过。 | 5–8 人日 |
| **L-03** | 绑定列表/切换与隐私 | 插件侧绑定列表/切换/默认绑定 UI（cloud 已有按平台用户列出接口，`GET /v1/bindings/{platform}/{userId}`）；`隐藏id`/`隐藏sk`/`隐私设置`；所有输出层统一打码；迁移现有“每区服一条”的绑定数据。 | X-06；隐私评审 | 数据迁移出错；用户误解默认绑定；打码遗漏导致泄露。 | 一个平台用户可列多个区服绑定并切换；默认绑定生效；隐藏设置在资料/榜线/组卡输出中一致生效；迁移脚本可回滚。 | 6–10 人日 |
| **L-04** | Postgres/Redis 与多实例 | 共享存储/缓存、分布式锁、队列可见性、admin purge 扇出、共享 `SAVE_ENCRYPTION_KEY`；迁移与回滚方案。 | X-08 指标证明单实例瓶颈；明确多实例需求 | 数据迁移/一致性；SQLite 共享盘误用；运维复杂度上升。 | 2 个 cloud 实例经 LB 工作；共享缓存生效；组卡任务任一实例可查；`/v1/admin/cache/purge` 对所有实例生效；回滚演练通过。 | 10–15 人日 |
| **L-05** | ranking 规模化 | Postgres/Timescale Store + 连续聚合 + 保留策略；多实例采样选主（DB 租约/advisory lock）；归档压缩。 | X-01；L-04 或独立扩容需求 | 写放大/锁；选主失效导致重复采样；迁移窗口。 | 两个采样器只有一个写；保留策略生效；查询 p95 在报告目标内；迁移可回滚。 | 8–12 人日 |
| **L-06** | 玩家轨迹/查房/查水表 | 玩家 ID/轨迹存储与更密采样；`查房`、`时速`、`日速`、`玩家追踪`。 | L-01/L-05；隐私评审；采样预算 | 隐私与合规；采样密度不够；上游预算被挤占。 | 默认不存玩家名/ID；玩家追踪需显式 opt-in；轨迹查询有测试；采样预算不超 `ranking-service.md` §2.5。 | 8–12 人日 |
| **L-07** | 只读管理页 | 队列/缓存/上游/ranking 健康一页展示；仅管理员可访问。 | X-08 | 信息泄露；页面与 `/v1/status` 双份真相。 | 管理员鉴权；不显示密钥；数据与 `/v1/status` 一致；有截图/手工验收记录。 | 4–6 人日 |

---

## 3. 榜线：查看 → 历史 → 预测 → 订阅

本节只给演进顺序与门禁；采样、schema、预测公式、API 字段的细节全部以 [`ranking-service.md`](ranking-service.md) 为准，不在这里重复。

### 3.1 演进阶段

| 阶段 | 用户可见能力 | 数据/服务 | 对应事项 | 门禁 | 参考 |
|---|---|---|---|---|---|
| **0. 现状** | `查榜` 返回前 20 条文本；默认 `1,10,100`；30 秒缓存 | cloud 透传上游快照 | — | — | `docs/api.md:59-62`、`internal/service/query.go:126-153` |
| **1. 查看增强** | 档位写法 `1-10`/`1k`/`1w`；榜线图；默认隐藏玩家名 | 仍用现有快照端点 | N-01/N-04/X-04 | 图/文都能出；缓存键不分裂 | `comparison-haruki.md` §5.3.1、§6.4.1 |
| **2. 历史** | `查线`、`榜线历史`；当前线、1 小时增量、时速、缺口 | 独立 `moenotes-ranking` 采样 + `line`/`history`/`events`/`health` | X-01..X-05 | `ranking-service.md` §8.1 验收全过；采样不挤占查询预算 | `ranking-service.md` §2、§3、§4.4-4.5 |
| **3. 预测** | `预测线`；p10/p50/p90、置信度、`issuedAt`、免责声明 | 本地模型 + 校准 + 回测 | L-01 | 至少 3 个完整活动；回测达标；默认关闭 | `ranking-service.md` §5、§8.2 |
| **4. 订阅** | 档线越过阈值、预测发布、临近结束提醒 | 订阅表 + 通知 + 插件轮询/ack | L-02 | 主动发送 API 验证；去重/补投/过期语义 | `ranking-service.md` §4.7、§8.2 |

### 3.2 关键决策 D-01：榜线历史放在独立服务

**决定**：按 `ranking-service.md` §7.1 落地独立 `cmd/moenotes-ranking`（规划），**不**把采样器塞进 cloud。

理由：

1. **采样频率不被 cloud 缓存压平，预算可独立配置**：`moenotes-api` 单账号约 1 req/s（`docs/architecture.md:113-122`）；采样器默认与 cloud 共用这个账号，0.25 rps 只是给查询留的余量，不是独立预算（`ranking-service.md` §2.5）。独立服务让运维可以给采样器单独配账号/令牌桶，也避免采样粒度被 cloud 的 30 秒 TTL 压平；共用账号时仍按 0.25 rps 限速并监控 429（见 R-08）。
2. **避免 SQLite 单写者互相拖累**：cloud 的写池固定 1 条连接（`internal/store/store.go:40-58`），历史采样的批量写与范围查询不应和绑定/存档/缓存共享同一个库。
3. **可独立换 Postgres/Timescale**：`ranking-service.md` §3.2/§3.3 已把 Store 接口与迁移路径设计好；独立服务可以先行升级，不牵动 cloud。
4. **代价可控**：多一个进程/端口/密钥；用 compose healthcheck 与 cloud 代理抵消，不新增第二套鉴权体系。

**备选**：`comparison-haruki.md` §6.4.1 建议“先 cloud 内表 + 采样，验证需求后再独立服务”。本路线图不选它，因为两套实现会重复维护；只有在一个月内确实无法承担新进程时，才整体退化为 cloud 内表方案，并**只保留一套**。

### 3.3 预测门禁（L-01）

- 采样覆盖**至少 3 个完整活动**；每个活动有从开始到结束的连续 `history`，缺口可见。
- 回测报告先登记指标与阈值，再跑数据；不得事后调参。报告至少包含 MAPE、Hit@5、Hit@10、Coverage、Bias，并按 rank bucket 与 checkpoint 分组（`ranking-service.md` §5.5）。
- `p50 ≥ current` 在回测中 100% 成立（§8.2）。
- 结束前 1 小时返回 `allowed:false, reason:"too_close_to_end"`（§8.2）。
- 默认 `RANKING_PREDICT_ENABLED=false`；只有回测达标才开；图片和文本都显示 `issuedAt`、`confidence`、免责声明。
- **不接 PJSK 的 33kit/Moesekai/SekaRun 外部源**：邦多利是否有对应源未验证（`comparison-haruki.md` §6.4.2）；P0/P1 只做本地模型。

### 3.4 订阅门禁（L-02）

- 先在测试环境验证 AstrBot 主动发送 API；失败则退回“下次查询时提示未读”（`ranking-service.md` §8.4 R10）。
- 阈值触发一次且只触发一次；重启后 24 小时内未送达仍能补；超过 24 小时标记过期（§8.2）。
- 群订阅需管理员开启；用户订阅只 @ 本人；退群清理。
- 不照抄 Haruki 的 SSE/多 bot 选举；AstrBot 侧用定时任务 + `event.send` 即可（`comparison-haruki.md` §6.4.3）。

---

## 4. Haruki 指令兼容迁移

迁移顺序固定为：**别名 → 行为对齐 → 帮助/文档 → 可选新指令**。每一步都能独立发布、独立回滚；不把四件事混在一个大版本里。

### 4.1 第一步：别名（Now）

**范围**：只给**已实现**的能力加别名。`comparison-haruki.md` §4.8 的 8 条清单中，`活动`/`榜线`
原本已有，另 6 条已在 Now 补齐；`sk线` 是清单外额外兼容的触发词，不注册裸 `sk`。

| Haruki 写法 | 我们的 kind | 状态 | 备注 |
|---|---|---|---|
| `活动` | `event` | 原有 | X-06 补相对选择器 |
| `榜线` | `ranking` | 原有 | 与 `查榜` 同义 |
| `个人信息` | `profile` | 已落地 | 已有 `查资料` 能力 |
| `打歌进度` | `song_progress` | 已落地 | 已有进度查询 |
| `卡牌列表` | `card` | 已落地 | 已有 `查卡` |
| `挑战组卡` | `deck_challenge` | 已落地 | 默认 `goal.kind=challenge` |
| `长草组卡` | `deck_power` | 已落地 | 默认 `goal.kind=power` |
| `查bpm` | `song` | 已落地 | 输出歌曲详情图，不是纯文本 |
| `sk线` / `sk線` | `ranking` | 额外兼容 | 与 `榜线` 同义 |

**护栏**：

- 不先加 `cf`/`skp`/`ms*` 这类触发词再让用户看到“暂不支持”；这比不响应更伤体验（`comparison-haruki.md` §5.1）。
- 英文裸词（`progress`/`cards`/`skl`）：`progress`/`cards` 已随本轮别名落地，与现有 `profile`/`song`/`card` 风格一致；若线上出现误触发，优先删除英文裸词，不要改正则；后续不再扩大英文裸词集合。
- 别名、参数、帮助、输出形态在同一张表里声明；不要一个指令在 `bdon/constants.py`、`main.py`、`bdon/templates/help.html` 三处各写一遍（§5.1）。

**验收**：每个别名都能被 `COMMAND_RE` 匹配；任意触发词只归属一个 kind；`查榜`/`榜线`/`sk线` 不互相抢；新增测试通过。

### 4.2 第二步：行为对齐（Now–Next）

| 行为 | 现状 | 目标 | 验收 | 事项 |
|---|---|---|---|---|
| 榜线名次写法 | 只接受逗号串，默认 `1,10,100` | `1-10`/`1k`/`1w`/`#1`，排序去重，最多 100 | `parse_rank_spec` 测试；后端拒绝 >100 | N-04 |
| 组卡变体 | 需要手写 `挑战`/`综合力` | `挑战组卡`/`长草组卡` 默认 goal | 缺参友好报错；goal 正确 | N-06 |
| 难度词 | `ma`/`apd` 可能落回 EX | 显式 `unsupported` + 友好错误 | 不静默映射 | N-05 |
| 事件选择器 | 只支持关键词/ID | `当期/上期/下期/-1/+1` | 解析到 event ID；非法输入报错 | X-06 |
| 跨区服脚本 | 显式前缀时可能被强制简体 | 显式区服优先；推断区服用该区服脚本 | 回归测试 | N-05 |
| 输出形态 | 榜线文本、组卡图/文混合 | 榜线图优先、文本兜底；组卡保持图失败转文本 | 图/文都有；默认隐藏玩家名 | X-04 |

**原则**：Haruki 的“图”与“文”按场景统一，不按历史包袱；绑定/隐私是文，榜线/查房/预测是图，组卡图失败必须文本兜底（`comparison-haruki.md` §5.1）。

### 4.3 第三步：帮助/文档（Now–Next）

- **每指令 help**：在 `main.py` 解析出 `kind` 后、进入业务 handler 前拦截 `help`/`-h`/`-help`/`--help`；`HELP_TEXT` 键与 `KIND_COMMANDS` 对齐，并覆盖 `KIND_COMMANDS` 之外的 5 个 kind（`bind_save`/`unbind_save`/`gacha_sim`/`gacha_reset`/`jacket`）。测试断言 27 个 kind 都有 help 或明确豁免，22 个 `KIND_COMMANDS` 键全部覆盖（`comparison-haruki.md` §5.4）。
- **帮助图**：`bdon/templates/help.html` 增加“Haruki 兼容写法”组，列出新增别名，并注明“MASTER/APPEND、烤森、5v5 在邦多利不适用”。
- **文档**：插件 `README.md` 与 `CHANGELOG.md` 记录新别名/行为；云端契约变化先改 `docs/api.md`，再同步插件 `bdon/cloud.py`。
- **验收**：27 个 kind 都有 help 或明确豁免；22 个 `KIND_COMMANDS` 键全部覆盖；帮助图包含新增别名；文档路径存在；`pytest` 通过。

### 4.4 第四步：可选新指令（Later，门禁驱动）

只有数据链路和隐私评审都到位才做；**不要先加别名再补实现**。

| 新指令 | 依赖 | 门禁 | 对应事项 |
|---|---|---|---|
| `查房`/`时速`/`日速`/`玩家追踪` | 榜线历史 + 玩家 ID/更密采样 | L-06；隐私评审；采样预算 | L-06 |
| `隐藏id`/`隐藏sk`/`隐私设置` | 绑定列表/切换 + 输出打码 | L-03；所有输出层测试 | L-03 |
| 活动/榜线订阅 | 预测 + 通知 API | L-02；AstrBot 发送验证 | L-02 |
| `查箱`/`歌曲列表`/`每日挑战`/`活动记录` | 现有 inventory/progression 数据 | 数据字段够用；页面有验收 | 未排期，按需求插入 |
| 资料卡背景/信息面板 | 背景存储/裁剪 | 产品决策；存储与隐私 | 未排期 |

**明确不做**：烤森/MySekai、5v5、3D 服装、逮捕、抓包、PJSK Rating/B30、MASTER/APPEND 谱面、负数新卡序号、`mnr1` 箱活（`comparison-haruki.md` §4.9）。这些是 PJSK 专属，邦多利没有对应数据/玩法。

---

## 5. 绘图系统优化

顺序固定为：**快赢 → 缓存/模板 → 独立渲染服务**。快赢不改架构，缓存/模板改插件内部，独立服务只在指标证明需要时做。

### 5.1 快赢（Now，<1 天/项）

| 项 | 动作 | 预期收益 | 验收 | 事项 |
|---|---|---|---|---|
| Q1 | 图标 data URI 去重，模板改 CSS class | 20 卡页 780 KB → ≈96 KB（−87%） | A3/A4 | N-07 |
| Q2 | 列表硬上限 40 条 + “结果过多”提示 | 最坏 70.3 MiB → ≈1.6 MiB | A1/A2 | N-07 |
| Q3 | `PageRenderer.html()`/`build_sheet()` 改 `asyncio.to_thread` | 事件循环阻塞 190 ms → <5 ms | A5 | N-07 |
| Q5 | 字体缺失打 WARN | 可诊断 | A8 | N-07 |
| Q6 | 超时也走一次回退 | 慢服务不再直接失败 | A7 | N-07 |

> Q4（R-07 字体注入下标、R-10 WebP 扩展名、R-11 URL 候选）已在 `rendering.md` §8 落地，并有 `tests/test_render_fixes.py` 覆盖；不要重复修。

### 5.2 缓存/模板（Next）

| 项 | 动作 | 说明 | 验收 | 事项 |
|---|---|---|---|---|
| M1 | 插件内渲染结果 LRU | 键 = 模板 + 规范化上下文/截图选项 + MasterData 代次 + 实际资源/字体指纹 | 静态页第二次请求 0 次 t2i 调用（A6） | X-07 |
| M2 | 名片底图 data URI 按内容摘要缓存 | 有界缓存，省去重复 PIL 解码/转码 | 重复查资料不重编码 | X-07 |
| M3 | 字体子集按部署区服重建 | 默认可变，静态字重可选；大小见 X-07 实测 | 合成字体生成与字重回归 | X-07 |
| M4 | 详情页/组卡页 PNG → WebP q90 | 本地转码；无法编码时保留 PNG | 两种产物均可解码 | X-07 |
| M5 | 共用 `screenshot_options()`，回退保留请求 scale | 两套后端行为一致 | 选项对比测试 | X-07 |
| M6 | 补 R-14 的渲染回归 | 体积/图标去重/上限/超时/字体降级 | A10 ≥15 个渲染测试 | X-07/X-09 |

**缓存失效规则**：MasterData 代次变化使对应区服页面失效；实际字体/图标内容变化不会
复用旧结果。榜线缓存 30 秒，帮助/图鉴 30 分钟，资料卡及详情/列表 10 分钟；组卡和模拟抽卡不缓存。

### 5.3 独立渲染服务（Later，指标驱动）

触发条件（任一）：

- X-08 指标显示 t2i p95 延迟或队列深度持续超目标；
- 单实例渲染并发打满，`Semaphore(2~4)` 仍出现排队；
- 渲染主机必须访问公网素材成为部署约束。

交付物：

1. **字体移出 HTML**：由渲染服务托管字体（其 `InlineAssetStore` 已有 1,800 s 缓存），插件只发 URL；或 AstrBot `html_render` 支持静态资源目录。
2. **图片预热/代理**：插件侧用已有 `_fetch_image` 会话与磁盘缓存预取首屏缩略图，只内联可见的 N 张；把“渲染服务 → assets.bdon.moe”的 N 次往返变成“插件 → CDN”的一次批量拉取。
3. **渲染队列与背压**：全局 `Semaphore(2~4)` + 每用户节流，避免突发把浏览器池打满。
4. **体积预算进 CI**：每个模板渲染一次，断言 `len(html) + font` 与 `<img>` 数不超过预算（`rendering.md` §6）。

**验收**：先测基线再定 SLO；至少满足 A1–A10；无 413；队列有界；渲染失败有指标和告警。

---

## 6. 工程与运维

### 6.1 多实例

**现状**：单实例足够 10k 用户；多实例时要换 Postgres/Redis，并把 `cache` 换成共享缓存（`docs/architecture.md:150`）。当前 SQLite + 进程内 L1 + 进程内熔断/队列，水平扩展前必须换共享存储。

**前置条件**（缺一不可）：

- `bindings`/`save_imports`/`cache`/`deck_jobs` 有共享存储实现；`service.Store` 已是接口（`docs/architecture.md:155`）。
- L1 换共享缓存或接受每实例独立 L1；singleflight 变成每实例合并（可接受）或加分布式锁。
- 组卡任务任一实例可查；`deck_jobs` 轮询不依赖本地内存。
- `/v1/admin/cache/purge` 能扇出到所有实例，或改为共享缓存前缀删除。
- `SAVE_ENCRYPTION_KEY` 在所有实例一致；`save.key` 不放在共享盘上“自动生成”。
- **不要把 SQLite 放共享盘**；不要用 NFS 跑 WAL。

**验收**：2 个 cloud 实例经 LB 工作；共享缓存生效；组卡任务任一实例可查；admin purge 对所有实例生效；回滚演练通过。

### 6.2 Postgres/Redis

**触发条件**（任一，需指标支撑）：

- 注册用户 >10k 或 DAU >2k，单实例容量接近上限；
- 需要多实例；
- SQLite 写锁等待/`database is locked` 持续出现；
- ranking 历史库超过 1.5 GB（`ranking-service.md` §8.4 R7）。

**迁移顺序**：`bindings` → `save_imports` → `cache` → `deck_jobs`；`store.Store` 接口不变，业务层不改。先双写/回填，再切读，最后停旧库；保留回滚脚本。

**Redis 用途**：共享缓存、限速、分布式锁；singleflight 可保留每实例。**不要**在没有指标前先上 Postgres/Redis；这会把“单点”换成“多一个要运维的单点”。

### 6.3 可观测性

`/healthz` 不访问 DB；`/readyz` 检查 SQLite；`/v1/status` 返回缓存、队列和上游状态。
X-08 在此之外提供 Prometheus 文本指标：

- Cloud：L1/L2 命中/未命中与 L1 容量，组卡队列深度、容量、活跃/失败与执行耗时，上游
  请求/错误/HTTP 响应/429、回退与熔断，以及 ranking 代理状态；`/metrics` 需管理 Bearer。
- Ranking：采样与上游尝试、落后周期、缺口、落库样本与逻辑库大小，只在独立私网监听暴露。
- 插件：渲染成功/失败、耗时计数、结果缓存命中/未命中；可选回环监听，不含用户标识。

[`deploy/prometheus/alerts.yml`](../deploy/prometheus/alerts.yml) 含队列 >80%、上游 HTTP 429 率
超过 5%、回退或熔断绕过 >20%、渲染失败 >5%、cloud 持续未就绪、采样落后 >2 周期，以及榜线
上游错误、容量、抓取失败。测试和抓取边界见 [`deployment.md`](deployment.md#10-指标与告警)；
上线两周后按实测量校准阈值，预测拒绝原因留到 L-01。

**日志**：只记录 `request_id`、`upstream`、`status`、`code`、耗时、计数；不记录 `Authorization`、key/token、存档 `_player`、完整请求体（`AGENTS.md` §6.2）。

### 6.4 容量

| 项 | 现状/预算 | 依据 |
|---|---|---|
| 上游 | 单账号约 1 req/s；10k 注册/2k DAU 估算峰值上游 0.24–0.48 QPS | `architecture.md` 容量模型 |
| 榜线采样 | 默认 0.25 rps 独立令牌桶；gateway-only；与 cloud 共用账号时仍竞争额度 | `ranking-service.md` §2.5、§8.4 R3 |
| 组卡 | cloud 并发不大于 worker 的 `HANEOKA_WORKER_CONCURRENCY`（worker 内部读 `WORKER_CONCURRENCY`），让突发在 cloud 排队 | `deployment.md`、`worker/src/config.mjs` |
| 渲染 | 本地结果 LRU；全局并发队列等改动留到有部署指标后 | `rendering.md` §5.2/§5.3 |

**压测**：已记录本地 [2× 入口峰值](capacity-test.md) 的延迟、错误、429、队列与缓存命中。
该测试不模拟真实账号排队、WASM 或 t2i，不据此扩大队列或上多实例。

### 6.5 CI

`.github/workflows/ci.yml` 保留 `go-cloud`（vet、格式、race）与 `haneoka-worker`（Node 22）。
`bash scripts/check.sh` 不跑插件或 race；告警有独立测试工作流。可选的跨仓库
`Plugin contract` 手动工作流固定审阅过的插件 SHA；未公开的提交用本地脚本验证，
前置条件见 [`deployment.md`](deployment.md#11-跨仓库契约验证)。

### 6.6 测试

本地排序去重、限速间隔/超时、`:memory:`、ranking 变化/心跳/缺口、渲染预算、别名/参数/help
回归详见 §2.3；预测与订阅测试随 L-01/L-02 补。

---

## 7. 里程碑与“不要做什么”

### 7.1 30/90/180 天

#### 第 30 天：正确性与快赢

**必须完成**：N-01..N-09；`bash scripts/check.sh` 输出 `all checks passed`；插件 pytest 全绿且不少于 89 项（新增用例计入）；列表页 ≤2.0 MiB/40 条；6 条别名可用（5 条实际缺口 + `sk线`）；`ma`/`apd` 明确不支持。

**可以不做**：榜线历史、预测、订阅、绑定列表/切换、Postgres/Redis。**不要**为了赶进度把新数据链路塞进 Now。

**证据**：测试输出、体积测量、帮助截图、`git diff` 审查。

#### 第 90 天：榜线历史与可观测性

**必须完成**：X-01..X-05、X-07..X-09（X-06 可顺延，但 8 条清单要有结论）；staging 上 `line`/`history` 可用；插件文本输出 + 旧端点回退；静态页渲染缓存命中；指标可抓取 + 3 条告警；压测报告。

**门禁**：`ranking-service.md` §8.1 验收全过；采样不挤占查询预算；没有 413/雪崩。

**可以不做**：预测、订阅、多实例。**不要**在没有 3 个完整活动历史时开预测。

#### 第 180 天：按门禁做决策

**必须完成**：L-01 的 go/no-go 记录；L-02 试点（仅当 L-01 达标）；L-03 的决策；L-04/L-05 的触发条件评估；否则明确写入“暂缓”。

**判断标准**：如果预测回测不达标，**不做订阅**；如果单实例指标健康，**不做多实例**；如果 ranking 历史库没超过 1.5 GB，**不迁 ranking 的 Postgres/Timescale**；cloud 是否迁 Postgres 看用户量/多实例指标，而不是看 ranking 库大小。

**不要**把 180 天当成“功能全部上线”的承诺；它是**决策点**。

### 7.2 不要做什么

1. **不做 PJSK 专属玩法**：烤森/MySekai、5v5、3D 服装、逮捕、抓包、PJSK Rating/B30、MASTER/APPEND 谱面、`mnr1` 箱活（`comparison-haruki.md` §4.9）。
2. **不在没有历史前做预测**；不接 PJSK 的 33kit/Moesekai/SekaRun 外部源。
3. **不为未实现的能力加别名**；不先加 `cf`/`skp`/`ms*` 再显示“暂不支持”。
4. **不引入第二套渲染栈**；不恢复列表分页（产品明确不要分页）。
5. **不把 SQLite 放共享盘**；不在没有指标前先上 Postgres/Redis；不并行维护 cloud 内表和独立 ranking 两套实现。
6. **不缓存空结果/404**；不用完整 TTL 回填 L2→L1（`AGENTS.md` §7.5）。
7. **不把原始存档落盘/写日志**；不把 `_player` 返回给插件；不把密钥值写进文档/提交/聊天。
8. **不照抄 Haruki 的 SSE/多 bot 选举/Noise 协议**；AstrBot 侧用定时任务 + `event.send`。
9. **不照搬 Haruki 的区服枚举**：Haruki 的 `cn` 是国服，邦多利的 `cn/tw/hk` 是同一服务器的不同脚本（`comparison-haruki.md` §5.5）。
10. **不在云端仓库改插件代码**；插件改动在插件仓库单独提交（`AGENTS.md` §7.2）。
11. **不删 Haneoka 署名**：任何组卡结果都必须保留 `Team-building algorithm from Haneoka — https://haneoka.org`（`AGENTS.md` §4.6）。

---

## 8. 风险登记表

概率/影响为【推断】，用于排优先级；触发后按“缓解”列执行，并在下一次路线图评审中更新。

| ID | 风险 | 概率 | 影响 | 证据/触发 | 缓解 | 关联事项 |
|---|---|---|---|---|---|---|
| **R-01** | 上游限流/429，突发查询把配额打满 | 高 | 高 | `moenotes-api` 单账号约 1 req/s（`docs/architecture.md:113-122`）；cloud 无客户端限速（`internal/upstream/gateway.go:18` 传 0） | 客户端令牌桶；账号池；缓存/singleflight；采样令牌桶 0.25 rps（共用账号时给查询留余量）；429 率告警；压测 | N-02、X-01、X-08 |
| **R-02** | 存档合规/隐私：明文、密钥丢失、外部渲染泄露 | 中 | 高 | 明文只在内存（`internal/service/save.go:168-184`）；`save.key` 丢失不可解密（`docs/deployment.md:204-209`）；整页资料卡发往外部 t2i（`rendering.md` R-15） | 继续 AES-256-GCM + 内存解析；备份 key 与 DB 成对；外部渲染最小化发送/告知/白名单；输出打码；日志脱敏 | 持续、L-03、X-07 |
| **R-03** | Haneoka AGPL-3.0-only + §7(b) 署名遗漏 | 低 | 高 | 引擎许可与署名义务（`worker/NOTICE:1-25`、`worker/README.md:153-161`）；署名固定文本（`worker/src/adapter.mjs:4`） | 结果原样保留 `attribution`；图片/文本都展示；改结果结构时加测试；NOTICE 不删 | 持续、N-06、X-04 |
| **R-04** | 预测准确率低，用户不信任 | 高 | 中 | 无历史/无回测（`ranking-service.md` §5.5）；外部源是否覆盖邦多利未验证（`comparison-haruki.md` §6.4.2） | 先采样 3 个完整活动；回测门禁；区间/置信度/免责声明；默认关闭；结束前 1 小时拒绝 | L-01 |
| **R-05** | 单点：cloud/SQLite/t2i/worker/上游账号 | 中 | 高 | 单实例说明（`docs/architecture.md:150`）；SQLite 单写者；t2i 不在本仓库；worker 可选 | 探针/告警；备份/恢复演练；降级链；有界队列；多实例前置条件满足后再扩 | 持续、L-04、L-05 |
| **R-06** | 渲染超时/413/页面过大 | 中 | 中 | 列表无上限 70.3 MiB；t2i `MAX_HTML_BYTES` 32 MiB（`rendering.md` §0） | 列表上限 40；体积预算；超时回退；信号量；缓存 | N-07、X-07 |
| **R-07** | 别名冲突/误吞普通聊天 | 中 | 低 | 中文指令无词边界；英文裸词风险（`current-plugin.md` §6.2 第 10 条） | 中文主词优先；英文需前缀；每个别名回归测试；帮助说明 | N-03 |
| **R-08** | 榜线采样挤占用户查询预算 | 中 | 中 | 采样与查询共享 gateway 1 req/s；`ranking-service.md` §8.4 R3 | 采样令牌桶 0.25 rps（默认共用账号，给查询留余量）；gateway-only；最后冲刺期限流跳过并记录；采样延迟告警 | X-01、X-08 |
| **R-09** | 活动时间/时区/榜线开关错误 | 中 | 中 | `ranking-service.md` §8.4 R4/R5 | 插件同步 Unix 秒；不解析本地时间字符串；显式 `rankingEnabled`；`missing` 语义 | X-01、X-05 |
| **R-10** | 插件独立仓库导致契约漂移 | 中 | 中 | 插件独立 git/版本（`AGENTS.md` §7.2） | 先改 `docs/api.md` 再改客户端；契约测试；版本记录；跨仓库 CI | X-02、X-09 |
| **R-11** | 密钥泄露 | 低 | 高 | 历史上有 key 被贴进聊天（`AGENTS.md` §6.1） | 只写变量名；泄露即吊销/轮换；日志脱敏；提交前扫描 | 持续 |

---

## 附录：证据索引

| 主题 | 文档/代码 |
|---|---|
| Haruki 对标、指令矩阵、P0/P1/P2 | [`comparison-haruki.md`](comparison-haruki.md) §1、§4、§5、§6 |
| 榜线服务设计、采样、schema、API、预测、订阅、分期 | [`ranking-service.md`](ranking-service.md) §1–§8 |
| 渲染审计、findings、快赢/中期/长期、验收 | [`rendering.md`](rendering.md) §0、§4、§5、§6、§8 |
| 云端架构、容量、存储、单实例 | [`architecture.md`](architecture.md) §容量模型、§存储 |
| HTTP 契约、榜线端点、错误码 | [`api.md`](api.md) |
| 部署、备份、并发 | [`deployment.md`](deployment.md) |
| 协作规则、安全、测试基线 | [`AGENTS.md`](../AGENTS.md) §3、§4、§6、§7、§8 |
| worker goal.kind | [`worker/README.md`](../worker/README.md) |
| 插件指令/渲染 | 插件仓库 `bdon/constants.py`、`bdon/render.py`、`bdon/deck.py`、`main.py` |
