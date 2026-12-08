# Haruki 式体验对标：HotaruBot 架构与指令兼容性评估

> 阅读基线：HotaruBot `main`（`a74c7ed`）加 2026-12-09 工作树中的 11 个未提交文件；插件 `astrbot_plugin_bdon` v1.10.0 加未提交改动（未 commit）；参考仓库 Haruki-Cloud HEAD `a08e0b2`、lunabot HEAD `838aa44`、moebot-sekai HEAD `8cb3d7e`。本文引用的是**工作树当前内容**，不是已发布版本。
>
> 标注约定：**【事实】** = 本次读到代码/文档；**【推断】** = 由代码与运行形态推断，未实测；**【建议】** = 面向维护者的落地建议。未标来源的数字一律不写。
>
> 安全声明：本文不出现任何密钥值，只写环境变量名；不引用 `deploy/.env` 内容；不描述原始存档落盘或写日志的路径，因为现有实现明确避免这两件事（`internal/service/save.go:168-184`、插件 `main.py:2031-2051`）。

---

## 1. 执行摘要

### 1.1 我们是什么

HotaruBot 是《BanG Dream! Our Notes》（下称邦多利）的“Go 云端 + AstrBot 插件”组合：

- **`ournotes-cloud`**：Go 1.27 内网后端，面向上层插件提供查档/查榜/卡池/公告/绑定/存档/组卡的 HTTP 契约；用 L1 内存 LRU + L2 SQLite TTL + singleflight 扛上游约 1 req/s 的网关；把组卡请求经有界队列转给 Node 22 + WASM 的 Haneoka worker（`README.md:3-9`、`docs/architecture.md:13-21`、`internal/cache/cache.go:98-143`、`internal/service/deck.go:88-102`）。
- **`astrbot_plugin_bdon`**：AstrBot Star 插件，把 75 张 MasterData（4 区服；`tw` 提供简/繁两套展示脚本，`jp/kr/en` 各一种语言）与云端数据用 Jinja2 模板 + AstrBot `html_render`（或可选直连 t2i）渲染成聊天图片；共 27 个指令 kind、181 个触发词（`COMMAND_ALIASES` 175 + `ART_COMMANDS` 4 + `SYNC_COMMANDS` 2），榜线/公告/卡组/绑定/导入/组卡任务类输出纯文本（`bdon/constants.py:327-528`、`main.py:515-722`、`bdon/render.py:428-495`）。
- **`haneoka-worker`**：Node 22 + worker_threads + WASM 的组卡求解器，`:8082`，可选；未配置时 cloud 直接返回 `unavailable`，不假装成功（`worker/README.md:6-10`、`docs/architecture.md:92`）。
- **渲染**：`astrbot-t2i` 不在本仓库内；云端不产出任何榜线图/名片图/组卡图的像素（`docs/architecture.md:9,21`、`docs/architecture.md:186-190`）。

设计目标是“Haruki 式全功能”：个人资料、榜线、卡组、名片、公告、组卡，单 bot、万级注册用户（`docs/architecture.md:3-9`）。**注意这是目标，不是现状**：当前榜线只有 30 秒快照，没有历史与预测（`README.md:153`、`docs/architecture.md:186-188`）。

### 1.2 三个前辈各是什么

| 前辈 | 一句话定位 | 关键事实 |
|---|---|---|
| **Haruki-Cloud** | PJSK bot（HarukiBot）的 Go 单体核心后端：Cloud 只下发命令 manifest、校验端点、解析参数并组织数据；前缀匹配在客户端，画图在独立 Drawing 服务，榜线语义在 Event-Tracker v2，组卡在 deck-service，存档在 Toolbox。 | Go 1.27 + Fiber v3 + Ent + Redis；单二进制三角色（API/`events` SSE/`migrate`）；7 个 Ent 客户端；PJSK 库没有 ranking 表（`Haruki-Cloud/go.mod:3-14`、`Haruki-Cloud/docs/architecture.cn.md:51-69`、`Haruki-Cloud/docs/database-schemas.cn.md:273-506`、`Haruki-Cloud/internal/pjsk/sekai/client_tracker.go:99-167`）。 |
| **lunabot** | StarMoe 的 PJSK QQ bot：NoneBot2 + OneBot v11 单体指令层，配 7 个旁挂服务（榜线采集、组卡推荐、本地预测、自动聊天、聊天室、MC 日志）；自研 PIL 声明式布局引擎出图；榜线走“采集进程写 SQLite → bot 读同一库 → 多源预测聚合”。 | Python + NoneBot2；SQLite 每活动一库（WAL）；`event_tracker` 60s/10s 双频率采集；`sk_forecast` 本地 KNN+FDA；`deck_recommender` 把 C++ 库包成 FastAPI（`lunabot/src/plugins/sekai/handler.py:59-160`、`lunabot/src/services/event_tracker/main.py:156-201`、`lunabot/src/services/sk_forecast/fda_forecaster.py:84-295`、`lunabot/src/services/deck_recommender/serve.py:31-70`）。 |
| **moebot-sekai** | PJSK bot 的 Go 单体实现：一个进程内含 QQ 官方 Bot 驱动、ZeroBot 兼容指令引擎、内置插件（MoeSekai/AutoChat/Gallery/StarMoe Status）、SQLite 与 Connect 控制台；出图交给并列部署的 Rust/Skia 服务 `moebot-render`（gRPC），卡片用 Go 组件树 DSL 或 YAML 模板描述。 | Go 1.27.4；SQLite（ncruces WASM）+ sqlite-vec；`moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go` 单表驱动指令/帮助/控制台；榜线消费公开 rks API；组卡用 cgo 静态链接 C++ 引擎（`moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go`、`moebot-sekai/cmd/moebot-sekai/render_host.go:225-331`、`moebot-sekai/internal/plugins/moesekai/ranking/client.go:29-36`、`moebot-sekai/internal/deck/engine/`）。 |

### 1.3 最值得抄的 5 件事

1. **指令定义单一事实来源 + 区服/分隔符归一**  
   Haruki 把 `Path` 只写在 handler 定义处，HTTP 路由与 manifest 都从 registry 派生；空格/`_`/`-`/`.` 等价、大小写不敏感；一个 `/查卡` 自动展开 `/jp查卡`；只有声明 `PrefixArgs` 的榜线类 handler 才展开 `/wl榜线`（`Haruki-Cloud/internal/handler/bot_route.go:24-42`、`Haruki-Cloud/internal/handler/handler.go:104-117`、`Haruki-Cloud/internal/pjsk/handler/sekai_registry.go:262-283`、`Haruki-Cloud/internal/pjsk/handler/sk.go:37`）。moebot 的 `moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go` 一份表同时服务聊天注册、控制台解析、帮助卡与别名管理；lunabot 的 `SekaiCmdHandler` 把区服/账号/抓包模式四类通用参数从业务剥离（`lunabot/src/plugins/sekai/handler.py:59-160`）。我们目前是一张 181 词的触发词表 + 手写 if 分发（`bdon/constants.py:327-528`、`main.py:525-722`），**应该保留单表，但把“参数归一化”和“帮助”也挂到同一张表上**。

2. **帮助即文档 + 每指令 `-help`**  
   Haruki 的 `-help` 在通用解析层拦截，读 `help/<path>.md` 自动补区服/别名两节，Drawing 出图失败降级纯文本（`Haruki-Cloud/internal/pjsk/handler/command_help.go:23-56`、`Haruki-Cloud/internal/i18n/help.go:10-24`）。lunabot 的 `lunabot/helps/*.md` 用 `###` 标题 + 第二行反引号自动生成“指令→帮助段落”映射，任意指令加 `help` 即渲染并缓存（`lunabot/src/plugins/utils/handler.py:2150-2233`）。我们已有全局帮助图（`main.py:3264-3283`、`bdon/templates/help.html`），但**没有每指令帮助**；这是低成本、高感知的兼容层。

3. **渲染缓存键 + 版本化 + 明确 TTL**  
   Haruki 的渲染键 = 规范化 payload 的哈希 + 显式 `Cache-Key-Version`，TTL 按端点规则（卡面/卡列表永久、profile 24h、SK 全线 12h、谱面 7 天、winrate 时间桶、event/detail 禁缓存）（`Haruki-Cloud/internal/pjsk/drawing/cache_helpers.go:54-73`、`Haruki-Cloud/internal/pjsk/drawing/cache_rules.go:36-230`、`Haruki-Cloud/internal/pjsk/drawing/directive.go:17-38`）。moebot 有渲染结果缓存（模板分层 TTL、256 MB/1024 条、LRU）与超像素自动降精度（`moebot-sekai/cmd/moebot-sekai/render_host.go:225-331,562-581`）。我们插件目前**每次渲染都重新走 t2i**，没有跨请求的结果缓存，字体还每页背 1.55 MB（`bdon/render.py:486-488`，实测 `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/res/noto-subset.b64.txt` 1,553,080 B）。

4. **榜线语义分层 + 多源预测的诚实产品行为**  
   Haruki 在契约层写死“同名 `speed` 在不同端点含义不同”，周回指标必须来自当前 rank 对应用户的 user trace，不能用 rank trace；预测多源分列、标注“仅供参考”、结束前 1 小时直接拒绝（`Haruki-Cloud/docs/sk-tracker-cloud-contract.cn.md:379-393`、`Haruki-Cloud/internal/pjsk/render/sk/controller_line_requests.go:54-110,254-267`）。lunabot 的预测每源独立 lock/缓存/重试，UI 展示预测时间、过期⚠️、冻结❄️，并保留 `history_final_score`（`lunabot/src/plugins/sekai/modules/sk_forecast.py:45-159,276-344`、`lunabot/src/plugins/sekai/modules/sk.py:407-425`）。**我们目前只有 30 秒快照，连“历史”都没有；要抄的是语义与诚实，不是直接抄预测源。**

5. **图片发 URL/文件、不内联 base64；渲染失败一律文本降级**  
   Haruki 的 Bot v2 响应是单条 Noise 消息、上限 65535 字节，注释里记录了 3.7.3 事故，所以图片永远转 URL（`Haruki-Cloud/internal/pjsk/handler/image_result.go:9-44`）。moebot 每条榜单指令都有 `formatXxxText` 兜底（如 `moebot-sekai/internal/plugins/moesekai/commands/ranking.go:757-823`）。我们插件的组卡已经做到“图失败转文本”（`main.py:2844-2846`），但榜线/公告/卡组本来就是文本，**应该统一成“图优先、文本兜底”，而不是按指令随意决定**。

### 1.4 一页结论

- **主干已对齐**：查卡/卡面/查曲/谱面/曲绘/活动列表/卡池/贴纸/绑定/解绑/组卡这 11 条 Haruki 指令，我们已有对应触发词与核心行为（详见 §4）。
- **真正的差距不在“查询”，在“榜线历史、隐私/多绑定、别名审核、活动成长、预测”**：这五类需要新数据链路，不是改别名能解决的。
- **P0 先做三组事**：补 Haruki 别名与参数归一化、把榜线输出成图并默认隐藏玩家名、修后端 `ranks` 缓存键排序与客户端限速。其余按 P1/P2 排。
- **不要为了“像 Haruki”引入第二套渲染栈或 PJSK 专属玩法**（烤森、5v5、3D 服装、逮捕、抓包）。我们的产品是邦多利，不是 PJSK 换皮。

---

## 2. 三方（+我们）架构对比

> 说明：标题写“三方”是因为三个前辈是参照系；表里加“我们”一列，方便维护者一眼看到取舍。所有结论均可在 §2.2 的证据索引中找到出处。

### 2.1 对比表

