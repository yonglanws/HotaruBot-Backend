import assert from "node:assert/strict";
import test from "node:test";
import { AdapterError, buildCardMeta, buildEngineRequest } from "../src/adapter.mjs";
import { buildCatalog } from "../src/catalog.mjs";

const DATASET = {
  datasetId: "a".repeat(64),
  line: "intl",
  region: "tw",
  data: {
    format: "nnnotes.deck-data/1",
    provenance: { region: "tw" },
    master: {
      MasterVip: { columns: ["_id", "_vipRank"], rows: [[1, 1]] },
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
    },
    charts: [
      { scoreId: 10000100 },
      { scoreId: 10000101 },
      { scoreId: 10000102 },
      { scoreId: 10000103 },
    ],
  },
  bytes: Buffer.from("{}"),
};
const CATALOG = buildCatalog(DATASET.data);

function request(goal, extra = {}) {
  return buildEngineRequest({ songId: 100001, goal, ...extra }, DATASET, CATALOG);
}

test("fraction strings reject empty, whitespace, hex and malformed exponents", () => {
  for (const bad of ["", "   ", "0x1", "0b1", "1e", "NaN", "Infinity"]) {
    assert.throws(
      () =>
        request({
          kind: "score",
          play: { kind: "pattern", greatFraction: bad, missEvery: 10 },
        }),
      (error) =>
        error instanceof AdapterError &&
        error.code === "invalid_request" &&
        error.field === "goal.play",
      JSON.stringify(bad)
    );
  }
  const built = request({
    kind: "score",
    play: { kind: "pattern", greatFraction: " 0.25 ", missEvery: 10 },
  });
  assert.equal(built.request.goal.play.greatFraction, 0.25);
});

test("optional null play fields are treated as absent", () => {
  const plain = request({
    kind: "score",
    play: {
      kind: null,
      missEvery: null,
      greatFraction: null,
      frameRate: null,
      cumulativeTiming: null,
    },
  });
  assert.equal("play" in plain.request.goal, false);

  const withGreat = request({
    kind: "score",
    play: { missEvery: null, greatFraction: 0.1 },
  });
  assert.deepEqual(withGreat.request.goal.play, { greatFraction: 0.1 });

  assert.throws(
    () => request({ kind: "score", play: { kind: "pattern", missEvery: null } }),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "goal.play.missEvery"
  );

  assert.throws(
    () =>
      request({
        kind: "score",
        play: { kind: "stream", stream: { frames: null, judged: null } },
      }),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "goal.play.stream.frames"
  );
  const stream = request({
    kind: "score",
    play: { kind: "stream", stream: { frames: [0], judged: null } },
  });
  assert.deepEqual(stream.request.goal.play, { kind: "stream", stream: { frames: [0] } });

  const battle = request({ kind: "battle", ranks: null });
  assert.equal(battle.request.goal.rank, 1);
  assert.equal("ranks" in battle.request.goal, false);

  const mission = request({ kind: "mission", ranks: null });
  assert.equal("ranks" in mission.request.goal, false);

  const room = request({ kind: "score", room: null });
  assert.equal("room" in room.request, false);
});

test("seedJson rejects non-string values and accepts null", () => {
  for (const bad of [1, true, false, {}, []]) {
    assert.throws(
      () => request({ kind: "score", seedJson: bad }),
      (error) =>
        error instanceof AdapterError &&
        error.code === "invalid_request" &&
        error.field === "goal.seedJson",
      JSON.stringify(bad)
    );
  }
  assert.equal(request({ kind: "score", seedJson: null }).seedJson, null);
  assert.equal(request({ kind: "score", seedJson: '{"seed":1}' }).seedJson, '{"seed":1}');
});

test("Gekisou justFraction participates in the total fraction bound", () => {
  assert.throws(
    () =>
      request({
        kind: "battle",
        play: { greatFraction: 0.5, justFraction: 0.9 },
      }),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "goal.play"
  );
  const valid = request({
    kind: "battle",
    play: { greatFraction: 0.5, justFraction: 0.5 },
  });
  assert.deepEqual(valid.request.goal.play, {
    greatFraction: 0.5,
    justFraction: 0.5,
  });
  const derived = request({
    kind: "battle",
    play: { greatFraction: 0.25 },
  });
  assert.deepEqual(derived.request.goal.play, { greatFraction: 0.25 });
});

test("card metadata drops overflowing scalar ids and values instead of emitting Infinity", () => {
  const hugeDigits = "9".repeat(400);
  const meta = buildCardMeta(
    {
      _memberCards: [
        {
          _masterId: "1",
          _exp: hugeDigits,
          _rank: hugeDigits,
          _awakeCount: "-" + hugeDigits,
          _liveSkillLevel: "2",
          _performanceSkillLevel: "3",
        },
        { _masterId: hugeDigits, _rank: 1 },
        { _masterId: Infinity, _rank: 1 },
      ],
      _supportCards: [
        { _masterId: "2", _rank: hugeDigits },
        { _masterId: hugeDigits, _rank: 1 },
      ],
    },
    {
      memberCardById: new Map(),
      memberLevelByGroup: new Map(),
      supportCardById: new Map(),
      supportLevelByGroup: new Map(),
    }
  );
  assert.deepEqual(Object.keys(meta.members), ["1"]);
  assert.equal(meta.members[1].rank, null);
  assert.equal(meta.members[1].awakeCount, null);
  assert.equal(meta.members[1].liveSkillLevel, 2);
  assert.equal(meta.members[1].performanceSkillLevel, 3);
  assert.deepEqual(Object.keys(meta.supports), ["2"]);
  assert.equal(meta.supports[2].rank, null);
  assert.doesNotMatch(JSON.stringify(meta), /Infinity/);
});
