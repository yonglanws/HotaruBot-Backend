"""HTML rendering for deck results.

The layout mirrors the MoeNotes deck share card: a 1200 px light Material 3
surface with a rank/goal/proof header, a metric hero, five member cards with
card art and growth meta, five Snap cards, and compact rows for the remaining
candidates. Card art is loaded from the public asset CDN; the renderer only
needs network access to that host.
"""

from __future__ import annotations

import base64
import html
import json
import re
import time
import uuid
from pathlib import Path
from typing import Any

import httpx

_COLOR = re.compile(r"^#[0-9a-fA-F]{6}$")
_SCALE_ORDER = {
    "ultra": ("ultra", "high", "normal"),
    "high": ("high", "normal"),
    "normal": ("normal",),
}


class DeckRenderError(RuntimeError):
    pass


def safe_color(value: Any, fallback: str = "#7cc4ff") -> str:
    return value if isinstance(value, str) and _COLOR.match(value) else fallback


def escape_jinja(text: str) -> str:
    """Keep already-rendered HTML opaque to the remote Jinja2 pass."""
    return text.replace("{{", "&#123;{").replace("{%", "&#123;%").replace("{#", "&#123;#")


def _esc(value: Any) -> str:
    return html.escape(str(value if value is not None else ""))


def _member_card(member: dict[str, Any]) -> str:
    color = safe_color(member.get("color"), "#8b97ab")
    name = _esc(member.get("name") or f"卡 {member.get('id')}")
    subtitle = _esc(member.get("subtitle") or "")
    meta = _esc(member.get("meta") or "")
    art = member.get("art")
    leader = bool(member.get("leader"))
    image = (
        f'<img src="{_esc(art)}" alt="" loading="eager" '
        f'onerror="this.style.display=\'none\'">'
        if art
        else ""
    )
    return (
        f'<div class="member{" leader" if leader else ""}" style="--c:{color}">'
        f'<div class="art">{image}<span class="initial">{_esc((member.get("name") or "?" )[0])}</span></div>'
        f'<span class="slot">{"队长" if leader else "#" + str(member.get("id"))}</span>'
        f'<div class="name">{name}</div>'
        f'<div class="sub">{subtitle}</div>'
        f'<div class="meta">{meta}</div>'
        f"</div>"
    )


def _snap_card(snap: dict[str, Any] | None) -> str:
    if not snap or snap.get("id") is None:
        return '<div class="snap empty">无支援</div>'
    color = safe_color(snap.get("color"), "#8b97ab")
    art = snap.get("art")
    image = (
        f'<img src="{_esc(art)}" alt="" loading="eager" '
        f'onerror="this.style.display=\'none\'">'
        if art
        else ""
    )
    return (
        f'<div class="snap" style="--c:{color}">'
        f'<div class="snap-art">{image}</div>'
        f'<div class="snap-text"><div class="name">{_esc(snap.get("name"))}</div>'
        f'<div class="meta">{_esc(snap.get("meta") or "")}</div></div>'
        f"</div>"
    )


def _other_slot(member: dict[str, Any]) -> str:
    """One small card-art tile; the name below it is the only text needed."""
    short = str(member.get("shortName") or member.get("name") or f"#{member.get('id')}")
    short = short.split(" / ")[-1].strip() or short
    if len(short) > 6:
        short = short[:5] + "…"
    art = member.get("art")
    image = (
        f'<img src="{_esc(art)}" alt="" loading="eager" '
        f'onerror="this.style.display=\'none\'">'
        if art
        else f'<span class="ph">{_esc(short[:1])}</span>'
    )
    leader = bool(member.get("leader"))
    return (
        f'<div class="row-slot{" leader" if leader else ""}" title="{_esc(member.get("name") or short)}">'
        f'<div class="row-art">{image}</div><div class="n">{_esc(short)}</div></div>'
    )


