# HotaruBot 架构、绑定与绘图审计（2026-12-09）

> 本文归档「HotaruBot 架构、绑定与绘图对标报告」的调查结论，工作流 ID 为 `dwfrun-29133f65-634d-4d97-a812-2ebeddc13137`。行号均以本次审计的固定提交为准。实施顺序见[后续优化计划](superpowers/plans/2026-12-09-architecture-optimization.md)。

## 结论与当前决定

1. **最高优先级是绑定一致性。** 同区服换绑后仍可能读到旧账号的存档；在途导入也可能覆盖新绑定，或在解绑后重建映射。先修绑定、存档和任务的版本关联，再完善插件在读缓存和发图文前的私有数据校验。
2. **先修检索语义，再改画布。** 普通关键词真正单命中时，卡牌、支援卡、歌曲和活动已能进详情。应修的是显式编号误跳、零命中空态、重复实体和截图失败兜底；明确清单和默认浏览不能因只画一行就变成详情。保持 1160×688 单页资料卡、组卡版式和完整宽谱面。
3. **本阶段保留自建 `moenotes-api`。** 保留当前 Gateway / Open Platform 分工与 Go Cloud；不安排停网关、切换部署模式或替换采样源。下文的无网关能力对照仅为调查证据，不是实施承诺。存档仍只走 Open Platform，榜线持续采样仍走自建网关。

## 范围和证据口径