| 维度 | 我们（HotaruBot） | Haruki-Cloud | lunabot | moebot-sekai |
|---|---|---|---|---|
| **语言/运行时** | Go 1.27（cloud）+ Python（AstrBot 插件）+ Node 22（worker） | Go 1.27 | Python / NoneBot2 | Go 1.27.4 |
| **Web/框架** | `net/http` + `ServeMux`（cloud）；AstrBot Star 插件 | Fiber v3 + Ent v0.14.6 + Redis | NoneBot2 + OneBot v11 适配器 | 自研 bot 引擎（ZeroBot v1.8.2 兼容）+ Connect 控制台 + Vue SPA |
| **存储** | SQLite WAL 四表：`bindings`/`save_imports`/`cache`/`deck_jobs`；写 1 读 4 | PostgreSQL/MySQL/SQLite，7 个 Ent 客户端；PJSK 库无 ranking 表 | SQLite（榜线每活动一库，WAL）+ FileDB（5s 批量落盘） | SQLite（ncruces WASM，无 cgo）+ sqlite-vec，迁移 0001-0008 |
| **缓存** | L1 进程内 LRU（512 条/单条 2 MiB/总 64 MiB）+ L2 SQLite TTL + 每 key singleflight；L2 命中按剩余 TTL 回填 | Redis + PG `image_cache_entries`/`render_cache_index` + 对象存储；渲染键版本化 | 榜线 DB→内存（以 DB mtime 为版本）→gameapi 兜底；Painter 内容 hash PNG 缓存 | 渲染结果缓存（模板分层 TTL、256 MB/1024 条、LRU）+ 并发预算（默认 2 并发/排队 8） |
| **部署** | cloud（:8081）+ 自建 moenotes-api（127.0.0.1:8080）+ haneoka-worker（:8082）+ AstrBot + t2i；内网 | 单二进制三角色；Drawing/Tracker/deck-service/Toolbox 均为外部服务 | bot 进程 + 7 个旁挂服务（HTTP + 共享 SQLite） | 两容器：moebot-sekai（:8080/:9466）+ moebot-render（:50051/:51051）；cgo 构建 |
| **指令层** | 单正则 181 词（按长度倒序、ASCII 词尾边界）+ 可选区服前缀 + 手写 if 分发 | manifest 下发 → 客户端前缀树 → `POST /api/v2/bot/:botId/pjsk/<path>`；端点校验 `matched_command`；`-help` 通用拦截 | `CmdHandler`（on_command+aliases）+ `SekaiCmdHandler` 对“命令×5 区服×prefix_arg”笛卡尔展开；`lunabot/helps/*.md` 即帮助 | `moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go` 单表 + 区服/WL 自动展开 + `yieldToLongerCommand`（长指令让位）+ 控制台别名 |
| **绘图** | Jinja2（autoescape、trim/lstrip、num/pct）+ `PageRenderer` → AstrBot `html_render`（默认）或直连 t2i；19 个页面模板 + 3 共享；谱面用 SVG | 独立 Drawing 服务（不在仓库）；Cloud 只发 C13 指令头、收 `ArtifactRef`/字节；图片转 URL | 自研 PIL Widget 布局引擎 + Painter 进程池 + 内容 hash 缓存；matplotlib 折线；Playwright 截谱面 SVG/Markdown | Rust/Skia `moebot-render`（gRPC）；Go 组件树 DSL + YAML 模板；每模板 testdata/snapshots + pixelmatch/SSIM 比对 |
| **榜线** | 上游快照 + 30 秒 TTL + singleflight；原样透传 JSON；**无历史、无预测** | 实时打 Event-Tracker v2（query/check-room/line/speed/trace）；Cloud **不存榜线**；预测多源 | `event_tracker` 写 SQLite（TOP100 强制插、border 变化才写；60s/10s 双频）；bot 读同库；多源+本地 KNN/FDA 预测 | 消费公开 `rks-n.exmeaning.com` 的 `latest`/`churn`/`worldlink-*`；预测单源 `rk.exmeaning.com`；无历史 |
| **组卡** | 异步 job + 有界队列（默认 `max(16, 并发×8)`）+ Node/WASM worker；202 + 轮询 | 外部 deck-service（HTTP，自定义多段帧 + zstd）；Cloud 只做 userdata 缓存与转发 | 外部 C++ `sekai_deck_recommend_cpp` 包成 FastAPI；zstd 分段；按 weight 多实例负载均衡 | 进程内 cgo 静态链接 Team-Haruki C++ 引擎；`/deck-recommend/{snapshot,calculate}` |
| **订阅/推送** | 无 | 仅 `/烤森生日监听`（MySekai 材料）；**没有活动/榜线订阅** | 群订阅 + 用户 @ 订阅双层；退群自动清理 | 本次盘点未见（JSON 未列） |
| **可观测性** | `/healthz` 不碰 DB、`/readyz` Ping 双池、`/v1/status` 缓存/队列/上游计数、`/v1/admin/status`、`/v1/admin/cache/purge` | 命令日志/遥测；Redis 会话/去重/选举 key；错误分类 | `psutil`/`yappi`/`memray`（配置项）；日志 | Prometheus（:9466）+ 控制台仪表盘/统计/日志/备份 |

### 2.2 证据索引

- **我们**：`go.mod:1-15`、`internal/httpapi/server.go:26-55`、`internal/cache/cache.go:15-19,98-143`、`internal/store/store.go:92-138`、`internal/service/service.go:70-90,102-175`、`internal/service/deck.go:88-102,162-193`、`docs/architecture.md:13-21,113-122,150-155`；插件 `bdon/constants.py:327-528`、`main.py:182-204,515-722`、`bdon/render.py:428-495`。
- **Haruki**：`Haruki-Cloud/go.mod:3-14`、`Haruki-Cloud/docs/architecture.cn.md:51-69,562-617`、`Haruki-Cloud/docs/database-schemas.cn.md:273-506`、`Haruki-Cloud/internal/server/run.go:20-29`、`Haruki-Cloud/docs/pjsk-command-system.cn.md:21-53`、`Haruki-Cloud/internal/handler/bot_route.go:24-42`、`Haruki-Cloud/internal/handler/handler.go:104-117`、`Haruki-Cloud/internal/pjsk/handler/sekai_registry.go:262-283`、`Haruki-Cloud/internal/pjsk/drawing/directive.go:17-38`、`Haruki-Cloud/internal/pjsk/drawing/cache_helpers.go:54-73`、`Haruki-Cloud/internal/pjsk/drawing/cache_rules.go:36-230`、`Haruki-Cloud/internal/pjsk/sekai/client_tracker.go:99-167`、`Haruki-Cloud/internal/pjsk/render/deck/remote_engine_http.go:279-292`、`Haruki-Cloud/internal/pjsk/handler/image_result.go:9-44`。
- **lunabot**：`lunabot/pyproject.toml`、`lunabot/src/plugins/utils/handler.py:2059,2105,2150-2233`、`lunabot/src/plugins/sekai/handler.py:59-160`、`lunabot/src/services/event_tracker/main.py:156-201,261-297`、`lunabot/src/services/event_tracker/sql.py:7`、`lunabot/src/plugins/sekai/modules/sk_sql.py:7`、`lunabot/src/plugins/draw/plot.py`、`lunabot/src/plugins/draw/painter.py:775,1675`、`lunabot/src/services/sk_forecast/fda_forecaster.py:84-295`、`lunabot/src/services/deck_recommender/serve.py:31-70`。
- **moebot**：`moebot-sekai/go.mod:1-3`、`moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go`、`moebot-sekai/internal/plugins/moesekai/commands/register.go:157-172`、`moebot-sekai/internal/plugins/moesekai/ranking/client.go:29-36,220-223`、`moebot-sekai/cmd/moebot-sekai/render_host.go:225-331,562-581`、`moebot-sekai/internal/app/render.go:7-13`、`moebot-sekai/internal/ui/tree/tree.go:1-60`、`moebot-sekai/internal/deck/engine/`、`moebot-sekai/Dockerfile`、`moebot-sekai/deploy/docker-compose.yml`。

### 2.3 四种取舍

**【事实】Haruki 是“云端薄、外围厚”。** Cloud 不画图、不存榜线、不组卡，把四件事分别交给 Drawing、Tracker、deck-service、Toolbox；好处是多 bot/多端共享、职责清晰；代价是 4+ 个外部服务、Noise/MsgPack/响应选举等协议复杂度（`Haruki-Cloud/docs/architecture.cn.md:562-617`、`Haruki-Cloud/api/bot/pjsk/response_election.go:20-39`）。

**【事实】lunabot 是“单体 bot + 旁挂服务 + 共享 SQLite”。** 开发快、部署简单；代价是跨进程 SQLite 是隐式契约（`lunabot/src/services/event_tracker/sql.py:7` 与 `lunabot/src/plugins/sekai/modules/sk_sql.py:7` 两处硬编码同一路径），改路径必须同步；`event_tracker_v2` 因 DB 路径不同写了但 bot 读不到（`lunabot/src/services/event_tracker_v2/database/query.py:11`）。

**【事实】moebot 是“单体 bot + 独立 Skia 渲染”。** 渲染质量/性能好（组件树 + 快照测试 + 超像素降精度），但需要 Rust/Skia 服务、cgo 构建、两容器，且 render 不在本仓库，跨仓库改动缺契约测试（`moebot-sekai/cmd/moebot-sekai/render_host.go:225-331`、`moebot-sekai/internal/cards/chart/svg.go:1-30`）。

**【推断】我们的组合是“云端做数据与任务、插件做指令与渲染”。** 边界比 Haruki 粗、比 lunabot 清晰；但云端不掌握最终观感，渲染质量/缓存策略都在 Python 插件里。**这意味着：榜线/组卡的数据能力可以继续加在 cloud，但“像 Haruki”的观感必须靠插件模板与渲染缓存解决，不能只改后端。**

### 2.4 对我们的启示

1. **不要把 cloud 做成 Haruki 那样的“薄云端”。** 我们已经在 cloud 承担缓存、存档加密、组卡队列；这些是邦多利场景的差异化能力，应该继续做厚，而不是把榜线也推给外部 Tracker。
2. **指令层学 Haruki/moebot 的“单表 + 自动展开”，不要继续堆 if。** 当前 `main.py:525-722` 已经 200 行；每加一个 Haruki 指令就要加分支，维护成本会指数上升。
3. **榜线必须自存历史。** Haruki 不存是因为它有 Tracker；我们没有，所以“抄 Haruki 的榜线图”必须先抄 lunabot 的采集，而不是抄 Haruki 的薄云端。
4. **渲染学缓存，不学第二套渲染栈。** Haruki 的 C13 缓存键/moebot 的结果缓存可以借鉴；Rust/Skia + gRPC 不适合我们当前的 t2i 体系。

---

## 3. 当前 HotaruBot 架构

### 3.1 架构图

```mermaid
flowchart LR
  subgraph Chat["聊天侧"]
    U["QQ / OneBot 用户"]
    AB["AstrBot >=4.5.0<br/>astrbot_plugin_bdon v1.10.0"]
  end
  subgraph Render["渲染与素材"]
    T2I["astrbot-t2i<br/>现有 .54 机器"]
    ASSET["assets.bdon.moe<br/>卡面 / 曲绘 / 贴纸"]
  end
  subgraph Cloud["内网 cloud（单实例）"]
    API["ournotes-cloud<br/>Go net/http :8081"]
    L1["L1 内存 LRU<br/>512 条 / 2 MiB / 64 MiB"]
    L2["L2 SQLite cache<br/>TTL"]
    SF["singleflight"]
    RT["upstream.Router<br/>gateway / openplatform / hybrid"]
    DB[("SQLite WAL<br/>bindings / save_imports<br/>cache / deck_jobs")]
    Q["组卡有界队列<br/>DECK_QUEUE_SIZE"]
  end
  subgraph Up["上游与 worker"]
    GW["moenotes-api<br/>127.0.0.1:8080"]
    OP["StarMoe Open Platform<br/>saves:read + 查询兜底"]
    WK["haneoka-worker<br/>Node 22 + WASM :8082"]
    DATA[("deck-data<br/>intl / jp")]
  end
  U --> AB
  AB -->|"Bearer CLOUD_API_KEY"| API
  AB -->|"HTML 截图"| T2I
  AB -->|"模板图片直链"| ASSET
  API --> L1 --> L2 --> SF --> RT
  RT -->|"gateway"| GW
  RT -->|"可重试失败回退"| OP
  API --> DB
  API --> Q
  Q -->|"POST /v1/recommend"| WK
  WK --> DATA
  API -->|"saves:read"| OP
```

