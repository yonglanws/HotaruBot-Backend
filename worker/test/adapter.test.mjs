import assert from "node:assert/strict";
import test from "node:test";
import {
  AdapterError,
  buildAccount,
  buildCardMeta,
  buildEngineRequest,
  compactResult,
  serverLine,
} from "../src/adapter.mjs";
import { buildCatalog } from "../src/catalog.mjs";

const DATASET_ID = "a".repeat(64);

function dataset() {
  const data = {
    format: "nnnotes.deck-data/1",
    provenance: { region: "tw" },
    master: {
      MasterVip: { columns: ["_id", "_vipRank"], rows: [[1, 1], [2, 2]] },
      MasterEvent: {
        columns: ["_id", "_eventItemId", "_startAt", "_endAt"],
        rows: [[1, 43, "2026/09/30 18:00:00", "2026/10/08 20:59:59"]],
      },
      MasterLiveMusic: {
        columns: [
          "_id",
          "_easyID",
          "_normalID",
          "_hardID",
          "_expertID",
          "_gekisouMission1",
          "_gekisouMission2",
          "_gekisouMission3",
        ],
        rows: [[100001, 10000100, 10000101, 10000102, 10000103, 1, 1, 1]],
      },
      MasterChallengeMusic: {
        columns: ["_id", "_eventId", "_liveMusicId"],
        rows: [[1, 1, 100001]],
      },
    },
    charts: [
      { scoreId: 10000100 },
      { scoreId: 10000101 },
      { scoreId: 10000102 },
      { scoreId: 10000103 },
    ],
  };
  return { datasetId: DATASET_ID, line: "intl", region: "tw", data, bytes: Buffer.from("{}") };
}

function player() {
  return {
    _memberCards: [{ _masterId: 1 }],
    _supportCards: [{ _masterId: 1 }],
    _characters: [{ _masterId: 1 }],
    _memory: {},
  };
}

test("serverLine maps regions to dataset lines", () => {
  assert.equal(serverLine("jp"), "jp");
  assert.equal(serverLine("tw"), "intl");
  assert.equal(serverLine("en"), "intl");
  assert.equal(serverLine("kr"), "intl");
  assert.equal(serverLine("INTL"), "intl");
  assert.throws(() => serverLine("xx"), AdapterError);
});

test("buildCatalog lists events, difficulties and luck", () => {
  const catalog = buildCatalog(dataset().data);
  assert.deepEqual(catalog.events.map((event) => event.id), [1]);
  assert.equal(catalog.eventById.get(1).itemId, 43);
  assert.deepEqual(catalog.musicById.get(100001).difficulties, [
    "easy",
    "normal",
    "hard",
    "expert",
  ]);
  assert.equal(catalog.musicById.get(100001).hasLuck, false);
  assert.deepEqual(catalog.challengeMusics, [
    { id: 1, eventId: 1, musicId: 100001, musicType: null, missions: [0, 0, 0] },
  ]);
});

test("buildAccount wraps the player and marks coverage complete", () => {
  const account = buildAccount({ player: player() }, dataset());
  assert.equal(account.format, "ournotes.account/1");
  assert.equal(account.datasetId, DATASET_ID);
  assert.equal(account.server, "intl");
  assert.equal(account.declared._vip._rank, 1);
  assert.equal(account.revision, "cloud-save");
  assert.deepEqual(account.assumptions, []);
  assert.equal(account.coverage["_player._memberCards"], "complete");
  assert.equal(account.coverage["_player._bandItems"], "complete");
  assert.equal(account.coverage["_player._memory._musicGroups"], "complete");
  assert.equal("_player._memory" in account.coverage, false);
});

test("buildAccount unwraps a _player wrapper and honours vipRank", () => {
  const account = buildAccount({ player: { _player: player() }, goal: { vipRank: 2 } }, dataset());
  assert.equal(account.account._player._memberCards.length, 1);
  assert.equal(account.declared._vip._rank, 2);
  assert.throws(() => buildAccount({ player: { _player: {} } }, dataset()), AdapterError);
  assert.throws(
    () => buildAccount({ player: player(), goal: { vipRank: 9 } }, dataset()),
    AdapterError
  );
});

