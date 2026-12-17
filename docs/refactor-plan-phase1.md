# 阶段 1：跨项目架构调研与重构契约锁定报告

> 状态：**阶段 1 契约已锁定（零源码改动，等待新会话按 Group C → Group B / Group A 执行阶段 2）**  
> 生成时间：2026-12-10  
> 调研对象：
> - 当前项目：`HotaruBot`（`ournotes-cloud` / `moenotes-ranking` / `ournotes-deck-worker`）与 `astrbot_plugin_bdon`
> - 参考项目：`StarMoe-org/moenotes`、`StarMoe-org/moebot-sekai`、`StarMoe-org/lunabot`

---

## 一、现状盘点与参考仓库扫描（Step 1）

### 1.1 当前工作区盘点

当前系统采用**“AstrBot Python 插件负责指令与视图渲染 + Go 云端后端负责聚合网关、缓存与敏感状态 + Node WASM Worker 负责组卡”**的前后端分离架构：

| 层次 | 仓库 / 目录 | 技术栈 | 核心职责 | 现状核验依据 |
|---|---|---|---|---|
| Bot 交互与渲染前端 | `astrbot_plugin_bdon` | Python 3.12、AstrBot Star、Jinja2、Pillow、aiohttp | 指令路由、MasterData 同步与检索、HTML 组装与 t2i 截图、图片 LRU 缓存 | `main.py`、`bdon/render.py`、`bdon/models.py`、`bdon/templates/`（3 个共享模板 + 20 个页面模板） |
| 后端业务与网关 | `HotaruBot` (`ournotes-cloud`) | Go 1.27、`net/http`、SQLite (`modernc.org/sqlite`) | 上游混合路由（`moenotes-api` + Open Platform）+ 熔断/RPS 限速、两级 TTL 缓存 + `singleflight`、绑定表、AES-256-GCM 加密存档、有界组卡队列 | `cmd/ournotes-cloud/main.go`、`internal/bootstrap/app.go`、`internal/httpapi/server.go`、`internal/service/`、`internal/store/store.go` |
| 榜线采样微服务 | `HotaruBot` (`moenotes-ranking`) | Go 1.27、独立 `ranking.db` | 定时采集 `moenotes-api` 榜线、变动+心跳采样、供 cloud `/v1/ranking/*` 代理 | `cmd/moenotes-ranking/main.go`、`internal/ranking/`、`internal/rankingclient/client.go` |
| 组卡算子服务 | `HotaruBot/worker` (`ournotes-deck-worker`，服务名 `haneoka-worker`) | Node.js >=22、`worker_threads`、WASM | 加载并校验 StarMoe-org/ournotes-deck WASM 引擎（默认从 `bdon.moe/ournotes-deck-engine/runtime.json`）执行组卡计算 | `worker/src/server.mjs`、`internal/service/deck.go` |

**前后端连接机制（实测源码路径）**：
1. **鉴权与作用域**：前端 `bdon/cloud.py` 通过 `Authorization: Bearer <CLOUD_API_KEY>` 调用 `ournotes-cloud`；涉及个人绑定/存档/组卡的请求由 `bdon/owner.py:Actor.headers` 注入 `X-BDON-Platform`、`X-BDON-Sender`、`X-BDON-Audience`（`public`/`private`/`group`）、`X-BDON-Region`，后端 `internal/httpapi/middleware.go:bdonScope` 强制校验并将请求标记 `Cache-Control: no-store`。
2. **双模式与回退**：未配置 `cloud_base` 时，资料/编队/进度查询直接走 Open Platform（`bdon/profile.py:DEFAULT_API_BASE`）；配置了 `cloud_base` 时，实时榜线/榜线历史采用 `main.py:_ranking_line_or_snapshot` 的 **2s 超时预算自动降级**策略（`ranking` 超时/5xx 即切回 `/v1/event/{region}/{eventID}/ranking`）。
3. **当前已识别关键缺口**：
   - **渲染素材不完整**：`astrbot_plugin_bdon/res/icons/` 仅包含 `CardType-*`、`RarityIcon_{R,SR,SSR,BD}`、`SP_CardRarityIcon_{R,SR,SSR}`；**缺少全套卡框（`FrameMemberThum_*` / `FrameSquare_*` / `FrameSupportThum_*`）、觉醒/突破等级标（`CardRank0..5` / `SupportCardRank0..5`）以及 `SP_CardRarityIcon_EX`**。
   - **生产存档归属核验尚未接线**：`HotaruBot/internal/bootstrap/app.go:49` 调用 `service.New(...)` 时传入 `ownerVerifier = nil`，导致所有私聊存档与云端组卡请求在生产默认 fail-closed 返回 `ErrProofRequired`（对应 `astrbot_plugin_bdon/main.py:1856` 的提示“当前部署未配置归属核验时存档功能暂不可用”）。
   - **单文件膨胀**：`astrbot_plugin_bdon/main.py` 达 4049 行、`bdon/models.py` 达 4362 行、`bdon/templates/base.html` 内联 625 行全站样式；指令注册依赖单一超大正则 `COMMAND_RE`（200+ 触发词）。

---

### 1.2 参考项目扫描与读取范围声明

