# 绘图（渲染）系统审计与优化

> 审计对象：`D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon`（AstrBot 插件，独立 git 仓库；审计阶段只读，R-07/R-10/R-11 的修复见 §8）。
> 渲染服务参考：本地检出 `D:/Users/桌面/astrbot-work/astrbot-t2i-service`（部署实例版本未核对，见 §7）。
> 审计日期：2026-12-09。所有数字均为本机实测，复现方式见 §3.8。
> §0–§4 与 §7–§8 保留首次审计的版本、行号和数字；当前优化结果和待实测项见 §5–§6。

---

## 0. 结论摘要

1. **每次渲染的请求体里 70%–99% 是同一份字体 base64。** `res/noto-subset.b64.txt` 1,553,080 字节：占 profile 页 **81.5%**（带真实底图）/ **98.7%**（测试夹具无底图）、谱面页 **69.9%**、help 页 **95.7%**。gzip 只能压到 1.33×（base64 的已是压缩数据）。
2. **列表页体积被重复内联的图标 data URI 撑大。** 20 张卡的列表页 780,053 B 中 **719,200 B（92.2%）** 是 40 个 data URI，而其中只有 **2 个唯一值**；把这 2 个值提到一次性 CSS 后页面约 **96 KB（−87%）**。
3. **列表没有上限。** `LIST_PAGE_SIZE = 10_000`，实测 2000 项 → **70.3 MiB**（72,002.9 KiB）HTML、6000 个 `<img>`、主线程 Jinja **189.8 ms**；该体积超过渲染服务 32 MiB 的 `MAX_HTML_BYTES`，实际会先收到 413。按 CSS 推算 500 卡页面高度已到 ≈ 47,000 px。
4. **没有任何渲染结果缓存。** 服务端 LRU 默认关闭（`RENDER_CACHE_ENABLED=false`），且含 `https://` 素材外链的页面会被 `contains_external_url` 判为不可缓存；`帮助`（69,262 B 静态页，0 张图片、无外链）本身可缓存，但开关默认关闭，仍每次都要走完整的「模板 → 1.5 MB 字体 → 截图」。
5. 测试从修复前 **86 个**增至 **89 个**（§8 新增 3 个渲染回归用例），渲染相关 **12 个**；但页面体积、图标去重、超时回退、字体缺失降级仍**没有**断言。

---

## 1. 范围与方法

| 项 | 内容 |
|---|---|
| 代码范围 | `bdon/render.py`、`icons.py`、`assets.py`、`templates/`(22 个)、`deck.py`、`profile.py`、`chart.py`、`chartsheet.py`、`gacha.py`、`main.py` 渲染段、`tests/`、`README.md` |
| 实测方式 | 纯本地：Jinja2 离线渲染 + 现有测试数据（`tests/.data/charts/*.json`、`tests/test_profile.py::_profile_context`、`tests/test_cloud_and_deck.py::_sample_catalog`），不联网、不调用渲染服务 |
| 未覆盖 | 真实 t2i 端到端耗时、图片下载耗时、Chrome 内存峰值（本机无部署中的渲染服务，见 §7） |

严重度口径：**severity** = 影响面（用户可感知/服务可用性）；**risk** = 触发概率×暴露面；**confidence** = 证据强度。

---

## 2. 现状链路

### 2.1 调用图

```text
指令 (main.py:516 on_bdon_message)
  └─ _render_help / _render_catalog / _render_event_listing / _render_query
     / _handle_chart(790) / _handle_profile(1770) / _handle_song_progress(2389) / _deck_reply(2811)
        │
        ├─ _base_context()                      main.py:3239   注入 region/script/accent/page_width
        ├─ build_sheet(score)                   main.py:874    ← 同步 CPU，谱面页 33–105 ms
        │
        └─ PageRenderer.render(template, ctx)   render.py:489
             ├─ env.get_template().render()     render.py:485-487  ← 同步 CPU
             ├─ _inject_font_face(html, font)   render.py:56-77    +1,553,080 B
             │
             └─ AstrBotRenderService.render()   render.py:348
                  ├─ _escape_jinja(html)        render.py:310-321   {{ → &#123;{
                  ├─ self.render_func(...)      = Star.html_render  → AstrBot t2i_endpoint
                  │    └─ 失败：按 scale 降级重试 ultra→high→normal（render.py:377-411）
                  │    └─ 超时：直接 raise，不走回退（render.py:390-396）
                  └─ fallback: RenderService    render.py:416-423（scale 固定 "normal"）
                       └─ POST {endpoint}/text2img/generate → /html   render.py:175
```

页面内容里所有素材（`assets.bdon.moe` 的 webp）由**渲染服务侧的浏览器**去拉，插件不预热、不缓存、不重试；只有贴纸/漫画单图、查曲绘的曲绘、原图直发走 `_fetch_image`（main.py:1042/1044、3113/3115、3425/3427）。

### 2.2 指令 → 模板 → 渲染参数

| 指令 | 模板 | width | type | scale | `tests/output` 样例（未标注页面） |
|---|---|---|---|---|---|
| 查歌/查卡/查支援卡/查贴纸/查漫画（列表） | `{kind}_list.html` | 1080（贴纸 900） | jpeg q90 | normal | 1080×2478 JPEG 674 KB；900×5152 PNG 1,389 KB |
| 查歌/查卡…（详情） | `{kind}_detail.html` | 1080 | **png**（默认值） | normal | 1080×1730 PNG 427 KB |
| 查活动 | `event_list/detail.html` | 900 | jpeg q90 | normal | 900×1916 JPEG 365 KB |
| 查谱面 | `chart_preview.html` | sheet 宽度（实测 **6546**） | jpeg q90 | normal | — |
| 查资料 | `profile.html` | 1160 | jpeg q92 | **high** | 1508×894 JPEG 288 KB |
| 查歌曲进度 | `song_progress.html` | 1080 | jpeg q90 | normal | — |
| 组卡 | `deck_result.html`（**独立模板**） | 720–1600（默认 1200） | **png** | **high** | 同目录 PNG 427–721 KB |
| 帮助/图鉴 | `help.html` / `catalog.html` | 1080 | jpeg q90 | normal | 同目录 JPEG 280–300 KB |