def _other_snap(snap: dict[str, Any] | None) -> str:
    """One small support-card thumbnail; the title carries the names."""
    if not snap or snap.get("id") is None:
        return '<div class="row-snap empty" title="无支援"></div>'
    art = snap.get("art")
    image = (
        f'<img src="{_esc(art)}" alt="" loading="eager" '
        f'onerror="this.style.display=\'none\'">'
        if art
        else ""
    )
    name = _esc(snap.get("name") or f"支援 {snap.get('id')}")
    return f'<div class="row-snap" title="{name}">{image}</div>'


def _other_row(team: dict[str, Any], metric_label: str) -> str:
    members = (team.get("members") or [])[:5]
    snaps = (team.get("snaps") or [])[:5]
    team_html = "".join(_other_slot(member) for member in members)
    snaps_html = "".join(_other_snap(snap) for snap in snaps)
    names = " / ".join(
        str(member.get("name") or f"#{member.get('id')}") for member in members
    )
    parts = [
        f'<span class="row-rank">{_esc(team.get("rankBadge") or team.get("rank"))}</span>',
    ]
    if team_html:
        deck = f'<div class="row-deck"><div class="row-team">{team_html}</div>'
        if snaps_html:
            deck += f'<div class="row-snaps">{snaps_html}</div>'
        deck += "</div>"
        parts.append(deck)
    else:
        parts.append(f'<span class="row-names">{_esc(names)}</span>')
    parts.append(f'<span class="row-power">综合力 {_esc(team.get("powerText") or "-")}</span>')
    if team.get("scoreText") not in (None, "-"):
        parts.append(f'<span class="row-score">得分 {_esc(team.get("scoreText"))}</span>')
    if team.get("payoffText") not in (None, "-"):
        parts.append(f'<span class="row-metric">{_esc(metric_label)} {_esc(team.get("payoffText"))}</span>')
    if team.get("bonusText") not in (None, "-"):
        parts.append(f'<span class="row-bonus">加成 {_esc(team.get("bonusText"))}</span>')
    return '<div class="other-row">' + "".join(parts) + "</div>"