| 项目 | 本地/远端路径 | 技术栈与核心机制 | 本阶段实际读取范围（未脑补声明） |
|---|---|---|---|
| **StarMoe-org/moenotes** | `d:\Users\桌面\StarMoe\moenotes` | Next.js 16 (App Router standalone) + React 19 + MUI (MD3) + Tailwind v4 + Go 1.25 半 SSR 网关 + Rust WASM | 已通读 `README.md`、`VISUAL_DESIGN.md`、`MemberCardArtwork.tsx`、`CardSquareArtwork.tsx`、`NativeGameCard.tsx`、`MemberCardItem.tsx`、`CardDetail.tsx`、`CardsExplorer.tsx`、`CardStats.tsx`、`DeckResult.tsx`、`PlayerProfileCard.tsx`、全部账号/Open Platform/存档组件、CSS 样式文件、`src/lib/masterdata/`、`src/app/api/v1/` 及 `public/assets/` 清单。 |
| **StarMoe-org/moebot-sekai** | 临时克隆于 scratch（`github.com/StarMoe-org/moebot-sekai`） | Go Bot 本体（自研 `bot.Engine` + QQ Official API v2）+ `internal/ui/{tree,ds,tmpl}` Figma 对齐组件树 + `moebot-render` + 内置 C++ 组卡引擎 + `internal/starmoe` Passport 登录 | 已通读 `README.md`、`docs/m1-design-system.md`、`internal/ui/ds/components.go`、`internal/assets/{assets,inapp}.go`、`internal/cards/{carddetail,cardlist,deckrecommend,profile,suitepanel}`、`internal/plugins/moesekai/{commandparser/definitions.go,commands/{register,profile,starmoe,query_helpers}.go,renderclient/client,renderpayloads/payloads}`、`internal/deck/http.go`、`internal/starmoe/service.go`、`internal/store/{store.go,migrations/0001_init.sql,0005_passport_links.sql}`。**未通读部分**：`internal/bot/engine.go`、其余 20+ 个 `internal/cards/*` 模板包、`web/` 控制台前端源码。 |
| **StarMoe-org/lunabot** | 临时克隆于 scratch（`github.com/StarMoe-org/lunabot`） | Python NoneBot2 + 自研 Pillow 布局引擎 (`draw/painter.py`) + `SekaiCmdHandler` + 独立 FastAPI `deck_recommender` & `event_tracker_v2` | 已通读 `README.md`、`helps/sekai.md`、`src/plugins/sekai/{handler,draw}.py`、`modules/{card,profile,deck(top 120)}.py`、`src/services/deck_recommender/serve.py`、`src/services/event_tracker_v2/main.py`。**未通读部分**：`src/plugins/draw/painter.py`、完整 `modules/deck.py` 后续渲染段、`modules/sk.py`。 |

---

## 二、四大核心维度对比与改进方案（Step 2）

### 维度 1：前端渲染页面与视觉细节（最高优先级）

> 遵循约定：当前 `astrbot_plugin_bdon` 的 Material 3 灰调舞台（`#f4f5f6` / `#ffffff`、字体与渐变主卡片）**视觉基础已很协调，不做推倒重来式改版**，重点改造**卡面图层合成逻辑、关键素材补齐与局部信息密度优化**。

#### 1.1 布局与信息密度对比

| 维度 | `astrbot_plugin_bdon`（现状） | `moenotes`（参考） | `moebot-sekai`（参考） | `lunabot`（参考） |
|---|---|---|---|---|
| **列表网格与密度** | `card_list.html` 使用 flex wrap（`max-width: 260px`），卡片底部 `item-foot` 只放稀有度小标 + `#ID` + `综合力`，单卡竖向留白较大 | `CardsExplorer` 提供 3 视图（表格 / 1:1 方卡 3~12 列 / 3:4 竖卡 2~8 列）+ `data-density="compact"` 全局收缩间距 | `cardlist.go` 固定 800pt 画布，单卡 `W(164)` 内边距 `8/12/12/12`，含 `110` 方卡 + `#ID 角色` + 卡名 + 关联活动 | Pillow 网格紧凑排列，直接将等级/突破角标内嵌进 128×128 缩略图，节省外部文字行 |
| **组卡结果（Deck）** | `deck_result.html` 1200px 宽；最佳队 + 候选行均重复完整 3:4 立绘 + 16:9 支援卡，`cand-face` 缩至 18px 图标、无卡框无 Rank 徽章 | `DeckResult.tsx` 折叠态用 `28px` 方卡 `TeamFaces`（主卡 `2px primary` 环），展开后用 5 列 `subgrid`（44px 成员方卡 + 28px 支援方卡 + `CardStats` 5 格 `StepMeter` 刻度） | `deckrecommend.go` 表格式紧凑单行：PT 列(72) + 5 张 `58pt` 含突破标缩略图 + 加成/实效/综合力三列(88)，卡片下只留 `SLv.x・My` 与 `+加成%` 胶囊 | 表格行内直接渲染带 `Lv./SLv.` 和 `masterRank` 的 128px 缩略图，无冗余描述 |
| **个人资料（Profile）** | `profile.html` 1160×688 固定双栏毛玻璃；**短板在左侧最爱卡与 5 人编队**：`.fav-art` 用纯色字块 `.r`/`.a`，`.deck .member`/`.support` 完全裸图无边框无等级无属性 | `PlayerProfileCard.tsx`（w-24 含框最爱卡 + 双栏摘要 + Profile Card 截图）+ `player-profile.css` 容器查询断点（620/480/310/200px） | `profile.go` 800pt 基础卡内分个人信息、队伍 `CardThumbnail`（带等级/队长 Pill）、称号徽章、清歌统计、角色 Rank | 高密度模块化圆角半透明面板（`roundrect_bg` + blurglass） |

**低侵入、高收益的密度与逻辑改进方案**：
1. **保持现有整体视觉基调**（`base.html` 的 M3 Cool-Grey Token 与双语 `script` 字体子集不变）。
2. **`profile.html` 编队区 & 最爱卡升维（不改画布 1160×688）**：
   - 左侧 `.fav-art`（56×75）与 `.deck .slot`（`.member` 3:4 + `.support` 16:9）替换掉裸图和纯文本色块 `.r`/`.a`，统一接入 **`card_thumb` 复合图框组件**（叠放 `FrameMemberThum_*` / `FrameSupportThum_*`、`CardType-*`、`CardRank*` / `SupportCardRank*`），可在不增加任何垂直高度的前提下直接读出稀有度、属性和突破等级（`R0~R5`）。
   - 最爱卡与编队成员补充微小清晰的状态角标（`CardRank` 置于右下，属性置于左上，Leader 徽章统一悬停于左下或右上避免遮挡属性页签）。
3. **`deck_result.html` 逻辑增强与候选行紧凑化**：
   - 将 `members` / `snaps` 的纯文本 `Lv.70 · R5 · Sk5` 改为更直观的视觉胶囊 + 图上 `CardRank` 图标：成员卡采用 **1:1 方卡框（`FrameSquare_*`）或 3:4 框（`FrameMemberThum_*`）+ 右下 `CardRank*` + 右下外侧或底条紧凑 `Sk5` 胶囊**；支援卡采用 **16:9 框（`FrameSupportThum_*`）+ 右侧 `SupportCardRank*`**，替换掉 `cf-snap` 黑底白字 `R{rank}` 遮罩。
   - 最佳队（`.best-card`）左侧成员名称与 `.member-meta` 拆分主次信息（等级/技能用等宽微标，`LEADER` 使用顶部居中/左上角不遮挡属性的位置）。