来源：`main.py:3276-3490`、`main.py:891`、`main.py:1839-1845`、`main.py:2831-2842`、`constants.py:16-31`。

### 2.3 两条后端

| | `AstrBotRenderService`（默认） | `RenderService`（可选直连回退） |
|---|---|---|
| 入口 | `Star.html_render`（AstrBot 内置） | `POST {render_endpoint}/text2img/generate` |
| 选项构造 | `render.py:335-346` | `render.py:146-157` |
| `animations`/`caret` | **未设置** | `disabled` / `hide` |
| 重试 | 3 档 scale | 2 个 URL 形状 |
| 超时语义 | 只把 `timeout` 塞进 options，无客户端超时 | aiohttp `total=timeout` |

同一页面在两条后端上收到的截图选项并不一致（见 R-09）。

### 2.4 渲染服务侧（本地 `astrbot-t2i-service` 检出，供参考）

- 缓存判定：`render_cache.py:199-203`，`cacheable=None` 时 **含 `<script>` 不单飞、含外链不 LRU**；素材页都含 `https://assets.bdon.moe` → 不能进 LRU，而 `help` 等纯静态页不含 `http(s)://`，`contains_external_url` 返回 False（`render_cache.py:20,27-42`），可以缓存。
- 请求体上限：`MAX_HTML_BYTES` 默认 33,554,432 B（32 MiB，`config.py:157`）；`api.py:583-604` 在 `len(html_bytes) > max_html_bytes` 时直接返回 413 `input payload too large`，不会进入截图。
- LRU 默认关闭：`config.py:199` `RENDER_CACHE_ENABLED=false`。
- data URI 抬升：`render.py:734-744` 把 data URI 搬到 loopback `InlineAssetStore`，缓存 1,800 s（`config.py:209`）——但**请求体仍是完整的 base64**，抬升只省服务端浏览器解析。
- 视口：`max_viewport_width=4096`（`config.py:158`）；谱面页 6546 px 靠 `captureBeyondViewport`（服务端 `render.py:484-505`）兜底。
- 字体等待：`WAIT_FOR_FONTS_DEFAULT=true`、`FONT_READY_TIMEOUT_MS=3000`（`.env.example:44-45`），每页都要等 1.1 MB woff2 解码。

---

## 3. 实测数据

### 3.1 静态资产

| 资产 | 字节 | 说明 |
|---|---|---|
| `res/noto-subset.woff2` | 1,164,808 | 子集覆盖 4,964 个字符（CJK 3,372 / 假名 191 / 全角 95）；WOFF2 实际 4,637 个 glyph，cmap 3,871 |
| `res/noto-subset.b64.txt` | **1,553,080** | base64，膨胀 1.333×，**每次渲染整份内联** |
| `res/icons/*.png`（12 个） | 147,379 | 单张 4,186–27,829 |
| 同上转 data URI | **196,788** | 膨胀 1.335×，`icons.py:37-45` 有 lru_cache |
| `bdon/templates/*.html`（22 个） | 228,203 | base 43,201 / profile 22,556 / deck_result 21,780 / help 20,140 / event_detail 17,492 / _gacha_styles 16,347 |
| `base.html` 的 `<style>` 块（`<style>` + 内容，不含 `</style>`） | 42,600 | deck_result 另有一份 14,122 B 的重复样式 |
| `_gacha_styles.html` | 16,347 | 被 gacha_detail / gacha_result / gacha_search 各 include 一次 |

字体来源：`tests/build_font.py:88-118`（模板全文 + 全部 masterdata 字符串 + 假名/全角/中文标点整段）。数字取自**工作区未提交版本**（`res/noto-subset.b64.txt` 1,553,080 B；`git show HEAD:` 为 1,552,920 B，差 160 B，不影响结论）。

### 3.2 单页 HTML 体积（Jinja 渲染后 → 注入字体后）

| 页面 | 数据 | HTML | +字体 | 字体占比 | `<img>`（其中远程） |
|---|---|---|---|---|---|
| profile（测试夹具，无底图） | `test_profile._profile_context()` | 19,629 B | 1,572,874 B (1,536.0 KiB) | **98.7%** | 5（5） |
| profile（真实底图 333,599 字符） | `card_data_uri(profile-bg.png)` | 353,230 B | **1,906,475 B (1,861.8 KiB)** | 81.5% | 6（5） |
| deck_result | `build_deck_view(测试 job)` | 22,204 B | 1,575,449 B (1,538.5 KiB) | 98.6% | 13（13） |
| chart_preview（880 notes） | `chart_0050_0050_03.json` | 669,169 B | 2,222,414 B (2,170.3 KiB) | 69.9% | 2（1） |
| help（纯静态） | 仅 base context | 69,262 B | 1,622,507 B (1,584.5 KiB) | 95.7% | **0** |

### 3.3 传输体积（`json.dumps({"html":…,"options":…})`）

| 页面 | JSON 请求体 | gzip 后 | gzip 比 | JSON 转义开销 |
|---|---|---|---|---|
| profile + 底图 | 1,862.6 KiB | 1,401.4 KiB | 1.33× | 0.04% |
| chart 最差夹具 | 2,235.9 KiB | 1,228.7 KiB | 1.82× | 3.36% |

> gzip 收益低是结构性的：体积主体是「已压缩字体 + base64」，再压缩几乎无效。**想靠压缩省带宽走不通，只能减少内联量或缓存结果。**