| 对象 | 本次实际审查的版本 |
|---|---|
| HotaruBot Cloud（本仓库） | `64ec461a2edc997f25cd9708da0d90512e19f441` |
| `astrbot_plugin_bdon`（独立仓库） | `b2fc7e725f3599cc2574fc03e4b8343c36adb867`，v1.12.0 |
| Haruki-Cloud | [`a08e0b227110be6ea41354b5376cbe44b2842eb1`](https://github.com/Team-Haruki/Haruki-Cloud/tree/a08e0b227110be6ea41354b5376cbe44b2842eb1) |
| LunaBot | [`838aa4421cd947ca28b3126d48d16446f582fb48`](https://github.com/StarMoe-org/lunabot/tree/838aa4421cd947ca28b3126d48d16446f582fb48) |
| 官方开放平台 | [公开目录](https://passport.bdon.moe/api/open/catalog)、[游戏 OpenAPI](https://passport.bdon.moe/api/open/openapi.json)、[独立存档指南](https://open-platform.bdon.moe/guides/saves.html) |

33 项记录，30 项独立确认，3 项原命题需要收窄。**复现**指合成输入、临时 SQLite、回环 HTTP 或离线浏览器实际观察；**静态**指源码/公开契约独立复核；**收窄**只采纳表中已经成立的部分。表内以 `插件` 标出的路径均相对于独立插件仓库。早期横评保留在[Haruki 对标](comparison-haruki.md)，不得把旧基线的“每次重新走 t2i”套到本次插件版本。

## 保持的架构分工

| 链路 | 本项目保留的机制 | 对标后值得改的边界 |
|---|---|---|
| 指令、图鉴、图片 | 插件负责区服与语言、MasterData、Jinja、两套渲染后端和聊天投递 | 借 Haruki 的视图模型边界、Luna 的页面尺寸预算；不把 PJSK 业务字段或 Pillow 绘图栈直接搬进邦多利 |
| 公开在线数据 | Go Cloud 负责 HTTP 契约、有界 L1、SQLite L2、同键合并、上游限速与熔断 | 取消归因、资料聚合键、冷回源和局部失败降级；不因参考项目用 Redis 就替换 SQLite |
| 绑定、存档、组卡 | Cloud 管绑定、密文快照和任务；Haneoka Worker 在内部求解；插件展示图文 | 原子提交导入、绑定代次、所有者校验、队列接纳与取消；私有数据门槛不能只加在 Cloud 入口 |
| 实时榜和历史 | 旧快照路由与独立 `moenotes-ranking` 历史库各司其职；缺档不借相邻档，历史断档基于轮询 | 明确各档数据来源、采样状态与新鲜度；实时查询不能改写历史或凭空造时速 |

## 逐项证据

### Cloud 数据和运行边界

| 编号 | 结论 | 证据 |
|---|---|---|
| CLOUD-1 | **复现：**同服换绑保留绑定 ID，旧存档仍挂在该 ID。 | `internal/store/bindings.go:17-28`、`internal/service/save.go:124-153`、`internal/service/deck.go:173-190`。`TestAuditSameRegionRebind` 合成验证：A 换到 B 后，进度来自 A，假 Worker 收到 B 的资料 ID、A 的存档；显式刷新后才取 B。 |
| CLOUD-2 | **复现：**当前线成功但缺档，不触发旧实时快照。 | `internal/ranking/api.go:226-300`、插件 `main.py:234-263`。全缺与部分缺的夹具均得到 `snapshot_calls=0`；缺档不借邻档。静态另见下游 400 可能经 `internal/httpapi/errors.go:41-64` 转成 502。 |
| CLOUD-3 | **复现：**同键等待者受首请求取消牵连，调用方取消还会计入 hybrid 回退和熔断失败。 | `internal/cache/cache.go:106-138`、`internal/upstream/router.go:112-145`。两个定向用例分别得到活跃等待者 `context canceled`，以及上游响应为 0 而失败和回退计数各加 1。 |
| CLOUD-4 | **复现：**资料聚合缓存跨活动复用旧编队，也延长了收藏查询的缺失结果。 | 插件 `main.py:2028-2101` 按区服、资料 ID 缓存。固定时钟跨活动仍使用旧编队，直到 601 秒后重取才刷新；Cloud 自己的编队缓存键含 `eventId`（`internal/service/query.go:160-175`）。 |
| CLOUD-5 | **静态＋复现：**组卡有界队列生效；入队前仍读整份存档并写任务，Node 已接纳的排队任务不会因客户端断开移除。 | `internal/service/deck.go:48-102`、`worker/src/server.mjs:163-180`、`worker/src/pool.mjs:128-169`。回环满队列 4/4，9 次提交中 4 次 429，热查询仍是 200，随后排空。假线程探针观察到 `queued_after_disconnect=1`，任务随后执行；未实测真实 WASM 中止。 |

### 绑定、授权和存档生命周期

| 编号 | 结论 | 证据 |
|---|---|---|
| BIND-1 | **静态＋首审复现：**在途导入可覆盖较新的绑定或在解绑后重建绑定。 | `internal/service/save.go:71-114` 先写快照，再用旧绑定整行写回；`internal/store/store.go:93-113` 只以绑定 ID 关联快照。首审用合成时序复现；独立复核确认写入交错，未重放竞态。绑定在快照写入前已被删除时，外键会阻止该写入。 |
| BIND-2 | **静态：**聊天发送者、公开资料 ID、开放平台授权是三个边界。 | `internal/service/binding.go:12-44` 对公开资料的查询不证明所有权；`internal/httpapi/middleware.go:61-68` 的 Bearer 认证应用，不是用户主体。插件 `main.py:645-670`、`main.py:2188-2224` 有默认身份回退和读 Cloud 前的摘要缓存。官方[存档授权](https://open-platform.bdon.moe/guides/saves.html)不能据此映射到聊天发送者。 |
| BIND-3 | **收窄：**Cloud 支持跨区绑定，每人每区一条；显式指定区服的导入可能回退到不同区服，但进度、组卡有显式错区检查。 | `internal/store/store.go:93-103`、插件 `main.py:1705-1740`、`main.py:2694-2702`、`main.py:3384-3398`。Haruki 优先同服默认不等于该默认必由用户手设：[绑定时可自动补默认](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/accountdata/binding_service.go#L151-L176)。 |
| BIND-4 | **静态＋复现：**显式刷新、撤权、解绑互不等价。 | `internal/service/save.go:124-165`、`internal/store/store.go:104-137`、`internal/store/deck_jobs.go:53-82`。`TestSaveProgressionAutoImportAndExtract` 验证默认再读不下载；撤权只阻止后续下载，不能证明本地副本已失效；解绑级联删快照，任务另按保留策略清理。 |
| BIND-5 | **静态：**旧绑定是按 Cloud 空结果懒补录一条，不是已记录的一次性迁移；本地与 Cloud 的解绑可能部分完成。 | 插件 `bdon/cloud.py:301-327`、`main.py:1705-1765`、`main.py:1781-1803`、`bdon/profile.py:508-558`。解析后的空结果可触发补录；失败不会回滚先前的删除，旧授权和存档也没有被迁移。 |

### 搜索、详情和列表

| 编号 | 结论 | 证据 |
|---|---|---|
| ROUTE-1 | **复现：**卡、支援卡、歌、活动普通搜索真的单命中时已有详情路由；同名同分留列表。零命中会出空列表，已有活动数据时仍可能写成“未收录”。 | 插件 `main.py:3808-3935`、`bdon/search.py:280-325`、`bdon/templates/event_list.html:42-44`。实际经过 AstrBot 事件桩和 Jinja；唯一标题、片段、全角编号、同分及活动空态分别检查。 |
| ROUTE-2 | **复现：**显式 `#ID` 精确找不到会进入模糊匹配。 | 插件 `bdon/search.py:242-289`、`main.py:3521-3550`。夹具中缺失 `#13` 可误入 `#137`；活动也复现同类情况。相反，原图路径对查无编号直接报错。 |
| ROUTE-3 | **复现：**默认浏览和明确清单的单行不是单候选详情。 | 插件 `main.py:3766-3908`、`bdon/search.py:74-85`。空参卡/支援/歌及活动清单保持列表；45 条只画 40 条，临时把展示上限设为 1 也不会把两个候选改判详情。相对活动及原素材分支独立处理。 |
| ROUTE-4 | **复现：**单区服检索支持多语种词元和别名，不等于严格字段筛选，也不去重实体。 | 插件 `main.py:3828-3858`、`bdon/masterdata.py:277-315`、`bdon/search.py:161-187`。四区同显示 ID 只取所选数据；重复源卡会产生重复候选。 |
| ROUTE-5 | **静态＋本地复现：**Haruki 分开详情和严格清单；本项目的活动清单独立，但 `卡牌列表` 仍是兼容查询别名。 | [Haruki 卡牌入口](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/handler/card.go#L18-L66)与[严格筛选](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/render/card/controller.go#L361-L389)；插件 `bdon/constants.py:360-383`，实测带编号的 `卡牌列表` 走详情。 |

### 画布、密度和渲染

| 编号 | 结论 | 证据 |
|---|---|---|
| DRAW-1 | **复现：**组卡宽度配置改的是截图视口，不改模板画布；查卡列表和详情共享 1080 px 宽。 | 插件 `main.py:3245-3281`、`_conf_schema.json:189-201`、`bdon/templates/deck_result.html:5-33`、`bdon/render.py:63-101`。960/1200/1440 px 视口下，组卡画布都实测为 1200 CSS px。 |
| DRAW-2 | **复现：**固定页宽挡不住不可断的标题和标签；列表截断与缺图占位有效。 | 插件 `bdon/templates/base.html:196-222`、`bdon/templates/card_detail.html:22-38`、`bdon/templates/_macros.html:2-19`。在 1080 px 视口下，合成超长标题和标签分别使文档宽到 2443、1428 px；列表实测两行省略，素材失败保留占位。 |
| DRAW-3 | **复现：**少结果留白、详情信息重复来自模板布局，不是截图故障。 | 插件 `bdon/templates/card_list.html:16-36`、`bdon/templates/card_detail.html:11-72`、`bdon/templates/deck_result.html:272-382`。两张卡在 1080 px 画布只占中间 514 px；详情有等高栏留白和重复数值。组卡主指标、推荐阵容、候选差值有清晰层次。 |
| DRAW-4 | **复现：**宽谱面和资料卡是两种例外；CSS 画布、视口、输出像素要分开描述。 | 插件 `bdon/chartsheet.py:797-812`、`bdon/templates/chart_preview.html:68-75`、`bdon/templates/profile.html:22-37`。离线 Chromium 的 17 列谱面在 4096×200 视口全页截为 6546×1968，末列可见；资料卡 CSS 为 1160×688，DPR 1.3 的合成 JPEG 为 1508×894。 |
| DRAW-5 | **收窄：**成图 LRU、共用选项、WebP 及 PNG 回退已落地；资料卡漏传顶层 `region`，并把模板未消费的 `dt` 带入缓存键。 | 插件 `main.py:2513-2566`、`bdon/render.py:874-880`、`bdon/render.py:914-967`。实测区服失效后资料卡仍命中旧图，跨分钟 HTML 相同却重截图。合成 2000→40 卡列表请求 1,674,887 B，内嵌字体占大头。榜线和组卡出图失败可保留数据文本；普通查卡只有错误文本（插件 `main.py:830-838`、`main.py:2903-2933`、`main.py:3245-3281`）。 |

### Haruki-Cloud 与 LunaBot

| 编号 | 结论 | 证据 |
|---|---|---|
| PEER-1 | **确定性检查＋静态：**公开提交没有共同 Git 祖先，但有明确源码参考，不能称为已证实的 Git fork。 | `git rev-list --parents` 分别核完 1236 和 10 个可达提交、无缺失父节点，交集 0；[Haruki 背景合并](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/accountdata/profile_backgrounds.go#L67-L81)注明参考 Luna。不能排除历史重写或代码移植。 |
| PEER-2 | **静态：**Haruki 以 manifest 注册和分派命令，再构造类型化请求交给 Drawing。 | [命令入口](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/api/bot/pjsk/handler.go#L126-L167)、[Drawing 请求](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/drawing/client.go#L409-L445)、[成图键](https://github.com/Team-Haruki/Haruki-Cloud/blob/a08e0b227110be6ea41354b5376cbe44b2842eb1/internal/pjsk/drawing/cache_helpers.go#L21-L79)。本次未验证 Drawing 服务端实现或像素。 |
| PEER-3 | **静态：**Luna 资料图用 Pillow 组件量尺寸，有横竖布局；它不是本项目固定资料卡的等价替换。 | [资料构图](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/sekai/modules/profile.py#L744-L960)、[Canvas](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/draw/plot.py#L1455-L1478)。基础资料失败可读已有 JSON，未核到文件年龄门槛；Suite 不是相同缓存路径。 |
| PEER-4 | **静态：**Luna 在过滤卡牌后决定空、单条详情、三列图，原卡面单走素材指令；页面预算不是全局常数。 | [列表与单条分支](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/sekai/modules/card.py#L260-L338)、[原卡面](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/sekai/modules/card.py#L1589-L1603)。可借鉴先判实体再布局，不照搬三列和上限。 |
| PEER-5 | **静态：**Luna 重点复用素材、解码和公共缩略图；整图需显式给缓存键。 | [解码复用](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/sekai/asset.py#L1100-L1147)、[Painter 成图缓存](https://github.com/StarMoe-org/lunabot/blob/838aa4421cd947ca28b3126d48d16446f582fb48/src/plugins/draw/painter.py#L799-L857)。本插件已经有成图缓存和配置后的双后端回退（插件 `bdon/render.py:736-803`、`bdon/render.py:914-973`），不需重建。 |

### 上游能力对照（非实施项）

下表区分“代码可走该路径”和“生产应用实测可用”。本阶段维持自建网关与现有部署分工。

| 编号 | 已知能力和边界 | 证据 |
|---|---|---|
| API-1 | **复现：**Cloud 只用平台模式可启动；默认 hybrid 和当前 Compose 未脱离网关。 | `internal/config/config.go:89-97`、`internal/config/config.go:150-163`、`deploy/docker-compose.yml:20-44`。真实 Cloud 对回环假平台查询 8/8、网关调用 0；默认模式缺网关配置退出，未实演停容器。 |
| API-2 | **静态＋复现：**官方平台有实时快照；现有独立采样器只走 Gateway。停采则只剩保留期内旧历史，`line` 的 200、缺档或陈旧并不等于仍有采样。 | `internal/upstream/openplatform.go:40-43`、`cmd/moenotes-ranking/main.go:61-96`、`internal/ranking/maintenance.go:12-38`。回环验证快照路由和缺档不自动回退；公开游戏规范未列时间序列/回补。 |
| API-3 | **公开元数据：**目录列四区、100 次/分钟、10,000 次/日，另有应用 scope、区服与并发限制。未验证本应用授权、真实配额或同网关逐字段一致。 | [公开目录](https://passport.bdon.moe/api/open/catalog)及[规范](https://passport.bdon.moe/api/open/openapi.json)独立获取；`internal/config/config.go:131-149`、`internal/upstream/httpclient.go:35-85` 的限速不是日预算器。 |
| API-4 | **收窄：**Cloud 单/批量资料、收藏、名片路由有公开契约及回环证据；插件多 ID 直连实际发一次逗号串，与公开 `explode:true` 的重复查询键不一致。 | `internal/upstream/openplatform.go:25-38`、`internal/upstream/openplatform.go:64-66`、插件 `bdon/profile.py:428-437`、`main.py:1497-1542`。托管端是否额外兼容未测；Cloud 请求失败不自动换插件直连。 |
| API-5 | **静态＋复现：**活动 `查卡组` 可走 Cloud 或平台直连，是读取已存在的公开卡组，不是优化。 | `internal/upstream/openplatform.go:45-48`、`internal/service/query.go:160-179`、插件 `bdon/profile.py:454-460`；查询回环命中正确路径。 |
| API-6 | **静态＋复现：**Cloud 公告及实时概率可走平台；插件公告必须经 Cloud，而插件查卡池和模拟抽卡是 MasterData 链路。 | `internal/upstream/openplatform.go:50-62`、`internal/service/query.go:182-221`、插件 `main.py:1289-1326`、`main.py:2972-2976`。回环核实公告分栏，Cloud 不透传平台的附加概率筛选参数。 |
| API-7 | **静态＋复现：**绑定用本地状态，存档永远只走平台。游戏 OpenAPI 没列存档不代表没有[独立存档接口](https://open-platform.bdon.moe/guides/saves.html)。 | `internal/upstream/router.go:190-198`、`internal/service/save.go:71-154`、`internal/secret/secret.go:54-86`。合成绑定、导入、库存、进度走通；正常响应不返回 `_player`，只有 AES-256-GCM 密文持久化。 |
| API-8 | **静态＋复现：**目录及推荐队是 Cloud → Haneoka Worker，不走游戏网关。 | `internal/service/deck.go:48-102`、`internal/service/deck.go:173-238`、`worker/src/adapter.mjs:669-683`。假 Worker 验证目录缓存、导入前拒绝/导入后完成；组卡图文保留 `Team-building algorithm from Haneoka — https://haneoka.org`。 |

## 实际验证与限制

- 定向 Go、Python 和 Node 检查覆盖上述合成写入、错误路径、路由、缓存和生命周期；不是两个仓库的全量套件。渲染缓存/体积专项 44 项通过；图片编码、参数、回退相关选定用例 7 项通过。部分探针的首轮因 Windows 回环限制或夹具清理失败未计为通过，以成功重跑或独立检查为证据。
- 本轮重跑的 [回环容量脚本](../scripts/loadtest.sh) 以假上游、假 Worker、真实 HTTP/SQLite 和采样器处理 288 请求，4.82 QPS，零错误，p95 407.08 ms、p99 906.96 ms，4/4 次采样落库；有意填满队列的阶段单独断言 429。与[原容量报告](capacity-test.md)是不同运行，不能推断真实游戏账号余量或 WASM 容量。
- 离线浏览器使用合成数据，验证真实模板几何和部分图片；未验证生产 AstrBot/t2i、QQ/OneBot 客户端压缩、密集资料真实样本、真实 WASM 超时或长时间负载。参考项目只读固定源码和公开提交图，不以参考项目作为生产行为证明。
- 未测试真实聊天身份与存档属主的关联、四区实际授权、撤权时序和应用配额；未使用真实存档、账号、生产凭据。没有上线、推送、修改部署，也没有触发远端 CI。路线图上的 staging 门禁保持未完成。