4. **`card_list.html` / `support_list.html` / `gacha_result.html` 统一卡片图框**：
   - `card_list.html` 封面从“裸图 + 左上属性标”升级为 `FrameSquare_*`（方框）或 `FrameMemberThum_*`（推荐统一为 1:1 方框以兼容 `FrameSquare_*`，也可支持视图切换：标准 3:4 + `FrameMemberThum_*` / 紧凑 1:1 + `FrameSquare_*`），并把**缺失的 `SP_CardRarityIcon_EX.png`**补入 `bdon/icons.py` 修复 EX 支援卡缺失图标的现状。

#### 1.2 视觉图层与素材合成细节（核心拆解）

##### (1) 三大参考项目图层叠加对比

| 图层维度 | `moenotes`（`MemberCardArtwork` / `CardSquareArtwork` / `RankingList`） | `moebot-sekai`（`ds.CardThumbnail` + `ds.MasterRankMark`） | `lunabot`（`get_card_full_thumbnail`） |
|---|---|---|---|
| **基准画布与比例** | 竖卡 `aspect-[3/4]`；方卡 `aspect-square`（`rounded-[12%]`）；支援 `aspect-[16/9]`；均基于相对百分比定位 | 基于游戏预制体 `ThumbBase = 152`（`152×152`），按比例因子 `k = Size / 152` 等比缩放，圆角 `10 * k` | 固定 `128×128` 像素画布合成后整体加 `radius=10` 圆角 Alpha 遮罩 |
| **Z-Index 栈顺序（从底到顶）** | 1. 容器背景 `bg-surface-container-highest`<br>2. 底图 `img` (`object-cover`)<br>3. **卡框 PNG** (`absolute inset-0 pointer-events-none`)<br>4. **左上属性图标** (`left-2 top-2 h-8 w-8` 竖卡；`left-[6%] top-[6%] h-[22%] w-[22%]` 方卡)<br>5. 业务角标 `z-10`（如 `NEW`、等级左下 `bottom-[5%] left-[7%]`、突破 `CardRank` 右下 `bottom-[3%] right-[4%] w-[30%]`） | 1. 底图 `Art` (`AbsFill`, `Cover`)<br>2. **卡框 `Frame`** (`AbsFill`, `Contain`)<br>3. **属性图标** (`Abs(2*k, 0)`, `Size(34.23*k, 36.36*k)`)<br>4. **星标 `Star`** (`22*k × 22*k`, `x=(4.34+i*22)*k`, `y=(152-8-22)*k`)<br>5. **突破标 `MasterRankMark`** (`Abs(98*k, 98*k)`, `Size(54*k, 54*k)`)<br>6. **限定角标 `SupplyBadge`** (`AbsEdges(top:4, right:4)`) | 1. 底图 (`128×128`)<br>2. （可选）底部等级暗条 `y: h-24..h`<br>3. **卡框 `frame_{rare}.png`** (`(0,0)` 铺满)<br>4. **特训/突破 `train_rank_{r}.png`** (右下 `35%×35%`)<br>5. **属性 `attr_{attr}.png`** (左上 `(1,0)` `22%×25%`)<br>6. **星标** (左下 `x=6+w*i`, `scale=0.15~0.17`)<br>7. 圆角 Alpha 遮罩 |
| **资源路径来源** | **游戏立绘/缩略图走 CDN**（`assets.bdon.moe/{server?}/{lang}/MemberCard/{id}/member_thumbnail.webp`）；**Frame/Type/Rarity/Rank 全量走本地 `/assets/*.png`** | **游戏插画走 CDN 回退链**（`storage.pjsk.moe` → `exmeaning` → `sekai.best`）；**UI 小图标支持本地 `LocalUIDir`（`data:`）优先 + `inapp` 客户端解包直链双轨** | 全部预下载到本地 `SEKAI_ASSET_DIR`（`rip` + `static_imgs`），Pillow 本地读盘合成 |

##### (2) 落地于 `astrbot_plugin_bdon` 的精确 CSS / DOM 合成规范

经核验，`d:\Users\桌面\StarMoe\moenotes\public\assets\` 已拥有全部 BanG Dream! Our Notes 原生透明 PNG 套件，**仅将此类小体积静态 UI 图标/卡框**同步/裁剪优化进入 `astrbot_plugin_bdon/res/icons/`（**卡面立绘继续保持 `bdon/assets.py` 远端 CDN + 回退机制，严禁打包入插件仓库**），同时在 `res/icons/` 内附带来源清单记录（如 `SOURCES.md`）或同步脚本（如 `tests/sync_icons.py`）以便追溯校验。渲染侧延续 **`bdon/icons.py` 的单次 CSS 规则注入机制**（`icon_css_for` 去重，确保一页 20 张卡只嵌入 1 次 Base64，`t2i` 截图进程无需外网拉取 UI 框素材）：

1. **资源分类与路径策略（混合优化）**：
   - **本地打包 + CSS Class 内联去重（零网络抖动）**：
     - 卡框：`FrameMemberThum_{R,SR,SSR,BD}.png`（3:4）、`FrameSquare_{R,SR,SSR,BD}.png`（1:1）、`FrameSupportThum_{R,SR,SSR,EX}.png`（16:9）、`FrameSupportThum_1x1_{R,SR,SSR,EX}.png`（1:1）
     - 属性：`CardType-{Red,Blue,Green,Yellow,Purple}.png`
     - 稀有度：`RarityIcon_{R,SR,SSR,BD}.png`、`SP_CardRarityIcon_{R,SR,SSR,EX}.png`（补齐 `EX`）
     - 突破/觉醒：`CardRank{0..5}.png`、`SupportCardRank{0..5}.png`
   - **云端直链 + 双重 Fallback（立绘/曲绘大图走远程 CDN）**：
     - 延续 `bdon/assets.py` 的 `AssetBuilder`：主链接 `https://assets.bdon.moe/{region}/{lang}/.../*.webp`，`tw` 服自动生成繁简另一版本作为 `data-fb` `onerror` 回退，再兜底 `.pic-fallback` 渐变文字底块（建议额外增加角色头像 `Character/Image/{charId}/character_face_icon/character_face_icon.webp` 作为卡面缩略图的二级图像兜底，对齐 `MemberCardArtwork.tsx:40`）。