### 3.4 列表页随条目数（`card_list.html`，每卡 3 张图：缩略图 + 稀有度 + 属性）

| 条目 | Jinja 耗时 | HTML | +字体 | `<img>` | 远程 `<img>` |
|---|---|---|---|---|---|
| 20 | 5.9 ms | 761.8 KiB | 2,278.5 KiB | 60 | 20 |
| 100 | 10.5 ms | 3,639.8 KiB | 5,156.5 KiB | 300 | 100 |
| 500 | 43.5 ms | 18,031.2 KiB | 19,547.9 KiB | 1,500 | 500 |
| **2000** | **189.8 ms** | **72,002.9 KiB** | 73,519.6 KiB | **6,000** | 2,000 |

图标去重实测（20 卡页）：`data:image/png;base64` 出现 **40 次，唯一值 2 个**，合计 719,200 B = 页面 **92.2%**；把唯一值提到一次性 CSS 后，页面约 **96 KB**（当前 780 KB）。

### 3.5 时间成本（单进程、单线程）

| 动作 | 耗时 | 位置 |
|---|---|---|
| 读字体文件（一次） | 4.03 ms | `render.py:41-53` |
| 冷编译模板（首次） | profile 17.39 ms / chart 7.43 ms | `render.py:489` |
| Jinja 渲染（热） | profile 0.12 / deck 0.11 / chart 2.18 / 列表 20→1.43 / 100→9.06 / 500→43.5 / 2000→189.8 ms | `render.py:486-487` |
| `_escape_jinja`（1.5–2.2 MB 串） | 0.92–1.74 ms | `render.py:310-321` |
| `build_sheet`（谱面） | 33.6 / 68.8 / 65.5 / 105.0 / 37.1 ms（5 个夹具） | `chartsheet.py:782`，调用点 `main.py:874` |
| `card_data_uri`（名片底图） | 54.1 ms 冷 / 26.7 ms 热，1.56 MB PNG → 333,599 字符 | `profile.py:582-603`，调用点 `main.py:1944/1965`（在 `to_thread` 里） |

> `build_sheet` 与 `PageRenderer.html()` 都在**事件循环线程**里同步执行；`card_data_uri` 已经 `to_thread`，不在循环里。

### 3.6 输出图片体积（`tests/output/` 真实渲染产物，PNG → 转码对比）

| 原 PNG | 尺寸 | PNG | JPEG q90 | WebP q90 | PNG/JPEG |
|---|---|---|---|---|---|
| 样例 A | 1080×1730 | 427,194 | 248,701 | 145,180 | 1.72× |
| 样例 B | 1080×2186 | 721,874 | 317,641 | 188,626 | 2.27× |
| 样例 C | 900×5152 | 1,389,172 | 823,656 | 499,558 | 1.69× |

（三张均为 `tests/output/` 里已有的 PNG 产物，只做转码对比，不改变原文件。）详情页与组卡页当前走 PNG（`main.py:3449` 未传 `image_type` 用默认 `png`，`main.py:2839` 显式 png）。

### 3.7 现有测试

```text
$ cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
# 修复前基线（HEAD 的 86 个用例；排除 §8 新增文件）
$ PYTHONPATH="D:/Users/桌面/astrbot-work/plugins" python -m pytest tests -q -p no:cacheprovider --ignore=tests/test_render_fixes.py
86 passed in 3.05s
# 修复后用例数（含 §8 新增 3 个 + Haruki 别名测试 1 个）
$ PYTHONPATH="D:/Users/桌面/astrbot-work/plugins" python -m pytest tests -q -p no:cacheprovider --collect-only
90 tests collected in 0.33s
```

渲染相关测试 12 个（修复前 9 个）：`test_builtin_renderer`（`test_plugin.py:994`）、`test_bdon_pools_sessions…`（`test_http_and_pil_fixes.py:138`）、`test_bdon_lazy_font_cycle_break…`（:295）、3 个模板渲染（`test_profile.py:723/754/763`）、deck 模板（`test_cloud_and_deck.py:177`）、2 个图片/PIL 测试，以及 §8 新增的 3 个（`tests/test_render_fixes.py`）。
新用例已覆盖字体注入结果（U+0130）、`_save` 的扩展名与 `_post` 的 URL 候选；仍**没有**测试断言页面字节数、图标去重、列表上限、超时回退、字体缺失降级、`_decode_json`/`_download`。

### 3.8 复现

```bash
# 1) 测试
cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
PYTHONPATH="D:/Users/桌面/astrbot-work/plugins" python -m pytest tests -q -p no:cacheprovider

# 2) 体积（任选一页）
python -I - <<'PY'
import sys; sys.path[:0]=[r"D:/Users/桌面/astrbot-work/plugins",
                          r"D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/tests"]
import test_profile
from pathlib import Path
from astrbot_plugin_bdon.bdon import render as R
T=Path(r"D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/bdon/templates")
env=R.build_environment(T); font=Path(r"D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon/res/noto-subset.b64.txt").read_text().strip()
html=env.get_template("profile.html").render(**test_profile._profile_context())
print(len(html.encode()), len(R._inject_font_face(html,font).encode()))
PY
```

本次实测脚本位于 `C:/Users/21557/AppData/Local/Temp/bdon-render-audit/measure.py`、`measure2.py`（临时目录，不入库）。

---

## 4. Findings