> 图中的端口/服务来自 `deploy/docker-compose.yml:6-77` 与 `docs/architecture.md:13-21`；`astrbot-t2i` 部署在 .54 机器，来自 `docs/architecture.md:21`。
>
> 插件 `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/metadata.yaml:7` 要求 AstrBot `>=4.5.0`；`docs/deployment.md:8` 建议 4.10.4+。

### 3.2 关键数据流

#### 3.2.1 查档（profile）

1. 插件 `查资料` → `CloudClient.profile()` → `GET /v1/profile/{region}/{profileId}`（`bdon/cloud.py:195-199`、`internal/httpapi/server.go:32`）。
2. cloud 先查 L1；未命中进入 singleflight，在 singleflight 内**二次检查 L1/L2**；L2 命中按剩余 TTL 回填 L1（`internal/cache/cache.go:106-135`）。
3. 仍未命中 → `upstream.Router` → gateway；transport/超时/429/5xx 才回退开放平台，400/401/403/404 不回退（`internal/upstream/router.go:83-127`、`internal/upstream/upstream.go:35-47`）。
4. 成功后写 L2 + L1，默认 TTL 10 分钟（`internal/config/config.go:80`、`internal/cache/cache.go:132-136`）。

#### 3.2.2 查榜（ranking）

1. 插件 `查榜`/`榜线` → `_handle_cloud_query()`（`main.py:2674-2689`）→ `CloudClient.event_ranking()`（`bdon/cloud.py:241-246`）。
2. cloud `GET /v1/event/{region}/{eventId}/ranking?ranks=...`（`internal/httpapi/server.go:36`）→ `handleEventRanking()`（`internal/httpapi/handlers.go:100-117`）→ `Service.EventRanking()`（`internal/service/query.go:126-153`）。
3. 缓存 key 为 `event:<region>:<eventId>:<ranks 逗号串>`，TTL 默认 30 秒；singleflight 合并后**原样透传上游 JSON**（`internal/service/query.go:145-152`、`internal/config/config.go:81`）。
4. 插件 `_format_ranking()` 只取前 20 条输出「#名次 名字 点数」纯文本（`main.py:2703-2717`）。

#### 3.2.3 绑定 + 存档

1. 插件 `绑定存档` → `_handle_binding()`：校验 ID 形状 → 云端 `POST /v1/bindings`（若配置）→ 本地保存 `region/profile_id/save_server/bound_at`（`main.py:1599-1684`、`bdon/profile.py:479-556`）。
2. `导入存档` → `POST /v1/saves/import`（`main.py:2502-2546`、`internal/httpapi/server.go:45`）。
3. cloud 从开放平台 `saves/{intl|jp}/{accountId}` 下载 gzip → 解压取 `_player`（上限 8 MiB gzip / 32 MiB JSON）→ 摘要 + AES-256-GCM 加密原文落库（`internal/upstream/openplatform.go:68-70`、`internal/service/save.go:32-114`）。
4. API 只返回摘要，不返回原始 `_player`（`docs/api.md:126`、`internal/service/save.go:116-122`）。

#### 3.2.4 组卡（deck）

1. 插件 `组卡` → `_handle_deck_command()` 解析参数 → `POST /v1/deck/jobs`（`main.py:2848,2980-3033`、`bdon/cloud.py:306-316`）。
2. cloud 校验绑定与已导入存档 → 建 job → 入有界队列；满则立即 429 `deck_queue_full` + `Retry-After: 5`，并把 job 写 `failed`（`internal/service/deck.go:52-102`）。
3. `DECK_MAX_CONCURRENT` 个 goroutine 消费；每个任务解密存档、整包序列化 `_player`，`POST {HANEOKA_WORKER_URL}/v1/recommend`；单任务超时 10 分钟（`internal/service/deck.go:162-193`、`internal/service/save.go:168-184`）。
4. 插件轮询 `GET /v1/deck/jobs/{jobId}`；完成后 `build_deck_view()` + `bdon/templates/deck_result.html` 出图，失败降级 `format_deck_text()`（`bdon/cloud.py:327-329`、`main.py:2811-2846`、`bdon/deck.py:970-1297`）。

### 3.3 单点与瓶颈

| # | 单点/瓶颈 | 现状 | 影响 | 证据 |
|---|---|---|---|---|
| 1 | **cloud 单实例** | SQLite + 进程内 L1 + 进程内熔断/队列；`/v1/status` 直接把进程内计数当全局状态 | 水平扩展前必须换共享缓存/存储；多实例会各自熔断、各自排队 | `docs/architecture.md:150-155`、`internal/service/service.go:102-175` |
| 2 | **网关 1 req/s/账号，cloud 不主动限速** | `HTTPClient` 支持 `rate.Limiter`，但 Gateway/OpenPlatform 构造都传 `0`，limiter 恒为 nil；实际只有并发上限 8 | 突发多 key 会撞上游 429 → 回退开放平台，额外消耗开放平台配额 | `internal/upstream/httpclient.go:31-37,64-68`、`internal/upstream/gateway.go:18`、`internal/upstream/openplatform.go:18`、`docs/architecture.md:113-122` |
| 3 | **榜线只有 30 秒快照** | 无历史表、无采样任务、无预测；SQLite 只有四张表 | 无法做 Haruki 的榜线图/涨势/时速/查房/预测；只能“查当前榜” | `internal/service/query.go:126-153`、`internal/store/store.go:92-138`、`README.md:153`、`docs/architecture.md:186-188` |
| 4 | **榜线缓存 key 的 ranks 未排序** | `joinInts(ranks)` 直接拼；`/v1/profiles` 已 `sort.Strings` | 同一组名次不同顺序各打一次上游 | `internal/service/query.go:145`、`internal/service/query.go:81-82` |
| 5 | **组卡每次任务都重新解密 + 整包序列化** | `playerObject()` 每次 `Decrypt` + `json.Decode`；worker 请求体带完整 `player` | 存档数 MB 时 CPU/内存开销重复；队列深时放大 | `internal/service/deck.go:166-183`、`internal/service/save.go:168-184` |
| 6 | **worker 内存重** | 每线程独立 WASM 实例 + 数据集，约 200–300 MB；默认 2 线程 | 并发受机器内存限制；扩容是加机器不是加 goroutine | `docs/architecture.md:94-96` |
| 7 | **t2i 是渲染单点** | 插件默认走 AstrBot `html_render`；只有配置了 `render_endpoint` 才有直连回退；**超时直接抛错，不走回退** | t2i 超时/挂掉时，配了回退也可能直接“图片渲染失败” | `bdon/render.py:378-392,404-411`、`main.py:327-334` |
| 8 | **每页 1.55 MB 字体** | `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/res/noto-subset.b64.txt` 实测 1,553,080 B；`PageRenderer.render` 每页注入 | 每张图上传 payload 至少 1.5 MB；`_escape_jinja` 还要对整串做 3 次 replace | `bdon/render.py:486-488,299-309` |
| 9 | **列表无上限** | `LIST_PAGE_SIZE=10_000`；宽泛关键词可能渲染几十上百张卡 | 页面极高、渲染慢、图片大；`search.parse_page` 仍被 `search.resolve` 调用（`bdon/search.py:232`），但 `LIST_PAGE_SIZE=10_000` 让分页几乎不触发 | `bdon/constants.py:15`、`bdon/search.py:16-19,50-56` |
| 10 | **素材站是外部依赖** | 模板图片直链 `assets.bdon.moe`，渲染机必须能访问 | 素材站故障时页面只剩占位/文字 | `bdon/assets.py:55-179`、`bdon/templates/_macros.html:2-12` |
| 11 | **无订阅/推送** | 没有任何订阅表或轮询任务 | 用户无法被提醒活动/榜线/公告 | `README.md:153`、`docs/architecture.md:186-190` |
| 12 | **未见可观测性指标导出** | 只有 `/v1/status` JSON 与请求日志；本次未发现 Prometheus/tracing 导出 | 故障发现靠人看；队列深度/回退率无法告警 | `internal/httpapi/middleware.go:18-58`、`internal/service/service.go:102-175` |

**【推断】最优先的两个瓶颈不是“功能少”，而是“上游限速”和“渲染成本”。** 前者会让功能越多越容易 429；后者会让用户越多渲染越慢。榜线历史是第三优先，因为它需要新存储与采样，周期最长。

---

## 4. Haruki 指令兼容矩阵

### 4.0 口径与统计

本文按 Haruki-Cloud 源码中的用户可见指令概念逐条对照：`internal/pjsk/handler/*.go` 的 `sekaiHandlers` 共 117 个 handler、97 个直接写出的 `Path:` 字面量（另有 `visibilitySettingHandler` 等以参数传入的 path；提取命令见 §8.1）；矩阵按用户可见指令概念归并（同一功能的开关/模式合并、别名不单列），共 **110 条**（§4.6 的 15 条烤森指令合并在一个表格行内展示）。状态只有四类：

- **完全一致**：触发词已存在，核心语义一致；参数子集差异写在“现状/备注”。
- **需别名**：能力已存在，只差触发词、参数归一化或输出形态；**不新增数据链路**。
- **需新实现**：需要新数据、新存储、新页面或新外部能力。
- **不适用**：邦多利没有对应玩法/数据，明确不实现并写原因。

> **先纠正一个常见误解**：盘点要求把“查卡、抽卡”列为不适用例子；按代码现状，这两类在邦多利**有对应实现**——插件已有 `查卡`、`查支援卡`、`查卡池`、`模拟抽卡`（`bdon/constants.py:327-421`、`main.py:1217-1265`）。因此本文把“查卡”标为完全一致，把“抽卡”视为已覆盖的扩展能力。真正不适用的是**烤森（MySekai）、5v5 胜率、3D 服装、逮捕、抓包**等 PJSK 专属玩法。
>
> 如果按“PJSK 专属语义”而不是“指令名”判定：负数新卡序号、`mnr1` 箱活、MASTER/APPEND 谱面、5v5、烤森、3D 服装、逮捕、抓包都不适用；但“查卡”和“抽卡”这两个动作本身在邦多利有对应实现，不能整条标不适用。

### 4.1 查询：卡牌 / 歌曲 / 活动 / 卡池