2. **统一 `z-index` 栈与自适应比例规范（容器内百分比 + `aspect-ratio` 驱动）**：
   - 以 `.card-thumb`（支持 `.is-portrait` `3/4`、`.is-square` `1/1`、`.is-wide` `16/9`）为独立 `isolation: isolate; position: relative; overflow: hidden;` 堆叠上下文，所有子层严格按以下顺序：
     - **`z-index: 0`（底垫层）**：`.pic-fallback` 角色主题渐变 / 音符占位。
     - **`z-index: 1`（卡面层）**：`.thumb-art`（`position: absolute; inset: 0; width: 100%; height: 100%; object-fit: cover;`；列表页若非方图加 `object-position: center 20%` 或 `top` 防切头）。
     - **`z-index: 2`（卡框层，新增）**：`<i class="thumb-frame bdon-ic-frame-..." aria-hidden="true">`（`position: absolute; inset: 0; width: 100%; height: 100%; background-size: 100% 100%; pointer-events: none;`）。
     - **`z-index: 3`（原生角标层）**：
       - **左上属性 icon**：竖卡 `left: 6%; top: 5%; width: 22%; aspect-ratio: 1`（方卡 `left: 6%; top: 6%; width: 22%`；宽支援卡 `left: 4%; top: 6%; height: 26%; width: auto`），`filter: drop-shadow(0 1px 2px rgba(0,0,0,.35))`。
       - **右下突破标 `CardRank` / `SupportCardRank`**（仅个人卡组/档案场景传值）：竖卡 `right: 4%; bottom: 3%; width: 30%`（小尺寸 `<=64px` 时放宽至 `width: 38%; right: 3%; bottom: 2%`，对齐 `RankingList.tsx:249`）；支援卡 `right: 4%; bottom: 10%; height: 36%; width: auto`。
       - **左下等级文字**（仅档案/组卡场景）：`left: 7%; bottom: 5%; font-size: clamp(10px, 14cqw, 13px)`（或配合父容器字号），使用 `0 0 2px rgba(0,0,0,.9), 0 1px 3px rgba(0,0,0,.8)` 描边阴影确保亮暗卡面皆可读。
     - **`z-index: 4`（业务浮标层）**：右上 `NEW` / `PICK UP` / `保底` 徽章（`right: 6%; top: 6%`）、队长 `LEADER` 顶条或底边胶囊（避让左上属性和右下突破标）。

---

### 维度 2：Bot 指令形式与用户绑定流程

#### 2.1 指令交互对比与统一范式

| 维度 | `astrbot_plugin_bdon`（现状） | `moebot-sekai`（参考） | `lunabot`（参考） |
|---|---|---|---|
| **匹配机制** | `COMMAND_RE` 单条巨大正则 + `COMMAND_ALIASES` 词典映射 `kind` + `REGION_ALIASES` 前置区服 | `commandparser.BaseDefinitions()` **单一真源（SSOT）**驱动注册、WebUI 帮助与参数提示；`onCommand` + **`yieldToLongerCommand` 消除短指令抢占**（如 `/查卡` vs `/查卡池`） | `SekaiCmdHandler` 继承体系自动展开 `/{region}{prefix}{cmd}`；内置正则抽取 `u<N>` / `uid` / `@QQ` 与 `抓包模式` 参数 |
| **参数容错** | `deck.py` 与 `params.py` 做了极强的 NFKC + `1-10, 1k, 2.5w` 区间解析，但其他指令各自解析 args，缺少统一 `<指令> help` 元数据同步（需同时维护 `COMMAND_ALIASES` 与 `help.py`） | Token 流提取年份/`leak`/`p页`/属性/团名/稀有度后，剩余 token 作为模糊匹配关键词并带候选列表提示 | 统一 `assert_and_reply(...)` 抛出用户可读异常，所有指令自动支持 `args == "help"` 返回模块文档 |
| **前缀与多账号切换** | 支持 `/`, `／`, `!`, `！` 或裸中文（部分指令如 `图鉴` 强制区服前缀防撞车）；**不支持同服多账号 `u1`/`u2` 槽位与默认区服设置** | 区分用户设置的 `/pjsk服务器` 默认区服与 `StarMoe` 全局唯一主账号（`defaultRegionCandidates`）；支援手动序号指定 | 支持 `/默认区服`（`default_region`）与查询参数 `u1` / `u2` / `u10` 切换已绑定小号 |

**建议的指令重构范式**：
1. **声明式 `CommandSpec` 注册表（Single Source of Truth）**：在新建 `bdon/commands.py` 中用 `@dataclass(frozen=True) class CommandSpec` 统一声明 `id`、`kind`、`primary`、`aliases`、`category`、`requires_region_prefix`、`usage`、`examples`、`requires_binding`、`supports_multi_account`；由注册表**自动编译 `COMMAND_RE`（按命令长度降序 + 精确词边界，内置等价 `yieldToLongerCommand` 语义）**并直接驱动 `help.py`（文本帮助与 `help.html` 渲染数据），彻底消除“加了别名忘了改帮助文档”的漂移。
2. **统一前置参数剥离器（Pre-parse Pipeline）**：在进入各业务 handler 前，统一从 `args` 剥离可选 **账号槽位参数**（`u1`~`u10` 或显式 `#档案ID`，严格使用负向前瞻如 `(?<!\w)u([1-9]\d?)` 避免误伤歌曲/卡名中的英文单词），以及统一识别 `?` / `help` / `帮助` 返回结构化用法与示例。
3. **默认区服偏好**：允许用户发送 `默认区服 tw|jp|en|kr`（缺省指令不再强行硬编码默认 `tw`，而是遵循：`显式前缀` > `档案ID形状自动推断（11位 2/3/4 开头）` > `用户默认区服` > `插件全局默认区服`）。

#### 2.2 用户绑定状态机与数据流重构

##### 现状对比与痛点诊断
- **`moebot-sekai` 实践**：分离为“本地快速 ID 绑定（仅查公开 API，可校验玩家昵称）”与“StarMoe Passport PKCE 授权（网页发确认码 `/确认 K7QF-2M9D` + 每日 Cron 刷新令牌 + `primary` 主账号标记 + `accounts` 列表）”；明确区分 `已验证` 与 `未验证`。
- **`lunabot` 实践**：`bind_list`（每区最多 N 个有序 UID）+ `main_bind_list`（默认主 UID）+ 绑定/解绑/切换主账号/交换顺序 + `VerifyCode`（改名片签名末尾 4 位斜杠码在 30 分钟内校验，防冒用）+ 黑名单保护。
- **`HotaruBot` + `astrbot_plugin_bdon` 现状**：
  1. `bindings` 表有 `UNIQUE(platform, platform_user_id, region)`，**每区只能绑 1 个账号**，无法像 `lunabot` 一样绑定大小号或切换主号；
  2. `bindings.generation` 已设计得非常严谨（同区切换 `profile_id` 自增 `generation`，使旧 `SaveAccess` / 旧 `deck_jobs` 立即失效），但**生产 `bootstrap.New` 尚未注入 `SaveOwnerVerifier`**，导致所有绑定在云端永远处于“仅公开书签、无存档权限”的半残状态；
  3. **双写漂移风险**：`astrbot_plugin_bdon` 在 `cloud is not None` 时调 `cloud.create_binding`，`cloud is None` 时写本地 `profile_bindings_v2.json`；一旦运维先用本地后开云端（或解绑时部分失败），本地与云端状态易不一致。