| ID | severity | risk | 位置 | 问题 | 证据 |
|---|---|---|---|---|---|
| R-01 | high | high | `constants.py:15` + `main.py:3352/3417` | 列表无上限，宽泛关键词把全表画进一张图 | 2000 项 → 70.3 MiB HTML（> 32 MiB 上限，413）/ 6000 `<img>` / 189.8 ms |
| R-02 | high | high | `templates/_macros.html:15,24` + `icons.py:48-66` | 每张卡重复整段图标 base64，无一去重 | 20 卡页 40 个 data URI 仅 2 个唯一，占 92.2% |
| R-03 | high | high | `render.py:499-500` + `res/noto-subset.b64.txt` | 每页内联 1.48 MiB 字体，占 profile 页 81.5%–98.7% | 1,553,080 B；gzip 仅 1.33× |
| R-04 | high | high | `main.py:327-334`、`render.py:440-507` | 插件层无渲染结果缓存；服务端 LRU 默认关，素材页跳过 | `config.py:199`、`render_cache.py:199-203` |
| R-05 | medium | high | `render.py:485-487`、`main.py:874` | Jinja 与谱面排版在事件循环里同步跑 | 189.8 ms / 105.0 ms |
| R-06 | medium | medium | `render.py:390-396,416-423` | 超时不走回退；不可重试错误却重试 3 次 | 实测 fallback calls=0（超时）/1（普通异常） |
| R-07 | medium | low | `render.py:68-77（修复后）` | 曾用 `html.lower()` 的下标切原串，长度变化时破坏 `</head>`（§8 已修） | U+0130 → 输出 `<<style>` 且无 `</head>` |
| R-08 | medium | medium | `render.py:41-53,499` | 字体文件缺失时静默不注入，无任何日志 | 返回 `""`，`if self.font_face:` 直接跳过 |
| R-09 | medium | medium | `render.py:146-157` vs `335-346,422` | 两后端选项不一致；回退固定 `scale="normal"` | 代码对比 |
| R-10 | low | low | `render.py:257-269（修复后）` | WebP 响应曾被存成 `.png` 扩展名（§8 已修） | 修复前 `_save(b'RIFF…WEBP','image/webp')` → `.png`；现 → `.webp` |
| R-11 | low | low | `render.py:175-178（修复后）` | endpoint 已含 `/text2img` 时曾多拼两个错误 URL（§8 已修） | 修复前多打 `/text2img/text2img/generate`、`/text2img/html`；现只打 `/text2img/generate` |
| R-12 | low | low | `main.py:891` + `config.py:158` | 谱面页 6546 px 超过服务端 4096 视口上限，依赖 beyond-viewport 兜底 | 实测 page_width=6546 |
| R-13 | low | medium | `assets.py:69-133` | 素材 URL 两套形状（`url/pair` 与 `derivative`）并存 | `models.py:1718` 用 derivative、`models.py:2807`/`main.py:924` 用 pair |
| R-14 | medium | medium | `tests/` | 渲染关键路径仍缺断言（体积/图标去重/上限/超时；字体注入已由 §8 覆盖） | 修复前 86 个用例中 9 个相关；现 89 个中 12 个（§8） |
| R-15 | medium | medium | `main.py:1828-1852,1932-1982` | 整页（含玩家自制名片底图与存档派生数据）发往外部 t2i，名片落盘 7 天 | 无白名单/无告知 |
| R-16 | low | low | `assets.py:30-52`、`render.py:237-247` | 回退下载只挡 IP 字面量与 localhost，DNS 名一律放行 | 注释自述为 fake-IP TUN 妥协 |
| R-17 | low | medium | `render.py:191,226` + `main.py:1849` | 服务端响应体前 300 字符会经 `图片渲染失败：{exc}` 回显给用户 | 代码路径 |

> 证据强度：R-01/R-02/R-05/R-06/R-07/R-10 在本机**跑出过结果**（见 §3 与复现脚本），其余为代码阅读 + 本地 t2i 源码对照。交付给下游的 `findings[].status` 中，跑过的记 `verified`，只读代码的记 `unconfirmed`。

### R-01 列表无上限（最影响可用性）

`LIST_PAGE_SIZE = 10_000`（`constants.py:15`），`_resolve_event` / `_render_query` 用它当 `page_size`（`main.py:3352`、`main.py:3417`），`search.resolve` 不做截断（`search.py:226-249`）。只有「无关键词浏览」被 `BROWSE_LIMIT=20` 限制（`main.py:3394-3416`），**任何命中多条的关键词都会全量渲染**。

后果叠加：
- 先撞渲染服务的 32 MiB `MAX_HTML_BYTES`：实测 2000 项 70.3 MiB > 33,554,432 B，`api.py:583-604` 返回 413 `input payload too large`；`render.py:189-191` 对 >=400 直接 raise（只有 404 继续），所以不会进入截图与高度阶段；
- HTML 体积线性增长（实测每卡 ≈ 39 KB，其中 ≈ 36 KB 是两张图标 data URI）；
- 渲染服务要发起 N 次远程图片请求，`wait_until=load`（服务端 `render.py:408`）会等全部完成或失败；
- 页面高度线性增长：`.item-card` 取 25% 宽 + 方形封面（`base.html:315-333`），1080 宽下每卡 ≈ 259 px 封面 + ≈ 105 px 正文 ≈ 364 px，加 14 px 间距 → 每行 ≈ 378 px；500 卡 = 125 行 ≈ **47,000 px**（按 CSS 推算，未逐像素实测）。服务端只 clamp 视口（`astrbot-t2i-service render.py:484-491`），不 clamp 内容高度，单次 `captureScreenshot` 在这个量级上不可靠。

修复：给列表一个硬上限（按「图高预算」换算行数，例如 1080 宽下 40 项），超出时返回「结果 N 条，请加关键词」+ 前 N 条；`resolve()` 的 `page_size` 只用于翻页参数，不再当渲染上限。

### R-02 图标 data URI 重复内联（最便宜的体积优化）

`_macros.html:15`（属性图标）与 `:24`（稀有度角标）每个条目都输出完整 `data:image/png;base64,…`。20 卡页面实测 40 次出现、2 个唯一值、719,200 B / 780,053 B = **92.2%**。

修复：`icons.py` 额外暴露「类名 + 一次性 CSS」接口，例如