test("eventPoints builds a played reward request with a raw tick token", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, difficulty: "ex", goal: { kind: "eventPoints", consumption: 3 } },
    dataset(),
    buildCatalog(dataset().data),
    1_700_000_000_000
  );
  assert.equal(built.request.goal.kind, "freeLive");
  assert.equal(built.request.goal.musicId, 100001);
  assert.equal(built.request.goal.difficulty, "expert");
  assert.deepEqual(built.request.metric, { kind: "eventPoints", eventId: 1, consumption: 3 });
  assert.deepEqual(built.request.eventIds, [1]);
  assert.equal(built.request.manualEvent, true);
  assert.equal(built.request.eventContext.resultClock.kind, "played");
  assert.equal(built.request.eventContext.resultClock.liveStartJstTicks, null);
  assert.match(built.requestText, /"serverNowJstTicks":\d{18}/);
  assert.doesNotMatch(built.requestText, /"serverNowJstTicks":"/);
  assert.equal(built.request.k, 5);
  assert.equal(built.request.limits.timeLimitMs, 10_000);

  const defaulted = buildEngineRequest(
    { eventId: 1, songId: 100001, difficulty: "", goal: { kind: "eventPoints" } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(defaulted.request.goal.difficulty, "expert");
});

test("eventPointsSkip uses the skip clock", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, goal: { kind: "eventPointsSkip" } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "skip");
  assert.equal(built.request.eventContext.resultClock.kind, "skip");
  assert.equal("liveStartJstTicks" in built.request.eventContext.resultClock, false);
});

test("eventItems resolves the event item id", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, goal: { kind: "eventItems" } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.deepEqual(built.request.metric, {
    kind: "eventItems",
    eventId: 1,
    resourceType: 1,
    resourceId: 43,
    consumption: 0,
  });
});

test("score and power requests omit event context", () => {
  const catalog = buildCatalog(dataset().data);
  const score = buildEngineRequest(
    { songId: 100001, goal: { kind: "score" } },
    dataset(),
    catalog
  );
  assert.deepEqual(score.request.metric, { kind: "score" });
  assert.equal("eventContext" in score.request, false);
  assert.equal("eventIds" in score.request, false);

  const power = buildEngineRequest({ goal: { kind: "power" } }, dataset(), catalog);
  assert.deepEqual(power.request.goal, { kind: "power" });
  assert.equal("metric" in power.request, false);
});

test("cross-song requests carry musicIds", () => {
  const base = dataset();
  base.data.master.MasterLiveMusic.rows.push([100002, 10000200, 10000201, 10000202, 10000203, 1, 1, 1]);
  base.data.charts.push(
    { scoreId: 10000200 },
    { scoreId: 10000201 },
    { scoreId: 10000202 },
    { scoreId: 10000203 }
  );
  const built = buildEngineRequest(
    { goal: { kind: "score", musicIds: [100001, 100002] } },
    base,
    buildCatalog(base.data)
  );
  assert.deepEqual(built.request.goal.musicIds, [100001, 100002]);
  assert.equal("musicId" in built.request.goal, false);
});

test("invalid inputs are rejected", () => {
  const catalog = buildCatalog(dataset().data);
  const cases = [
    [{ eventId: 99, songId: 100001, goal: { kind: "eventPoints" } }, "unknown_event"],
    [{ eventId: 1, songId: 999999, goal: { kind: "eventPoints" } }, "unknown_song"],
    [{ eventId: 1, songId: 100001, goal: { kind: "eventPoints", consumption: 11 } }, "invalid_request"],
    [{ eventId: 1, songId: 100001, goal: { kind: "eventPoints", aggregation: "max" } }, "invalid_request"],
    [{ eventId: 1, songId: 100001, goal: { kind: "eventPoints", musicIds: [100001] } }, "invalid_request"],
    [{ songId: 100001, goal: { kind: "eventPoints" } }, "invalid_request"],
    [{ eventId: 1, goal: { kind: "eventPoints" } }, "invalid_request"],
    [{ songId: 100001, difficulty: "lunatic", goal: { kind: "score" } }, "invalid_request"],
    [{ songId: 100001, goal: { kind: "nope" } }, "invalid_request"],
  ];
  for (const [request, code] of cases) {
    assert.throws(
      () => buildEngineRequest(request, dataset(), catalog),
      (error) => error instanceof AdapterError && error.code === code,
      JSON.stringify(request)
    );
  }
});

