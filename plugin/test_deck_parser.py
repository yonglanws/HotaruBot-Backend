import importlib.util
import sys
import types
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

PLUGIN_DIR = Path(__file__).resolve().parent


def install_astrbot_stubs() -> None:
    astrbot = types.ModuleType("astrbot")
    api = types.ModuleType("astrbot.api")

    class Logger:
        def __getattr__(self, _name):
            return lambda *args, **kwargs: None

    api.logger = Logger()
    api.AstrBotConfig = dict

    event = types.ModuleType("astrbot.api.event")

    class AstrMessageEvent:
        pass

    class Filter:
        def command(self, *args, **kwargs):
            def wrap(fn):
                return fn

            return wrap

    event.AstrMessageEvent = AstrMessageEvent
    event.filter = Filter()

    star = types.ModuleType("astrbot.api.star")

    class Star:
        def __init__(self, context=None):
            self.context = context

    star.Star = Star
    star.Context = object

    command = types.ModuleType("astrbot.core.star.filter.command")

    class GreedyStr(str):
        pass

    command.GreedyStr = GreedyStr
    sys.modules.update(
        {
            "astrbot": astrbot,
            "astrbot.api": api,
            "astrbot.api.event": event,
            "astrbot.api.star": star,
            "astrbot.core": types.ModuleType("astrbot.core"),
            "astrbot.core.star": types.ModuleType("astrbot.core.star"),
            "astrbot.core.star.filter": types.ModuleType("astrbot.core.star.filter"),
            "astrbot.core.star.filter.command": command,
        }
    )


install_astrbot_stubs()
sys.path.insert(0, str(PLUGIN_DIR))
spec = importlib.util.spec_from_file_location("ournotes_plugin", PLUGIN_DIR / "main.py")
plugin_module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(plugin_module)


def catalog() -> dict:
    now = datetime.now(timezone.utc)
    start = (now - timedelta(days=1)).astimezone(timezone(timedelta(hours=9)))
    end = (now + timedelta(days=1)).astimezone(timezone(timedelta(hours=9)))
    fmt = "%Y/%m/%d %H:%M:%S"
    data = {
        "events": [
            {"id": 1, "itemId": 43, "startAt": start.strftime(fmt), "endAt": end.strftime(fmt)},
            {"id": 2, "itemId": 44, "startAt": "2026/01/01 12:00:00", "endAt": "2026/01/08 12:00:00"},
        ],
        "musics": [
            {
                "id": 100001,
                "difficulties": ["easy", "normal", "hard", "expert"],
                "title": {"zh-Hans": "迷星叫", "ja": "迷星叫"},
                "phonetic": {"zh-Hans": "迷星叫", "ja": "まよいうた"},
            },
            {
                "id": 100109,
                "difficulties": ["easy", "normal", "hard", "expert"],
                "title": {"zh-Hans": "夢我夢中"},
                "phonetic": {"ja": "むがむちゅう"},
            },
            {
                "id": 100002,
                "difficulties": ["easy", "normal", "hard", "expert"],
                "title": {"zh-Hans": "壹雫空"},
            },
        ],
        "challengeMusics": [
            {"id": 1, "eventId": 1, "musicId": 100109, "musicType": 2, "missions": [0, 0, 0]},
        ],
        "memberCards": [
            {"id": 11, "characterId": 1, "levelGroup": 1},
            {"id": 12, "characterId": 2, "levelGroup": 1},
        ],
        "supportCards": [{"id": 70, "characterIds": [1, 2]}],
        "characters": [
            {"id": 1, "name": {"zh-Hans": "高松灯"}, "color": "#77BBDD"},
            {"id": 2, "name": {"zh-Hans": "千早爱音"}, "color": "#FF8899"},
        ],
    }
    for key, name in (
        ("musics", "_musics"),
        ("memberCards", "_memberCards"),
        ("supportCards", "_supportCards"),
        ("characters", "_characters"),
    ):
        data[name] = {row["id"]: row for row in data[key]}
    return data