```python
def icon_css() -> str:            # 每个图标一条，整页只出现一次
    return "".join(f".ri-{key}{{background-image:url({uri});background-size:contain}}"
                   for key, uri in _all_icons().items())
```

模板改成 `<span class="rarity-mark ri-ssr"></span>`；`base.html` 的 `{% block styles %}` 里注入 `{{ icon_css() }}`。预计 20 卡页从 780 KB 降到 ≈ 96 KB，100 卡页从 3.6 MB 降到 ≈ 160 KB（唯一图标仍需出现一次）。

### R-03 字体内联

1,553,080 B / 页：profile 页 **81.5%**（带底图）至 **98.7%**（测试夹具无底图），谱面页 69.9%，`help` 页 95.7%（一个纯静态页面为了中文字体付 1.5 MB）。gzip 仅 1.33×，所以压缩不是出路。

可选路径（按性价比）：
1. **缓存渲染结果**（R-04），把这份成本从「每次」变成「每内容一次」；
2. **缩小子集**：当前 4,964 个字符里 3,372 个 CJK、191 假名、95 全角，且是四区服数据的并集；按部署区服重建可再砍一截；
3. **去掉可变字重轴**：只需要 400/600/700 三个静态实例（`build_font.py:13-15` 保留 `wght 100-900` 与 `gvar`，`:142-143` 以 WOFF2 保存）；
4. **长期**：字体不进 HTML——由渲染服务侧托管（服务已有 `InlineAssetStore` + 1,800 s 缓存，`config.py:209`），插件只发 URL。

### R-04 无渲染结果缓存

`PageRenderer` 只有模板缓存（Jinja 自身）与字体缓存，**没有「这个页面渲染过」的记忆**。而服务端：
- `RENDER_CACHE_ENABLED=false`（`config.py:199`）；
- 即使打开，`cacheable=None` 时 `contains_external_url()` 命中即拒绝 LRU（`render_cache.py:199-203`）；素材页都含 `https://assets.bdon.moe/...`，但 `help`（0 张图、无 `http(s)://`）不含外链，`contains_external_url` 返回 False（`render_cache.py:20,27-42`），打开开关后可以缓存。

`help.html` 的渲染上下文只随 region / script / prefix 变化（其余是常量），69,262 B，0 张图片，是最典型的缓存对象。

修复：插件内 LRU，key = `(template, blake2b(canonical_context), width, scale, image_type, masterdata_version)`，`help/catalog/event_list` 用长 TTL（10–30 min），详情页 TTL 跟 masterdata 版本走；命中直接返回文件路径，不发渲染请求。顺带把 `card_data_uri` 的结果与 PNG 一起缓存（现在每页重编码 27–54 ms）。

### R-05 事件循环阻塞

`PageRenderer.html()`（`render.py:485-487`）与 `build_sheet()`（`main.py:874`）都是同步调用。实测 2000 卡 189.8 ms、谱面 105 ms、100 卡 10.5 ms。AstrBot 并发处理消息，一个重页面会拖慢同一进程内其他指令的响应。

修复：`await asyncio.to_thread(self.html, template, context)`；谱面 `build_sheet` 同样 `to_thread`（`chart.py` 纯 CPU，无线程安全问题）。

### R-06 重试/回退语义不一致

```python
except TimeoutError as exc:          # render.py:390
    ...
    raise RenderError(...)           # ← 不走 fallback
except Exception as exc:             # render.py:397
    ...
    continue                         # ← 降 scale 重试，最终走 fallback
```

实测：`TimeoutError` → `RenderError`、fallback 调用 **0** 次；普通异常 → 2 次尝试 + fallback 1 次。
另外降级重试不区分错误类型：413/400 这类确定性失败也会把 2 MB 请求体重发 3 遍（ultra 档）。

修复：超时也进入回退（或至少先降 scale 重试一次）；对 4xx（除 408/429）不重试；把「最多总耗时」而不是「每档超时」写进配置。

### R-07 字体注入的 lower() 下标

```python
lowered = html.lower()                     # 修复前 render.py:67
index = lowered.find("</head>")            # 修复前 render.py:68
return html[:index] + rule + html[index:]  # 下标来自 lowered，切片用 html
```

Python `str.lower()` 对 U+0130（`İ`）会变成 2 个码位，整串长度 +1，下标错位。实测：

```
输入  <head><title>İx</title></head><body>ok</body>
输出  <head><title>İx</title><<style>@font-face…   （不再包含 </head>）
```

BanG Dream 数据里出现土耳其语大写 İ 的概率很低，但这是「数据驱动的内容 × 字符串长度假设」的典型脆弱点，且失败时页面结构损坏而不是报错。

修复：`m = re.search(r"</head\s*>", html, re.IGNORECASE)`，用 `m.start()`；找不到再退 `re.search(r"<body\b", …)`。

### R-08 字体缺失静默降级

`_load_font_face` 在 `OSError` 或空文件时返回 `""`（`render.py:41-53`），`PageRenderer.render` 只做 `if self.font_face:`（`render.py:499`）。容器里没装 CJK 字体时，整页中文变豆腐块，日志里**一行都没有**。

修复：首次读取失败 `logger.warning` 一次并记录 `font_loaded=False`，在 `/status` 或启动日志里暴露；测试覆盖「字体文件缺失 → 页面仍渲染 + 有 WARN」。

### R-09 两套后端选项分叉

| 选项 | 直连 `RenderService` | 内置 `AstrBotRenderService` |
|---|---|---|
| `animations` | `disabled` | 缺省 |
| `caret` | `hide` | 缺省 |
| `omit_background` | 缺省 | `False` |
| 回退 scale | — | 固定 `"normal"`（`render.py:422`） |

模板目前没有 CSS 动画，所以影响是「同一页面换个后端行为可能不同」的隐患，不是现网 bug。