##### 重构后的用户绑定状态机

```text
                       ┌─────────────────────────────┐
                       │         UNBOUND             │
                       │    (未绑定任何档案/存档)       │
                       └──────────────┬──────────────┘
                                      │ 绑定档案 <id>（按前缀或11位规则定区）
                                      ▼
                       ┌─────────────────────────────┐
                       │ 1. 格式校验 + Profile 存在性  │
                       │    (tw/en/kr 11位; jp int64) │
                       └──────────────┬──────────────┘
                         404/格式错   │ 存在（填充 displayName / playerId）
                         ┌────◄───────┴─────────┐
                         ▼                      ▼
                  返回可读错误       ┌─────────────────────────┐
                                    │   PUBLIC_BOOKMARKED     │
                                    │ (已绑公开书签; generation│
                                    │  递增; 自动设首绑为主号) │
                                    └───────┬────────┬────────┘
                                            │        │ 解绑 / 切换主号 / 删除
             私聊触发存档/组卡或主动同步       │        └──────────────► 回退或清理
             (SaveOwnerVerifier 核验)        ▼
                         ┌──────────────────────────────┐
                         │ 2. 核验 Open Platform 存档授权 │
                         │    (starmoe-api / 保存库核验)  │
                         └──────┬───────────────┬───────┘
                    未授权 / 群聊 │               │ 核验通过（返回 Grant + proofVersion）
                    ┌────◄──────┘               ▼
                    ▼              ┌──────────────────────────────┐
             返回 fail-closed       │     SAVE_VERIFIED_READY      │
             + 平台授权引导链接     │  (可拉取加密存档 / 运行组卡)    │
             (?invite=<clientId>)  └──────────────┬───────────────┘
                                                  │ 换绑 profileId / 平台撤销授权
                                                  ▼
                                   generation++ / proofVersion 变更
                                   → 旧 SaveAccess 与旧 DeckJob 自动失效
```

**必须补全的边界校验与字段（已锁定硬约束）**：
1. **多账号槽位与主号字段**：`bindings` 表支持同 `(platform, platform_user_id, region)`（即 `(user_id, server)`）绑定多个 `profile_id`（上限可配，如 `MAX_BINDINGS_PER_REGION = 5`），唯一约束改为 `UNIQUE(platform, platform_user_id, region, profile_id)`；新增 `is_primary INTEGER NOT NULL DEFAULT 0` 与 `slot_order INTEGER NOT NULL DEFAULT 1`，并通过部分唯一索引 `WHERE is_primary = 1` 保证同 `(platform, platform_user_id, region)` 至多 1 条 `is_primary = 1`。**无损迁移**：历史存量单账号绑定迁移后一律置为 `is_primary = 1`、`slot_order = 1`。
2. **默认槽位读取向后兼容**：查询与私有存档操作未显式指定槽位（`u1`..`uN`）时，**默认读取 `is_primary = 1` 的主账号**；指定 `uK` 时按 `slot_order` 升序匹配第 K 个账号。
3. **用户全局偏好表**：新增 `user_preferences(platform, platform_user_id, default_region, updated_at)`，使“不加区服前缀查询”的结果不再由前端本地文件孤立决定。
4. **单一真相源（SSOT）与旧本地文件迁移引导**：当 `cloud_base` 已配置时，`astrbot_plugin_bdon` **停止双写本地 `profile_bindings_v2.json`**（只在未配置 `cloud_base` 时使用本地 store）；**若检测到旧 `profile_bindings_v2.json` 存在且含有效绑定，必须在回复中保留一次性提示或提供迁移引导至云端，禁止静默丢弃或静默覆盖**。
5. **重复绑定与解绑递补边界**：
   - 重复绑定同区同 `profile_id`：**幂等更新** `display_name`/`player_id`，若显式带“设为主号”则更新 `is_primary`，**绝不无故递增 `generation` 误杀已有存档导入**；
   - 同槽位更换为新 `profile_id` 或显式解绑再绑不同号：**必须递增 `generation`**，并依靠 `ON DELETE CASCADE` / `generation` 校验使历史密文存档与进行中 `deck_jobs` 立即隔离不可读；
   - **解绑主号递补**：解绑当前主账号时，事务内自动将同区剩余绑定中 `slot_order` 最小的一条递补为 `is_primary = 1` 并返回提示（若无剩余账号则清空主号）。

---

### 维度 3：微服务架构与服务性（Serviceability）

#### 3.1 当前服务边界评估 vs 参考项目

| 服务 / 能力 | 现状归属 | `moebot-sekai` / `lunabot` 做法 | 评估与拆分结论 |
|---|---|---|---|
| **API 聚合、鉴权与加密状态** | `ournotes-cloud` (Go) | `moebot-sekai` 将状态合入单体进程；`moenotes` 将用户/存档/Open Platform 独立为 `starmoe-api` | **保留 `ournotes-cloud` 作为独立内网有状态网关**（管理 `bindings`、`save_imports`、L1/L2 缓存、上游熔断），职责最清晰。 |
| **存档归属核验（`SaveOwnerVerifier`）** | 接口已定义于 `service.go:79`，**生产未接实现** | `moebot-sekai` 通过 `internal/starmoe` 对接 Passport + `moesekai-api`；`moenotes` 走 `starmoe-api` `/api/open/v1/...` | **必须作为 HTTP 上游客户端接入 `ournotes-cloud`**（配置 `OWNER_VERIFIER_BASE` / 复用 Open Platform 应用凭据），严禁让 Bot 插件自报归属。 |
| **榜线定时采样与历史** | `moenotes-ranking` (Go, 独立 `ranking.db`) | `lunabot` `event_tracker_v2` 独立进程 + SQLite；`moebot-sekai` 独立 `ranking` HTTP 客户端 | **保持独立进程 + 独立 SQLite**（避免抢占 `ournotes-cloud` 单写连接池），通过 `rankingclient` 熔断代理。 |
| **组卡推荐引擎** | `haneoka-worker` (Node + WASM) | `lunabot` `deck_recommender` 独立 FastAPI + zstd + C++ Worker 池；`moebot-sekai` CGO 内嵌 / 独立 `/deck-recommend/*` | **保持 `ournotes-deck-worker` 独立进程**（隔离 Node WASM 内存尖峰与 180s 计算超时），可补齐 `/v1/catalog/{region}` 与 worker 启动版本对齐校验。 |
| **图片渲染服务** | `astrbot_plugin_bdon` 组装 HTML → `AstrBot html_render` / 直连 `t2i` | `moebot-sekai` 将视图树 DSL 与 `moebot-render` 彻底拆成独立渲染容器（`gRPC/HTTP` + 字体目录共享） | **中长期演进方向**：保留 `astrbot_plugin_bdon` 默认走 AstrBot `t2i` 的零部署成本优势，同时将 `bdon/render.py` 抽象出显式 `RendererBackend` 协议（支持无缝接入独立 `playwright-renderer` HTTP 微服务或后续 `Skia` 服务，摆脱对 AstrBot 主进程 `html_render` 超时与 Jinja 二次转义的强耦合）。 |

