"""AstrBot plugin: thin client for ournotes-cloud.

The plugin only parses commands, calls the cloud HTTP API and renders the reply.
All upstream game access, caching, bindings, save import and deck jobs live in
ournotes-cloud.
"""

from __future__ import annotations

import asyncio
import re
import tempfile
import time
import unicodedata
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, AsyncIterator
from urllib.parse import quote

import httpx

from astrbot.api import logger
from astrbot.api.event import AstrMessageEvent, filter
from astrbot.api.star import Context, Star

try:
    from astrbot.api import AstrBotConfig
except ImportError:  # older AstrBot releases type the config as a plain mapping
    AstrBotConfig = dict  # type: ignore[misc,assignment]

try:
    from astrbot.core.star.filter.command import GreedyStr
except ImportError:  # older AstrBot releases do not have GreedyStr
    class GreedyStr(str):  # type: ignore[no-redef]
        pass

try:
    from .deck_render import (
        DeckRenderError,
        build_deck_html,
        escape_jinja,
        render_direct,
        render_options,
        scale_order,
    )
except ImportError:  # loaded as a plain module (tests, manual runs)
    from deck_render import (  # type: ignore[no-redef]
        DeckRenderError,
        build_deck_html,
        escape_jinja,
        render_direct,
        render_options,
        scale_order,
    )

REGIONS = {"tw", "jp", "en", "kr"}
REGION_LABELS = {"tw": "繁中服", "jp": "日服", "en": "国际服", "kr": "韩服"}
PROFILE_PATTERNS = {
    "tw": re.compile(r"^2\d{10}$"),
    "en": re.compile(r"^3\d{10}$"),
    "kr": re.compile(r"^4\d{10}$"),
}
DECK_DIFFICULTIES = {
    "easy": "easy",
    "ez": "easy",
    "normal": "normal",
    "nm": "normal",
    "hard": "hard",
    "hd": "hard",
    "expert": "expert",
    "ex": "expert",
}
DECK_KINDS = {
    "pt": "eventPoints",
    "点数": "eventPoints",
    "活动pt": "eventPoints",
    "eventpoints": "eventPoints",
    "徽章": "eventItems",
    "items": "eventItems",
    "item": "eventItems",
    "得分": "score",
    "score": "score",
    "自由": "score",
    "free": "score",
    "跳过": "skipScore",
    "skip": "skipScore",
    "跳过pt": "eventPointsSkip",
    "skippt": "eventPointsSkip",
    "综合力": "power",
    "power": "power",
    "撃奏": "battle",
    "激奏": "battle",
    "battle": "battle",
    "mission": "mission",
    "单人": "mission",
    "任务": "mission",
    "挑战": "challenge",
    "challenge": "challenge",
    "cp": "challengePoints",
    "挑战点": "challengePoints",
    "challengepoints": "challengePoints",
    "挑战跳过": "challengeSkip",
    "challengeskip": "challengeSkip",
}
DECK_METRICS = {
    "pt": "eventPoints",
    "点数": "eventPoints",
    "徽章": "eventItems",
    "items": "eventItems",
    "得分": "score",
    "score": "score",
    "cp": "challengePoints",
    "挑战点": "challengePoints",
}
DECK_USAGE = (
    "用法：组卡 [活动] [歌曲] [难度] [类型] [条件]\n"
    "活动：当前 / 活动4 / 4；歌曲：ID 或标题；难度：ez/nm/hd/ex\n"
    "类型：pt（默认）/ 徽章 / 得分 / 跳过 / 跳过pt / 综合力 / 撃奏 / 单人 / 挑战 / cp / 挑战跳过\n"
    "条件：加成3 / 30s / 最高 / great5 just95 / #卡ID / -#卡ID / #s支援ID / 无支援 / 名次1 / 房间5人 / 对比 歌1 歌2\n"
    "例：组卡 当前 迷星叫 ex pt 加成3\n"
    "例：组卡 100109 ex 挑战 60s\n"
    "查歌曲：组卡歌曲 <关键词>；查活动：组卡活动"
)
DECK_KIND_LABELS = {
    "eventPoints": "活动PT",
    "eventItems": "活动徽章",
    "score": "得分",
    "skipScore": "跳过得分",
    "eventPointsSkip": "跳过PT",
    "power": "综合力",
    "battle": "撃奏得分",
    "mission": "单人 Mission",
    "challenge": "挑战曲冲榜",
    "challengePoints": "挑战点数",
    "challengeSkip": "挑战 Skip",
}
DECK_GOAL_LABELS = {
    "eventPoints": "活动 PT",
    "eventItems": "活动徽章",
    "score": "自由 Live 得分",
    "freeLive": "自由 Live",
    "skip": "Skip",
    "skipScore": "Skip 分数",
    "eventPointsSkip": "活动 PT Skip",
    "power": "综合力",
    "battle": "撃奏 Live 得分",
    "mission": "单人 Mission",
    "challenge": "挑战曲冲榜",
    "challengePoints": "挑战点数",
    "challengeSkip": "挑战 Skip",
}
DECK_ACCURACY_RE = re.compile(r"^(great|good|bad|miss|just|g|j)(\d{1,3})$")
DECK_TIME_RE = re.compile(r"^(\d{1,3})(s|秒|m|分)$")
DECK_BOOST_RE = re.compile(r"^(?:加成|boost|b)(\d{1,2})$")
DECK_CP_COST_RE = re.compile(r"^(?:消耗|cp消耗)(\d{3,4})$")
DECK_CONSTRAINT_RE = re.compile(r"^(-?)#(s)?(\d+)$")
DECK_LEADER_RE = re.compile(r"^队长#?(\d+)$")
DECK_ROOM_RE = re.compile(r"^房间(\d)人$")
DECK_OTHERS_RE = re.compile(r"^队友(?:均分|平均)(\d+)$")
DECK_RANK_RE = re.compile(r"^(?:名次|第)(\d)(?:名)?$")
DECK_MISS_EVERY_RE = re.compile(r"^每(\d+)miss$")
DECK_FRAME_RE = re.compile(r"^(\d{2,3})hz$")
HANEOKA_ATTRIBUTION = (
    "组卡算法来自 Haneoka（Team-building algorithm from Haneoka）— https://haneoka.org"
)


class CloudError(RuntimeError):
    def __init__(self, message: str, status: int = 0, code: str = "") -> None:
        super().__init__(message)
        self.status = status
        self.code = code


class DeckUsageError(RuntimeError):
    """A user-facing 组卡 syntax/resolution error; the message is sent as-is."""