修复：抽 `_screenshot_options(width, image_type, quality, scale, *, full_page=True)` 一个函数两边共用；回退时传 `requested` 而不是硬编码。

### R-10 WebP 存成 .png

修复前：`_image_type()` 能识别 RIFF/WEBP（HEAD `render.py:247-248`），但 `_save()` 只判断 `jpeg/jpg`（HEAD `render.py:252`）。实测 `_save(b'RIFF…WEBPVP8 ','image/webp')` 产出 `bdon-….png`，内容是 WebP。下游按扩展名判断的平台可能拒绝或错误解码。

修复（§8 已落地，当前 `render.py:257-269`）：`{".jpg": jpeg, ".webp": webp, ".png": 其余}` 映射。

### R-11 直连 URL 候选拼错

修复前 `render.py:168-172`：`urls = [f"{endpoint}/text2img/generate", f"{endpoint}/html"]`，当 endpoint 本身以 `/text2img` 结尾时，这两条变成 `/text2img/text2img/generate`、`/text2img/html`，只有 `insert(0)` 的那条是对的。正确那条 404 时会白白多打两次错误路径。§8 已改为按 endpoint 形状分支（当前 `render.py:175-178`），不再产生这两条死路径。

### R-12 谱面页宽度 vs 服务端视口

实测 `chart_0050` 的 `page_width = 6546`，而服务端 `MAX_VIEWPORT_WIDTH=4096`（`config.py:158`）。`base.html:61-65` 的注释已经说明这是设计：`.page{max-width:none}` + `captureBeyondViewport`。能用，但把「右侧列不丢」押在服务端版本行为上；若某个部署把 `MAX_VIEWPORT_WIDTH` 调小或 CDP 走 `clip` 而非 beyond-viewport，会静默裁列。建议在 `build_sheet` 侧对 `page_width > 4096` 打一条一次性 warning，并在 `render_samples` 里保留一张超宽夹具做回归。

### R-13 素材 URL 两套形状

`AssetBuilder.url/pair`（`assets.py:69-104`，扁平 `…/{key}/{label}`）与 `derivative`（`:111-133`，重复名 `…/{key}/{name}.webp`）并存，docstring 里写「新代码用 derivative」，但 `models.py:2807`、`main.py:924` 仍在用 `pair`。拼错一个段就是 404 + `onerror` 静默隐藏，页面「少一张图」而没有任何告警。

### R-14 测试缺口

见 §3.7。优先级最高的 6 个新增测试：
1. `_inject_font_face` 在含 `</head>` / 无 head / 含 U+0130 三种输入下的输出；
2. `PageRenderer.render` 端到端（fake service 捕获 `html`，断言含 `@font-face`、`&#123;{`）；
3. 列表体积护栏：给定 40 项，断言 HTML ≤ 阈值、`<img>` ≤ 3×N；
4. 图标去重：断言整页同一图标只出现一次；
5. 超时 → 回退（当前实测 0 次）；
6. 字体文件缺失 → 页面仍能渲染 + WARN 日志。

### R-15 信任边界与隐私

- `profile.html` 的底图是**玩家在游戏内自制的名片**（可能含现实信息），以 base64 形式随整页发往 `t2i_endpoint`；
- 页面同时含存档派生的 Rank / 通关数据；
- 名片 PNG 落盘在 `data/plugin_data/.../profile_cards/`，保留 120 个 / 7 天（`main.py:1967-1982`）；
- 渲染完成后 HTML 字符串里仍持有这些数据，直到 GC。

约束（来自任务上下文）：原始存档只在内存解析、不落盘不写日志——**当前实现满足**（`_save_summaries` 是内存 OrderedDict，`main.py:304`）。但「派生的 Rank 数字」会随页面离开本机。

建议：README 里明确「t2i 必须部署在可信内网」；可选：名片页只允许发往内网 endpoint（配置白名单），保留期可降到 24 h。

### R-16 回退下载的 SSRF 面

`is_public_http_url`（`assets.py:30-52`）只拒绝非 http(s)、localhost/`.local`、以及**IP 字面量**的私网地址；DNS 名一律放行（注释说明是为了 fake-IP TUN）。`RenderService._download` 对「非同源 + 公网」的 URL 直接 `session.get(allow_redirects=False)`（`render.py:237-247`）。因此一个被控制/配错的渲染服务返回 `http://intranet.corp/x.png` 时，bot 会去抓内网域名。

风险有限（要求渲染服务本身不可信），但建议：可选开启「DNS 解析后校验」，并保留一个显式的 fake-IP 网段豁免（198.18.0.0/15）。

### R-17 错误回显

`RenderError(f"HTTP {response.status}: {body[:300]}")`（`render.py:191`）与 `f"渲染服务返回了未知格式: {str(payload)[:200]}"`（`:226`）最终通过 `图片渲染失败：{exc}`（`main.py:1849`，同类站点还有 664/697/716/905/1028/2493）出现在聊天里。服务端的错误页/JSON 片段可能包含内部路径。建议用户侧只显示错误码，细节进日志。

---

## 5. 优化路线

### 5.1 快赢（< 1 天，风险低，收益立竿见影）

| # | 动作 | 预期收益（按实测外推） |
|---|---|---|
| Q1 | 图标去重：`icons.icon_css()` + 模板改 class（R-02） | 20 卡页 780 KB → ≈ 96 KB（−87%）；100 卡页 3.6 MB → ≈ 160 KB |
| Q2 | 列表硬上限（按图高预算换算，如 40 项）+ 「结果过多」提示（R-01） | 最坏 70.3 MiB → ≈ 1.6 MiB（40 项） |
| Q3 | `PageRenderer.html()` 与 `build_sheet()` 改 `asyncio.to_thread`（R-05） | 事件循环阻塞 190 ms → < 5 ms |
| Q4 | 修 `_inject_font_face` 的下标（R-07）、WebP 扩展名（R-10）、URL 候选（R-11） | 消除 3 个静默错误 |
| Q5 | 字体缺失打 WARN（R-08） | 可诊断 |
| Q6 | 超时也走回退（R-06 前半） | 慢服务不再直接失败 |