| Haruki 指令 | 我们现状 | 状态 | 落地动作 | 优先级 |
|---|---|---|---|---|
| `/查卡` | 已有 `查卡/查牌/查卡牌/查卡面`；详情/列表；`#ID` 可用；负数新卡序号与 `mnr` 箱活不适用 | 完全一致 | 保持；补 `#ID`/列表回归测试 | P0（已覆盖） |
| `/贴纸` | Haruki `Haruki-Cloud/internal/pjsk/handler/stamp.go:21-23` 定义 `/贴纸`；我们已有 `查贴纸/查貼紙/查貼圖/查表情/查表情包`，单条发 PNG 原图、多条列表（`bdon/constants.py:358-363`、`main.py:3419-3432`、`main.py:3465-3490`） | 完全一致 | 保持 | P0（已覆盖） |
| `/卡牌列表` | 无独立列表模式；`查卡` 无关键词只显示最近 20（`bdon/constants.py:35-38`） | 已落地（别名） | 2026-12-09 已加 `卡牌列表/cards/card-list` → `card`；空参数走列表 | P0 |
| `/查箱` | 无持有/未持有筛选；云端 `GET /v1/inventory/{bindingId}` 有 `memberCardIds`（`docs/api.md:128-130`） | 需新实现 | 新增 `card_box` 视图，按 `memberCardIds` 过滤；复用 `bdon/templates/card_list.html` | P1 |
| `/卡面` | `ART_COMMANDS["卡面"]="card"`，直接发原图（`bdon/constants.py:522-527`、`main.py:3041`） | 完全一致 | 保持 | P0（已覆盖） |
| `/查服装` | 无 3D 服装；MasterData 75 张表无服装表（`bdon/constants.py:232-324`） | 不适用 | 不实现；原因：邦多利无 3D 服装系统 | — |
| `/查曲` | 已有 `查曲/查歌/歌曲/song/music`；`ma/apd/28 位自制谱` 不适用 | 完全一致 | 保持；补 `#ID` 回归测试 | P0（已覆盖） |
| `/歌曲列表` | 无全量/定数表；无关键词只显示最近 20 | 需新实现 | 新增 `song_list` 全量/定数视图；设硬上限（不恢复分页） | P1 |
| `/谱面` | 已有 `谱面/谱面预览/查谱`；仅 EZ–EX（`bdon/constants.py:189-192`） | 完全一致 | 保持；`ma/apd` 给友好错误 | P0（已覆盖） |
| `/查物量` | 无反向按物量搜曲；`build_sheet` 返回 `note_count`（`bdon/chartsheet.py:782-816`） | 需新实现 | 扫 `charts/` 缓存建索引；注意该目录无淘汰（`main.py:371-382`） | P2 |
| `/查bpm` | 歌曲详情含 BPM；无独立文本命令 | 已落地（别名） | 2026-12-09 已加 `查bpm` → `song`；输出为详情图，不是纯文本 | P2 |
| `/bpms` | 无 BPM 搜索 | 需新实现 | 基于歌曲表建 BPM 索引 | P2 |
| `/曲绘` | 已有 `曲绘/查曲绘`；唯一命中发原图，多条回列表（`main.py:979-1053`） | 完全一致 | 保持 | P0（已覆盖） |
| `/歌曲奖励` | 存档有歌曲通关/FC/AP（`bdon/save.py:207-254`），奖励领取状态待验证 | 需新实现 | 先验证 `_player` 奖励字段；再做页面 | P2 |
| `/打歌进度` | 已有 `查歌曲进度/歌曲进度` | 已落地（别名） | 2026-12-09 已加 `打歌进度/打歌信息/progress` → `song_progress` | P0 |
| `/b30` | 无 Rating/B30；Haruki 自身也固定回复「暂不提供」（`Haruki-Cloud/internal/pjsk/handler/rating.go:11-24`） | 不适用 | 不实现；原因：邦多利无 PJSK Rating | — |
| `/活动` | 已有 `活动/event`；无 `当期/上期/下期/-1/+1` 选择器 | 需别名 | 新增活动选择器解析；复用 `_resolve_event()`（`main.py:3348-3376`） | P1 |
| `/活动列表` | 已有 `活动一览/活动列表`（`bdon/constants.py:358-359`） | 完全一致 | 保持 | P0（已覆盖） |
| `/活动记录` | 无；存档是否含活动履历待验证 | 需新实现 | 先验证存档；若无则新增采集 | P2 |
| `/活动规划` | 无；需活动 PT 模型 + 组卡 | 需新实现 | 先做 PT/消耗模型，再接组卡 | P2 |
| `/卡池` | 已有 `查卡池/卡池/招募/转蛋`；详情/搜索/当前池 | 完全一致 | 保持 | P0（已覆盖） |
| `/查背包` | 无；存档物品字段待验证 | 需新实现 | 先验证 `_player` 物品；再做分类页 | P2 |
| `/生日` | 原始 `MasterCharacter` 已有 `_birthdayMonth`/`_birthdayDay`（`D:/Users/桌面/astrbot-work/out/MasterCharacter.json` 首行 11/22），但插件 `_build_characters` 未读（`bdon/models.py:1708-1737`） | 需新实现 | 补模型字段 + 生日页面 | P2 |
| `/虚拟live` | 无虚拟 Live 表/模型 | 不适用 | 不实现；原因：邦多利无虚拟 Live | — |

### 4.2 个人资料 / 绑定 / 隐私

| Haruki 指令 | 我们现状 | 状态 | 落地动作 | 优先级 |
|---|---|---|---|---|
| `/个人信息` | 已有 `查资料/个人资料/profile`；1160×688 横版资料卡（无竖屏） | 已落地（别名） | 2026-12-09 已加 `个人信息/个人中心`；核心行为已覆盖（`bdon/constants.py:439-455`） | P0 |
| `/绑定` | 已有 `绑定/绑定存档`；云端建绑定 + 本地保存（`main.py:1599-1684`） | 完全一致 | 保持 | P0（已覆盖） |
| `/绑定列表` | `BindingStore` 单绑定（`bdon/profile.py:479-556`）；云端可按平台用户列出（`bdon/cloud.py:264-269`） | 需新实现 | 扩展为多绑定；新增列表文案 | P1 |
| `/查uid` | 邦多利无游戏 UID；profileId 即公开标识（`docs/api.md:29-33`） | 不适用 | 不实现；可用 `查资料` 显示 profileId | — |
| `/绑定交换` | 无多绑定顺序 | 需新实现 | 依赖多绑定模型 | P2 |
| `/解绑` | 已有 `解绑/解绑存档` | 完全一致 | 保持 | P0（已覆盖） |
| `/默认绑定` | 无多绑定/默认 | 需新实现 | 依赖多绑定模型 | P2 |
| `/清除默认绑定` | 同上 | 需新实现 | 同上 | P2 |
| `/隐藏id /显示id` | 无输出打码；profileId 直接显示 | 需新实现 | 新增用户设置 + 输出层打码 | P1 |
| `/隐藏sk /显示sk` | 无可见性开关 | 需新实现 | 与隐私设置一起做 | P1 |
| `/隐藏个人信息 /显示个人信息` | 无 | 需新实现 | 同上 | P1 |
| `/隐藏逮捕 /显示逮捕` | 无逮捕玩法 | 不适用 | 不实现 | — |
| `/隐藏全部 /显示全部` | 无 | 需新实现 | 聚合开关 | P1 |
| `/隐私设置` | 无 | 需新实现 | 六项设置总览（可裁剪为邦多利四项） | P1 |
| `/隐藏抓包 /展示抓包` | 邦多利无抓包；存档是授权导入 | 不适用 | 不实现；语义不同 | — |
| `/隐藏烤森抓包 /展示烤森抓包` | 无烤森 | 不适用 | 不实现 | — |
| `/抓包状态` | 无抓包；可显示存档导入状态 | 不适用 | 不映射；建议新增「存档状态」P1 | — |
| `/烤森抓包` | 无烤森 | 不适用 | 不实现 | — |
| `/注册时间` | 无；`_player` 是否有注册时间待验证 | 需新实现 | 先验证字段 | P2 |
| `/逮捕` | 无逮捕 | 不适用 | 不实现 | — |
| `/逮捕难度` | 无逮捕 | 不适用 | 不实现 | — |
| `/谱面样式` | 谱面模板固定配色（`bdon/templates/chart_preview.html`） | 需新实现 | 加 `black/white` 主题参数 | P2 |
| `/时区` | 当前按区服时区（`bdon/constants.py:101-138` 的 `timezone`） | 需新实现 | 用户时区设置 + 格式化 | P2 |
| `/上传个人信息背景` | 资料卡固定画布（`bdon/templates/profile.html:22`） | 需新实现 | 新增背景存储/裁剪 | P2 |
| `/清除个人信息背景` | 同上 | 需新实现 | 同上 | P2 |
| `/调整个人信息背景` | 同上 | 需新实现 | 同上 | P2 |
| `/自定义个人信息` | 无 | 需新实现 | 自定义资料卡 | P2 |
| `/信息面板` | 无透明 PNG 面板 | 需新实现 | 新模板 | P2 |
| `/pjsk验证` | 绑定用公开 profile 校验（`internal/service/binding.go:32-44`），无验证码 | 不适用 | 不实现 | — |
| `/pjsk验证列表` | 同上 | 不适用 | 不实现 | — |

### 4.3 组卡 / 成长

| Haruki 指令 | 我们现状 | 状态 | 落地动作 | 优先级 |
|---|---|---|---|---|
| `/组卡` | 已有 `组卡/组队/deck`；goal 覆盖 `eventPoints/eventItems/score/skipScore/eventPointsSkip/power/battle/mission/challenge/challengePoints/challengeSkip`（`bdon/deck.py:25-66`） | 完全一致 | 保持；条件 DSL 为子集 | P0（已覆盖） |
| `/挑战组卡` | 有 `挑战` goal；Haruki 以角色为首参，我们以歌曲/挑战曲为首参 | 需别名 | 新增 `挑战组卡` → `deck_challenge`，默认 `goal=challenge`；适配角色参数 | P1 |
| `/长草组卡` | 有 `综合力` goal；无活动场景 | 需别名 | 新增 `长草组卡/最强组卡/最强卡组` → `deck_power`，默认 `goal=power` | P1 |
| `/加成组卡` | 无 bonus goal；worker 结果有 `bonusPercent`（`docs/api.md:255-260`） | 需新实现 | worker 增加 bonus 目标，或客户端对候选队伍按加成排序 | P1 |
| `/烤森组卡` | 无烤森 | 不适用 | 不实现 | — |
| `/实效` | 无技能倍率计算器 | 需新实现 | 用 `MasterLiveSkill` 等表做文本计算 | P2 |
| `/每日挑战` | 存档有 `mission`/`arena` 摘要（`internal/model/model.go:104-136`） | 需新实现 | 新增挑战进度页面 | P1 |
| `/角色加成` | 无 PJSK power bonus | 不适用 | 不实现 | — |
| `/区域道具` | 无区域道具 | 不适用 | 不实现 | — |
| `/羁绊` | 存档无羁绊 | 不适用 | 不实现 | — |
| `/队长次数` | 存档无队长统计 | 不适用 | 不实现 | — |
| `/cr任务` | 无角色等级任务 | 不适用 | 不实现 | — |
| `/控分` | 无；有 `score`/`challengePoints` goal | 需新实现 | 需分数模型 + 组卡 | P2 |
| `/自定义房间控分` | 无自定义房间 | 不适用 | 不实现 | — |
| `/歌曲meta` | 无歌曲 meta 对比 | 需新实现 | 用谱面/技能数据 | P2 |
| `/歌曲排行` | 无歌曲效率排行 | 需新实现 | 用 meta + 组卡 | P2 |

### 4.4 榜线 / 预测

| Haruki 指令 | 我们现状 | 状态 | 落地动作 | 优先级 |
|---|---|---|---|---|
| `/榜线` | 已有 `榜线/查榜`；默认 `1,10,100`（`main.py:2684`）；输出文本（`main.py:2703-2717`） | 需别名 | 默认档位、图输出、默认隐藏玩家名 | P1 |
| `/sk` | 无按玩家/UID 查；只有名次列表 | 需新实现 | 需全榜/玩家搜索；上游能力待验证 | P1 |
| `/查房` | 无 churn/周回 | 需新实现 | 需历史采样 | P2 |
| `/查水表` | 无停车区间 | 需新实现 | 需历史采样 | P2 |
| `/时速` | 无 | 需新实现 | 需历史采样 | P2 |
| `/日速` | 无 | 需新实现 | 需历史采样 | P2 |
| `/玩家追踪` | 无 | 需新实现 | 需历史采样 | P2 |
| `/排名追踪` | 无 | 需新实现 | 需历史采样 | P2 |
| `/榜线预测` | 无 | 需新实现 | 需历史 + 模型/外部源；邦多利外部源待验证 | P2 |
| `/胜率预测` | PJSK 5v5；邦多利无 | 不适用 | 不实现 | — |

### 4.5 别名 / 管理 / 订阅

| Haruki 指令 | 我们现状 | 状态 | 落地动作 | 优先级 |
|---|---|---|---|---|
| `/歌曲别名` | 无歌曲别名系统；插件只有角色别名 JSON（`bdon/aliases.py`），且无查询指令 | 需新实现 | 新增 `歌曲别名` 查询；数据源可复用 MasterData 标题/别名 | P2 |
| `/添加歌曲别名` | 无提交 | 需新实现 | 需审核表/权限 | P2 |
| `/删除歌曲别名` | 无 | 需新实现 | 管理员 | P2 |
| `/角色别名` | 只读 `bdon/aliases.py` + `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/res/character_aliases.json`；无查询指令 | 需新实现 | 新增查询 | P2 |
| `/添加角色别名` | 无 | 需新实现 | 审核 | P2 |
| `/删除角色别名` | 无 | 需新实现 | 管理员 | P2 |
| `/待审核别名` | 无 | 需新实现 | 审核队列 | P2 |
| `/同意别名` | 无 | 需新实现 | 审核 | P2 |
| `/拒绝别名` | 无 | 需新实现 | 审核 | P2 |
| `/批量拒绝别名` | 无 | 需新实现 | 审核 | P2 |
| `/别名提交者` | 无 | 需新实现 | 审核 | P2 |
| `/禁用别名提交` | 无 | 需新实现 | 审核 | P2 |
| `/back` | 无全局封禁 | 不适用 | 不实现；由 AstrBot 侧的黑名单/权限能力处理，不在本插件实现 | — |
| `/烤森生日监听` | 无烤森 | 不适用 | 不实现 | — |
| `/烤森生日取消监听` | 无烤森 | 不适用 | 不实现 | — |