def build_deck_html(view: dict[str, Any]) -> str:
    teams = view.get("teams") or []
    top = teams[0] if teams else {}
    members = "".join(_member_card(member) for member in (top.get("members") or []))
    snaps = "".join(_snap_card(snap) for snap in (top.get("snaps") or []))
    others = "".join(_other_row(team, view.get("metricLabel") or "收益") for team in teams[1:])

    proof_class = "ok" if view.get("proven") else "warn"
    proof = _esc(view.get("proofBadge") or ("已证明最优" if view.get("proven") else "未证明"))
    rank = _esc(top.get("rankBadge") or f"#{top.get('rank') or '-'}")
    goal = _esc(view.get("goalLabel") or "组卡")
    song = _esc(view.get("songSummary") or view.get("subject") or "")
    event = f"活动 {view.get('eventId')}" if view.get("eventId") else "无活动"
    consumption = _esc(view.get("consumptionText") or "")
    meta_line = " · ".join(part for part in (song, event, consumption) if part)

    elapsed = view.get("elapsedMs")
    elapsed_text = f"{elapsed / 1000:.1f}s" if isinstance(elapsed, (int, float)) else ""
    coverage = view.get("coverage") or {}
    coverage_text = ""
    if isinstance(coverage, dict) and coverage.get("total"):
        coverage_text = (
            f"覆盖 {coverage.get('covered', 0)}/{coverage.get('total')} 首"
            f"（已证明 {coverage.get('proven', 0)}）"
        )
    warning = "存档未覆盖全部持有卡" if view.get("coversAllOwnedCards") is False else ""
    footer_note = " · ".join(part for part in (elapsed_text, coverage_text, warning) if part)

    dataset = _esc(str(view.get("dataset") or "")[:12])
    commit = _esc(str(view.get("commit") or "")[:12])
    attribution = _esc(
        str(view.get("attribution") or "Team-building algorithm from Haneoka — https://haneoka.org")
    )
    power_block = (
        f'<div class="right"><div class="k">{_esc(view.get("powerLabel") or "综合力")}</div>'
        f'<div class="v blue">{_esc(view.get("powerValue"))}</div></div>'
        if view.get("powerValue")
        else ""
    )

    return f"""<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=1200">
<style>
:root{{
  --bg-top:#f9f9ff;--bg-bottom:#edeef6;--card:#ffffff;--subtle:#f3f3fb;
  --chip:#dce2f9;--primary:#3f5f90;--on-primary:#ffffff;--primary-soft:#d6e3ff;
  --text:#191c22;--muted:#434750;--border:#c3c6d2;--ok:#1d6b45;--warn:#8a5a12;
}}
*{{box-sizing:border-box}}
body{{margin:0;background:linear-gradient(135deg,var(--bg-top),var(--bg-bottom));color:var(--text);
font-family:"Noto Sans SC","Microsoft YaHei","PingFang SC","Hiragino Sans GB",sans-serif}}
.page{{width:1200px;padding:32px 40px}}
.card{{background:var(--card);border:1.5px solid var(--border);border-radius:28px;padding:30px 32px 24px;
box-shadow:0 18px 44px rgba(25,28,34,.08)}}
.header{{display:flex;align-items:center;gap:10px;flex-wrap:wrap}}
.badge{{display:inline-flex;align-items:center;height:42px;padding:0 16px;border-radius:14px;
font-size:22px;font-weight:800;letter-spacing:.01em}}
.badge.rank{{background:var(--primary);color:var(--on-primary)}}
.badge.goal{{height:36px;background:var(--primary-soft);color:#001b3d;font-size:18px;font-weight:700;border-radius:12px}}
.badge.proof{{height:36px;background:var(--chip);color:var(--text);font-size:18px;font-weight:600;border-radius:12px}}
.badge.proof.ok{{background:#d9f2e4;color:var(--ok)}}
.badge.proof.warn{{background:#fbecd2;color:var(--warn)}}
.brand{{margin-left:auto;font-size:16px;font-weight:800;color:var(--muted);letter-spacing:.08em}}
.song{{margin-top:14px;color:var(--muted);font-size:18px;font-weight:500}}
.hero{{margin-top:16px;background:var(--subtle);border:1px solid var(--border);border-radius:20px;
padding:18px 24px;display:flex;justify-content:space-between;align-items:center;gap:24px}}
.hero .k{{font-size:15px;color:var(--muted);font-weight:600}}
.hero .v{{font-size:38px;font-weight:800;line-height:1.15;margin-top:4px}}
.hero .v.blue{{color:var(--primary);font-size:30px}}
.hero .right{{text-align:right}}
.section{{margin-top:20px;font-size:17px;font-weight:800;color:var(--muted)}}
.members{{margin-top:8px;display:grid;grid-template-columns:repeat(5,1fr);gap:14px}}
.member{{position:relative;background:var(--subtle);border:1px solid var(--border);border-radius:18px;padding:10px;min-width:0}}
.member.leader{{background:var(--primary-soft);border:2px solid var(--primary)}}
.art{{position:relative;aspect-ratio:1/1;border-radius:14px;overflow:hidden;
background:var(--c);background:linear-gradient(160deg,color-mix(in srgb,var(--c) 55%,#ffffff),color-mix(in srgb,var(--c) 22%,#ffffff))}}
.art img{{position:relative;z-index:2;width:100%;height:100%;object-fit:cover;display:block}}
.initial{{position:absolute;inset:0;display:grid;place-items:center;font-size:42px;font-weight:800;color:#ffffffcc;z-index:1}}
.slot{{position:absolute;top:16px;left:16px;z-index:3;background:#191c22c2;color:#fff;font-size:13px;
font-weight:800;padding:3px 8px;border-radius:8px}}
.member.leader .slot{{background:var(--primary)}}
.member .name{{margin-top:9px;font-size:16px;font-weight:800;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}}
.member .sub{{color:var(--muted);font-size:12px;height:16px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}}
.member .meta{{margin-top:3px;color:var(--primary);font-size:13px;font-weight:700;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}}
.snaps{{margin-top:8px;display:grid;grid-template-columns:repeat(5,1fr);gap:14px}}
.snap{{display:flex;align-items:center;gap:10px;background:var(--subtle);border:1px solid var(--border);
border-radius:16px;padding:10px;min-height:88px;min-width:0}}
.snap.empty{{justify-content:center;color:var(--muted);font-size:14px;border-style:dashed}}
.snap-art{{width:68px;height:68px;border-radius:12px;overflow:hidden;flex:none;
background:var(--c);background:linear-gradient(160deg,color-mix(in srgb,var(--c) 55%,#ffffff),color-mix(in srgb,var(--c) 22%,#ffffff))}}
.snap-art img{{width:100%;height:100%;object-fit:cover;display:block}}
.snap-text{{min-width:0}}
.snap .name{{font-size:14px;font-weight:800;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}}
.snap .meta{{margin-top:3px;color:var(--muted);font-size:13px;font-weight:600}}
.others{{margin-top:18px}}
.other-row{{display:flex;align-items:center;gap:12px;background:var(--subtle);border:1px solid var(--border);
border-radius:12px;padding:8px 12px;margin-top:8px;font-size:14px}}
.row-rank{{font-weight:800;color:var(--primary);min-width:52px}}
.row-deck{{display:flex;flex-direction:column;gap:3px;flex:none}}
.row-team{{display:flex;gap:4px;flex:none}}
.row-snaps{{display:flex;gap:4px}}
.row-snap{{width:44px;height:25px;border-radius:5px;overflow:hidden;background:#e6e8f2;
box-shadow:0 0 0 1px rgba(25,28,34,.08)}}
.row-snap img{{width:100%;height:100%;object-fit:cover;display:block}}
.row-snap.empty{{background:transparent;border:1px dashed #c9ced8;box-shadow:none}}
.row-slot{{width:44px;text-align:center}}
.row-art{{position:relative;width:44px;height:44px;border-radius:10px;overflow:hidden;background:#e6e8f2;
box-shadow:0 0 0 1px rgba(25,28,34,.08)}}
.row-art img{{width:100%;height:100%;object-fit:cover;display:block}}
.row-art .ph{{position:absolute;inset:0;display:grid;place-items:center;font-size:16px;font-weight:800;color:#8b97ab}}
.row-slot.leader .row-art{{box-shadow:0 0 0 2px var(--primary)}}
.row-slot .n{{margin-top:2px;font-size:8.5px;line-height:1.2;color:var(--muted);font-weight:700;
white-space:nowrap;overflow:hidden;text-overflow:ellipsis}}
.row-power{{font-weight:700;min-width:112px}}
.row-score{{color:var(--text);font-weight:700;min-width:112px}}
.row-metric{{color:var(--text);font-weight:700;min-width:84px}}
.row-bonus{{color:var(--muted);min-width:84px;margin-left:auto;text-align:right}}
.row-names{{color:var(--muted);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;max-width:520px}}
.footer{{margin-top:20px;border-top:1px solid var(--border);padding-top:12px;display:flex;justify-content:space-between;
gap:20px;color:var(--muted);font-size:12px}}
.footer .note{{color:var(--muted)}}
.footer .right{{text-align:right;white-space:nowrap}}
</style></head>
<body><div class="page"><div class="card">
  <div class="header">
    <span class="badge rank">{rank}</span>
    <span class="badge goal">{goal}</span>
    <span class="badge proof {proof_class}">{proof}</span>
    <span class="brand">Our Notes Bot</span>
  </div>
  <div class="song">{meta_line}</div>
  <div class="hero">
    <div><div class="k">{_esc(view.get("metricLabel") or "收益")}</div>
      <div class="v">{_esc(view.get("metricValue") or "-")}</div></div>
    {power_block}
  </div>
  <div class="section">成员</div>
  <div class="members">{members}</div>
  <div class="section">Snap</div>
  <div class="snaps">{snaps}</div>
  {f'<div class="others"><div class="section">其他候选</div>{others}</div>' if others else ''}
  <div class="footer">
    <div>{attribution}</div>
    <div class="right">{footer_note}<br>dataset {dataset} · {commit}</div>
  </div>
</div></div></body></html>"""