test("compactResult keeps the bot-facing fields", () => {  const compact = compactResult(
    {
      status: "ok",
      engine: { name: "untrusted", commit: "bogus", patchSha256: "bogus", source: "bogus" },
      errors: [],
      missing: [],
      result: {
        phase: "done",
        exitReason: "complete",
        elapsedMs: 12,
        optimality: { proven: true, lowerBound: 31, upperBound: 31 },
        account: { cards: { coversAllOwnedCards: true } },
        teams: [
          {
            rank: 1,
            rankCertified: true,
            power: 57447,
            value: {
              score: 234665,
              interval: { lower: 234600, upper: 234700 },
              payoff: {
                score: 31,
                exact: { numerator: "3720", denominator: "120" },
                interval: { lower: 30, upper: 32 },
              },
            },
            bonusPercent: 110,
            leader: { member: 12, snap: 70 },
            others: [{ member: 15, snap: 51 }, { member: 11, snap: 61 }],
            layout: { members: [15, 11, 12], snaps: [51, 61, 70] },
            song: { musicId: 100001, difficulty: "expert" },
            orders: {
              count: 120,
              min: { score: 230000, order: [12, 15, 11] },
              median: { score: 234000, order: [15, 12, 11] },
              max: { score: 238000, order: [11, 12, 15] },
            },
            bestOrder: { score: 238000, order: [11, 12, 15] },
            levels: [{ value: 31, terms: [31, 0] }],
          },
        ],
        goal: { kind: "event" },
        metric: { kind: "combined", levels: [[{ kind: "eventPoints", weight: 1 }]] },
        aggregation: "expected",
      },
    },
    {
      line: "intl",
      region: "tw",
      datasetId: DATASET_ID,
      engineName: "ournotes-deck",
      engineVersion: "0.0.12",
      engineSource: "s",
      commit: "c",
      patchSha256: "p",
    }
  );
  assert.equal(compact.status, "ok");
  assert.equal(
    compact.attribution,
    "Deck search by ournotes-deck — https://github.com/StarMoe-org/ournotes-deck"
  );
  assert.equal(compact.engine.name, "ournotes-deck");
  assert.equal(compact.engine.commit, "c");
  assert.equal(compact.engine.source, "s");
  assert.equal(compact.result.proven, true);
  assert.equal(compact.result.teams[0].rankCertified, true);
  assert.deepEqual(compact.result.teams[0].members, [12, 15, 11]);
  assert.deepEqual(compact.result.teams[0].snaps, [70, 51, 61]);
  assert.equal(compact.result.teams[0].payoff, 31);
  assert.deepEqual(compact.result.teams[0].payoffExact, { numerator: "3720", denominator: "120" });
  assert.deepEqual(compact.result.teams[0].interval, { lower: 234600, upper: 234700 });
  assert.deepEqual(compact.result.teams[0].payoffInterval, { lower: 30, upper: 32 });
  assert.equal(compact.result.teams[0].bonusPercent, 110);
  assert.equal(compact.result.teams[0].orders.count, 120);
  assert.deepEqual(compact.result.teams[0].bestOrder.order, [11, 12, 15]);
  assert.equal(compact.result.teams[0].levels[0].value, 31);
  assert.deepEqual(compact.result.levels, [[{ kind: "eventPoints", weight: 1 }]]);
});