### 4.6 烤森（MySekai）：全部不适用

邦多利没有 MySekai；插件 75 张 MasterData 表也没有烤森表（`bdon/constants.py:232-324`）。以下 15 条**全部不实现**：

| Haruki 指令 | 状态 | 原因 |
|---|---|---|
| `/烤森资源`、`/烤森总览`、`/烤森地图`、`/烤森对话列表`、`/烤森家具列表`、`/msf`、`/烤森首次制作`、`/烤森大门升级`、`/烤森唱片`、`/msb`、`/烤森商店`、`/烤森限时蓝图`、`/百景sk`、`/msp`、`/烤森合成表` | 不适用 | 邦多利无 MySekai/烤森玩法；无对应 MasterData 与存档字段 |

### 4.7 反向差异：我们已有、Haruki 没有

| 我们的能力 | Haruki 对应 | 说明 |
|---|---|---|
| `查支援卡` / `查snap` | 无独立查支援卡指令 | PJSK 组卡数据含 support deck/support card（`Haruki-Cloud/internal/pjsk/render/deck/types.go:167`、`Haruki-Cloud/internal/pjsk/render/deck/remote_engine_results.go:42-52`）；邦多利有支援卡（Snap），我们提供独立查询 |
| `查漫画` | 无 | 邦多利有加载四格漫画；`查贴纸` 已对应 Haruki `/贴纸`，见 §4.1 |
| `查图鉴` 总览 | 无 | Haruki 只有卡牌/活动/卡池列表，没有“图鉴总览” |
| `模拟抽卡` / `重置抽卡` | 无 | Haruki 只有卡池查询；我们有真实权重模拟与按用户计数（`bdon/gacha.py:224-256,404-494`） |
| `组卡歌曲` / `组卡活动` | 无独立指令 | Haruki 把歌曲/活动作为组卡参数；我们提供独立查询 |
| `查卡组`（活动编队） | 无独立指令 | Haruki 把活动编队放在个人信息/组卡里；我们提供 `查卡组 <活动ID> <玩家ID>` 文本查询 |
| `名片原图` | 有信息面板/自定义名片 | 我们直接发上游 PNG，Haruki 走 Drawing 合成 |
| `同步数据` | 无 | Haruki MasterData 自动更新；我们提供管理员强制同步 4 区服（`main.py:725-745`） |
| `帮助` 总览图 | 无全局帮助，只有 `-help` | 我们保留全局帮助图，同时补每指令 `-help` |

### 4.8 矩阵统计与解读

按本文矩阵的 110 条指令概念统计：

- **完全一致 11 条**（查卡、卡面、查曲、谱面、曲绘、活动列表、卡池、贴纸、绑定、解绑、组卡）。
- **需别名 8 条**（卡牌列表、查bpm、打歌进度、活动、个人信息、挑战组卡、长草组卡、榜线）；其中 `卡牌列表`/`查bpm`/`打歌进度`/`个人信息` 已于 2026-12-09 落地，`活动`/`榜线` 剩行为对齐（选择器/图输出），`挑战组卡`/`长草组卡` 仍未落地。
- **需新实现 52 条**（集中在榜线历史、隐私/多绑定、别名审核、活动成长、预测）。
- **不适用 39 条**（烤森 15 条、PJSK 专属成长/5v5/服装/逮捕/抓包/验证等）。

**【推断】这说明“查询主干”已经对齐，差距主要在“数据链路”而不是“指令表”。** 因此 P0 不应该去堆新功能，而应该先把 P0 的别名/参数做掉、把榜线输出成图、把后端限速与缓存键修好；否则新功能越多，上游 429 与渲染成本越先爆。

### 4.9 明确不适用清单（PJSK 专属）

| PJSK 专属能力 | 邦多利现状 | 处理 |
|---|---|---|
| 烤森 / MySekai（资源、地图、家具、蓝图、商店、生日监听等 15 条） | 无 MySekai；MasterData 75 张表无对应表（`bdon/constants.py:232-324`） | 不适用；不实现 |
| 5v5 胜率预测 | 邦多利有撃奏（`battle` goal），但不是 PJSK 5v5 | 不适用；不实现 |
| 3D 服装预览（`/查服装`） | 无服装表/模型 | 不适用；不实现 |
| 逮捕 / 逮捕难度 / 隐藏逮捕 | 无逮捕玩法 | 不适用；不实现 |
| 抓包 / Toolbox 上传（`/抓包状态`、`/隐藏抓包` 等） | 存档走 StarMoe Box + 开放平台授权导入，不是抓包 | 不适用；语义不同 |
| PJSK Rating / B30 | 无 PJSK Rating；Haruki 自身也固定回复「暂不提供」（`Haruki-Cloud/internal/pjsk/handler/rating.go:11-24`） | 不适用；不实现 |
| MASTER / APPEND 谱面、28 位自制谱 ID | 邦多利只有 EZ/NM/HD/EX 四档（`bdon/constants.py:189-192`） | 参数不适用；给友好错误 |
| 负数新卡序号、`mnr1` 箱活 | 邦多利卡池/活动编号语义不同 | 参数不适用；不实现 |
| 角色加成（power bonus）、区域道具、羁绊、队长次数、cr任务、自定义房间 | 邦多利无对应成长系统（当前 MasterData/存档摘要未见） | 不适用；不实现 |

> 再次强调：`查卡`、`抽卡` 不在此表，因为邦多利有成员卡、支援卡、卡池与模拟抽卡；不适用的是 PJSK 的**卡牌语义/参数**，不是“查卡”这个动作。

---

## 5. 兼容层设计

### 5.1 总原则

1. **只给已实现的能力加别名。** 不要先加 `cf`/`skp`/`ms*` 这类触发词再让用户看到“暂不支持”；这比不响应更伤体验。
2. **别名、参数、帮助、输出形态四件事在同一张表里声明。** 不要一个指令在 `bdon/constants.py`、`main.py`、`bdon/templates/help.html` 三处各写一遍。
3. **Haruki 的“图”与“文”要按场景统一，不按历史包袱。** 榜线/查房/预测应该是图；绑定/隐私应该是文；组卡图失败必须文本兜底。
4. **不照抄 Haruki 的协议复杂度。** 我们走 AstrBot/OneBot，不需要 Noise/MsgPack/响应选举；只需要“单表 + 归一化 + 帮助”。

### 5.2 指令表扩展（`bdon/constants.py`）

**落点**：`bdon/constants.py:327` 的 `COMMAND_ALIASES`。现有别名表（`COMMAND_ALIASES` 175 + `ART_COMMANDS` 4 + `SYNC_COMMANDS` 2）共覆盖 181 个触发词，新增 Haruki 别名只需追加；`_build_command_pattern()` 会按长度倒序自动拼进正则（`main.py:182-204`），无需改正则。

```python
# 建议：bdon/constants.py，追加到 COMMAND_ALIASES 之后
HARUKI_ALIASES = {
    # profile / progress
    "个人信息": "profile",
    "个人中心": "profile",
    "打歌进度": "song_progress",
    "打歌信息": "song_progress",
    "progress": "song_progress",
    # card list
    "卡牌列表": "card",
    "cards": "card",
    "card-list": "card",
    # ranking line
    "sk线": "ranking",
    "skl": "ranking",
    "sk-line": "ranking",
    # deck variants（需要 main.py 新增 kind 分支）
    "挑战组卡": "deck_challenge",
    "挑战组队": "deck_challenge",
    "长草组卡": "deck_power",
    "最强组卡": "deck_power",
    "最强卡组": "deck_power",
}
COMMAND_ALIASES.update(HARUKI_ALIASES)
```

> **落地状态（2026-12-09）**：`个人信息/个人中心`、`打歌进度/打歌信息/progress`、`卡牌列表/cards/card-list`、`查bpm` 已直接追加到 `COMMAND_ALIASES`（未新建 `HARUKI_ALIASES`）；`sk线`、`挑战组卡`、`长草组卡` 仍未落地，因为它们需要新的 kind 分支或默认 `goal`，不能只加别名。

配套改 `KIND_LABELS` / `KIND_COMMANDS`（`bdon/constants.py:529-577`）：

```python
KIND_LABELS.update({"deck_challenge": "挑战组卡", "deck_power": "最强组卡"})
KIND_COMMANDS.update({"deck_challenge": "挑战组卡", "deck_power": "长草组卡"})
```

**注意事项**：

- `sk` 裸词不要直接加。Haruki 的 `/sk` 是核心指令，但 `sk` 也是常见英文片段；建议只加 `sk查询/sk查分/sk-query`，或像裸 `图鉴` 一样要求区服前缀（`main.py:537-543` 已有先例）。
- `progress`/`cards`/`skl` 等英文裸词同理：正则已锚定行首（`main.py:197-201`），但仍可能误吞普通英文句子。本轮已落地的 `progress`/`cards` 与现有 `profile`/`song`/`card` 风格一致；**若线上出现误触发，优先删除英文裸词，不要改正则**；后续不再扩大英文裸词集合。
- `挑战组卡`/`长草组卡` 不是简单别名：它们需要默认 `goal` 与不同的首参语义。建议在 `bdon/deck.py` 增加 `DECK_VARIANTS`：

```python
# 建议：bdon/deck.py
DECK_VARIANTS = {
    "deck_challenge": {"goal": "challenge", "first_arg": "challenge_music"},
    "deck_power": {"goal": "power", "first_arg": "song"},
}
```

- `ART_COMMANDS`（`bdon/constants.py:522-527`）已覆盖 `卡面`；Haruki 的 `/卡面` 不需要新增。
- `SYNC_COMMANDS`（`bdon/constants.py:579`）与 Haruki 无关，保持。

### 5.3 参数归一化

#### 5.3.1 榜线名次

Haruki 支持 `1-10` 闭区间、一次最多 20 个（`Haruki-Cloud/internal/pjsk/handler/sk_parse.go:183-210`、`Haruki-Cloud/internal/i18n/locales/zh-CN/help/sk_line.md`）；moebot 另外支持 `1k`/`1w`/`#` 前缀（`moebot-sekai/internal/plugins/moesekai/commands/ranking.go:534-575`）。我们目前只接受逗号串，默认 `1,10,100`，最多 100 个（`main.py:2684`、`internal/service/query.go:126-153`）。

**建议新增 `bdon/params.py`（尚未创建）：**

```python
def parse_rank_spec(text: str, limit: int = 100) -> list[int]:
    """1,10,100 / 1-10 / 1k / 1w / #1 -> 排序去重的正整数列表。"""
    ...
    return sorted(set(values))
```

**插件侧调用点**：`main.py:2684`

```python
ranks = parse_rank_spec(tokens[1] if len(tokens) > 1 else "1,10,100")
data = await cloud.event_ranking(
    region, int(event_id_raw), ",".join(map(str, ranks))
)
```

**后端侧同时修缓存键**：`internal/service/query.go:145`

```go
sort.Ints(ranks) // 与 /v1/profiles 的 canonical key 一致（internal/service/query.go:81-82）
key := cache.Key("event", r, fmt.Sprintf("%d", eventID), joinInts(ranks))
```

> 只改插件不够：不同插件实例/不同用户传不同顺序仍会各打一次上游。两端都排序，才能共享缓存。

#### 5.3.2 活动选择器

