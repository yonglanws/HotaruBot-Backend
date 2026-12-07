import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from deck_render import build_deck_html, render_options, scale_order  # noqa: E402


def view() -> dict:
    member = {
        "id": 12,
        "name": "高松灯",
        "shortName": "灯",
        "subtitle": "",
        "meta": "Lv.1 · R1 · Sk1",
        "color": "#77BBDD",
        "art": "https://assets.bdon.moe/zh-Hant/MemberCard/12/member_thumbnail/member_thumbnail.webp",
        "leader": True,
    }
    snap = {
        "id": 70,
        "name": "三角初华 / 若叶睦",
        "meta": "R1",
        "color": "#BB88DD",
        "art": "https://assets.bdon.moe/zh-Hant/SupportCard/70/snap_thumbnail/snap_thumbnail.webp",
    }
    team = {
        "rank": 1,
        "rankBadge": "#1",
        "powerText": "57,447",
        "scoreText": "234,665",
        "payoffText": "31",
        "bonusText": "110%",
        "certified": True,
        "members": [member] * 5,
        "snaps": [snap, {"id": None, "name": "无支援", "meta": "", "color": None, "art": None}] * 2 + [snap],
    }
    other = dict(team, rank=2, rankBadge="#2", powerText="57,100", scoreText="233,000")
    return {
        "title": "迷星叫",
        "subject": "迷星叫 [expert]",
        "songSummary": "迷星叫 · EXPERT",
        "difficulty": "expert",
        "eventId": 1,
        "goalKind": "eventPoints",
        "goalLabel": "活动 PT",
        "metricLabel": "PT",
        "metricValue": "31",
        "powerLabel": "综合力",
        "powerValue": "57,447",
        "consumptionText": "3 加成",
        "teams": [team, other],
        "proven": True,
        "proofBadge": "已证明最优",
        "exitReason": "complete",
        "elapsedMs": 117,
        "coverage": {"covered": 1, "total": 1, "proven": 1},
        "coversAllOwnedCards": True,
        "dataset": "839a7837a6ef41ad",
        "commit": "6de572be31b0",
        "attribution": "Team-building algorithm from Haneoka — https://haneoka.org",
    }


class DeckRenderTest(unittest.TestCase):
    def test_share_card_contains_art_meta_and_other_teams(self):
        html = build_deck_html(view())
        self.assertIn("member_thumbnail", html)
        self.assertIn("snap_thumbnail", html)
        self.assertIn("Lv.1", html)
        self.assertIn("已证明最优", html)
        self.assertIn("活动 PT", html)
        self.assertIn("其他候选", html)
        self.assertIn("row-slot", html)
        self.assertIn("row-deck", html)
        self.assertIn("row-snap", html)
        self.assertIn(">灯<", html)
        self.assertIn("Team-building algorithm from Haneoka", html)
        self.assertIn("Our Notes Bot", html)

    def test_empty_team_is_rendered(self):
        data = view()
        data["teams"] = []
        data["proven"] = False
        data["proofBadge"] = "未证明"
        html = build_deck_html(data)
        self.assertIn("成员", html)
        self.assertIn("未证明", html)

    def test_render_options_use_full_page(self):
        options = render_options(60, 1200, "high")
        self.assertTrue(options["full_page"])
        self.assertEqual(options["viewport_width"], 1200)
        self.assertEqual(options["timeout"], 60_000)
        self.assertEqual(scale_order("ultra"), ("ultra", "high", "normal"))


if __name__ == "__main__":
    unittest.main()