test("compactResult uses verified runtime metadata instead of engine-supplied overrides", () => {
  const compact = compactResult(
    {
      status: "ok",
      engine: {
        name: "",
        version: "9.9.9",
        commit: "evil",
        source: "https://evil.example",
        wasmSha256: "0".repeat(64),
      },
    },
    {
      line: "intl",
      region: "tw",
      datasetId: DATASET_ID,
      engineName: "verified-engine",
      engineVersion: "0.0.12",
      engineSource: "https://github.com/StarMoe-org/ournotes-deck",
      commit: "c0ffee",
      wasmSha256: "a".repeat(64),
    }
  );
  assert.deepEqual(compact.engine, {
    name: "verified-engine",
    version: "0.0.12",
    commit: "c0ffee",
    source: "https://github.com/StarMoe-org/ournotes-deck",
    wasmSha256: "a".repeat(64),
  });
});

test("compactResult derives rankCertified from proven when the engine omits it", () => {
  const compact = compactResult(
    {
      status: "ok",
      result: {
        optimality: { proven: false },
        teams: [
          { rank: 1, power: 1, layout: { members: [1, 2, 3, 4, 5], snaps: [null, null, null, null, null] } },
        ],
      },
    },
    { line: "intl", region: "tw", datasetId: DATASET_ID }
  );
  assert.equal(compact.result.proven, false);
  assert.equal(compact.result.teams[0].rankCertified, false);
});

test("battleLive carries rank, room and event context", () => {
  const built = buildEngineRequest(
    {
      eventId: 1,
      songId: 100001,
      goal: { kind: "battle", metric: "eventPoints", consumption: 3, rank: 2 },
    },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "battleLive");
  assert.equal(built.request.goal.rank, 2);
  assert.deepEqual(built.request.room, { mode: "battle", players: 5, othersAverageScore: null });
  assert.deepEqual(built.request.metric, { kind: "eventPoints", eventId: 1, consumption: 3 });
  assert.equal(built.request.eventContext.resultClock.kind, "played");
});

test("missionLive omits ranks so the engine uses first place", () => {
  const built = buildEngineRequest(
    { songId: 100001, goal: { kind: "mission" } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "missionLive");
  assert.equal("ranks" in built.request.goal, false);
  assert.deepEqual(built.request.metric, { kind: "score" });
  assert.equal("eventContext" in built.request, false);
});

test("challengeLive resolves the challenge song from the event", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, goal: { kind: "challenge", consumption: 0 } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "challengeLive");
  assert.equal(built.request.goal.challengeMusicId, 1);
  assert.equal(built.request.goal.difficulty, "expert");
  assert.equal("musicId" in built.request.goal, false);
  assert.deepEqual(built.request.metric, { kind: "score" });
  assert.equal("eventContext" in built.request, false);
});

