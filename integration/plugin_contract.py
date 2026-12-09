"""Offline contract driver, invoked by cloud_contract_test.go with python -I -B."""

import asyncio
import importlib.machinery
import importlib.util
import ipaddress
import json
import logging
from pathlib import Path
import socket
import sys
from types import ModuleType, SimpleNamespace


def loopback_only(event, args):
    """Prevent accidental service access; this is not a sandbox for untrusted code."""
    if event in {"socket.connect", "socket.sendto"}:
        sock, address = args
        if sock.family not in {socket.AF_INET, socket.AF_INET6}:
            return
        host = address[0]
    elif event in {"socket.getaddrinfo", "socket.gethostbyname", "socket.gethostbyaddr"}:
        host = args[0]
        if host is None:
            return
    else:
        return
    try:
        if ipaddress.ip_address(host).is_loopback:
            return
    except ValueError:
        pass
    raise RuntimeError("contract tests may only connect to numeric loopback addresses")


def expose_plugin(root):
    # The checkout can have any directory name; retain the package name that
    # plugin modules/tests use without adding its root to Python's import path.
    name = "astrbot_plugin_bdon"
    init = root / "__init__.py"
    if init.is_file():
        spec = importlib.util.spec_from_file_location(name, init)
    else:
        spec = importlib.machinery.ModuleSpec(name, loader=None, is_package=True)
        spec.submodule_search_locations = [str(root)]
    sys.modules[name] = package = importlib.util.module_from_spec(spec)
    if init.is_file():
        spec.loader.exec_module(package)


def stub_astrbot():
    # Only the host framework is stubbed. Import the real plugin fallback helper
    # from main.py and keep the actual aiohttp-backed CloudClient untouched.
    astrbot = ModuleType("astrbot")
    api = ModuleType("astrbot.api")
    api.logger = logging.getLogger("plugin-contract")
    api.AstrBotConfig = dict
    event = ModuleType("astrbot.api.event")
    event.AstrMessageEvent = type("AstrMessageEvent", (), {})
    event.filter = SimpleNamespace(regex=lambda _pattern: lambda fn: fn)
    star = ModuleType("astrbot.api.star")
    star.Context = type("Context", (), {})
    star.Star = type("Star", (), {})
    sys.modules.update({module.__name__: module for module in (astrbot, api, event, star)})


async def check_http(settings):
    from astrbot_plugin_bdon.bdon.cloud import CloudClient, CloudError
    from astrbot_plugin_bdon.main import _ranking_line_or_snapshot

    async def expect_error(request, status, code):
        try:
            await request
        except CloudError as exc:
            assert (exc.status, exc.code) == (status, code), (
                f"expected HTTP {status} {code}; got HTTP {exc.status} {exc.code}"
            )
        else:
            raise AssertionError(f"expected HTTP {status} {code}, but request succeeded")

    cloud = CloudClient(settings["cloud_url"], settings["api_key"], timeout=5)
    disabled = CloudClient(settings["disabled_url"], settings["api_key"], timeout=5)
    anonymous = CloudClient(settings["cloud_url"], timeout=5)
    try:
        profile_id = "20000000001"
        await expect_error(anonymous.profile("tw", profile_id), 401, "unauthorized")
        profile = await cloud.profile("tw", profile_id)
        assert (profile.player_id, profile.rank_exp) == ("contract-player", 321)
        binding = await cloud.create_binding("qq", "contract-user", "TW", profile_id)
        binding_id = binding["id"]
        assert (await cloud.list_bindings("qq", "contract-user"))[0]["id"] == binding_id
        await expect_error(cloud.save_progression(binding_id, auto_import=False), 404, "not_found")
        summary = await cloud.import_save(binding_id)
        assert (summary["saveServer"], summary["memberCardIds"]) == ("intl", [101])
        saved = await cloud.save_progression(binding_id, auto_import=False)
        assert saved["sha256"] == summary["sha256"] and saved["characterExps"] == {"1": 1000}
        refreshed = await cloud.save_progression(binding_id, refresh=True, auto_import=False)
        assert refreshed["characterExps"] == {"1": 2000}, "refresh must read the changed fixture"
        inventory = await cloud.get_json(f"/v1/inventory/{binding_id}")
        assert inventory["sha256"] == refreshed["sha256"] != summary["sha256"]
        assert inventory["memberCardIds"] == [102]
        for payload in (summary, saved, refreshed, inventory):
            assert "_player" not in payload and "fixture-internal-only" not in json.dumps(payload)

        now = settings["now"]
        window = {"startAt": now - 7200, "endAt": now + 7200}
        events = [
            {"eventId": 42, "name": "Contract Event", "rankingEnabled": True, **window},
            {"eventId": 43, "name": "Disabled Event", "rankingEnabled": False, **window},
        ]
        assert (await cloud.sync_ranking_events("tw", events))["upserted"] == 2
        calendar = await cloud.get_json("/v1/ranking/events/tw", {"status": "ongoing"})
        by_id = {row["eventId"]: row for row in calendar["events"]}
        assert by_id[42]["rankingEnabled"] is True and by_id[43]["rankingEnabled"] is False
        assert by_id[43]["hasSamples"] is False

        ranks = "100,10,1,10"
        source, line = await _ranking_line_or_snapshot(cloud, "tw", 42, ranks)
        assert source == "line" and line["eventName"] == "Contract Event" and line["windowKnown"] is True
        tiers = line["tiers"]
        assert [(row["rank"], row["score"]) for row in tiers] == [(1, 120), (10, 60), (100, None)], (
            "line must expose the sampled scores in canonical rank order"
        )
        assert tiers[0]["delta"] == 20 and tiers[2]["missing"] is True
        history = await cloud.ranking_history("tw", 42, ranks, step="raw")
        assert history["step"] == "raw" and history["gapsAvailable"] is True
        assert [(row["rank"], [p["score"] for p in row["points"]]) for row in history["series"]] == [
            (1, [100, 120]), (10, [60]), (100, []),
        ]
        await expect_error(_ranking_line_or_snapshot(cloud, "tw", 42, "0"), 400, "invalid_request")
        await expect_error(disabled.ranking_line("tw", 42), 503, "ranking_disabled")
        source, snapshot = await _ranking_line_or_snapshot(disabled, "tw", 42, "10,1,10")
        assert source == "snapshot" and snapshot["ranking"] == [{"rank": 1, "point": 125}, {"rank": 10, "point": 65}]
    finally:
        for client in (cloud, disabled, anonymous):
            await client.close()
    print("CloudClient contract passed: auth/profile, save import/read/refresh, ranking sync/read, disabled ranking and legacy fallback")


def main():
    mode, checkout = sys.argv[1:]
    root = Path(checkout).resolve(strict=True)
    sys.addaudithook(loopback_only)
    if mode == "http":
        stub_astrbot()
        expose_plugin(root)
        asyncio.run(check_http(json.load(sys.stdin)))
        return 0
    if mode == "pytest":
        import pytest

        expose_plugin(root)
        return pytest.main(["-q", "-rs", "-p", "no:cacheprovider", str(root / "tests")])
    raise ValueError("expected http or pytest mode")


if __name__ == "__main__":
    sys.exit(main())