#### 3.2 可维护性与容错加固清单

1. **全链路追踪与观测**：在 `astrbot_plugin_bdon/bdon/cloud.py` 每次请求生成/透传 `X-Request-Id`（目前仅 `HotaruBot` 服务端在无头时自行生成），错误日志与用户排障提示携带 `request_id` 后 8 位，方便与后端 `slog` 对齐。
2. **渲染无状态化与资源降级**：
   - 将卡框/属性/Rank 等 UI 静态小图标内联去重（CSS Class 注入），**渲染模板对本机/公网零附加图标依赖**；
   - 远端立绘/曲绘加载失败时执行**三级兜底**：主 CDN (`tw` 对应语言) → 备选简/繁路径 (`data-fb`) → 角色头像 / SVG 渐变底块，确保 `t2i` 绝不因单张远端图片 404 而整页失败或出现裂图框。
3. **超时与熔断降级规范**：
   - 保持 `moenotes-ranking` **2s 预算降级实时榜线**策略；
   - `SaveOwnerVerifier` 上游客户端需配置独立超时（建议 `5s`）与独立断路器，**核验失败/超时必须 fail-closed 拒绝敏感读操作（返回 503/403 明确机器码 `owner_verifier_unavailable` vs `proof_required`）**，防止“核验服务超时被误当成未授权”或相反的安全漏洞；
   - `RendererBackend` 渲染超时/失败时，对支持文字输出的核心指令（`profile`、`ranking`、`deck`、`announcements`）统一执行**文字兜底**。
4. **单文件拆分治理**：阶段 2 将 `astrbot_plugin_bdon/main.py`（4049 行）按领域拆分为薄入口 `main.py` + `bdon/commands.py` + `bdon/handlers/{query,profile,deck,binding}.py`，将 `bdon/models.py` 拆分为模型定义与搜索索引构建两层。

---

### 维度 4：README 与技术文档规范

对比 `moenotes`（`README.md` + `README.en.md` + `VISUAL_DESIGN.md` + `docs/*.md`）与 `moebot-sekai`（`README.md` + `docs/m1-design-system.md` + `docs/docker.md`），前一轮工作已把两仓库的核心入口和契约文档重写入高质量状态，**对照参考标杆仍可补全的规范清单**：

| 缺失 / 待补项 | 参考来源 | 建议补充文档与大纲 |
|---|---|---|
| **独立视觉与图层设计规范** | `moenotes/VISUAL_DESIGN.md`、`moebot-sekai/docs/m1-design-system.md` | 在 `astrbot_plugin_bdon/docs/design-system.md` 固化：M3 Cool-Grey Token、字号体系、**卡面 5 层 `z-index` 与 Frame/Rank/Attribute 比例规范**、`t2i` CSS 约束与本地图标打包清单（运行 `build_icons.py` / `build_font.py`）。 |
| **前端架构与测试说明** | `moenotes/README.md`、`docs/account.md` | `astrbot_plugin_bdon/README.md` 补充 `bdon/` 模块职责分层（`commands` / `handlers` / `cloud` / `owner` / `render`）与本地视觉快照对比测试命令（如何无联网跑通渲染冒烟）。 |
| **阶段重构与契约追踪文档** | `moebot-sekai/docs/m*-*.md` | 保留本报告 `HotaruBot/docs/refactor-plan-phase1.md` 作为 Stage 2 并行改造基准；后续阶段 2 完成后将新 API 与表结构合入 `docs/api.md`、`docs/architecture.md` 并清理临时计划标记。 |
| **Open Platform 归属核验部署说明** | `moenotes/docs/deployment.md`、`moebot-sekai/docs/local-qq-official.md` | 在 `HotaruBot/docs/deployment.md` 补齐 `OWNER_VERIFIER_*` 环境变量配置、以及与 `starmoe-api` 联调 `proofVersion` 的检查步骤。 |

---

## 三、Stage 2 数据契约锁定与并行拆解蓝图（Step 3）

### 3.1 渲染数据结构契约（JSON / TypeScript / Python 对齐）

面向 `astrbot_plugin_bdon` 的 Jinja2 视图模型（并在未来可零转换透传给独立渲染微服务），锁定统一卡牌缩略图与展示契约：