def render_options(timeout: int, width: int, scale: str) -> dict[str, Any]:
    return {
        "type": "png",
        "full_page": True,
        "viewport_width": int(width),
        # Not a cap: full_page grows to the real document height.
        "viewport_height": 200,
        "device_scale_factor_level": scale,
        "animations": "disabled",
        "caret": "hide",
        "timeout": max(15, int(timeout)) * 1000,
    }


def _decode_json(raw: bytes, endpoint: str) -> bytes:
    try:
        payload = json.loads(raw.decode("utf-8"))
    except Exception as exc:  # noqa: BLE001
        raise DeckRenderError("渲染服务返回了无法识别的内容") from exc
    if not isinstance(payload, dict):
        raise DeckRenderError("渲染服务返回了无法识别的内容")
    for key in ("data", "image", "base64"):
        value = payload.get(key)
        if isinstance(value, str) and value:
            if value.startswith("data:image"):
                value = value.split(",", 1)[-1]
            try:
                return base64.b64decode(value)
            except Exception:  # noqa: BLE001
                continue
    raise DeckRenderError(f"渲染服务返回了未知格式: {str(payload)[:200]}")


async def render_direct(
    html_text: str,
    endpoint: str,
    timeout: int,
    width: int,
    scale: str,
    output_dir: Path,
    prefix: str = "deck",
) -> Path:
    endpoint = endpoint.rstrip("/")
    if endpoint.endswith("/text2img/generate"):
        urls = [endpoint]
    elif endpoint.endswith("/text2img"):
        urls = [f"{endpoint}/generate"]
    else:
        urls = [f"{endpoint}/text2img/generate", f"{endpoint}/html"]
    payload = {"html": html_text, "options": render_options(timeout, width, scale)}
    last_error: Exception | None = None
    async with httpx.AsyncClient(timeout=max(15, int(timeout))) as client:
        for url in urls:
            try:
                response = await client.post(url, json=payload)
            except Exception as exc:  # noqa: BLE001 - try the next endpoint shape
                last_error = exc
                continue
            if response.status_code == 404:
                last_error = DeckRenderError(f"HTTP 404: {url}")
                continue
            if response.status_code >= 400:
                raise DeckRenderError(f"HTTP {response.status_code}: {response.text[:300]}")
            content_type = response.headers.get("content-type", "")
            if content_type.startswith("image/"):
                raw = response.content
            else:
                raw = _decode_json(response.content, endpoint)
            return _save_image(raw, output_dir, prefix)
    raise DeckRenderError(f"无法连接渲染服务 {endpoint}: {last_error}")


def _save_image(raw: bytes, output_dir: Path, prefix: str) -> Path:
    if not raw:
        raise DeckRenderError("渲染服务返回了空图片")
    output_dir.mkdir(parents=True, exist_ok=True)
    name = f"{prefix}-{time.strftime('%Y%m%d-%H%M%S')}-{uuid.uuid4().hex[:8]}.png"
    path = output_dir / name
    path.write_bytes(raw)
    _cleanup(output_dir, prefix)
    return path


def _cleanup(output_dir: Path, prefix: str, keep: int = 50) -> None:
    try:
        files = sorted(
            output_dir.glob(f"{prefix}-*.png"),
            key=lambda item: item.stat().st_mtime,
            reverse=True,
        )
    except OSError:
        return
    for path in files[keep:]:
        try:
            path.unlink()
        except OSError:
            continue


def scale_order(scale: str) -> tuple[str, ...]:
    return _SCALE_ORDER.get(scale, _SCALE_ORDER["high"])