class OurNotesQueryPlugin(Star):
    def __init__(self, context: Context, config: AstrBotConfig | dict | None = None) -> None:
        super().__init__(context)
        self.config = config or {}
        self._client: httpx.AsyncClient | None = None
        self._temp_dir = Path(tempfile.mkdtemp(prefix="ournotes-query-"))
        self._catalogs: dict[str, dict[str, Any]] = {}
        self._catalog_loaded: dict[str, float] = {}

    async def initialize(self) -> None:
        base = str(self.config.get("cloud_base") or "http://127.0.0.1:8081").rstrip("/")
        key = str(self.config.get("cloud_api_key") or "").strip()
        timeout = float(self.config.get("timeout") or 15)
        headers = {"Accept": "application/json"}
        if key:
            headers["Authorization"] = f"Bearer {key}"
        self._client = httpx.AsyncClient(base_url=base, timeout=timeout, headers=headers)
        logger.info("ournotes-query 插件就绪：%s", base)

    async def terminate(self) -> None:
        if self._client is not None:
            await self._client.aclose()
            self._client = None

    # ---- HTTP -------------------------------------------------------------

    def _http(self) -> httpx.AsyncClient:
        if self._client is None:
            raise CloudError("插件尚未初始化，请重载插件")
        return self._client

    async def _request(self, method: str, path: str, **kwargs: Any) -> Any:
        response = await self._http().request(method, path, **kwargs)
        if response.status_code in {200, 201, 202}:
            content_type = response.headers.get("content-type", "")
            if "application/json" in content_type:
                return response.json()
            return response.content
        message = response.text[:300]
        code = ""
        try:
            payload = response.json()
            error = payload.get("error")
            if isinstance(error, dict):
                code = str(error.get("code") or "")
                message = str(error.get("message") or message)
            elif isinstance(error, str):
                code = error
        except Exception:  # noqa: BLE001 - error bodies are not guaranteed JSON
            pass
        raise CloudError(message or f"HTTP {response.status_code}", response.status_code, code)

    async def _get_json(self, path: str, params: dict[str, Any] | None = None) -> Any:
        return await self._request("GET", path, params=params)

    async def _post_json(self, path: str, body: dict[str, Any]) -> Any:
        return await self._request("POST", path, json=body)

    # ---- helpers ----------------------------------------------------------

    @staticmethod
    def _tokens(args: str) -> list[str]:
        return [
            token
            for token in re.split(r"\s+", unicodedata.normalize("NFKC", args or "").strip())
            if token
        ]

    @staticmethod
    def _first_arg(args: str) -> str:
        tokens = OurNotesQueryPlugin._tokens(args)
        return tokens[0].lstrip("#＃") if tokens else ""

    def _default_region(self) -> str:
        region = str(self.config.get("region") or "tw").lower().strip()
        return region if region in REGIONS else "tw"

    @staticmethod
    def _infer_region(profile_id: str) -> str | None:
        for region, pattern in PROFILE_PATTERNS.items():
            if pattern.match(profile_id):
                return region
        return None

    @staticmethod
    def _valid_profile_id(region: str, profile_id: str) -> bool:
        if region == "jp":
            return profile_id.isdigit() and 0 < int(profile_id) < 2**63
        pattern = PROFILE_PATTERNS.get(region)
        return bool(pattern and pattern.match(profile_id))

    @staticmethod
    def _platform(event: AstrMessageEvent) -> str:
        for name in ("get_platform_name", "get_platform_id"):
            getter = getattr(event, name, None)
            if callable(getter):
                try:
                    value = getter()
                    if value:
                        return str(value)
                except Exception:  # noqa: BLE001 - older event implementations
                    pass
        origin = str(getattr(event, "unified_msg_origin", "") or "")
        return origin.split(":")[0] if origin else "astrbot"

    @staticmethod
    def _sender(event: AstrMessageEvent) -> str:
        getter = getattr(event, "get_sender_id", None)
        if callable(getter):
            try:
                value = getter()
                if value:
                    return str(value)
            except Exception:  # noqa: BLE001
                pass
        return "default"

    def _resolve_profile(self, args: str, binding: dict[str, Any] | None = None) -> tuple[str, str]:
        tokens = self._tokens(args)
        region = self._default_region()
        profile_id = ""
        if tokens and tokens[0].lower() in REGIONS:
            region = tokens[0].lower()
            profile_id = tokens[1].lstrip("#＃") if len(tokens) > 1 else ""
        elif tokens:
            profile_id = tokens[0].lstrip("#＃")
        if not profile_id and binding:
            return str(binding["region"]), str(binding["profileId"])
        if not profile_id:
            raise CloudError("请提供资料 ID，或先用「绑定 <资料ID>」绑定。")
        inferred = self._infer_region(profile_id)
        if inferred:
            region = inferred
        if not self._valid_profile_id(region, profile_id):
            raise CloudError(f"{REGION_LABELS.get(region, region)} 的资料 ID 格式不正确：{profile_id}")
        return region, profile_id

    async def _binding(self, event: AstrMessageEvent) -> dict[str, Any] | None:
        platform = self._platform(event)
        user_id = self._sender(event)
        try:
            data = await self._get_json(f"/v1/bindings/{quote(platform, safe='')}/{quote(user_id, safe='')}")
        except CloudError as exc:
            if exc.status == 404:
                return None
            raise
        bindings = data.get("bindings") if isinstance(data, dict) else None
        if not isinstance(bindings, list) or not bindings:
            return None
        preferred = self._default_region()
        for binding in bindings:
            if isinstance(binding, dict) and binding.get("region") == preferred:
                return binding
        return bindings[0] if isinstance(bindings[0], dict) else None

    @staticmethod
    def _error_text(exc: CloudError) -> str:
        if exc.status == 404:
            return "没有找到该玩家，或对方未公开资料。"
        if exc.status in {401, 403}:
            return "ournotes-cloud 鉴权失败，请管理员检查 cloud_api_key。"
        if exc.status == 429:
            return "查询过于频繁，请稍后重试。"
        if exc.status == 503:
            return f"上游暂时不可用：{exc}"
        if exc.status == 0:
            return f"无法连接 ournotes-cloud：{exc}"
        return f"查询失败：{exc}"

    @staticmethod
    def _pick_name(value: Any) -> str:
        if isinstance(value, dict):
            for key in ("zh-Hans", "zh-Hant", "ja", "en", "ko"):
                name = value.get(key)
                if name:
                    return str(name)
        return ""

    async def _deck_catalog(self, region: str) -> dict[str, Any]:
        """Load and index the worker catalogue. Missing catalogues are not fatal:
        deck jobs still run, the reply just shows numeric card IDs."""
        line = "jp" if region == "jp" else "intl"
        cached = self._catalogs.get(line)
        if cached is not None and time.monotonic() - self._catalog_loaded.get(line, 0) < 600:
            return cached
        try:
            data = await asyncio.wait_for(
                self._get_json(f"/v1/deck/catalog/{region}"), timeout=5
            )
        except (CloudError, asyncio.TimeoutError) as exc:
            logger.warning("组卡目录不可用：%s", exc)
            return {}
        if not isinstance(data, dict):
            return {}

        def index(key: str) -> dict[int, dict[str, Any]]:
            result: dict[int, dict[str, Any]] = {}
            for row in data.get(key) or []:
                if isinstance(row, dict) and isinstance(row.get("id"), int):
                    result[row["id"]] = row
            return result

        data["_musics"] = index("musics")
        data["_memberCards"] = index("memberCards")
        data["_supportCards"] = index("supportCards")
        data["_characters"] = index("characters")
        self._catalogs[line] = data
        self._catalog_loaded[line] = time.monotonic()
        return data

    # ---- deck argument parsing --------------------------------------------

    @staticmethod
    def _event_time(value: Any) -> datetime | None:
        text = str(value or "").strip()
        if not text:
            return None
        for fmt in (
            "%Y/%m/%d %H:%M:%S",
            "%Y-%m-%d %H:%M:%S",
            "%Y/%m/%d %H:%M",
            "%Y-%m-%d %H:%M",
        ):
            try:
                return datetime.strptime(text, fmt).replace(
                    tzinfo=timezone(timedelta(hours=9))
                )
            except ValueError:
                continue
        return None

    def _held_event(self, catalog: dict[str, Any]) -> dict[str, Any] | None:
        now = datetime.now(timezone.utc)
        held: list[tuple[datetime, dict[str, Any]]] = []
        for event in catalog.get("events") or []:
            start = self._event_time(event.get("startAt"))
            end = self._event_time(event.get("endAt"))
            if start and end and start <= now < end:
                held.append((end, event))
        if not held:
            return None
        return min(held, key=lambda item: item[0])[1]

    def _latest_event(self, catalog: dict[str, Any]) -> dict[str, Any] | None:
        events = [event for event in catalog.get("events") or [] if isinstance(event, dict)]
        if not events:
            return None
        return max(
            events,
            key=lambda event: self._event_time(event.get("endAt"))
            or datetime.min.replace(tzinfo=timezone.utc),
        )

    def _resolve_event(
        self, catalog: dict[str, Any], value: Any
    ) -> dict[str, Any] | None:
        events = {
            int(event["id"]): event
            for event in catalog.get("events") or []
            if isinstance(event.get("id"), int)
        }
        if value in {"当前", "本期", "这期", "current"}:
            event = self._held_event(catalog)
            if event is None:
                raise DeckUsageError("当前没有举办中的活动；请用「组卡活动」查看活动 ID。")
            return event
        if isinstance(value, str):
            low = value.strip().lower()
            if low.startswith("活动"):
                value = low[2:]
            elif low.startswith("event"):
                value = low[5:]
        try:
            event_id = int(value)
        except (TypeError, ValueError):
            raise DeckUsageError(f"无法识别活动：{value}") from None
        event = events.get(event_id)
        if event is None:
            raise DeckUsageError(f"活动 {event_id} 不在当前数据集中；用「组卡活动」查看。")
        return event

    def _song_text(self, song: dict[str, Any]) -> str:
        title = song.get("title") or {}
        phonetic = song.get("phonetic") or {}
        ruby = song.get("ruby") or {}
        parts: list[str] = []
        for value in (title, phonetic, ruby):
            if isinstance(value, dict):
                parts.extend(str(item) for item in value.values() if item)
        return " ".join(parts).lower()

    def _find_songs(self, catalog: dict[str, Any], keyword: str) -> list[dict[str, Any]]:
        keyword = unicodedata.normalize("NFKC", keyword).strip().lower()
        if not keyword:
            return []
        songs = list((catalog.get("_musics") or {}).values())
        if keyword.isdigit():
            exact = (catalog.get("_musics") or {}).get(int(keyword))
            return [exact] if exact else []
        matched = [
            song
            for song in songs
            if keyword in self._song_text(song)
            or keyword in self._pick_name(song.get("title")).lower()
        ]
        matched.sort(key=lambda song: int(song.get("id") or 0))
        return matched

    def _song_label(self, song: dict[str, Any]) -> str:
        title = self._pick_name(song.get("title")) or f"歌曲 {song.get('id')}"
        difficulties = "/".join(
            {"easy": "EZ", "normal": "NM", "hard": "HD", "expert": "EX"}.get(
                str(value), str(value)
            )
            for value in song.get("difficulties") or []
        )
        return f"{song.get('id')} {title}" + (f" [{difficulties}]" if difficulties else "")

    def _resolve_song(
        self,
        catalog: dict[str, Any],
        value: Any,
        difficulty: str,
    ) -> tuple[dict[str, Any], str]:
        if isinstance(value, int) or (isinstance(value, str) and value.isdigit()):
            song = (catalog.get("_musics") or {}).get(int(value))
            if song is None:
                raise DeckUsageError(f"歌曲 {value} 不在当前数据集中；用「组卡歌曲 <关键词>」查询。")
        else:
            matches = self._find_songs(catalog, str(value))
            if not matches:
                raise DeckUsageError(f"没有找到包含「{value}」的歌曲。")
            if len(matches) > 1:
                lines = ["找到多首歌曲，请用 ID 指定："]
                lines.extend(self._song_label(song) for song in matches[:10])
                raise DeckUsageError("\n".join(lines))
            song = matches[0]
        available = song.get("difficulties") or []
        if difficulty not in available:
            names = " / ".join(available) or "无"
            raise DeckUsageError(
                f"歌曲 {song.get('id')} 没有 {difficulty} 难度；可用：{names}"
            )
        return song, difficulty

    def _challenge_rows(
        self, catalog: dict[str, Any], event_id: int | None
    ) -> list[dict[str, Any]]:
        rows = [
            row
            for row in catalog.get("challengeMusics") or []
            if isinstance(row, dict) and (event_id is None or row.get("eventId") == event_id)
        ]
        return rows

    def _challenge_label(self, catalog: dict[str, Any], row: dict[str, Any]) -> str:
        song = (catalog.get("_musics") or {}).get(row.get("musicId")) or {}
        return f"挑战曲 {row.get('id')} · {self._song_label(song)}"

    def _resolve_challenge(
        self,
        catalog: dict[str, Any],
        event_id: int | None,
        song_id: int | None,
    ) -> dict[str, Any]:
        rows = self._challenge_rows(catalog, event_id)
        if song_id is not None:
            for row in rows:
                if row.get("musicId") == song_id:
                    return row
            if rows:
                lines = ["该歌曲不是本期挑战曲；可用："]
                lines.extend(self._challenge_label(catalog, row) for row in rows[:10])
                raise DeckUsageError("\n".join(lines))
            raise DeckUsageError("当前活动没有挑战曲。")
        if len(rows) == 1:
            return rows[0]
        if not rows:
            raise DeckUsageError("当前活动没有挑战曲。")
        lines = ["本期有多首挑战曲，请指定歌曲："]
        lines.extend(self._challenge_label(catalog, row) for row in rows[:10])
        raise DeckUsageError("\n".join(lines))

    @staticmethod
    def _goal_label(kind: str, metric: str | None) -> str:
        if kind in {"battle", "mission", "challenge"} and metric in {
            "eventPoints",
            "eventItems",
            "challengePoints",
        }:
            venue = {"battle": "撃奏", "mission": "单人 Mission", "challenge": "挑战"}.get(
                kind, kind
            )
            return f"{venue} · {DECK_KIND_LABELS.get(metric, metric)}"
        return DECK_GOAL_LABELS.get(kind, kind)

    def _parse_deck_args(
        self,
        args: str,
        catalog: dict[str, Any],
        binding: dict[str, Any],
    ) -> dict[str, Any]:
        tokens = self._tokens(args)
        if not tokens:
            raise DeckUsageError(DECK_USAGE)

        region = str(binding.get("region") or self._default_region())
        event_value: Any = None
        numbers: list[int] = []
        text_tokens: list[str] = []
        difficulty = "expert"
        goal: str | None = None
        metric: str | None = None
        consumption = 0
        cp_cost: int | None = None
        time_limit = 30_000
        aggregation = "expected"
        play: dict[str, Any] = {}
        constraints: dict[str, Any] = {}
        room: dict[str, Any] | None = None
        rank: int | None = None
        multi_song = "individual"
        compare = False

        for token in tokens:
            low = token.lower()
            if low in REGIONS:
                region = low
                continue
            if low in {"当前", "本期", "这期", "current"}:
                event_value = "当前"
                continue
            if low.startswith("活动") and low[2:].isdigit():
                event_value = int(low[2:])
                continue
            if low.startswith("event") and low[5:].isdigit():
                event_value = int(low[5:])
                continue
            if low in {"对比", "比较", "歌曲比较", "对比歌曲"}:
                compare = True
                continue
            if low in {"均分", "平均分"}:
                multi_song = "mean"
                continue
            if low in {"平均", "期望", "expected"}:
                aggregation = "expected"
                continue
            if low in {"最高", "理论最高", "maximum"}:
                aggregation = "maximum"
                continue
            if low in {"无支援", "nosnap", "no-snap"}:
                constraints["noSnaps"] = True
                continue
            if low in {"solo", "单人房间"}:
                room = {**(room or {}), "mode": "solo"}
                continue
            if low in {"协力", "协力房间"}:
                room = {**(room or {}), "mode": "battle"}
                continue
            m = DECK_CONSTRAINT_RE.fullmatch(token)
            if m:
                exclude = m.group(1) == "-"
                snap = bool(m.group(2))
                value = int(m.group(3))
                key = (
                    ("excludeSnaps" if snap else "excludeMembers")
                    if exclude
                    else ("includeSnaps" if snap else "includeMembers")
                )
                constraints.setdefault(key, []).append(value)
                continue
            m = DECK_LEADER_RE.fullmatch(token)
            if m:
                constraints["leader"] = int(m.group(1))
                continue
            m = DECK_ROOM_RE.fullmatch(token)
            if m:
                room = {**(room or {}), "mode": "battle", "players": int(m.group(1))}
                continue
            m = DECK_OTHERS_RE.fullmatch(token)
            if m:
                room = {**(room or {}), "othersAverageScore": int(m.group(1))}
                continue
            m = DECK_RANK_RE.fullmatch(token)
            if m:
                rank = int(m.group(1))
                continue
            m = DECK_CP_COST_RE.fullmatch(low)
            if m:
                cp_cost = int(m.group(1))
                continue
            m = DECK_BOOST_RE.fullmatch(low)
            if m:
                consumption = int(m.group(1))
                continue
            m = DECK_TIME_RE.fullmatch(low)
            if m:
                value = int(m.group(1))
                time_limit = value * 1000 if m.group(2) in {"s", "秒"} else value * 60_000
                continue
            m = DECK_MISS_EVERY_RE.fullmatch(low)
            if m:
                play["missEvery"] = int(m.group(1))
                continue
            m = DECK_FRAME_RE.fullmatch(low)
            if m:
                frame = int(m.group(1))
                if frame not in {30, 60, 90, 120}:
                    raise DeckUsageError("帧率只支持 30/60/90/120 Hz。")
                play["frameRate"] = frame
                continue
            m = DECK_ACCURACY_RE.fullmatch(low)
            if m:
                key = {
                    "great": "greatFraction",
                    "g": "greatFraction",
                    "good": "goodFraction",
                    "bad": "badFraction",
                    "miss": "missFraction",
                    "just": "justFraction",
                    "j": "justFraction",
                }[m.group(1)]
                play[key] = int(m.group(2)) / 100.0
                continue
            if low in DECK_DIFFICULTIES:
                difficulty = DECK_DIFFICULTIES[low]
                continue
            if low in DECK_METRICS:
                token_metric = DECK_METRICS[low]
                if goal == "challenge":
                    if token_metric == "challengePoints":
                        raise DeckUsageError("挑战 Live 消耗 CP，不获得 CP；CP 目标请用普通 Live。")
                    metric = token_metric
                elif goal == "challengeSkip":
                    if token_metric != "eventPoints":
                        raise DeckUsageError("挑战 Skip 只计算活动 PT，不能改成徽章或 CP。")
                elif goal in {"challengePoints", "power"}:
                    continue
                elif goal in {"battle", "mission", "score", "skipScore", "free"}:
                    metric = token_metric
                else:
                    goal = token_metric
                continue
            if low in DECK_KINDS:
                goal = DECK_KINDS[low]
                continue
            m = re.fullmatch(r"(\d+)(ez|nm|hd|ex|easy|normal|hard|expert)", low)
            if m:
                numbers.append(int(m.group(1)))
                difficulty = DECK_DIFFICULTIES[m.group(2)]
                continue
            if token.isdigit():
                numbers.append(int(token))
                continue
            text_tokens.append(token)

        event: dict[str, Any] | None = None
        if event_value is not None:
            event = self._resolve_event(catalog, event_value)
        event_id = int(event["id"]) if event else None

        event_ids = {
            int(item["id"])
            for item in catalog.get("events") or []
            if isinstance(item.get("id"), int)
        }
        music_ids = set((catalog.get("_musics") or {}).keys())
        songs: list[int] = []
        if event_id is None:
            if compare:
                songs = list(numbers)
            elif len(numbers) >= 2 and numbers[0] in event_ids and numbers[1] in music_ids:
                event_id = numbers[0]
                songs = numbers[1:]
            elif len(numbers) >= 2 and numbers[1] in event_ids and numbers[0] in music_ids:
                event_id = numbers[1]
                songs = [numbers[0], *numbers[2:]]
            elif len(numbers) == 1:
                if numbers[0] in event_ids and numbers[0] not in music_ids:
                    event_id = numbers[0]
                elif numbers[0] in music_ids:
                    songs = [numbers[0]]
                else:
                    raise DeckUsageError(f"{numbers[0]} 既不是活动 ID 也不是歌曲 ID。")
            elif len(numbers) > 1:
                if numbers[0] in event_ids:
                    event_id = numbers[0]
                    songs = numbers[1:]
                else:
                    songs = list(numbers)
        else:
            songs = list(numbers)

        if event_id is not None and event is None:
            event = self._resolve_event(catalog, event_id)

        if text_tokens:
            if compare:
                for text in text_tokens:
                    matches = self._find_songs(catalog, text)
                    if len(matches) != 1:
                        raise DeckUsageError(f"无法唯一确定歌曲「{text}」。")
                    songs.append(int(matches[0]["id"]))
            elif not songs:
                matches = self._find_songs(catalog, " ".join(text_tokens))
                if len(matches) > 1:
                    lines = ["找到多首歌曲，请用 ID 指定："]
                    lines.extend(self._song_label(song) for song in matches[:10])
                    raise DeckUsageError("\n".join(lines))
                if not matches:
                    raise DeckUsageError(f"没有找到包含「{' '.join(text_tokens)}」的歌曲。")
                songs = [int(matches[0]["id"])]

        if compare and len(songs) < 2:
            raise DeckUsageError("对比至少需要两首歌曲。")
        if compare and len(songs) > 5:
            raise DeckUsageError("对比最多 5 首歌曲。")
        if len(songs) > 1 and not compare:
            raise DeckUsageError("多首歌曲请用「对比 歌1 歌2」；单曲组卡请只保留一个歌曲 ID。")
        if compare and (
            goal is None
            or goal
            in {
                "eventPoints",
                "eventItems",
                "eventPointsSkip",
                "challengePoints",
                "challengeSkip",
            }
        ):
            goal = "score"
        if compare and metric in {"eventPoints", "eventItems", "challengePoints"}:
            raise DeckUsageError("多曲对比只比较分数，不能叠加活动奖励目标。")

        requires_event = goal in {
            "eventPoints",
            "eventItems",
            "eventPointsSkip",
            "challenge",
            "challengePoints",
            "challengeSkip",
        }
        if event_id is None and goal in {"challenge", "challengeSkip"} and songs:
            matches = [
                row
                for row in catalog.get("challengeMusics") or []
                if row.get("musicId") == songs[0]
            ]
            if len(matches) == 1:
                event_id = int(matches[0]["eventId"])
                event = self._resolve_event(catalog, event_id)
        if event_id is None and requires_event:
            current = self._held_event(catalog) or self._latest_event(catalog)
            if current is None:
                raise DeckUsageError("当前没有可用活动；请用「组卡活动」查看活动 ID。")
            event = current
            event_id = int(current["id"])
        if goal is None:
            if event_id is None:
                current = self._held_event(catalog) or self._latest_event(catalog)
                if current is not None:
                    event = current
                    event_id = int(current["id"])
            goal = "eventPoints" if event_id is not None else "score"

        challenge_row: dict[str, Any] | None = None
        if goal in {"challenge", "challengeSkip"}:
            challenge_row = self._resolve_challenge(
                catalog, event_id, songs[0] if songs else None
            )
            event_id = int(challenge_row["eventId"])
            songs = [int(challenge_row["musicId"])]
        if goal == "challengePoints" and event_id is None:
            raise DeckUsageError("cp 目标需要活动 ID。")

        if not songs and goal != "power":
            if event_id is not None:
                rows = self._challenge_rows(catalog, event_id)
                if rows:
                    lines = ["请指定歌曲；本期挑战曲："]
                    lines.extend(self._challenge_label(catalog, row) for row in rows[:10])
                    raise DeckUsageError("\n".join(lines))
            raise DeckUsageError("请提供歌曲 ID 或标题。\n" + DECK_USAGE)

        resolved_songs: list[dict[str, Any]] = []
        for song_id in songs:
            song, difficulty = self._resolve_song(catalog, song_id, difficulty)
            resolved_songs.append(song)

        kind = goal
        if kind == "score" and metric in {"eventPoints", "eventItems", "challengePoints"}:
            kind = {
                "eventPoints": "eventPoints",
                "eventItems": "eventItems",
                "challengePoints": "challengePoints",
            }[metric]
            metric = None
        if kind == "skipScore" and metric == "eventPoints":
            kind = "eventPointsSkip"
            metric = None
        if kind in {"battle", "mission", "challenge"}:
            metric = metric or "score"
        elif kind in {
            "score",
            "skipScore",
            "eventPoints",
            "eventItems",
            "eventPointsSkip",
            "power",
            "challengePoints",
            "challengeSkip",
        }:
            metric = None

        if kind == "challengeSkip":
            if cp_cost is not None:
                consumption = cp_cost
            if consumption not in {200, 400, 800, 1600}:
                consumption = 200
        elif kind == "challengePoints":
            if cp_cost is not None:
                raise DeckUsageError("cp 目标用「加成N」表示 Boost；CP 消耗只用于挑战 Skip。")
            consumption = max(0, min(10, consumption))
        elif kind == "challenge":
            if metric in {"eventPoints", "eventItems"}:
                if cp_cost is not None:
                    consumption = cp_cost
                if consumption not in {200, 400, 800, 1600}:
                    consumption = 200
            else:
                consumption = 0
        else:
            consumption = max(0, min(10, consumption))

        if play:
            total = sum(
                play.get(key, 0.0)
                for key in (
                    "greatFraction",
                    "goodFraction",
                    "badFraction",
                    "missFraction",
                )
            )
            play.setdefault("justFraction", max(0.0, 1.0 - total))

        member_ids = set((catalog.get("_memberCards") or {}).keys())
        support_ids = set((catalog.get("_supportCards") or {}).keys())
        for key in ("includeMembers", "excludeMembers"):
            for value in constraints.get(key) or []:
                if member_ids and value not in member_ids:
                    raise DeckUsageError(f"成员卡 {value} 不在当前数据集中。")
        for key in ("includeSnaps", "excludeSnaps"):
            for value in constraints.get(key) or []:
                if support_ids and value not in support_ids:
                    raise DeckUsageError(f"支援卡 {value} 不在当前数据集中。")
        leader = constraints.get("leader")
        if isinstance(leader, int) and member_ids and leader not in member_ids:
            raise DeckUsageError(f"成员卡 {leader} 不在当前数据集中。")
        if constraints.get("noSnaps") and constraints.get("includeSnaps"):
            raise DeckUsageError("「无支援」不能和固定支援卡同时使用。")
        for include_key, exclude_key in (
            ("includeMembers", "excludeMembers"),
            ("includeSnaps", "excludeSnaps"),
        ):
            overlap = set(constraints.get(include_key) or []) & set(
                constraints.get(exclude_key) or []
            )
            if overlap:
                raise DeckUsageError(
                    f"同一张卡不能同时固定和排除：{', '.join(str(value) for value in sorted(overlap))}"
                )

        try:
            vip_rank = int(self.config.get("deck_vip_rank") or 1)
        except (TypeError, ValueError):
            vip_rank = 1
        vip_rank = max(1, min(100, vip_rank))

        goal_payload: dict[str, Any] = {
            "kind": kind,
            "consumption": consumption,
            "k": 5,
            "timeLimitMs": max(1_000, min(120_000, int(time_limit))),
            "vipRank": vip_rank,
            "aggregation": aggregation,
        }
        if metric:
            goal_payload["metric"] = metric
        if play:
            goal_payload["play"] = play
        for key in (
            "leader",
            "includeMembers",
            "excludeMembers",
            "includeSnaps",
            "excludeSnaps",
            "noSnaps",
        ):
            if key in constraints:
                goal_payload[key] = constraints[key]
        if challenge_row is not None:
            goal_payload["challengeMusicId"] = int(challenge_row["id"])
        if len(songs) > 1:
            goal_payload["musicIds"] = songs
            goal_payload["multiSong"] = multi_song
        if room:
            room.setdefault("mode", "battle")
            room.setdefault("players", 5)
            goal_payload["room"] = room
        if rank is not None:
            goal_payload["rank"] = max(1, min(5, rank))

        if compare:
            subject = f"对比 {len(songs)} 首"
        elif resolved_songs:
            song = resolved_songs[0]
            title = self._pick_name(song.get("title")) or f"歌曲 {song.get('id')}"
            subject = f"{title} [{difficulty}]"
        else:
            subject = "综合力"

        return {
            "region": region,
            "eventId": event_id or 0,
            "songId": songs[0] if len(songs) == 1 else 0,
            "difficulty": difficulty,
            "goal": goal_payload,
            "label": self._goal_label(kind, metric),
            "subject": subject,
            "compare": compare,
        }

    # ---- commands ---------------------------------------------------------

    @filter.command("查档", alias={"查资料", "profile", "查profile"})
    async def profile_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            binding = await self._binding(event)
            region, profile_id = self._resolve_profile(args, binding)
            data = await self._get_json(f"/v1/profile/{region}/{profile_id}")
            yield event.plain_result(self._format_profile(data))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("查档失败")
            yield event.plain_result(f"查档失败：{exc}")

    @filter.command("查榜", alias={"榜线", "查线", "ranking"})
    async def ranking_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            tokens = self._tokens(args)
            region = self._default_region()
            if tokens and tokens[0].lower() in REGIONS:
                region = tokens[0].lower()
                tokens = tokens[1:]
            if not tokens:
                yield event.plain_result("用法：查榜 <活动ID> [名次，如 1,10,100]")
                return
            event_id = tokens[0].lstrip("#＃")
            if not event_id.isdigit() or int(event_id) <= 0:
                yield event.plain_result("活动 ID 必须是正整数。")
                return
            ranks = tokens[1] if len(tokens) > 1 else "1,10,100"
            data = await self._get_json(
                f"/v1/event/{region}/{event_id}/ranking",
                params={"ranks": ranks},
            )
            yield event.plain_result(self._format_ranking(region, event_id, data))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("查榜失败")
            yield event.plain_result(f"查榜失败：{exc}")

    @filter.command("名片", alias={"资料卡", "profilecard"})
    async def card_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            binding = await self._binding(event)
            region, profile_id = self._resolve_profile(args, binding)
            tokens = self._tokens(args)
            page = 1
            if tokens and tokens[-1].isdigit() and len(tokens) > 1:
                page = max(1, min(50, int(tokens[-1])))
            payload = await self._request(
                "GET", f"/v1/profile/{region}/{profile_id}/card/{page}"
            )
            if not isinstance(payload, bytes) or not payload:
                yield event.plain_result("名片图片为空。")
                return
            path = self._temp_dir / f"card-{region}-{profile_id}-{page}.png"
            path.write_bytes(payload)
            yield event.image_result(str(path))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("名片失败")
            yield event.plain_result(f"名片失败：{exc}")

    @filter.command("公告", alias={"announcements", "通知"})
    async def announcement_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            tokens = self._tokens(args)
            region = self._default_region()
            tab = "ALL"
            if tokens and tokens[0].lower() in REGIONS:
                region = tokens[0].lower()
                tokens = tokens[1:]
            if tokens:
                tab = tokens[0].upper()
            data = await self._get_json(f"/v1/announcements/{region}", params={"tab": tab})
            yield event.plain_result(self._format_announcements(region, data))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("公告失败")
            yield event.plain_result(f"公告查询失败：{exc}")

    @filter.command("绑定", alias={"bind"})
    async def bind_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            region, profile_id = self._resolve_profile(args)
            data = await self._post_json(
                "/v1/bindings",
                {
                    "platform": self._platform(event),
                    "platformUserId": self._sender(event),
                    "region": region,
                    "profileId": profile_id,
                },
            )
            name = data.get("displayName") or "（未验证）"
            yield event.plain_result(
                f"已绑定 {REGION_LABELS.get(region, region)} 资料 {profile_id}：{name}\n"
                f"之后直接发送「查档」即可。"
            )
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("绑定失败")
            yield event.plain_result(f"绑定失败：{exc}")

    async def _invite_link(self) -> str:
        """Prefer the cloud's Client ID; fall back to the plugin config."""
        try:
            data = await self._get_json("/v1/openplatform/invite")
            if isinstance(data, dict):
                invite = str(data.get("invite") or "").strip()
                if invite:
                    return invite
        except CloudError:
            pass
        client_id = str(self.config.get("moenotes_client_id") or "").strip()
        if not client_id:
            raise CloudError(
                "云端未配置 OPEN_PLATFORM_CLIENT_ID，插件也没有 moenotes_client_id。\n"
                "请管理员在 https://bdon.moe/open-platform 创建应用并填入 Client ID。"
            )
        base = str(self.config.get("invite_base") or "https://bdon.moe/open-platform").rstrip("/")
        return f"{base}?invite={quote(client_id, safe='')}"

    @filter.command("绑定存档", alias={"存档授权", "bind-save"})
    async def bind_save_cmd(self, event: AstrMessageEvent) -> AsyncIterator[Any]:
        try:
            invite = await self._invite_link()
        except CloudError as exc:
            yield event.plain_result(str(exc))
            return
        yield event.plain_result(
            "打开下面的链接，登录 StarMoe Passport，上传存档并授权给本应用：\n"
            f"{invite}\n"
            "授权完成后发送「导入存档」。"
        )

    @filter.command("导入存档", alias={"import-save", "导入卡池"})
    async def import_save_cmd(self, event: AstrMessageEvent) -> AsyncIterator[Any]:
        try:
            binding = await self._binding(event)
            if binding is None:
                yield event.plain_result("请先发送「绑定 <资料ID>」。")
                return
            data = await self._post_json("/v1/saves/import", {"bindingId": binding["id"]})
            yield event.plain_result(self._format_inventory(data))
        except CloudError as exc:
            if exc.status == 404:
                yield event.plain_result(
                    "没有可用的存档授权。请先发送「绑定存档」，在 bdon.moe 上传并授权后再试。"
                )
                return
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("导入存档失败")
            yield event.plain_result(f"导入存档失败：{exc}")

    @filter.command("组卡", alias={"deck", "组队"})
    async def deck_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            binding = await self._binding(event)
            if binding is None:
                yield event.plain_result("请先发送「绑定 <资料ID>」并「导入存档」。")
                return
            region = str(binding.get("region") or self._default_region())
            catalog = await self._deck_catalog(region)
            if not catalog.get("_musics"):
                yield event.plain_result(
                    "组卡目录暂不可用；请确认云端已配置 HANEOKA_WORKER_URL。"
                )
                return
            try:
                parsed = self._parse_deck_args(args, catalog, binding)
            except DeckUsageError as exc:
                yield event.plain_result(str(exc))
                return
            if parsed["region"] != region:
                region = parsed["region"]
                catalog = await self._deck_catalog(region)
                try:
                    parsed = self._parse_deck_args(args, catalog, binding)
                except DeckUsageError as exc:
                    yield event.plain_result(str(exc))
                    return

            data = await self._post_json(
                "/v1/deck/jobs",
                {
                    "bindingId": binding["id"],
                    "eventId": parsed["eventId"],
                    "songId": parsed["songId"],
                    "difficulty": parsed["difficulty"],
                    "goal": parsed["goal"],
                },
            )
            status = str(data.get("status") or "")
            if status == "unavailable":
                yield event.plain_result(
                    "组卡服务尚未配置（HANEOKA_WORKER_URL 为空）。\n"
                    "云后端已收到请求，但还没有接上 Haneoka worker。"
                )
                return

            job_id = str(data.get("id") or "")
            wait_seconds = self._deck_wait_seconds(self.config)
            if wait_seconds > 0 and status not in {"done", "failed"} and job_id:
                data = await self._wait_deck_job(job_id, wait_seconds)
                status = str(data.get("status") or "")

            if status == "done":
                kind, payload = await self._deck_reply(data)
                if kind == "image":
                    yield event.image_result(str(payload))
                else:
                    yield event.plain_result(payload)
                return

            early = self._deck_early_text(data)
            if early:
                yield event.plain_result(early)
                return

            prefix = f"活动 {parsed['eventId']} · " if parsed["eventId"] else ""
            label = parsed["label"]
            subject = parsed["subject"]
            tail = "" if label == subject else f" · {label}"
            consumption = parsed["goal"].get("consumption")
            goal_kind = parsed["goal"].get("kind")
            goal_metric = parsed["goal"].get("metric")
            if goal_kind == "challengeSkip" or (
                goal_kind == "challenge" and goal_metric in {"eventPoints", "eventItems"}
            ):
                extra = f" · 消耗 {consumption} CP" if consumption else ""
            else:
                extra = f" · 加成 {consumption}" if consumption else ""
            yield event.plain_result(
                f"已提交组卡任务：{job_id}\n"
                f"{prefix}{subject}{tail}{extra}\n"
                f"任务还在计算；发送「组卡结果 {job_id}」查看。"
            )
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("组卡失败")
            yield event.plain_result(f"组卡失败：{exc}")

    @filter.command("组卡歌曲", alias={"查歌", "歌曲", "deck-songs"})
    async def deck_song_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            tokens = self._tokens(args)
            region = self._default_region()
            if tokens and tokens[0].lower() in REGIONS:
                region = tokens[0].lower()
                tokens = tokens[1:]
            catalog = await self._deck_catalog(region)
            songs = list((catalog.get("_musics") or {}).values())
            if not songs:
                yield event.plain_result("组卡目录暂不可用；请确认云端已配置 HANEOKA_WORKER_URL。")
                return
            keyword = " ".join(tokens).strip()
            if keyword:
                matched = self._find_songs(catalog, keyword)
            else:
                matched = songs
            if not matched:
                yield event.plain_result(f"没有找到包含「{keyword}」的歌曲。")
                return
            lines = [f"{REGION_LABELS.get(region, region)} 歌曲（{len(matched)} 首）"]
            for song in matched[:15]:
                title = self._pick_name(song.get("title")) or f"#{song.get('id')}"
                phonetic = self._pick_name(song.get("phonetic"))
                difficulties = "/".join(
                    {"easy": "EZ", "normal": "NM", "hard": "HD", "expert": "EX"}.get(
                        str(value), str(value)
                    )
                    for value in song.get("difficulties") or []
                )
                suffix = f"  {phonetic}" if phonetic and phonetic != title else ""
                lines.append(f"{song.get('id')}  {title}{suffix}  [{difficulties}]")
            if len(matched) > 15:
                lines.append(f"…… 还有 {len(matched) - 15} 首，请输入更具体的关键词")
            lines.append("组卡：组卡 [活动] [歌曲] [难度] [类型] [条件]")
            yield event.plain_result("\n".join(lines))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("查歌失败")
            yield event.plain_result(f"查歌失败：{exc}")

    @filter.command("组卡活动", alias={"活动列表", "deck-events"})
    async def deck_event_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            tokens = self._tokens(args)
            region = self._default_region()
            if tokens and tokens[0].lower() in REGIONS:
                region = tokens[0].lower()
            catalog = await self._deck_catalog(region)
            events = catalog.get("events") or []
            if not events:
                yield event.plain_result("组卡目录暂不可用；请确认云端已配置 HANEOKA_WORKER_URL。")
                return
            lines = [f"{REGION_LABELS.get(region, region)} 活动（{len(events)}）"]
            held = self._held_event(catalog)
            held_id = held.get("id") if held else None
            for item in events:
                start = str(item.get("startAt") or "")[:10]
                end = str(item.get("endAt") or "")[:10]
                marker = " · 当前" if item.get("id") == held_id else ""
                challenges = [
                    row
                    for row in catalog.get("challengeMusics") or []
                    if row.get("eventId") == item.get("id")
                ]
                challenge_text = ""
                if challenges:
                    names = []
                    for row in challenges[:4]:
                        song = (catalog.get("_musics") or {}).get(row.get("musicId")) or {}
                        names.append(
                            f"{self._pick_name(song.get('title')) or row.get('musicId')}"
                            f"({row.get('musicId')})"
                        )
                    challenge_text = " · 挑战曲 " + " / ".join(names)
                lines.append(
                    f"活动 {item.get('id')} · 徽章 {item.get('itemId') or '-'} · {start} ~ {end}"
                    f"{marker}{challenge_text}"
                )
            lines.append("组卡：组卡 [当前|活动ID] [歌曲] [难度] [类型] [条件]")
            yield event.plain_result("\n".join(lines))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("查活动失败")
            yield event.plain_result(f"查活动失败：{exc}")

    @filter.command("组卡结果", alias={"deck-result", "组卡查询"})
    async def deck_result_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            job_id = self._first_arg(args)
            if not job_id:
                yield event.plain_result("用法：组卡结果 <任务ID>")
                return
            data = await self._get_json(f"/v1/deck/jobs/{quote(job_id, safe='')}")
            kind, payload = await self._deck_reply(data)
            if kind == "image":
                yield event.image_result(str(payload))
            else:
                yield event.plain_result(payload)
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("组卡结果失败")
            yield event.plain_result(f"组卡结果失败：{exc}")

    @filter.command("查卡组", alias={"event-deck", "活动卡组"})
    async def event_deck_cmd(self, event: AstrMessageEvent, args: GreedyStr = "") -> AsyncIterator[Any]:
        try:
            tokens = self._tokens(args)
            region = self._default_region()
            if tokens and tokens[0].lower() in REGIONS:
                region = tokens[0].lower()
                tokens = tokens[1:]
            if len(tokens) < 2:
                yield event.plain_result("用法：查卡组 <活动ID> <玩家ID>")
                return
            event_id, player_id = tokens[0], tokens[1]
            if not event_id.isdigit() or int(event_id) <= 0:
                yield event.plain_result("活动 ID 必须是正整数。")
                return
            data = await self._get_json(
                f"/v1/event/{region}/{int(event_id)}/deck/{quote(player_id, safe='')}"
            )
            yield event.plain_result(self._format_event_deck(region, event_id, data))
        except CloudError as exc:
            yield event.plain_result(self._error_text(exc))
        except Exception as exc:  # noqa: BLE001
            logger.exception("查卡组失败")
            yield event.plain_result(f"查卡组失败：{exc}")

    # ---- formatting -------------------------------------------------------

    @staticmethod
    def _format_profile(data: dict[str, Any]) -> str:
        card = data.get("profileCard") or {}
        favorite = data.get("favoriteMemberCard") or {}
        lines = [
            f"【{data.get('name') or '未知玩家'}】",
            f"区服：{REGION_LABELS.get(str(data.get('region')), data.get('region'))}"
            f" · 资料 ID：{data.get('profileId')}",
            f"玩家 ID：{data.get('playerId')}",
            f"Rank EXP：{data.get('rankExp', 0)}",
        ]
        if card.get("name") or card.get("pages"):
            lines.append(f"资料卡：{card.get('name') or '未命名'}（{card.get('pages', 0)} 页）")
        if favorite.get("cardId"):
            lines.append(
                f"最爱卡：#{favorite.get('cardId')} · 觉醒 {favorite.get('awakeCount', 0)}"
                f" · 卡阶 {favorite.get('cardRank', 0)}"
                f" · 技能 {favorite.get('liveSkillLevel', 0)}/{favorite.get('performanceSkillLevel', 0)}"
            )
        return "\n".join(lines)

    @staticmethod
    def _format_ranking(region: str, event_id: str, data: dict[str, Any]) -> str:
        rows = data.get("ranking") if isinstance(data, dict) else None
        if not isinstance(rows, list) or not rows:
            return f"活动 {event_id}（{REGION_LABELS.get(region, region)}）暂无榜线数据。"
        lines = [f"活动 {event_id} · {REGION_LABELS.get(region, region)} 榜线"]
        for row in rows[:20]:
            if not isinstance(row, dict):
                continue
            profile = row.get("profile") or {}
            name = profile.get("name") or profile.get("profileId") or "?"
            lines.append(f"#{row.get('rank')}  {name}  {row.get('point', 0)}")
        if len(rows) > 20:
            lines.append(f"…… 共 {len(rows)} 条")
        return "\n".join(lines)

    @staticmethod
    def _format_announcements(region: str, data: dict[str, Any]) -> str:
        rows = data.get("announcements") if isinstance(data, dict) else None
        if not isinstance(rows, list) or not rows:
            return f"{REGION_LABELS.get(region, region)} 暂无公告。"
        lines = [f"{REGION_LABELS.get(region, region)} 公告"]
        for row in rows[:8]:
            if not isinstance(row, dict):
                continue
            title = row.get("title") or row.get("name") or "(无标题)"
            lines.append(f"#{row.get('id', '?')}  {title}")
        if len(rows) > 8:
            lines.append(f"…… 共 {len(rows)} 条")
        return "\n".join(lines)

    @staticmethod
    def _format_inventory(data: dict[str, Any]) -> str:
        return (
            "存档导入完成\n"
            f"账号：{data.get('name') or '?'}（{data.get('accountId')}）\n"
            f"成员卡：{data.get('memberCardCount', 0)} 张"
            f" · 支援卡：{data.get('supportCardCount', 0)} 张\n"
            f"数据版本：{data.get('sha256', '')[:12]}…"
        )

    @staticmethod
    def _format_int(value: Any) -> str:
        if isinstance(value, (int, float)):
            return f"{value:,.0f}"
        return "-"

    @staticmethod
    def _format_number(value: Any) -> str:
        if not isinstance(value, (int, float)):
            return "-"
        if abs(value - round(value)) < 0.05:
            return f"{round(value):,}"
        return f"{value:,.1f}"

    @staticmethod
    def _deck_image_enabled(config: Any) -> bool:
        value = config.get("deck_image") if hasattr(config, "get") else None
        if value is None:
            return True
        if isinstance(value, str):
            return value.strip().lower() not in {"0", "false", "off", "no", "disabled", ""}
        return bool(value)

    @staticmethod
    def _deck_wait_seconds(config: Any) -> int:
        value = config.get("deck_wait_seconds") if hasattr(config, "get") else 20
        try:
            seconds = int(value if value is not None else 20)
        except (TypeError, ValueError):
            seconds = 20
        return max(0, min(120, seconds))

    async def _wait_deck_job(self, job_id: str, seconds: int) -> dict[str, Any]:
        deadline = time.monotonic() + seconds
        data: dict[str, Any] = {"id": job_id, "status": "queued"}
        while time.monotonic() < deadline:
            await asyncio.sleep(0.5)
            try:
                data = await self._get_json(f"/v1/deck/jobs/{quote(job_id, safe='')}")
            except CloudError as exc:
                logger.warning("组卡任务轮询失败：%s", exc)
                return data
            if str(data.get("status")) in {"done", "failed", "unavailable"}:
                return data
        return data

    async def _deck_reply(self, data: dict[str, Any]) -> tuple[str, Any]:
        early = self._deck_early_text(data)
        if early:
            return "text", early
        view = await self._deck_view(data)
        if self._deck_image_enabled(self.config):
            try:
                image = await self._render_deck(view)
                if image:
                    return "image", image
            except Exception as exc:  # noqa: BLE001 - text fallback is fine
                logger.warning("组卡图片渲染失败，降级为文本：%s", exc)
        return "text", self._format_deck_text(view)

    @staticmethod
    def _deck_early_text(data: dict[str, Any]) -> str | None:
        status = str(data.get("status") or "")
        job_id = data.get("id")
        if status in {"queued", "running"}:
            return f"组卡任务 {job_id} 还在计算（{status}），请稍后再发「组卡结果 {job_id}」。"
        if status == "unavailable":
            return "组卡服务尚未配置（HANEOKA_WORKER_URL 为空）。"
        if status == "failed":
            return f"组卡任务 {job_id} 失败：{data.get('error') or '未知错误'}"
        envelope = data.get("result")
        if not isinstance(envelope, dict):
            return f"组卡任务 {job_id}：{status or '未知状态'}"
        inner = envelope.get("result")
        if envelope.get("status") != "ok" or not isinstance(inner, dict):
            errors = envelope.get("errors") or []
            missing = envelope.get("missing") or []
            detail = ""
            if errors and isinstance(errors[0], dict):
                detail = str(errors[0].get("message") or errors[0].get("code") or "")
            elif missing and isinstance(missing[0], dict):
                detail = f"存档缺少 {missing[0].get('path')}"
            return f"组卡失败：{detail or envelope.get('status') or '未知错误'}"
        return None

    def _asset_prefix(self, region: str) -> str:
        override = str(self.config.get("asset_lang") or "").strip().strip("/")
        if override:
            return override
        return {"jp": "jp/ja", "tw": "zh-Hant", "en": "en", "kr": "ko"}.get(
            region, "zh-Hans"
        )

    def _asset_url(self, region: str, kind: str, card_id: Any) -> str | None:
        if not isinstance(card_id, int) or card_id <= 0:
            return None
        base = str(self.config.get("asset_base") or "https://assets.bdon.moe").rstrip("/")
        prefix = self._asset_prefix(region)
        if kind == "member":
            return f"{base}/{prefix}/MemberCard/{card_id}/member_thumbnail/member_thumbnail.webp"
        return f"{base}/{prefix}/SupportCard/{card_id}/snap_thumbnail/snap_thumbnail.webp"

    @staticmethod
    def _card_meta(cards: dict[str, Any], kind: str, card_id: Any) -> dict[str, Any]:
        if not isinstance(card_id, int):
            return {}
        bucket = cards.get("members" if kind == "member" else "supports") or {}
        return bucket.get(str(card_id)) or bucket.get(card_id) or {}

    def _member_view(
        self,
        catalog: dict[str, Any],
        card_id: Any,
        leader: bool = False,
        cards: dict[str, Any] | None = None,
        region: str = "tw",
    ) -> dict[str, Any]:
        card = (catalog.get("_memberCards") or {}).get(card_id) or {}
        character = (catalog.get("_characters") or {}).get(card.get("characterId")) or {}
        meta = self._card_meta(cards or {}, "member", card_id)
        parts = []
        if isinstance(meta.get("level"), int):
            parts.append(f"Lv.{meta['level']}")
        if isinstance(meta.get("rank"), int):
            parts.append(f"R{meta['rank']}")
        if isinstance(meta.get("liveSkillLevel"), int):
            parts.append(f"Sk{meta['liveSkillLevel']}")
        name = self._pick_name(character.get("name")) or f"卡 {card_id}"
        return {
            "id": card_id,
            "name": name,
            "shortName": self._pick_name(character.get("shortName")) or name,
            "subtitle": "",
            "meta": " · ".join(parts) or f"#{card_id}",
            "color": character.get("color"),
            "art": self._asset_url(region, "member", card_id),
            "leader": leader,
        }

    def _snap_view(
        self,
        catalog: dict[str, Any],
        card_id: Any,
        cards: dict[str, Any] | None = None,
        region: str = "tw",
    ) -> dict[str, Any]:
        if not isinstance(card_id, int):
            return {"id": None, "name": "无支援", "meta": "", "color": None, "art": None}
        card = (catalog.get("_supportCards") or {}).get(card_id) or {}
        character_ids = [value for value in (card.get("characterIds") or []) if isinstance(value, int)]
        names = []
        for character_id in character_ids[:2]:
            character = (catalog.get("_characters") or {}).get(character_id) or {}
            name = self._pick_name(character.get("name"))
            if name:
                names.append(name)
        color = None
        if character_ids:
            color = ((catalog.get("_characters") or {}).get(character_ids[0]) or {}).get("color")
        meta = self._card_meta(cards or {}, "support", card_id)
        rank = meta.get("rank")
        return {
            "id": card_id,
            "name": " / ".join(names) or f"支援 {card_id}",
            "meta": f"R{rank}" if isinstance(rank, int) else f"#{card_id}",
            "color": color,
            "art": self._asset_url(region, "support", card_id),
        }

    async def _deck_view(self, data: dict[str, Any]) -> dict[str, Any]:
        envelope = data["result"]
        inner = envelope["result"]
        region = str(data.get("region") or self._default_region())
        catalog = await self._deck_catalog(region)
        cards = inner.get("cards") if isinstance(inner.get("cards"), dict) else {}
        song_id = data.get("songId")
        music = (catalog.get("_musics") or {}).get(song_id) if song_id else None
        title = self._pick_name((music or {}).get("title")) or f"歌曲 {song_id}"
        difficulty = str(data.get("difficulty") or "expert")
        metric = (inner.get("metric") or {}).get("kind")
        metric_label = {
            "eventPoints": "PT",
            "eventItems": "徽章",
            "challengePoints": "CP",
            "score": "得分",
        }.get(str(metric), "收益")
        goal = data.get("goal") if isinstance(data.get("goal"), dict) else {}
        goal_kind = str(goal.get("kind") or inner.get("goalKind") or "")
        goal_label = self._goal_label(goal_kind, metric)
        consumption = goal.get("consumption") if isinstance(goal.get("consumption"), int) else 0
        if goal_kind == "challengeSkip" or (
            goal_kind == "challenge" and metric in {"eventPoints", "eventItems"}
        ):
            consumption_text = f"{consumption} CP"
        elif consumption:
            consumption_text = f"{consumption} 加成"
        else:
            consumption_text = ""

        teams = []
        for team in (inner.get("teams") or [])[:5]:
            if not isinstance(team, dict):
                continue
            leader = (team.get("leader") or {}).get("member")
            layout = team.get("layout") or {}
            member_ids = layout.get("members") or team.get("members") or []
            snap_ids = layout.get("snaps") or team.get("snaps") or []
            members = [
                self._member_view(catalog, card_id, card_id == leader, cards, region)
                for card_id in member_ids
            ]
            snaps = [
                self._snap_view(catalog, card_id, cards, region) for card_id in snap_ids
            ]
            teams.append(
                {
                    "rank": team.get("rank"),
                    "rankBadge": f"#{team.get('rank')}"
                    if team.get("rankCertified") is True
                    else f"候选#{team.get('rank')}",
                    "power": team.get("power"),
                    "powerText": self._format_int(team.get("power")),
                    "scoreText": self._format_int(team.get("score"))
                    if team.get("score") is not None
                    else "-",
                    "payoffText": self._format_number(team.get("payoff"))
                    if team.get("payoff") is not None
                    else "-",
                    "bonusText": f"{self._format_number(team.get('bonusPercent'))}%"
                    if team.get("bonusPercent") is not None
                    else "-",
                    "certified": team.get("rankCertified") is True,
                    "members": members,
                    "snaps": snaps,
                }
            )

        top = teams[0] if teams else {}
        metric_value = (
            top.get("payoffText")
            if metric in {"eventPoints", "eventItems", "challengePoints"}
            and top.get("payoffText") != "-"
            else top.get("scoreText", "-")
        )
        power_value = top.get("powerText", "-")
        if goal_kind == "power":
            metric_label = "综合力"
            metric_value = power_value
            power_value = ""
        return {
            "title": title,
            "subject": f"{title} [{difficulty}]" if song_id else "综合力",
            "songSummary": f"{title} · {difficulty.upper()}" if song_id else "综合力",
            "difficulty": difficulty,
            "eventId": data.get("eventId") or 0,
            "goalKind": goal_kind,
            "goalLabel": goal_label,
            "metricLabel": metric_label,
            "metricValue": metric_value or "-",
            "powerLabel": "综合力",
            "powerValue": power_value,
            "consumption": consumption,
            "consumptionText": consumption_text,
            "teams": teams,
            "proven": inner.get("proven") is True,
            "proofBadge": "已证明最优" if inner.get("proven") is True else "未证明",
            "exitReason": inner.get("exitReason"),
            "elapsedMs": inner.get("elapsedMs"),
            "coverage": inner.get("coverage"),
            "coversAllOwnedCards": (inner.get("account") or {}).get("coversAllOwnedCards")
            is not False,
            "dataset": (envelope.get("dataset") or {}).get("sha256"),
            "commit": (envelope.get("engine") or {}).get("commit"),
            "attribution": envelope.get("attribution") or HANEOKA_ATTRIBUTION,
        }

    def _format_deck_text(self, view: dict[str, Any]) -> str:
        prefix = f"活动 {view.get('eventId')} · " if view.get("eventId") else ""
        lines = [f"组卡结果 · {prefix}{view.get('subject')} · {view.get('goalLabel')}"]
        state = "已完成" if view.get("proven") or view.get("exitReason") == "complete" else "搜索中"
        if view.get("proven"):
            state += " · 已证明最优"
        elif view.get("exitReason") == "timeLimit":
            state += " · 达到时间上限，未证明最优"
        elapsed = view.get("elapsedMs")
        if isinstance(elapsed, (int, float)):
            state += f" · {elapsed / 1000:.1f}s"
        lines.append(f"状态：{state}")
        if view.get("consumptionText"):
            lines.append(f"消耗：{view['consumptionText']}")
        coverage = view.get("coverage")
        if isinstance(coverage, dict) and coverage.get("total"):
            lines.append(
                f"覆盖：{coverage.get('covered', 0)}/{coverage.get('total')}"
                f" 首（已证明 {coverage.get('proven', 0)} 首）"
            )
        if view.get("coversAllOwnedCards") is False:
            lines.append("注意：存档未覆盖全部持有卡，结果可能偏差。")

        teams = view.get("teams") or []
        if not teams:
            lines.append("没有找到合法队伍。")
        for team in teams:
            parts = [f"{team.get('rankBadge') or team.get('rank')}. 综合力 {team.get('powerText')}"]
            if team.get("scoreText") != "-":
                parts.append(f"得分 {team.get('scoreText')}")
            if team.get("payoffText") != "-":
                parts.append(f"{view.get('metricLabel')} {team.get('payoffText')}")
            if team.get("bonusText") != "-":
                parts.append(f"加成 {team.get('bonusText')}")
            lines.append(" · ".join(parts))
            members = team.get("members") or []
            snaps = team.get("snaps") or []
            lines.append(
                "   成员："
                + " / ".join(
                    f"{member.get('name')} #{member.get('id')}"
                    + (f"（{member.get('meta')}）" if member.get("meta") else "")
                    + ("（队长）" if member.get("leader") else "")
                    for member in members
                )
            )
            lines.append(
                "   支援："
                + " / ".join(
                    f"{snap.get('name')} #{snap.get('id')}"
                    + (f"（{snap.get('meta')}）" if snap.get("meta") else "")
                    if snap.get("id")
                    else "-"
                    for snap in snaps
                )
            )
        lines.append(view.get("attribution") or HANEOKA_ATTRIBUTION)
        return "\n".join(lines)

    async def _render_deck(self, view: dict[str, Any]) -> Any:
        html_text = build_deck_html(view)
        try:
            timeout = int(self.config.get("render_timeout") or 60)
        except (TypeError, ValueError):
            timeout = 60
        try:
            width = int(self.config.get("render_width") or 1200)
        except (TypeError, ValueError):
            width = 1200
        width = max(640, min(1600, width))
        scale = str(self.config.get("render_scale") or "high").lower()
        if scale not in {"normal", "high", "ultra"}:
            scale = "high"
        options = render_options(timeout, width, scale)

        render = getattr(self, "html_render", None)
        last_error: Exception | None = None
        if callable(render):
            escaped = escape_jinja(html_text)
            for candidate in scale_order(scale):
                try:
                    result = await render(
                        escaped,
                        {},
                        return_url=False,
                        options={**options, "device_scale_factor_level": candidate},
                    )
                    if result:
                        return result
                except Exception as exc:  # noqa: BLE001 - try the next scale
                    last_error = exc
                    logger.warning("AstrBot html_render 失败（%s）：%s", candidate, exc)

        endpoint = str(self.config.get("t2i_endpoint") or "").strip()
        if endpoint:
            return await render_direct(html_text, endpoint, timeout, width, scale, self._temp_dir)
        raise DeckRenderError(f"AstrBot 内置生图不可用，且未配置 t2i_endpoint：{last_error}")

    @staticmethod
    def _format_event_deck(region: str, event_id: str, data: dict[str, Any]) -> str:
        deck = data.get("deck") if isinstance(data, dict) else None
        if not isinstance(deck, dict) or not deck:
            return f"活动 {event_id}（{REGION_LABELS.get(region, region)}）没有找到卡组。"
        lines = [f"活动 {event_id} · {REGION_LABELS.get(region, region)} 卡组"]
        if deck.get("name"):
            lines.append(f"名称：{deck['name']}")
        if deck.get("totalPower"):
            lines.append(f"综合力：{deck['totalPower']}")
        for index, card in enumerate(deck.get("cards") or [], start=1):
            if not isinstance(card, dict):
                continue
            member = card.get("memberCard") or {}
            support = card.get("supportCard") or {}
            lines.append(
                f"{index}. 卡 #{member.get('cardId', '?')}"
                f" · 支援 #{support.get('cardId', '-')}"
            )
        return "\n".join(lines)