```typescript
// CardVisualContract.d.ts — 阶段 2 前后端/渲染层统一视图契约
export type CardKind = "member" | "support";
export type ThumbAspect = "portrait" | "square" | "wide"; // 3:4 | 1:1 | 16:9
export type MemberRarityCode = "R" | "SR" | "SSR" | "BD";
export type SupportRarityCode = "R" | "SR" | "SSR" | "EX";
export type AttrCode = "Red" | "Blue" | "Green" | "Yellow" | "Purple";

export interface CardThumbView {
  kind: CardKind;
  id: number;
  displayId: number;
  aspect: ThumbAspect;

  // 图层 1：卡面与兜底（远端 CDN + data-fb 双语回退 + 主题色底块）
  artUrl: string;
  artFallback: string;
  faceFallback?: string;       // 成员卡缩略图失效时的二级角色头像
  accentColor: string;         // 角色/属性/乐队安全十六进制色
  fallbackGlyph: string;       // 文字兜底字符（如角色首字 / "✦"）

  // 图层 2 & 3：本地内置 PNG/WebP 图标（经 bdon/icons.py 生成 IconURI + css_class）
  frameIcon: string;           // portrait->FrameMemberThum_* | square->FrameSquare_* / FrameSupportThum_1x1_* | wide->FrameSupportThum_*
  attrIcon: string;            // CardType-{Red|Blue|Green|Yellow|Purple}
  attrLabel: string;
  rarityIcon: string;          // RarityIcon_* | SP_CardRarityIcon_* (含 EX)
  rarityLabel: MemberRarityCode | SupportRarityCode | string;
  rankIcon?: string;           // CardRank0..5 | SupportCardRank0..5（仅有存档/练度时提供）

  // 图层 3 & 4：数值与业务角标
  level?: number | null;       // 左下角等级显示（仅个人档案/组卡）
  skillLevel?: number | null;  // 技能等级
  awakeCount?: number | null;  // 觉醒次数
  rank?: number | null;        // 突破阶数 (0..5)
  isLeader?: boolean;          // 图层 4：队长标识
  isNew?: boolean;             // 图层 4：右上 NEW（30 天内实装）
  isPickup?: boolean;          // 图层 4：卡池 PICK UP
  isGuaranteed?: boolean;      // 图层 4：模拟十连保底
}

export interface DeckSlotView {
  slotIndex: number;           // 0..4（常规 leader 为动态索引或下标 2）
  member: CardThumbView;
  support: CardThumbView | null;
  metaSummary: string;         // 例："Lv.70 · Sk5"（Rank 已通过 rankIcon 视觉化时可省略 R5）
}

export interface DeckResultMetadata {
  attribution: string;         // 固定包含 "Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck"
  requestId?: string;
  elapsedText?: string;
  proofBadge: string;
}
```

**Python 侧对应约定（`bdon/icons.py` 扩展）**：
- `frame_icon(kind: Literal["card", "support"], aspect: Literal["portrait", "square", "wide"], rarity: int) -> str`
- `rank_icon(kind: Literal["card", "support"], rank: int) -> str`
- 修复 `rarity_icon("support", 10)` 以加载 `SP_CardRarityIcon_EX`（删除旧过滤 `if _kind != "support" or _value != 10`）。
- 上述所有 URI 均继承 `IconURI(str)`，通过 `icon_el(...)` 在 `<head>` 按页面去重注入单份 Base64 CSS 规则。

---

### 3.2 绑定状态与核心 API 契约

#### (1) SQLite Schema 增量迁移（`HotaruBot/internal/store/store.go`）

保持向后兼容，对 `bindings` 做无损迁移并新增 `user_preferences`（写入 `PRAGMA user_version = 3`；因 v2 已用于 `ownerProofColumns`）：

```sql
-- 1. 迁移重建 bindings：原 UNIQUE(platform, platform_user_id, region)
--    升级为 UNIQUE(platform, platform_user_id, region, profile_id)（对应逻辑唯一键 (user_id, server, profile_id)）
--    旧数据无损迁移：历史单行记录一律填充 slot_order = 1, is_primary = 1
--      slot_order  INTEGER NOT NULL DEFAULT 1   -- 槽位序号（u1, u2... 按绑定先后排序）
--      is_primary  INTEGER NOT NULL DEFAULT 0   -- 同 (platform, platform_user_id, region) 至多 1 条为 1
CREATE UNIQUE INDEX IF NOT EXISTS idx_bindings_primary_per_region
  ON bindings(platform, platform_user_id, region)
  WHERE is_primary = 1;
CREATE INDEX IF NOT EXISTS idx_bindings_user_region_slot
  ON bindings(platform, platform_user_id, region, slot_order, id);

-- 2. 用户跨指令默认区服偏好表（由 cloud 持久化，替代前端孤立 JSON）
CREATE TABLE IF NOT EXISTS user_preferences (
  platform TEXT NOT NULL,
  platform_user_id TEXT NOT NULL,
  default_region TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY(platform, platform_user_id)
);
```

#### (2) 微服务与前后端绑定 / 核验 API 契约

所有 `/v1/bindings*` 与 `/v1/preferences*` 端点继续由 `httpapi.Server.bdonScope` 强制要求 `Authorization: Bearer <CLOUD_API_KEY>` 与 `X-BDON-Platform` / `X-BDON-Sender` / `X-BDON-Audience` / (`X-BDON-Region`)：

| 方法与路径 | Scope 策略 | 请求体 / 参数 | 响应体 / 状态码 | 语义说明 |
|---|---|---|---|---|
| `POST /v1/bindings` | `metadataScope` | `{"platform","platformUserId","region","profileId","setPrimary":false}`（`setPrimary` 可选） | `201`（新建）/ `200`（幂等更新）`Binding`（含 `id`, `generation`, `slotOrder`, `isPrimary`, `displayName`, `playerId`） | 幂等 Upsert：同 `(platform,sender,region,profileId)` 已存在则仅更新元数据与 `isPrimary`，**不自增 `generation`**；首绑自动设为主号；超过同区上限返回 `400 binding_limit_exceeded`。 |
| `GET /v1/bindings/{platform}/{userID}` | `metadataScope` | 可选 `?region=tw`（或 `X-BDON-Region`） | `200` `{"bindings": Binding[], "defaultRegion": "tw"}` | 返回绑定列表（按 `region, slot_order, id` 排序）及用户默认区服；未设偏好则返回 `""`。 |
| `PATCH /v1/bindings/{bindingID}/primary` | `metadataScope` | `{}` 或空请求体（校验 `X-BDON-Platform/Sender/Region` 归属） | `200` `Binding` | 事务内将该区原主号置 `0`，目标 `bindingID` 置 `is_primary=1`。 |
| `DELETE /v1/bindings/{bindingID}` | `metadataScope` | 校验 `X-BDON-Platform/Sender/Region` 归属 | `200` `{"deleted": true, "promotedBindingId": 12}`（未递补时省略 `promotedBindingId`） | 删除绑定（`ON DELETE CASCADE` 清理密文存档）；若删的是主号则自动将同区剩余最小 `slot_order` 升为主号并返回 `promotedBindingId`。 |
| `GET /v1/preferences/{platform}/{userID}` | `metadataScope` | 无 | `200` `{"defaultRegion": "tw"}` | 读取用户默认区服偏好，未设置时返回 `""`。 |
| `PUT /v1/preferences/{platform}/{userID}` | `metadataScope` | `{"defaultRegion": "tw|jp|en|kr|"}` | `200` `{"defaultRegion": "tw"}` | 设置或清空（空串）用户默认区服。 |
| `GET /v1/bindings/{bindingID}/save-access` | `deckScope` | `X-BDON-Audience: private` 或 `group` + `X-BDON-Region` | `200` `SaveAccess` / `403 proof_required` / `503 owner_verifier_unavailable` | 调用生产 `SaveOwnerVerifier` 校验当前绑定账号与开放平台存档授权是否仍有效；`group` 仅供群聊组卡。 |