Haruki 支持 `当期/上期/下期`、相对序号 `-1/+1`、`event123`、`mnr1` 箱活（`Haruki-Cloud/internal/i18n/locales/zh-CN/help/event.md`）。我们目前只支持关键词/ID（`main.py:3348-3376`）。

**建议**：在 `bdon/search.py` 或 `bdon/models.py` 增加 `resolve_event_selector(text, events)`，返回 `event_id`；在 `_resolve_event()` 里优先解析选择器，再走关键词搜索。`mnr1` 是 PJSK 箱活语义，邦多利不适用，给明确错误即可。

#### 5.3.3 难度

Haruki 支持 `ez/nm/hd/ex/ma/apd` 与颜色词；我们只有 EZ–EX（`bdon/constants.py:189-204`）。`ma/apd` 不应静默映射到 EX，否则用户以为打的是 Master。

**建议**：在 `CHART_DIFFICULTY_WORDS`（`bdon/constants.py:194-204`）增加：

```python
"ma": "unsupported", "master": "unsupported",
"apd": "unsupported", "append": "unsupported",
```

解析层遇到 `unsupported` 返回：“邦多利只有 EZ/NM/HD/EX 四档，没有 MASTER/APPEND。” 组卡侧同样处理 `bdon/deck.py:1-23` 的难度词表。

#### 5.3.4 输出形态

| 场景 | Haruki | 我们 | 兼容策略 |
|---|---|---|---|
| 榜线 | 图；Haruki 的 `/榜线` 以档线/PT 为主（`Haruki-Cloud/internal/i18n/locales/zh-CN/help/sk_line.md`） | 文本，显示名字（`main.py:2703-2717`） | 新增 `bdon/templates/ranking.html`（建议，尚未创建）；默认隐藏名字；文本兜底 |
| 查资料 | 图（横/竖屏） | 图（1160×688 固定横版） | 保持横版；竖屏需新模板（P2） |
| 组卡 | 图 | 图，失败文本（`main.py:2844-2846`） | 保持，补候选表/署名 |
| 绑定/隐私 | 文本 | 文本 | 直接兼容 |
| 帮助 | 每指令 `-help` | 全局帮助图 | 保留全局，新增每指令 help |
| 图片传输 | URL（Noise 65535 上限） | AstrBot `event.image_result(path)` | 不内联 base64；不照抄 URL 规则 |

### 5.4 帮助文案

**落点**：`bdon/templates/help.html`（静态分组）与 `main.py:3264-3283` 的 `_render_help()`。

建议做两件事：

1. **在帮助图里加一组“Haruki 兼容写法”**：列出 `榜线`、`sk线`、`打歌进度`、`卡牌列表`、`挑战组卡`、`长草组卡` 等新增别名，并注明“Haruki 的 MASTER/APPEND、烤森、5v5 在邦多利不适用”。
2. **增加每指令 help**：在 `main.py` 解析出 `kind` 后、进入业务 handler 前拦截：

```python
# 建议：main.py，kind 解析之后、dispatch 之前
if args.strip().lower() in {"help", "-h", "-help", "--help", "帮助"}:
    yield event.plain_result(HELP_TEXT.get(kind, "该指令暂无帮助。"))
    return
```

`HELP_TEXT` 建议放在 `bdon/constants.py` 或新建 `bdon/help.py`（建议文件，尚未创建），键与 `KIND_COMMANDS` 对齐；测试断言“每个 kind 都有 help”。

> Haruki 没有全局 `/帮助`，只有 `-help`（`Haruki-Cloud/internal/i18n/locales/zh-CN/help/generic.md`）。我们反过来：保留全局帮助图（新用户友好），再补每指令 `-help`（老用户精确查询）。这是比 Haruki 更好的组合，不需要照抄它的“无全局帮助”。

### 5.5 地区前缀

**现状**：`REGIONS`/`REGION_ALIASES`/`resolve_region()` 已支持 Haruki 的 `jp/cn/tw/kr/en`，并额外支持 `hk/港台/繁中/台服/港服/港澳台/日服/韩服/国际服/global` 等（`bdon/constants.py:101-160`）。正则的区服前缀可选且可紧贴指令（`main.py:197-201`），所以 `jp查榜`、`jp 查榜`、`tw查卡` 都能命中。

**语义差异**：

- `cn` 是默认前缀，读 `hk-tw-mo` 表但显示简体；`tw/hk` 同一份数据但显示繁体；`jp` 日文；`kr` 韩文；`en` 英文（`bdon/constants.py:101-160`）。
- Haruki 的 `cn` 是国服、`tw` 是台服；邦多利的 `cn/tw/hk` 是同一服务器的不同脚本。**不要照搬 Haruki 的区服枚举**；保持现有映射，但在帮助里写清楚“cn=简体，tw/hk=繁体，jp=日文，kr=韩文，en=英文”。

**可选增强**：lunabot/moebot 有 `/pjsk服务器`（默认区服；lunabot `lunabot/src/plugins/sekai/handler.py:175-176`、moebot `moebot-sekai/internal/plugins/moesekai/commandparser/definitions.go:661-665`），Haruki 没有；我们也没有。建议新增 `/默认区服`（P2），存到 `BindingStore` 之外的设置文件（建议名 `settings.json`，尚未创建），不要污染绑定文件。

### 5.6 代码落点清单

| 目标 | 文件 | 现有锚点 | 改动 |
|---|---|---|---|
| Haruki 别名 | `bdon/constants.py` | `COMMAND_ALIASES:327` | 追加 `HARUKI_ALIASES`；同步 `KIND_LABELS/KIND_COMMANDS:529-577` |
| 指令正则 | `main.py` | `_build_command_pattern():182-204` | 无需改；新增测试断言所有别名可匹配 |
| 分发 | `main.py` | `on_bdon_message():515-722` | 新增 `deck_challenge/deck_power` 分支；把 `raw_command` 传给 `_handle_cloud_query` |
| 榜线参数 | `main.py` | `_handle_cloud_query():2674-2689` | 用 `parse_rank_spec()`；默认档位改为 Haruki 常用档 |
| 榜线输出 | `main.py` + `bdon/templates/ranking.html`（建议新增，尚未创建） | `_format_ranking():2703-2717` | 图优先；文本兜底；默认隐藏玩家名 |
| 活动选择器 | `main.py` / `bdon/search.py` | `_resolve_event():3348-3376` | 解析 `当期/上期/下期/-1/+1` |
| 组卡变体 | `bdon/deck.py` | `DECK_KINDS:25-66`、`parse_deck_args():362-786` | 增加 `DECK_VARIANTS` 与默认 goal |
| 帮助 | `bdon/templates/help.html`、`main.py` | `_render_help():3264-3283` | 加“Haruki 兼容写法”组；加每指令 help |
| 云端榜线缓存键 | `internal/service/query.go` | `EventRanking():126-153`、`joinInts():293-299` | `sort.Ints(ranks)` |
| 云端限速 | `internal/upstream/httpclient.go` | `NewHTTPClient():31-37` | 新增 `UPSTREAM_RPS` 配置，传非 0 值 |
| 云端组卡解密 | `internal/service/save.go` | `playerObject():168-184` | 可选：按 binding 缓存解密结果（注意内存与失效） |
| 测试 | `tests/test_commands.py`、`tests/test_cloud_and_deck.py` | 现有 86 个测试 | 加别名/参数/help/榜线输出测试 |

### 5.7 测试计划

**插件（Python）**：

```bash
cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
python -m pytest tests -q -p no:cacheprovider
```

上一轮运行结果：`86 passed in 2.84s`（Python 3.12.10）。新增测试建议：

- `tests/test_commands.py`：每个 `HARUKI_ALIASES` 都能被 `COMMAND_RE` 匹配；`查榜`/`榜线`/`sk线` 不互相抢；`挑战组卡`/`长草组卡` 命中正确 kind。
- `tests/test_params.py`（建议新增，尚未创建）：`parse_rank_spec("1-10,20,1k")` 去重排序；非法值报错；`parse_event_selector("当期")`。
- `tests/test_cloud_and_deck.py`：`deck_challenge`/`deck_power` 默认 goal；榜线图失败时文本兜底。
- `tests/test_help.py`（建议新增，尚未创建）：每个 `KIND_COMMANDS` 都有 `HELP_TEXT`；帮助图包含新增别名。

**云端（Go）**：

```bash
cd D:/Users/桌面/mzkbot/HotaruBot
GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe test ./...
```

上一轮运行结果：`internal/cache`、`internal/httpapi`、`internal/secret`、`internal/service`、`internal/store`、`internal/upstream` 全部 `ok`；`cmd/bootstrap/config/model` 无测试文件。未运行 `-race`。新增测试建议：

- `internal/service/query_test.go`（建议新增，尚未创建；也可并入现有 service 测试）：`EventRanking` 对 `[10,1,100]` 与 `[1,10,100]` 生成同一 cache key。
- `internal/upstream`：配置 `UPSTREAM_RPS` 后 limiter 非 nil；未配置时保持当前行为。
- `internal/service/deck_test.go`（建议新增，尚未创建）：队列满 429 与 `failed` 终态已有覆盖（`internal/service/deck_queue_test.go:36`），补“解密失败/worker 超时”分支。

**未运行**：真实 t2i 渲染、Haruki/lunabot/moebot 的构建与测试、压测。本文不把“未运行”写成“通过”。

---

## 6. 功能差距清单（P0 / P1 / P2）

优先级定义：

- **P0**：不改数据模型、1–3 天可完成；直接改善 Haruki 式体验或修正确性。
- **P1**：需要新存储/新页面/新接口，1–2 周；决定“像不像 Haruki”。
- **P2**：长期/可选；依赖外部数据或产品决策。

### 6.1 P0

| 编号 | 领域 | 差距 | 影响 | 证据 | 动作 |
|---|---|---|---|---|---|
| P0-1 | 指令 | Haruki 别名剩余缺口：`sk线`、`挑战组卡`、`长草组卡`（`个人信息`/`打歌进度`/`卡牌列表`/`查bpm` 已于 2026-12-09 落地） | 用户按 Haruki 习惯输入无响应或落到错误 kind | `bdon/constants.py:327-528` | 补剩余别名；`sk线` 需防误吞普通英文 |
| P0-2 | 指令 | 榜线默认档位只有 `1,10,100`；不支持 `1-10`/`1k`/`1w` | 与 Haruki 的常用档位不一致 | `main.py:2684` | 新增 `parse_rank_spec()`；默认档对齐 Haruki 常用档 |
| P0-3 | 输出 | 榜线是纯文本，Haruki 是图且以档线为主 | 观感差距；玩家名默认展示与 Haruki 不一致 | `main.py:2703-2717` | 新增 `bdon/templates/ranking.html`（建议，尚未创建）；默认隐藏名字；文本兜底 |
| P0-4 | 后端 | `ranks` 未排序导致缓存 key 分裂 | 同组名次重复打上游 | `internal/service/query.go:145`；对比 `internal/service/query.go:81-82` | `sort.Ints(ranks)` |
| P0-5 | 后端 | 网关无客户端限速，limiter 恒 nil | 突发 429 → 回退开放平台，消耗配额 | `internal/upstream/httpclient.go:31-37`、`internal/upstream/gateway.go:18`、`internal/upstream/openplatform.go:18` | 新增 `UPSTREAM_RPS`；按账号数配置 |
| P0-6 | 帮助 | 帮助图未覆盖 Haruki 别名；无每指令 help | 用户不知道怎么写 | `bdon/templates/help.html`、`main.py:3264-3283` | 加“Haruki 兼容写法”组；加 `HELP_TEXT` |
| P0-7 | 参数 | `ma/apd` 不在难度词表里，可能被当成歌曲关键词或落回默认 EX | 用户以为邦多利有 MASTER/APPEND，得不到明确反馈 | `bdon/constants.py:189-204` | 显式 `unsupported` + 友好错误 |
| P0-8 | 组卡 | `挑战组卡`/`长草组卡` 没有默认 goal | 用户必须手写 `挑战`/`综合力` | `bdon/deck.py:25-66` | 新增 `DECK_VARIANTS`；dispatch 分支 |