Q1+Q2 合计可把「最坏情况请求体」从 **70.3 MiB 降到 ≈ 1.7 MiB（−97.6%）**，且不需要动字体；剩下的 1.5 MiB 是字体本身，交给 M1/M3 再降。

### 5.2 中期（1–2 周）

> **落地状态（2026-12-09，X-07）**：M1–M6 已落地（插件仓库 v1.12.0）。M1 缓存键包含
> MasterData 发布代次及实际字体/图标指纹；M2 名片 data URI 按内容摘要做有界缓存；M3 支持
> `--region` / `--static-weight`，jp 静态 400 子集 base64 约 464 KiB（默认全区服可变约
> 1.48 MiB）；M4 详情/组卡兼容 PNG 截图后在本地转 WebP q90，转码不可用则保留 PNG；
> M5 两套后端共用 `screenshot_options()`；M6 由 `test_render_cache.py` 等测试覆盖。
> 默认保留 600–800 真实字重；按区服字体是部署选项，不是默认。

| # | 动作 | 说明 |
|---|---|---|
| M1 | 插件内渲染结果 LRU（R-04） | 帮助/图鉴 30 分钟；详情/列表 10 分钟，MasterData 发布立即失效；命中直接返回已验证的图片路径 |
| M2 | 名片底图 data URI 按内容摘要缓存 | 重复命中跳过 PIL 解码与重编码；8 份/4 MiB/10 分钟 |
| M3 | 字体子集按部署区服重建（R-03） | 可选静态字重；默认保留可变轴 |
| M4 | 详情页/组卡页 PNG → WebP q90 | 兼容截图后本地转码；样例体积见 §3.6 |
| M5 | 共用 `screenshot_options()`，回退传 requested scale（R-09） | 截图选项一致 |
| M6 | 补 R-14 的渲染回归 | 验收证据见 §6 |

### 5.3 长期

1. **字体移出 HTML**：由渲染服务托管字体（其 `InlineAssetStore` 已有 1,800 s 缓存），插件只发 URL；或让 AstrBot 的 `html_render` 支持静态资源目录。
2. **图片预热/代理**：插件侧用已有的 `_fetch_image` 会话与磁盘缓存预取首屏缩略图并内联（只内联可见的 N 张），把「渲染服务 → assets.bdon.moe」的 N 次往返变成「插件 → CDN」的一次批量拉取，同时消除渲染主机必须能上公网的前提（README:169 现在把它写成部署要求）。
3. **渲染队列与背压**：全局 `Semaphore(2~4)` + 每用户节流，避免突发流量把 t2i 的浏览器池打满。
4. **体积预算进 CI**：对每个模板渲染一次，断言 `len(html) + font` 与 `<img>` 数不超过预算（见 §6）。

---

## 6. 验收标准

| 编号 | 标准 | 测量方法 |
|---|---|---|
| A1 | 任意关键词的列表页请求体 ≤ 2.0 MiB（当前最坏 70.3 MiB） | 对 40/100/500/2000 项渲染，量 `len(json.dumps(payload))` |
| A2 | 单页条目数 ≤ 40，超出返回「结果过多」文案 | 构造 200 条命中，断言输出文本与 `resolved.items` 长度 |
| A3 | 20 卡列表页 HTML ≤ 150 KiB（当前 762 KiB） | 同上，量 `len(html)` |
| A4 | 同一图标在整页 HTML 中只出现一次 | `len(re.findall(uri, html)) == 1` |
| A5 | 单次渲染的同步阻塞 ≤ 5 ms（当前 190 ms） | 用 `asyncio` 事件循环心跳测最大间隔 |
| A6 | 静态页（help/catalog）第二次请求命中缓存，端到端 ≤ 100 ms | 两次调用 `PageRenderer.render`，第二次断言不发请求 |
| A7 | 超时会尝试回退后端 | 单测：`render_func` 抛 `TimeoutError`，断言 `fallback.calls == 1` |
| A8 | 字体文件缺失时页面仍渲染且日志有 1 条 WARN | 单测：临时改 `_font_package_dir` |
| A9 | `_inject_font_face` 对 U+0130 输入仍保留 `</head>` | 单测：断言 `html.count("</head>") == 1` |
| A10 | 测试全绿且渲染相关测试 ≥ 15 个（当前 12：修复前 9 + §8 新增 3） | `pytest -q` 计数 |

**本地验收（2026-12-09，X-07/X-09）**：

- A1–A4：`test_render_budget.py` 用合成 MasterData 回归 40/100/500/2000 条命中，实际
  列表模板、内嵌字体和 JSON 请求体最大约 1.65 MiB；最多展示 40 条且有缩小范围提示。
  20 卡页 HTML 为 88,593 B，每个已用图标只内嵌一次。无需下载 `tests/.data`。
- A5：`test_render_budget.py` 断言 Jinja 和 `build_sheet` 不在事件循环线程执行，另有
  50 ms 容差的心跳回归。它不是 5 ms 的部署实测，严格延迟目标仍需在目标环境验证。
- A6：`test_render_cache.py::test_static_page_hits_the_render_cache` 的帮助、图鉴各自第二次
  渲染均在 100 ms 内、额外截图请求数为 0；更新 MasterData 或字体/图标后不复用旧文件。
- A7–A9：回退路径、缺字体告警和 U+0130 注入回归保留。两条后端的 q90 WebP 产物均经
  Pillow 解码，模拟缺编码器时保留可解码的 PNG；不缓存空图与错误响应。
