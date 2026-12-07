# astrbot_plugin_ournotes_query

AstrBot 薄插件：所有查询、缓存、绑定、存档解析和组卡队列都在 `ournotes-cloud`。

## 安装

1. 把本目录复制到 AstrBot 的 `data/plugins/astrbot_plugin_ournotes_query/`。
2. 安装依赖：

```bash
pip install -r data/plugins/astrbot_plugin_ournotes_query/requirements.txt
```

3. 在 AstrBot WebUI 配置：
   - `cloud_base`：`http://127.0.0.1:8081`（跨机填内网 IP）
   - `cloud_api_key`：与云端 `CLOUD_API_KEY` 一致
   - `region`：默认区服
   - `moenotes_client_id`：可选；云端已配置 `OPEN_PLATFORM_CLIENT_ID` 时不需要
   - `deck_vip_rank`：组卡用的 VIP Rank，默认 1（存档不含该字段）
   - `deck_image`：组卡结果发图片，默认开启；失败自动降级为文字
   - `deck_wait_seconds`：提交后等待结果秒数，默认 20；0 表示只回任务 ID
   - `asset_base` / `asset_lang`：结果图卡面资源站与语言前缀（默认按区服）
   - `t2i_endpoint`：可选兜底渲染地址（默认走 AstrBot 全局 `html_render`）
   - `render_timeout` / `render_width` / `render_scale`：渲染超时、宽度、清晰度

4. 重载插件，日志出现 `ournotes-query 插件就绪`。

## 指令

| 指令 | 说明 |
|---|---|
| `查档 [资料ID]` | 玩家资料；不带 ID 时用已绑定资料 |
| `查榜 <活动ID> [名次]` | 活动榜线 |
| `名片 [资料ID] [页]` | 资料卡 PNG |
| `公告 [ALL\|OPENING_EVENTS\|BUG]` | 公告 |
| `绑定 <资料ID>` | 绑定平台用户与资料 |
| `绑定存档` | 返回 StarMoe Box 授权链接 |
| `导入存档` | 下载并解析已授权存档 |
| `组卡 [活动] [歌曲] [难度] [类型] [条件]` | 提交组卡任务；默认等待结果并直接发图 |
| `组卡歌曲 [关键词]` | 按标题/假名/罗马字搜歌曲 ID |
| `组卡活动` | 列出活动 ID、挑战曲与当前活动 |
| `组卡结果 <任务ID>` | 查询任务；默认返回组卡图片，失败降级为文字 |
| `查卡组 <活动ID> <玩家ID>` | 查玩家活动卡组 |

组卡类型：`pt`（默认）、`徽章`、`得分`/`自由`、`跳过`、`跳过pt`、`综合力`、`撃奏`/`激奏`、`单人`/`mission`、`挑战`、`cp`、`挑战跳过`。
`挑战` 默认按分数；`挑战 pt` / `挑战 徽章` 按活动奖励计算，消耗 CP（默认 200）。

组卡条件：

- 活动：`当前`、`活动4`、`4`；不写时用当前活动，没有当前活动时用最近一期
- 歌曲：ID 或标题，例如 `100001`、`迷星叫`、`100001ex`
- 难度：`ez` / `nm` / `hd` / `ex`
- 加成：`加成3`、`boost3`；挑战跳过用 `消耗800`（200/400/800/1600 CP）
- 时间：`30s`、`60秒`、`2m`，最大 120 秒
- 优化：`平均`（默认）、`最高`/`理论最高`
- 演奏：`great5`、`just95`、`miss0`、`每50miss`、`120hz`
- 约束：`#12` 固定成员、`-#12` 排除成员、`#s70` 固定支援、`-#s70` 排除支援、`队长#12`、`无支援`
- 多人：`房间5人`、`队友均分200000`、`solo`
- 激奏：`名次1`（1–5）
- 多曲：`对比 100001ex 100002ex`，`均分` 表示共用一套均分最优

例：`组卡 当前 迷星叫 ex pt 加成3`、`组卡 活动1 100109 ex 挑战 60s`、`组卡 100001 ex cp 加成3`。

## 说明

- 插件不直接访问游戏 API，也不保存游戏账号。
- 图片通过 AstrBot 的 `image_result` 发送；后续可换成 t2i 模板。
- 组卡需要云端配置 `HANEOKA_WORKER_URL` 并启动 `worker/`，否则返回 `unavailable`。
- 组卡结果会显示 Haneoka 署名；这是 AGPL-3.0-only 的 section 7(b) 要求，不要删除。