### 6.2 P1

| 编号 | 领域 | 差距 | 影响 | 证据 | 动作 |
|---|---|---|---|---|---|
| P1-1 | 榜线 | 无历史采样、无 `ranking_samples` 表 | 无法做榜线图/时速/查房/追踪 | `internal/store/store.go:92-138`、`README.md:153` | 新增采样表或独立 `moenotes-ranking` 服务；固定档位、60s 采样、只写变化 |
| P1-2 | 榜线 | `/sk` 不能按玩家/UID 查 | 用户只能查名次，不能查自己 | `main.py:2674-2689` | 先验证上游是否返回全榜/可搜索；再做玩家查询 |
| P1-3 | 榜线 | `/查房`、`/时速`、`/日速`、`/玩家追踪`、`/排名追踪` 全无 | 与 Haruki 榜线体验差距最大 | `Haruki-Cloud/internal/pjsk/sekai/client_tracker.go:99-167`、`lunabot/src/services/event_tracker/main.py:156-201` | 在 P1-1 的历史数据上做聚合查询 |
| P1-4 | 账号 | 单绑定；无绑定列表/交换/默认绑定 | 多区服/多账号用户体验差 | `bdon/profile.py:479-556`、`bdon/cloud.py:264-269` | 扩展 `BindingStore` 为列表；云端已支持按平台用户列出 |
| P1-5 | 隐私 | 无 `隐藏id`/`隐藏sk`/`隐私设置` | 他人用资料 ID 查询会暴露 profileId/榜线 | `main.py:1686-1770` | 新增用户设置；输出层统一打码 |
| P1-6 | 查询 | 无 `查箱`、`歌曲列表`、`每日挑战`、`活动记录` | 查询面比 Haruki 窄 | `docs/api.md:128-130`、`internal/model/model.go:104-136` | 用现有 inventory/progression 数据做页面 |
| P1-7 | 组卡 | 无 `加成组卡`（bonus goal） | 无法按活动加成凑队 | `docs/api.md:192-206`、`bdon/deck.py:25-66` | worker 增加 bonus 目标，或客户端排序 |
| P1-8 | 绘图 | 插件侧未见跨请求渲染结果缓存 | 同一榜单重复渲染成本高 | `bdon/render.py:428-495`、`Haruki-Cloud/internal/pjsk/drawing/cache_helpers.go:54-73` | 加“模板+参数+版本”缓存键；TTL 按页面类型 |
| P1-9 | 绘图 | 每页 1.55 MB 字体 + 三次全串 replace | 上传/渲染慢；t2i 模板缓存压力 | `bdon/render.py:498-500,311-319` | 字体改静态 URL 或按页面拆子集；转义改单次正则 |
| P1-10 | 绘图 | 列表无上限 | 宽泛关键词渲染巨大图 | `bdon/constants.py:15` | 硬上限（如 40 条）+ 页头提示；不恢复分页 |
| P1-11 | 订阅 | 无活动/榜线/公告订阅 | 用户无法被提醒 | `README.md:153` | 群订阅 + 用户订阅；轮询 + 已通知集合；不要照抄 SSE |
| P1-12 | 运维 | 未见 Prometheus/告警；只有 `/v1/status` | 队列/回退/渲染故障发现慢 | `internal/service/service.go:102-175` | 加指标端点或结构化日志；告警队列深度/429/回退率 |

### 6.3 P2

| 编号 | 领域 | 差距 | 影响 | 证据 | 动作 |
|---|---|---|---|---|---|
| P2-1 | 预测 | 无榜线预测 | 与 Haruki 的“预测”差距 | `Haruki-Cloud/internal/pjsk/render/sk/controller_line_requests.go:54-110` | 先有历史；再评估邦多利外部源；无源则本地拟合 |
| P2-2 | 别名 | 无用户可编辑别名/审核 | 搜索靠内置 JSON，社区无法贡献 | `bdon/aliases.py:1-68` | 两阶段 `pending_alias → alias`；管理员审核 |
| P2-3 | 查询 | 无 `歌曲meta`、`歌曲排行`、`控分` | 进阶玩家需求 | `bdon/models.py`、`bdon/chartsheet.py` | 用谱面/技能数据 + 组卡 |
| P2-4 | 资料卡 | 无背景上传/调整/自定义/信息面板 | 与 Haruki 的资料卡个性化差距 | `bdon/templates/profile.html:22` | 新增背景存储/裁剪；透明 PNG 模板 |
| P2-5 | 杂项 | 无 `时区`、`注册时间`、`生日`、`背包` | 长尾体验 | `bdon/constants.py:232-324`、`D:/Users/桌面/astrbot-work/out/MasterCharacter.json` | 生日补模型；其余先验证存档字段 |
| P2-6 | 查询 | 无 `查物量`、`bpms`、`谱面样式` | 长尾查询 | `bdon/chartsheet.py:782-816` | 建索引/主题参数 |
| P2-7 | 架构 | 单实例 SQLite/进程内缓存 | 无法水平扩展 | `docs/architecture.md:150-155` | 换 Postgres/Redis；先抽象 `service.Store`（已接口化） |
| P2-8 | 运维 | 无管理后台/压测 | 运营效率低 | `README.md:153` | 先做只读状态页；压测脚本 |
| P2-9 | 活动 | 无 `活动规划` | 冲榜用户需要估算 | `Haruki-Cloud/internal/i18n/locales/zh-CN/help/event_planner.md` | 先做 PT/消耗模型 |

### 6.4 专项

#### 6.4.1 榜线

**现状（事实）**：只有 `GET /v1/event/{region}/{eventId}/ranking?ranks=`，30 秒 TTL，原样透传上游 JSON；SQLite 四张表没有 ranking 表（`internal/service/query.go:126-153`、`internal/store/store.go:92-138`）。插件只输出前 20 条文本（`main.py:2703-2717`）。

**目标（建议）**：

1. **先做“历史采样”**：固定档位（如 Haruki 的常用档位）、每 60 秒拉一次、只写分数变化的档位；按活动/区服分表或分库；保留 30 天。
2. **再做聚合查询**：最新档线、档线轨迹、时速/日速、玩家轨迹、查房（周回）、查水表（停车区间）。
3. **最后做预测**：没有历史不要做预测；邦多利是否有 33kit/Moesekai/SekaRun 类外部源**待验证**，不要假设。

**两种实现取舍**：

| 方案 | 优点 | 缺点 | 建议 |
|---|---|---|---|
| cloud 内新增 `ranking_samples` 表 + 采样 goroutine | 部署简单；复用 SQLite/现有鉴权 | cloud 变重；单实例写库；与缓存 TTL 耦合 | 适合先验证需求 |
| 独立 `moenotes-ranking` 服务 | 与 `docs/architecture.md:186-188` 的规划一致；可独立扩容/归档 | 多一个进程/端口/部署；cloud 需换上游 URL | 适合榜线成为核心功能后 |

**【建议】先做 cloud 内表 + 采样，验证“榜线图/时速”有用户再用独立服务。** 不要一上来就照 Haruki 的 Tracker 架构；我们没有 Tracker 团队和 SLA。

#### 6.4.2 预测

**事实**：Haruki 的预测源是 33kit/Moesekai/SekaRun/本地服务（`Haruki-Cloud/internal/pjsk/render/sk/forecast_provider.go:17-22`）；lunabot 是 33kit/Moesekai/SekaRun + 本地 KNN/FDA（`lunabot/src/plugins/sekai/modules/sk_forecast.py:45-159`）。**这些都是 PJSK 数据源，不能假设覆盖邦多利。**

**建议**：

- **先不做**，直到 P1-1 有至少 2–3 个完整活动的历史。
- 如果做，优先**本地模型**（按历史活动曲线拟合），外部源只作为可选列；每列标注来源/时间/过期状态。
- 产品规则照抄 Haruki 的诚实部分：结束前 N 小时拒绝预测、无数据不返回 0、明确“仅供参考”。
- **不要**把预测做成默认开启；它是高维护、低确定性的功能。

#### 6.4.3 订阅

**事实**：Haruki 只有 `/烤森生日监听`，没有活动/榜线订阅（`Haruki-Cloud/internal/i18n/locales/zh-CN/help/mysekai_birthday-monitor.md`）；lunabot 有群订阅 + 用户 @ 订阅双层（`lunabot/src/plugins/sekai/sub.py:7-245`）。

**建议（P1）**：

- 数据表（建议结构，尚未实现）：`subscriptions(id, platform, group_id, user_id, kind, target, created_at)`；`notified` 集合按 `(subscription_id, event_key)` 去重。
- 轮询：活动开始/结束、榜线档位、公告更新；30–60 秒一次；只对活跃活动。
- 推送：群订阅决定“发不发”，用户订阅决定“@ 谁”；退群清理。
- **不要**照抄 Haruki 的 SSE/多 bot 选举；AstrBot 侧用定时任务 + `event.send` 即可。
- 隐私：群订阅需管理员开启；用户订阅只 @ 本人。

#### 6.4.4 绘图

**现状（事实）**：Jinja2 + t2i；每页注入 1.55 MB 字体；列表 `LIST_PAGE_SIZE=10_000`；插件侧未见跨请求渲染缓存；t2i 超时不回退（`bdon/render.py:486-488`、`bdon/constants.py:15`、`bdon/render.py:378-392`）。

**建议**：

1. **字体**：把 WOFF2 挂到 t2i 可访问的静态 URL，或按页面类型拆子集；保留 data URI 作为离线兜底。`_escape_jinja` 三次 `replace` 改一次正则/`str.translate`（`bdon/render.py:299-309`）。
2. **缓存**：键 = `template + 规范化 context + 资源版本 + 字体版本`；TTL 按页面类型（榜单 30–60s、资料卡 10min、卡面/曲绘 24h）；命中直接发文件。
3. **列表上限**：宽泛关键词设硬上限（如 60 条）+ “请加关键词”提示；不要恢复分页（产品明确不要分页，`bdon/constants.py:15` 注释）。
4. **t2i 超时**：超时也应尝试一次 `render_endpoint` 回退（当前只在非超时全失败后才回退，`bdon/render.py:378-392,404-411`）。
5. **榜线图**：新增 `bdon/templates/ranking.html`（建议，尚未创建），固定列宽、默认隐藏玩家名、显示档位/点数/与上一档差值；文本兜底保留。
6. **资料卡溢出**：`bdon/templates/profile.html:22` 固定 1160×688 + `overflow:hidden`；数据变多会静默裁切。建议加“内容超限缩放/提示”，并让 `PROFILE_HEIGHT` 真正被模板使用（`bdon/constants.py:28`）。

#### 6.4.5 运维

**现状（事实）**：`/healthz` 不碰 DB；`/readyz` Ping 双池；`/v1/status` 暴露缓存命中/队列/上游计数；本次未发现 Prometheus/tracing 导出；请求日志只有 method/path/status/duration（`internal/httpapi/middleware.go:18-58`、`internal/service/service.go:102-175`）。

**建议（P1）**：

- 增加指标导出（例如 Prometheus 文本格式的 `/metrics`，端点命名待定）或至少结构化 JSON 指标：`cache_hits_total`、`cache_misses_total`、`upstream_requests_total{upstream,mode}`、`upstream_fallbacks_total`、`deck_queue_depth`、`deck_jobs_failed_total`、`render_failures_total`。
- 告警：队列深度 > 80%、上游 429 率 > 5%、回退率 > 20%、渲染失败率 > 5%、`/readyz` 连续失败。
- 备份：`save.key` 与 SQLite 文件必须一起备份；丢失 `save.key` 等于所有存档不可解密（`internal/secret/secret.go:22-87`、`docs/architecture.md:162`）。
- 单实例：在 `docs/architecture.md:150-155` 已写明；扩多实例前先换共享缓存/存储，不要把 SQLite 放共享盘。

---

## 7. 不建议照搬的部分与理由

### 7.1 Haruki

