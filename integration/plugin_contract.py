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
from urllib.parse import quote


def loopback_only(event, args):
    """Prevent accidental service access; this is not a sandbox for untrusted code."""
    if event in {"socket.connect", "socket.sendto"}:
        sock, address = args
        if sock.family not in {socket.AF_INET, socket.AF_INET6}:
            # Block Unix-domain sockets too (e.g. /var/run/docker.sock on CI
            # runners); loopback contract tests only use IPv4/IPv6 loopback.
            raise RuntimeError("contract tests may only connect to numeric loopback addresses")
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

    async def check_private(profile_id):
        platform = "bot:0123456789abcdef0123456789ab"
        sender = "contract-user"
        region = "tw"
        revision = "contract-fixture-v1"
        has_owner_client = hasattr(cloud, "save_access")
        if has_owner_client:
            from astrbot_plugin_bdon.bdon.owner import Actor

            actor = Actor(platform, sender, True)

        async def scoped(method, path, *, body=None, params=None, scope_region=region, private=True, user=sender):
            if has_owner_client:
                return await cloud.request(
                    method, path, json_body=body, params=params,
                    actor=Actor(platform, user, private), region=scope_region,
                )
            # The CI-pinned pre-O-02 client still checks denial. Use generic
            # JSON for its positive case without patching or subclassing it.
            import aiohttp

            headers = {
                "Authorization": "Bearer " + settings["api_key"],
                "X-BDON-Platform": platform,
                "X-BDON-Sender": user,
                "X-BDON-Audience": "private" if private else "group",
            }
            if scope_region is not None:
                headers["X-BDON-Region"] = scope_region
            async with aiohttp.ClientSession(timeout=aiohttp.ClientTimeout(total=5), headers=headers) as session:
                async with session.request(method, settings["cloud_url"] + path, json=body, params=params) as response:
                    payload = await response.json()
                    if response.status >= 400:
                        error = payload["error"]
                        raise CloudError(error["message"], status=response.status, code=error["code"])
                    return payload

        if has_owner_client:
            binding = await cloud.create_binding(platform, sender, region, profile_id, actor=actor)
            assert (await cloud.list_bindings(platform, sender, actor=actor, region=region))[0]["id"] == binding["id"]
        else:
            binding = await scoped("POST", "/v1/bindings", body={
                "platform": platform, "platformUserId": sender, "region": region, "profileId": profile_id,
            })
            path = f"/v1/bindings/{quote(platform, safe='')}/{quote(sender, safe='')}"
            assert (await scoped("GET", path))["bindings"][0]["id"] == binding["id"]
        binding_id = binding["id"]
        access_path = f"/v1/bindings/{binding_id}/save-access"
        progression_path = f"/v1/saves/progression/{binding_id}"
        import_path = "/v1/saves/import"
        job_path = "/v1/deck/jobs"

        async def check_access(snapshot_version):
            expected = {
                "bindingId": binding_id, "region": region, "profileId": profile_id,
                "generation": 1, "snapshotVersion": snapshot_version, "proofVersion": revision,
                "stale": False,
            }
            assert await scoped("GET", access_path) == expected
            if has_owner_client:
                parsed = await cloud.save_access(binding_id, actor=actor, region=region)
                assert parsed.matches(expected)
            return {key: value for key, value in expected.items() if key != "stale"}

        await check_access(0)
        await expect_error(scoped("GET", access_path, private=False), 403, "proof_required")
        await expect_error(scoped("GET", progression_path), 404, "not_found")
        if has_owner_client:
            summary = await cloud.import_save(binding_id, actor=actor, region=region)
            saved = await cloud.save_progression(binding_id, actor=actor, region=region, auto_import=False)
            job = await cloud.create_deck_job(
                binding_id=binding_id, event_id=42, song_id=7, difficulty="expert",
                goal={"kind": "power"}, actor=actor, region=region,
            )
        else:
            summary = await scoped("POST", import_path, body={"bindingId": binding_id})
            saved = await scoped("GET", progression_path)
            job = await scoped("POST", job_path, body={"bindingId": binding_id, "eventId": 42})
        assert (summary["saveServer"], summary["accountId"], summary["memberCardIds"]) == ("intl", "51", [101])
        assert saved["sha256"] == summary["sha256"] and saved["characterExps"] == {"1": 1000}
        stamp = await check_access(1)
        for payload in (summary, saved):
            assert all(payload[key] == value for key, value in stamp.items())
        assert job["status"] == "unavailable"
        assert all(job[key] == value for key, value in stamp.items() if key != "profileId")
        job_path += "/" + job["id"]
        if has_owner_client:
            assert await cloud.get_deck_job(job["id"], actor=actor) == job
        else:
            assert await scoped("GET", job_path, scope_region=None) == job
        await expect_error(scoped("GET", job_path, scope_region="jp"), 403, "proof_required")
        await expect_error(scoped("GET", job_path, scope_region=None, user="other-user"), 403, "proof_required")

        if has_owner_client:
            refreshed = await cloud.save_progression(binding_id, refresh=True, auto_import=False, actor=actor, region=region)
        else:
            refreshed = await scoped("GET", progression_path, params={"refresh": "1"})
        assert refreshed["characterExps"] == {"1": 2000}, "refresh must read the changed fixture"
        inventory = await scoped("GET", f"/v1/inventory/{binding_id}")
        assert inventory["sha256"] == refreshed["sha256"] != summary["sha256"]
        assert inventory["memberCardIds"] == [102]
        stamp = await check_access(2)
        for payload in (refreshed, inventory):
            assert all(payload[key] == value for key, value in stamp.items())
        await expect_error(scoped("GET", job_path, scope_region=None), 403, "proof_required")
        for payload in (summary, saved, refreshed, inventory):
            assert "_player" not in payload and "fixture-internal-only" not in json.dumps(payload)

    cloud = CloudClient(settings["cloud_url"], settings["api_key"], timeout=5)
    disabled = CloudClient(settings["disabled_url"], settings["api_key"], timeout=5)
    anonymous = CloudClient(settings["cloud_url"], timeout=5)
    try:
        profile_id = "20000000001"
        await expect_error(anonymous.profile("tw", profile_id), 401, "unauthorized")
        profile = await cloud.profile("tw", profile_id)
        assert (profile.player_id, profile.rank_exp) == ("contract-player", 321)
        from astrbot_plugin_bdon.bdon.owner import Actor

        canonical_actor = Actor("qq", "contract-user", True)
        binding = await cloud.create_binding(
            "qq", "contract-user", "TW", profile_id, actor=canonical_actor
        )
        binding_id = binding["id"]
        assert (
            await cloud.list_bindings("qq", "contract-user", actor=canonical_actor)
        )[0]["id"] == binding_id
        await expect_error(cloud.import_save(binding_id), 403, "proof_required")
        await expect_error(cloud.save_progression(binding_id, auto_import=True), 403, "proof_required")
        await check_private(profile_id)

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
    print("CloudClient contract passed: public auth/profile, denied unscoped saves, scoped save/deck versions, ranking and legacy fallback")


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