#### (3) `SaveOwnerVerifier` 可配置开关与联调契约（`HotaruBot/internal/service`）

先按本契约实现**带开关的可配置 HTTP 客户端** + **显式 mock/test 联调模式**，**生产默认严格保持 fail-closed**：
- 环境变量配置（`internal/config/config.go`）：
  - `OWNER_VERIFIER_MODE`：`disabled`（生产默认，fail-closed）| `http`（开启远程 HTTP 核验）| `mock`（**仅限显式测试/本地联调开启**，生产严禁使用）。
  - `OWNER_VERIFIER_BASE`：上游核验服务基址（`http` 模式必填）。
  - `OWNER_VERIFIER_PATH`：核验请求路径（默认 `/v1/saves/verify-owner`，支持 `{appId}`/`{platform}`/`{sender}`/`{region}`/`{profileId}` 占位与 JSON POST）。
  - `OWNER_VERIFIER_AUTH_HEADER`（默认 `Authorization`）、`OWNER_VERIFIER_AUTH_PREFIX`（未显式设置时，`Authorization` 默认 `"Bearer "`，其余头默认 `""`）与 `OWNER_VERIFIER_TOKEN`（为空时回退读取 `OPEN_PLATFORM_APP_KEY`）。
  - `OWNER_VERIFIER_TIMEOUT`（默认 `5s`）。
  - `OWNER_VERIFIER_MOCK_VERIFIED`（默认 `true`）、`OWNER_VERIFIER_MOCK_ACCOUNT_ID`（默认使用 `profileId`）、`OWNER_VERIFIER_MOCK_PROOF_VERSION`（默认 `mock-v1`）。
  - `MAX_BINDINGS_PER_REGION`（默认 `5`）。
- 协议与错误码语义：
  - `http` 模式下，cloud 携带 `{appId, platform, sender, region, profileId}` 请求可配置路径与鉴权头，期望返回 `{verified: true, downloadAccountId, proofVersion}` 或 `{verified: false}`。
  - **严格错误区分**：
    - `403 proof_required`：用户未在开放平台授权、或授权归属与绑定不匹配（`verified: false` / 上游 403 / 404）；
    - `503 owner_verifier_unavailable`：`OWNER_VERIFIER_MODE=disabled`、配置缺失、核验上游返回 5xx、网络超时或断路器开启（**绝不降级放行**）。
  - **Mock 隔离约束**：`OWNER_VERIFIER_MODE=mock`（或 `OWNER_VERIFIER_MOCK_*`）仅在显式配置或集成测试注入时生效；未显式声明 mock/test 时永远按 fail-closed 处理。

---

### 3.3 文件级并行职责划分蓝图（Stage 2 `/swarm` 零冲突方案）

为确保下一阶段开启 `/swarm` 时 3 个工作组并行编辑**零文件锁冲突**，严格按以下边界切分文件所有权：

| 并行组 | 负责范围 | 独占可写文件清单（严禁跨组修改） | 完成验证门禁 |
|---|---|---|---|
| **Group A：前端渲染与图层组** | `Frame*`/`CardRank*` 素材接入、`icons.py` 扩展、统一 `card_thumb` 宏、`profile`/`deck`/`card_list`/`support_list`/`gacha_result` 视觉密度升级 | `astrbot_plugin_bdon/res/icons/`、`bdon/icons.py`、`bdon/models.py`（仅 Card/Support 字段）、`bdon/deck.py`（仅 `_member_view`/`_snap_view`）、`bdon/templates/{_macros.html,base.html,card_list.html,support_list.html,profile.html,deck_result.html,gacha_result.html}`、`tests/test_render_*.py`、`tests/test_layout.py`、`tests/test_profile.py` | `python -m pytest tests/test_render_*.py tests/test_layout.py tests/test_profile.py -q` 全绿 + 产出视觉自检样例 |
| **Group B：Bot 指令与绑定交互组** | 声明式 `CommandSpec` 注册表、剥离 `main.py` 入口、多账号 `u1`/`u2` 槽位与主号切换指令、`默认区服` 指令、Cloud-SSOT 绑定逻辑、`X-Request-Id` 透传 | `astrbot_plugin_bdon/main.py`、`bdon/commands.py`（新）、`bdon/help.py`、`bdon/cloud.py`、`bdon/owner.py`、`bdon/save.py`、`tests/test_commands.py`、`tests/test_help.py`、`tests/test_owner.py`、`tests/test_cloud_and_deck.py` | `python -m pytest tests/test_commands.py tests/test_help.py tests/test_owner.py tests/test_cloud_and_deck.py -q` 全绿（不依赖 Group A） |
| **Group C：微服务架构与后端契约组** | `bindings` Schema v2 迁移、`user_preferences`、`PATCH .../primary` & `PUT .../preferences`、生产 HTTP `SaveOwnerVerifier`、全链路 `X-Request-Id` 日志与错误码细分、部署/API 文档更新 | `HotaruBot/internal/model/model.go`、`internal/config/config.go`、`internal/store/{store,bindings,bindings_test}.go`、`internal/service/{service,binding,save_verifier}.go`、`internal/bootstrap/app.go`、`internal/httpapi/{server,handlers,middleware,errors,server_test}.go`、`deploy/.env.example`、`docs/{api,architecture,deployment}.md` | `bash scripts/check.sh`（Go fmt/vet/test + worker test）全绿 |

**跨组唯一接口边界**：
- Group B 与 Group C **仅通过本文 3.2 节锁定的 REST JSON 契约**对接，无需修改彼此代码；
- Group A 与 Group B **仅通过 `bdon/templates/` 约定的 3.1 节 `CardThumbView`/`DeckSlotView` 键名**及渲染入口对接；`main.py`（Group B）对 `profile.html` 传入 favorite/deck slot 数据结构时只调用 Group A 暴露的稳定构造辅助函数或严格按 3.1 节字段拼装。

---

**阶段 1 契约已按确认细则全部锁定（本会话不改任何业务代码），建议新开干净会话按 `Group C → Group B / Group A` 顺序执行阶段 2。**