| 不建议照搬 | 理由 | 证据 |
|---|---|---|
| 174 文件巨型 handler 包 + 反射自动注册 + 同 path 多 handler | 命令/解析/执行/文案混在一起；漏写 Path 或 executor 启动时 panic；同 path 多 handler 需额外映射补救 | `Haruki-Cloud/internal/pjsk/handler/sekai_registry.go:224-240,257-259`、`Haruki-Cloud/internal/pjsk/handler/sk.go`、`Haruki-Cloud/internal/pjsk/handler/command_help.go:131-165` |
| 别名爆炸 | `/组卡` 18 个写法、`/时速` 14 个写法，重复列 5 个；维护成本高且易冲突 | `Haruki-Cloud/internal/pjsk/handler/deck.go:35-41`、`Haruki-Cloud/internal/pjsk/handler/sk.go:68-71` |
| 没有全局 `/帮助` | 新用户不知道有哪些指令，只能猜一个再 `-help` | `Haruki-Cloud/internal/i18n/locales/zh-CN/help/generic.md` |
| Cloud 不存榜线历史 | Tracker 挂掉就没有降级数据；我们若自建榜线，必须自存最近 N 个快照 | `Haruki-Cloud/ent/pjsk/schema/`、`Haruki-Cloud/internal/pjsk/sekai/client_tracker.go` |
| 预测依赖无 SLA 第三方 | 33kit/Moesekai/SekaRun 字段随时可能变；只能靠 cache + 15 分钟失败重试 | `Haruki-Cloud/internal/pjsk/render/sk/forecast_provider.go:17-22`、`Haruki-Cloud/internal/pjsk/render/sk/forecast_data_cache.go:19-25` |
| 去重/重放/选举失败静默 200 | 线上排障只能靠 trace；至少要日志/指标 | `Haruki-Cloud/api/bot/pjsk/handler.go:289-296`、`Haruki-Cloud/api/bot/pjsk/replay.go:75-90` |
| Noise/MsgPack/多 bot 响应选举 | 我们走 AstrBot/OneBot，不需要这套协议复杂度；照搬只会增加故障面 | `Haruki-Cloud/api/bot/pjsk/response_election.go:20-39` |
| i18n 单 locale 结构预留 | 我们只做中文；过早引入 locale 参数增加复杂度 | `Haruki-Cloud/internal/i18n/locales/` |

### 7.2 lunabot

| 不建议照搬 | 理由 | 证据 |
|---|---|---|
| 跨进程共享 SQLite 文件 | 隐式契约；`lunabot/src/services/event_tracker/sql.py:7` 与 `lunabot/src/plugins/sekai/modules/sk_sql.py:7` 两处硬编码同一路径；改路径必须同步；v2 因路径不同写了但读不到 | `lunabot/src/services/event_tracker/sql.py:7`、`lunabot/src/plugins/sekai/modules/sk_sql.py:7`、`lunabot/src/services/event_tracker_v2/database/query.py:11` |
| 单文件 2600+ 行 | `lunabot/src/plugins/sekai/modules/profile.py` 2671 行、`lunabot/src/plugins/sekai/modules/deck.py` 2605 行、`lunabot/src/plugins/sekai/modules/music.py` 2746 行；数据获取/绘图/指令混在一起 | `lunabot/src/plugins/sekai/modules/profile.py`、`lunabot/src/plugins/sekai/modules/deck.py`、`lunabot/src/plugins/sekai/modules/music.py` |
| sekarun 手写 JS 数组解析 + 魔法下标 | 对上游格式极脆弱；33kit 不校验当期活动 | `lunabot/src/plugins/sekai/modules/sk_forecast.py:229-255` |
| 本地预测用 subprocess 起 pandas | 冷启动慢、依赖部署目录；不适合高并发聊天 | `lunabot/src/plugins/sekai/modules/sk_forecast.py:425-444` |
| Painter 操作列表必须可 pickle | 未知类型只哈希类型名，可能缓存误命中；自研时要明确可序列化边界 | `lunabot/src/plugins/draw/painter.py`、`lunabot/src/plugins/utils/utils.py` |

### 7.3 moebot

| 不建议照搬 | 理由 | 证据 |
|---|---|---|
| Rust/Skia + gRPC 双渲染栈 | 我们已有 t2i；再引入一套渲染服务会增加构建/部署/字体/协议成本，且 render 不在本仓库 | `moebot-sekai/cmd/moebot-sekai/render_host.go:225-331`、`moebot-sekai/go.mod` 的 `replace ../moebot-render/sdk/go` |
| Go 组件树 + YAML 两套卡片语言 | 帮助卡走 YAML、其余走 Go；改版式要判断改哪边 | `moebot-sekai/internal/cards/*`、`moebot-sekai/internal/ui/tmpl/engine.go` |
| `nearestRanking` 静默就近取档 | 目标档不存在时显示最近一条；实测 churn 只有 TOP100，查房 200+ 档会重复 #100 | `moebot-sekai/internal/plugins/moesekai/commands/ranking.go:636-647` |
| 默认档位缺 200000/300000 | API 已提供但展示面少两档 | `moebot-sekai/internal/plugins/moesekai/commands/ranking.go:593-595` |
| 把 PJSK 专属玩法当通用能力 | 烤森/5v5/3D 服装/逮捕/抓包与邦多利无关 | `moebot-sekai/internal/plugins/moesekai/` |

### 7.4 我们自己的历史包袱

| 不建议继续 | 理由 | 证据 |
|---|---|---|
| 每页 1.55 MB 字体 data URI | 每张图上传/解析成本固定；t2i 模板缓存压力 | `bdon/render.py:486-488`、`bdon/constants.py:15` |
| 三次全串 `replace` 转义 | 大字符串复制；可改单次正则 | `bdon/render.py:299-309` |
| 列表 `10_000` 无上限 | 宽泛关键词渲染巨大图；`-p2` 仍被解析（`bdon/search.py:232`），只是分页几乎不触发 | `bdon/constants.py:15`、`bdon/search.py:16-19` |
| 固定 1160×688 + `overflow:hidden` | 数据变多会静默裁切；`PROFILE_HEIGHT` 未被使用 | `bdon/templates/profile.html:22`、`bdon/constants.py:28` |
| `deck_render_width` 不改变版面 | schema 滑块 720–1440；`main.py:2828-2830` 的 clamp 是 720–1600，但模板仍固定 1200px | `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/_conf_schema.json:171-178`、`bdon/templates/deck_result.html:33` |
| 超时不走回退 | 最常见的超时场景下“回退地址”失效 | `bdon/render.py:378-392` |

---

## 8. 附录

### 8.1 验证记录

上一轮实际运行（非本轮复核）：

| 命令 | 结果 | 说明 |
|---|---|---|
| `cd D:/Users/桌面/mzkbot/HotaruBot && GOTOOLCHAIN=local ./.toolchain/go/bin/go.exe test ./...` | `ok`：`internal/cache`、`internal/httpapi`、`internal/secret`、`internal/service`、`internal/store`、`internal/upstream`；`no test files`：`cmd/ournotes-cloud`、`internal/bootstrap`、`internal/config`、`internal/model` | 多数包为 cached；未运行 `-race`；Go 工具链为仓库内 `.toolchain/go/bin/go.exe` |
| `cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon && python -m pytest tests -q -p no:cacheprovider` | `86 passed in 2.84s` | Python 3.12.10；未运行真实 AstrBot `html_render`/t2i 渲染 |

> 本轮复核只重跑了 Haruki handler 提取、插件 kind/trigger 统计、生日 JSON 读取与路径/行号检查；Go/Python 全量测试为上一轮记录，未重跑。

**Haruki 指令集提取（本轮复核运行）**：

```bash
cd C:/Users/21557/AppData/Local/Temp/zcode-refs/Haruki-Cloud
grep -rhoE 'func \(sekaiHandlers\) [A-Za-z0-9_]+Handle\(' --include='*.go' --exclude='*_test.go' internal/pjsk/handler | wc -l
# 117
grep -rhoE 'Path:[[:space:]]*"[^"]+"' --include='*.go' --exclude='*_test.go' internal/pjsk/handler | sed -E 's/.*"([^"]+)"/\1/' | sort -u | wc -l
# 97
```

**未运行**：

- 真实 t2i 渲染（没有本地 t2i endpoint）。
- Haruki-Cloud / lunabot / moebot-sekai 的构建与测试（只读研究）。
- 压测/容量验证。
- 未读取 `deploy/.env`；本文不含任何密钥值。

### 8.2 待验证清单

以下条目仍需验证，不要在实现前当成事实；已确认的会注明：

1. 邦多利 `_player` 是否含**活动履历**（`/活动记录`）、**注册时间**（`/注册时间`）、**物品/背包**（`/查背包`）、**奖励领取状态**（`/歌曲奖励`）。**生日已确认**（`MasterCharacter`，不在 `_player`）：`MasterCharacter` 原始表含 `_birthdayMonth`/`_birthdayDay`（`D:/Users/桌面/astrbot-work/out/MasterCharacter.json` 首行 11/22），插件 `_build_characters` 未读（`bdon/models.py:1708-1737`）。
2. 邦多利是否存在 **5v5**、**power bonus**、**区域道具**、**羁绊**、**队长次数**、**角色等级任务**、**自定义房间**、**3D 服装**、**虚拟 Live**、**MySekai**。当前 MasterData 75 张表与存档摘要中未见对应表/字段（`bdon/constants.py:232-324`、`internal/model/model.go:104-136`）。
3. 上游榜线接口是否支持**全榜**（而非只返回请求的档位）、是否支持**按玩家搜索**；这决定 `/sk` 能否低成本实现。
4. 邦多利是否有**第三方榜线预测源**（33kit/Moesekai/SekaRun 是 PJSK 源，不能假设覆盖邦多利）。
5. Haneoka worker 是否支持 **bonus（活动加成）** 作为求解目标；当前 `docs/api.md:192-206` 的 goal 列表没有 bonus。
6. t2i 是否支持**静态字体 URL**、是否有**渲染结果缓存**；当前插件按“每次注入 data URI”实现（`bdon/render.py:486-488`）。
7. 资料卡实际输出像素：插件 `scale=high`（`main.py:1845`）按 t2i `device_scale_factor_level` 推断约 1508×894，但未实测（插件 `README` 仍写 1160×688）。
8. `moenotes-api` 是否有榜线历史/采样端点；如果没有，P1-1 必须自建。
9. 插件 `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/CHANGELOG.md:8`、`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/README.md:201`、`bdon/constants.py:21-22` 的文档漂移是否要在本轮一并修（别名仍在、模板 19 个、贴纸 5 列）。

### 8.3 参考索引

**本仓库**：

- `README.md`、`docs/architecture.md`、`docs/api.md`、`docs/deployment.md`
- `cmd/ournotes-cloud/main.go`、`internal/bootstrap/app.go`、`internal/config/config.go`
- `internal/httpapi/server.go`、`internal/httpapi/handlers.go`、`internal/httpapi/middleware.go`
- `internal/cache/cache.go`、`internal/service/service.go`、`internal/service/query.go`、`internal/service/deck.go`、`internal/service/save.go`
- `internal/upstream/router.go`、`internal/upstream/circuit.go`、`internal/upstream/httpclient.go`、`internal/upstream/gateway.go`、`internal/upstream/openplatform.go`
- `internal/store/store.go`、`internal/store/cache_store.go`、`internal/store/deck_jobs.go`
- `worker/README.md`、`worker/src/server.mjs`

**插件仓库**：

- `D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/main.py`
- `bdon/constants.py`、`bdon/cloud.py`、`bdon/deck.py`、`bdon/render.py`、`bdon/profile.py`、`bdon/save.py`、`bdon/progression.py`、`bdon/aliases.py`、`bdon/search.py`、`bdon/assets.py`
- `bdon/templates/help.html`、`bdon/templates/profile.html`、`bdon/templates/chart_preview.html`、`bdon/templates/deck_result.html`
- `tests/`（86 passed）

**参考仓库笔记**：

- `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/current-cloud.md`
- `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/current-plugin.md`
- `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/haruki-cloud.md`
- `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/lunabot.md`
- `C:/Users/21557/AppData/Local/Temp/zcode-refs/notes/moebot-sekai.md`