- A10：渲染、预算与渲染指标相关的聚焦回归共 66 项；最终插件全套 283 项通过。干净检出
  282 项通过，1 项历史用例因没有忽略目录中的样例 MasterData 跳过。

---

## 7. 未验证 / 边界

1. **端到端渲染耗时**（Chrome 启动、图片下载、字体等待）未实测：本次审计环境没有可用的 t2i 服务（未配置 `render_endpoint`，也未调用 AstrBot 内置 `html_render`）。§3 的时间都是插件侧 CPU 时间。
2. **部署实例的 `RENDER_CACHE_ENABLED` / `MAX_VIEWPORT_WIDTH` 实际取值**未知。§2.4 引用的是本地检出 `D:/Users/桌面/astrbot-work/astrbot-t2i-service` 的默认值；`docs/architecture.md` 写 t2i 在 `.54`，未核对版本。
3. **AstrBot `Star.html_render` 的实现细节**（是否把 2 MB 模板落盘、是否透传 `options` 全部字段）未核对，本机无 AstrBot 源码；`tests/` 里的 stub 只保证签名一致。
4. **生产 masterdata 的卡片/歌曲总量**未知：`tests/.data/masterdata` 只是样例（7 个活动、28 个卡池），所以 §3.4 的 2000 项是合成上界，不是真实命中数。
5. **Chrome 单次截图的高度上限**未在本机验证；R-01 里「47,000 px 不可靠」是基于通用 CDP 限制与 CSS 推算的推断，不是实测。
6. 本轮审计**未修改任何插件代码**；所有验证脚本在临时目录，未入库。审计后的修复见 §8。

---

## 8. 已落地修复

本轮只改 `bdon/render.py` 的三个已确认缺陷（§4 的 R-07 / R-10 / R-11，即 §5.1 的 Q4）。改动都落在字符串处理、输出文件名与请求 URL 这类外围逻辑上，**不改模板、字体、截图参数或图片内容**，所以页面外观与渲染结果的像素语义不变。

| 编号 | 位置（修复后） | 改了什么 | 为什么 |
|---|---|---|---|
| R-07 | `bdon/render.py:56-77` | `_inject_font_face` 改用 `re.search(r"</head\s*>", html, re.IGNORECASE)`，找不到再退 `re.search(r"<body\b", html, re.IGNORECASE)`，用 `match.start()` 切**原串** | 旧实现拿 `html.lower()` 的下标去切 `html`。U+0130 小写化成两个码位、整串长度 +1，注入点错位，输出 `<head><title>İx</title><<style>…` 且 `</head>` 消失。新实现顺带接受 `</HEAD>`、`</head >` 这类大小写/空白变体 |
| R-10 | `bdon/render.py:257-269` | `_save` 的扩展名映射补 `webp`：含 `jpeg`/`jpg` → `.jpg`，含 `webp` → `.webp`，其余 → `.png` | `_image_type()` 能识别 RIFF/WEBP，但 `_save` 只认 jpeg/jpg，WebP 响应被存成 `.png`；下游按扩展名解码会拒绝或解错 |
| R-11 | `bdon/render.py:166-178` | endpoint 以 `/text2img` 结尾时候选只剩 `{endpoint}/generate`；否则仍是 `{endpoint}/text2img/generate`、`{endpoint}/html` | 旧实现无条件先拼两条再 `insert(0)` 正确项，`/text2img` endpoint 会多打 `/text2img/text2img/generate`、`/text2img/html` 两条死路径（正确项 404 后才会走到）。本地 t2i 服务只有 `POST /text2img/generate`（`astrbot-t2i-service src/api.py:486`），两条都是 404 |

测试：新增 `tests/test_render_fixes.py`，三个用例分别覆盖 R-07（U+0130 输入仍保留唯一的 `</head>`，并覆盖 `<body>` 回退）、R-10（`_save(RIFF…WEBP, "image/webp")` 得到 `.webp`，jpeg/png 不变）、R-11（两种 endpoint 形状的候选 URL 精确匹配）。

插件模板都显式写 `</head>`（`base.html:581`、`profile.html:161`、`deck_result.html:213`，下一行才是 `<body>`），实际走 `</head>` 分支；profile 的 `page_title` 含玩家名（`main.py:2334`），标题里出现 U+0130 一类字符时旧实现会把 `</head>` 切断，新实现取原串下标。

```text
$ cd D:/Users/桌面/astrbot-work/plugins/astrbot_plugin_bdon
$ PYTHONPATH="D:/Users/桌面/astrbot-work/plugins" python -m pytest tests/test_render_fixes.py -q -p no:cacheprovider
...                                                                      [100%]
3 passed in 0.37s
```

同日另跑了受影响的既有文件（覆盖 `RenderService._post` 会话复用与 `_download`）：

```text
$ PYTHONPATH="D:/Users/桌面/astrbot-work/plugins" python -m pytest tests/test_http_and_pil_fixes.py -q -p no:cacheprovider
...                                                                      [100%]
3 passed in 0.38s
```

完整套件（含插件其余测试）由后续统一执行，本轮未跑。

未纳入本轮、仍为 §4 开放项：R-01/R-02（列表上限、图标去重）、R-03/R-08（字体子集与缺失 WARN）、R-04/R-05（渲染缓存、事件循环阻塞）、R-06/R-09（超时回退、两套后端选项统一）、R-12（谱面页宽度只加 warning）、R-13（素材 URL 两套形状）、R-14（其余渲染测试缺口，仅被新用例部分覆盖）、R-15（隐私边界）、R-16（DNS 名 SSRF 面，需要解析后校验并保留 fake-IP 豁免）、R-17（错误回显）。其中 R-10 只修了 `content_type → 扩展名` 映射；`_decode_json` 对 `url` 下载仍硬编码 `image/png`（`bdon/render.py:225`），该路径拿到 WebP 时扩展名依旧不准，属于同一问题的残留，未在本轮扩大改动。