test("challenge event rewards spend CP and require a challenge song", () => {
  const built = buildEngineRequest(
    {
      eventId: 1,
      songId: 100001,
      goal: { kind: "challenge", metric: "eventPoints", consumption: 200 },
    },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "challengeLive");
  assert.deepEqual(built.request.metric, {
    kind: "eventPoints",
    eventId: 1,
    consumption: 200,
  });
  assert.equal(built.request.eventContext.resultClock.kind, "played");
  assert.throws(
    () =>
      buildEngineRequest(
        {
          eventId: 1,
          songId: 100001,
          goal: { kind: "challenge", metric: "eventPoints", consumption: 0 },
        },
        dataset(),
        buildCatalog(dataset().data)
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
});

test("challengePoints uses a normal live and a played clock", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, goal: { kind: "cp", consumption: 3 } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "freeLive");
  assert.equal("challengeMusicId" in built.request.goal, false);
  assert.deepEqual(built.request.metric, {
    kind: "challengePoints",
    eventId: 1,
    consumption: 3,
  });
  assert.equal(built.request.eventContext.resultClock.kind, "played");
  assert.throws(
    () =>
      buildEngineRequest(
        { eventId: 1, songId: 100001, goal: { kind: "cp", consumption: 11 } },
        dataset(),
        buildCatalog(dataset().data)
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
  assert.throws(
    () =>
      buildEngineRequest(
        {
          eventId: 1,
          songId: 100001,
          goal: { kind: "challengeLive", metric: "challengePoints" },
        },
        dataset(),
        buildCatalog(dataset().data)
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
});

test("optional empty challengeMusicId values are treated as absent", () => {
  const catalog = buildCatalog(dataset().data);
  for (const empty of [null, "", 0, "0"]) {
    const built = buildEngineRequest(
      {
        eventId: 1,
        songId: 100001,
        goal: { kind: "skip", challengeMusicId: empty },
      },
      dataset(),
      catalog
    );
    assert.equal(built.request.goal.kind, "skip");
    assert.equal("challengeMusicId" in built.request.goal, false, JSON.stringify(empty));

    const withMusicIds = buildEngineRequest(
      {
        eventId: 1,
        goal: { kind: "skip", challengeMusicId: empty, musicIds: [100001] },
      },
      dataset(),
      catalog
    );
    assert.deepEqual(withMusicIds.request.goal.musicIds, [100001]);
    assert.equal("challengeMusicId" in withMusicIds.request.goal, false);

    const challengeLive = buildEngineRequest(
      {
        eventId: 1,
        songId: 100001,
        goal: { kind: "challengeLive", challengeMusicId: empty },
      },
      dataset(),
      catalog
    );
    assert.equal(challengeLive.request.goal.challengeMusicId, 1);
  }
  assert.throws(
    () =>
      buildEngineRequest(
        { eventId: 1, songId: 100001, goal: { kind: "skip", challengeMusicId: "abc" } },
        dataset(),
        catalog
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
});

test("challenge skip goals reject musicIds instead of silently dropping them", () => {
  assert.throws(
    () =>
      buildEngineRequest(
        {
          eventId: 1,
          goal: { kind: "skip", challengeMusicId: 1, musicIds: [100001] },
        },
        dataset(),
        buildCatalog(dataset().data)
      ),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "goal.musicIds"
  );
});

test("challengeSkip uses the skip clock", () => {
  const built = buildEngineRequest(
    { eventId: 1, songId: 100001, goal: { kind: "challengeSkip", consumption: 400 } },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.goal.kind, "skip");
  assert.equal(built.request.goal.challengeMusicId, 1);
  assert.equal("musicId" in built.request.goal, false);
  assert.deepEqual(built.request.metric, {
    kind: "eventPoints",
    eventId: 1,
    consumption: 400,
  });
  assert.equal(built.request.eventContext.resultClock.kind, "skip");
  assert.equal("liveStartJstTicks" in built.request.eventContext.resultClock, false);
});

test("aggregation, accuracy, constraints and time limits pass through", () => {
  const built = buildEngineRequest(
    {
      eventId: 1,
      songId: 100001,
      goal: {
        kind: "eventPoints",
        aggregation: "maximum",
        timeLimitMs: 10_000,
        accuracy: { greatFraction: 0.05, justFraction: 0.95, missEvery: 50 },
        leader: 12,
        includeMembers: [15],
        excludeMembers: [11],
        includeSnaps: [70],
        excludeSnaps: [51],
        bindings: [[12, 70]],
        noSnaps: false,
      },
    },
    dataset(),
    buildCatalog(dataset().data)
  );
  assert.equal(built.request.aggregation, "maximum");
  assert.equal(built.request.limits.timeLimitMs, 10_000);
  assert.deepEqual(built.request.goal.play, {
    kind: "pattern",
    greatFraction: 0.05,
    justFraction: 0,
    missEvery: 50,
  });
  assert.equal(built.request.constraints.leader, 12);
  assert.deepEqual(built.request.constraints.includeMembers, [15]);
  assert.deepEqual(built.request.constraints.excludeMembers, [11]);
  assert.deepEqual(built.request.constraints.includeSnaps, [70]);
  assert.deepEqual(built.request.constraints.excludeSnaps, [51]);
  assert.deepEqual(built.request.constraints.bindings, [[12, 70]]);
  assert.equal("noSnaps" in built.request.constraints, false);
  assert.throws(
    () =>
      buildEngineRequest(
        { eventId: 1, songId: 100001, goal: { kind: "eventPoints", timeLimitMs: 10_001 } },
        dataset(),
        buildCatalog(dataset().data)
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
});

test("accuracy play drops justFraction for non-Gekisou and keeps it for Gekisou", () => {
  const catalog = buildCatalog(dataset().data);
  const free = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", play: { greatFraction: 0.05, justFraction: 0.95 } } },
    dataset(),
    catalog
  );
  assert.deepEqual(free.request.goal.play, { greatFraction: 0.05 });

  const battle = buildEngineRequest(
    { songId: 100001, goal: { kind: "battle", play: { greatFraction: 0.05, justFraction: 0.95 } } },
    dataset(),
    catalog
  );
  assert.deepEqual(battle.request.goal.play, { greatFraction: 0.05, justFraction: 0.95 });

  const pattern = buildEngineRequest(
    { songId: 100001, goal: { kind: "battle", play: { kind: "pattern", greatFraction: 0.05, missEvery: 20 } } },
    dataset(),
    catalog
  );
  assert.deepEqual(pattern.request.goal.play, {
    kind: "pattern",
    greatFraction: 0.05,
    justFraction: 0.95,
    missEvery: 20,
  });
  assert.throws(
    () =>
      buildEngineRequest(
        {
          songId: 100001,
          goal: {
            kind: "score",
            accuracy: { greatFraction: 0.01 },
            play: { kind: "stream", stream: { frames: [0], judged: [] } },
          },
        },
        dataset(),
        catalog
      ),
    (error) => error instanceof AdapterError
  );
  const stream = buildEngineRequest(
    {
      songId: 100001,
      goal: { kind: "score", play: { kind: "stream", stream: { frames: [0], judged: [] } } },
    },
    dataset(),
    catalog
  );
  assert.equal(stream.request.goal.play.kind, "stream");
});

test("cross-song mean requests set multiSong", () => {
  const base = dataset();
  base.data.master.MasterLiveMusic.rows.push([100002, 10000200, 10000201, 10000202, 10000203, 1, 1, 1]);
  base.data.charts.push(
    { scoreId: 10000200 },
    { scoreId: 10000201 },
    { scoreId: 10000202 },
    { scoreId: 10000203 }
  );
  const built = buildEngineRequest(
    { goal: { kind: "battle", musicIds: [100001, 100002], multiSong: "mean" } },
    base,
    buildCatalog(base.data)
  );
  assert.deepEqual(built.request.goal.musicIds, [100001, 100002]);
  assert.equal(built.request.goal.multiSong, "mean");
  assert.equal(built.request.goal.kind, "battleLive");
});

test("buildCardMeta reads levels, ranks and skills from the save", () => {
  const base = dataset();
  base.data.master.MasterMemberCard = {
    columns: ["_id", "_characterID", "_rarity", "_cardType", "_memberCardLevelGroup"],
    rows: [[1, 1, 2, 5, 1]],
  };
  base.data.master.MasterMemberCardLevel = {
    columns: ["_id", "_group", "_level", "_exp"],
    rows: [[1, 1, 1, 0], [2, 1, 2, 70], [3, 1, 3, 210]],
  };
  const catalog = buildCatalog(base.data);
  const meta = buildCardMeta(
    {
      _memberCards: [{ _masterId: 1, _exp: 80, _rank: 3, _awakeCount: 1, _liveSkillLevel: 4, _performanceSkillLevel: 2 }],
      _supportCards: [{ _masterId: 1, _rank: 2 }],
    },
    catalog
  );
  assert.equal(meta.members[1].level, 2);
  assert.equal(meta.members[1].rank, 3);
  assert.equal(meta.members[1].awakeCount, 1);
  assert.equal(meta.members[1].liveSkillLevel, 4);
  assert.equal(meta.members[1].performanceSkillLevel, 2);
  assert.equal(meta.supports[1].rank, 2);
});

test("adapter rejects oversized collections before dispatch", () => {
  const base = dataset();
  const catalog = buildCatalog(base.data);
  const expectField = (payload, field) => {
    assert.throws(
      () => buildEngineRequest(payload, base, catalog),
      (error) => error instanceof AdapterError && error.field === field
    );
  };
  expectField(
    { goal: { kind: "score", musicIds: Array.from({ length: 101 }, () => 100001) } },
    "goal.musicIds"
  );
  expectField(
    { songId: 100001, goal: { kind: "score", includeMembers: Array.from({ length: 501 }, () => 1) } },
    "goal.includeMembers"
  );
  expectField(
    { songId: 100001, goal: { kind: "score", play: { kind: "stream", stream: { frames: Array(200001) } } } },
    "goal.play.stream.frames"
  );
  expectField(
    { songId: 100001, goal: { kind: "score", bindings: Array.from({ length: 51 }, () => [1, null]) } },
    "constraints.bindings"
  );
  expectField(
    { songId: 100001, goal: { kind: "score", seedJson: "x".repeat((1 << 20) + 1) } },
    "goal.seedJson"
  );
  assert.throws(
    () => buildAccount({ player: player(), goal: { rosterPreset: "unknownPreset" } }, base, catalog),
    (error) => error instanceof AdapterError && error.field === "goal.rosterPreset"
  );
});

test("allMax rosterPreset synthesizes full catalog without a save", () => {
  const base = dataset();
  base.data.master.MasterMemberCard = {
    columns: ["_id", "_characterID", "_rarity", "_cardType", "_memberCardLevelGroup", "_memberCardAwakeGroup", "_memberCardRankGroup"],
    rows: [[1, 1, 4, 5, 1, 1, 1], [2, 2, 3, 2, 1, 1, 1]],
  };
  base.data.master.MasterMemberCardLevel = {
    columns: ["_id", "_group", "_level", "_exp"],
    rows: [[1, 1, 1, 0], [2, 1, 80, 900000]],
  };
  base.data.master.MasterMemberCardLevelLimit = {
    columns: ["_id", "_rarity", "_awakeCount", "_limitLevel"],
    rows: [[1, 4, 2, 80], [2, 3, 2, 80]],
  };
  base.data.master.MasterMemberCardAwake = {
    columns: ["_id", "_group", "_awakeCount"],
    rows: [[1, 1, 1], [2, 1, 2]],
  };
  base.data.master.MasterMemberCardRank = {
    columns: ["_id", "_group", "_rank"],
    rows: [[1, 1, 1], [2, 1, 5]],
  };
  base.data.master.MasterSupportCard = {
    columns: ["_id", "_characterIDs", "_rarity", "_cardType", "_supportCardLevelGroup", "_supportCardRankGroup"],
    rows: [[10, [1, 3], 4, 5, 1, 1]],
  };
  base.data.master.MasterSupportCardLevel = {
    columns: ["_id", "_group", "_level", "_exp"],
    rows: [[1, 1, 1, 0], [2, 1, 70, 721000]],
  };
  base.data.master.MasterSupportCardRank = {
    columns: ["_id", "_group", "_rank", "_limitLevel"],
    rows: [[1, 1, 1, 40], [2, 1, 5, 70]],
  };
  const catalog = buildCatalog(base.data);
  const account = buildAccount(
    { goal: { kind: "score", rosterPreset: "allMax" } },
    base,
    catalog
  );
  assert.equal(account.revision, "simulated-all-max");
  assert.deepEqual(account.assumptions, [
    {
      path: "_player",
      reason: "allMax: synthesized full catalog at max level, awake, rank, and skill",
    },
  ]);
  assert.deepEqual(
    account.account._player._memberCards.map((c) => [c._masterId, c._exp, c._awakeCount, c._rank, c._liveSkillLevel]),
    [[1, 900000, 2, 5, 5], [2, 900000, 2, 5, 5]]
  );
  assert.deepEqual(
    account.account._player._supportCards.map((c) => [c._masterId, c._exp, c._rank]),
    [[10, 721000, 5]]
  );
  assert.deepEqual(
    account.account._player._characters.map((c) => c._masterId),
    [1, 2, 3]
  );
  const built = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", rosterPreset: "allMax" } },
    base,
    catalog
  );
  assert.equal(built.rosterPreset, "allMax");
  assert.equal("rosterPreset" in built.request.goal, false);
});

test("ownedMax rosterPreset upgrades owned cards without mutating source save", () => {
  const base = dataset();
  base.data.master.MasterMemberCard = {
    columns: ["_id", "_characterID", "_rarity", "_cardType", "_memberCardLevelGroup", "_memberCardAwakeGroup", "_memberCardRankGroup"],
    rows: [[1, 1, 4, 5, 1, 1, 1]],
  };
  base.data.master.MasterMemberCardLevel = {
    columns: ["_id", "_group", "_level", "_exp"],
    rows: [[1, 1, 1, 0], [2, 1, 60, 400000], [3, 1, 80, 900000], [4, 1, 90, 1006950]],
  };
  base.data.master.MasterMemberCardLevelLimit = {
    columns: ["_id", "_rarity", "_awakeCount", "_limitLevel"],
    rows: [[1, 4, 1, 60], [2, 4, 2, 80]],
  };
  base.data.master.MasterMemberCardAwake = {
    columns: ["_id", "_group", "_awakeCount"],
    rows: [[1, 1, 1], [2, 1, 2]],
  };
  base.data.master.MasterMemberCardRank = {
    columns: ["_id", "_group", "_rank"],
    rows: [[1, 1, 1], [2, 1, 5]],
  };
  base.data.master.MasterSupportCard = {
    columns: ["_id", "_characterIDs", "_rarity", "_cardType", "_supportCardLevelGroup", "_supportCardRankGroup"],
    rows: [[1, [1], 4, 5, 1, 1]],
  };
  base.data.master.MasterSupportCardLevel = {
    columns: ["_id", "_group", "_level", "_exp"],
    rows: [[1, 1, 1, 0], [2, 1, 70, 721000]],
  };
  base.data.master.MasterSupportCardRank = {
    columns: ["_id", "_group", "_rank", "_limitLevel"],
    rows: [[1, 1, 1, 40], [2, 1, 5, 70]],
  };
  const catalog = buildCatalog(base.data);
  const srcPlayer = {
    _memberCards: [{ _masterId: 1, _exp: 0, _awakeCount: 1, _rank: 1, _liveSkillLevel: 1, _performanceSkillLevel: 1 }],
    _supportCards: [{ _masterId: 1, _exp: 0, _rank: 1 }],
    _characters: [{ _masterId: 1 }],
  };
  const account = buildAccount(
    { player: srcPlayer, goal: { kind: "score", rosterPreset: "ownedMax" } },
    base,
    catalog
  );
  assert.deepEqual(account.assumptions, [
    {
      path: "_player",
      reason: "ownedMax: upgraded owned cards to maximum allowed level, awake, rank, and skill",
    },
  ]);
  assert.equal(srcPlayer._memberCards[0]._exp, 0);
  const upgradedMember = account.account._player._memberCards[0];
  assert.equal(upgradedMember._exp, 900000);
  assert.equal(upgradedMember._awakeCount, 2);
  assert.equal(upgradedMember._rank, 5);
  assert.equal(upgradedMember._liveSkillLevel, 5);
  assert.equal(upgradedMember._performanceSkillLevel, 5);
  const upgradedSupport = account.account._player._supportCards[0];
  assert.equal(upgradedSupport._exp, 721000);
  assert.equal(upgradedSupport._rank, 5);

  const meta = buildCardMeta(account.account._player, catalog);
  assert.equal(meta.members[1].level, 80);
  const built = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", rosterPreset: "ownedMax" } },
    base,
    catalog
  );
  assert.equal(built.rosterPreset, "ownedMax");
  assert.equal("rosterPreset" in built.request.goal, false);
});