class DeckParserTest(unittest.TestCase):
    def setUp(self):
        self.plugin = plugin_module.OurNotesQueryPlugin(
            None, {"region": "tw", "deck_vip_rank": 1}
        )
        self.binding = {"id": 1, "region": "tw", "profileId": "29746438291"}
        self.catalog = catalog()

    def parse(self, text):
        return self.plugin._parse_deck_args(text, self.catalog, self.binding)

    def test_event_and_song_ids(self):
        parsed = self.parse("1 100001 ex pt 加成3")
        self.assertEqual(parsed["eventId"], 1)
        self.assertEqual(parsed["songId"], 100001)
        self.assertEqual(parsed["goal"]["kind"], "eventPoints")
        self.assertEqual(parsed["goal"]["consumption"], 3)
        self.assertEqual(parsed["difficulty"], "expert")

    def test_current_event_and_title(self):
        parsed = self.parse("当前 迷星叫 ex 得分")
        self.assertEqual(parsed["eventId"], 1)
        self.assertEqual(parsed["songId"], 100001)
        self.assertEqual(parsed["goal"]["kind"], "score")

    def test_challenge_inferred_from_song(self):
        parsed = self.parse("100109 挑战 60s")
        self.assertEqual(parsed["eventId"], 1)
        self.assertEqual(parsed["songId"], 100109)
        self.assertEqual(parsed["goal"]["kind"], "challenge")
        self.assertEqual(parsed["goal"]["challengeMusicId"], 1)
        self.assertEqual(parsed["goal"]["timeLimitMs"], 60_000)

    def test_challenge_skip_consumes_cp(self):
        parsed = self.parse("100109 挑战跳过 消耗800")
        self.assertEqual(parsed["goal"]["kind"], "challengeSkip")
        self.assertEqual(parsed["goal"]["consumption"], 800)
        self.assertEqual(parsed["goal"]["challengeMusicId"], 1)

    def test_challenge_event_points(self):
        parsed = self.parse("100109 挑战 pt 消耗400")
        self.assertEqual(parsed["goal"]["kind"], "challenge")
        self.assertEqual(parsed["goal"]["metric"], "eventPoints")
        self.assertEqual(parsed["goal"]["consumption"], 400)

    def test_compare_and_mean(self):
        parsed = self.parse("对比 100001ex 100002ex 均分")
        self.assertEqual(parsed["goal"]["kind"], "score")
        self.assertEqual(parsed["goal"]["musicIds"], [100001, 100002])
        self.assertEqual(parsed["goal"]["multiSong"], "mean")
        self.assertEqual(parsed["songId"], 0)

    def test_constraints_and_play(self):
        parsed = self.parse("100001 ex pt 最高 60s great5 just95 #12 -#11 #s70")
        goal = parsed["goal"]
        self.assertEqual(goal["aggregation"], "maximum")
        self.assertEqual(goal["timeLimitMs"], 60_000)
        self.assertEqual(goal["play"], {"greatFraction": 0.05, "justFraction": 0.95})
        self.assertEqual(goal["includeMembers"], [12])
        self.assertEqual(goal["excludeMembers"], [11])
        self.assertEqual(goal["includeSnaps"], [70])

    def test_battle_event_points_and_room(self):
        parsed = self.parse("100001 ex 撃奏 pt 名次2 房间5人 队友均分200000")
        goal = parsed["goal"]
        self.assertEqual(goal["kind"], "battle")
        self.assertEqual(goal["metric"], "eventPoints")
        self.assertEqual(goal["rank"], 2)
        self.assertEqual(goal["room"], {"mode": "battle", "players": 5, "othersAverageScore": 200000})

    def test_conflicting_constraints_are_rejected(self):
        with self.assertRaises(plugin_module.DeckUsageError):
            self.parse("100001 ex pt #12 -#12")
        with self.assertRaises(plugin_module.DeckUsageError):
            self.parse("100001 ex pt 无支援 #s70")

    def test_unknown_song_is_rejected(self):
        with self.assertRaises(plugin_module.DeckUsageError):
            self.parse("999999 ex pt")


if __name__ == "__main__":
    unittest.main()
