import test from "node:test";
import assert from "node:assert/strict";
import { buildAccount, buildCardMeta } from "../src/adapter.mjs";

test("buildAccount allMax without catalog throws dataset_unavailable on goal.rosterPreset", () => {
  for (const catalog of [null, undefined]) {
    assert.throws(
      () => buildAccount({ goal: { kind: "score", rosterPreset: "allMax" } }, {}, catalog),
      (err) => {
        assert.equal(err.code, "dataset_unavailable");
        assert.equal(err.field, "goal.rosterPreset");
        assert.match(err.message, /catalog is required for allMax/);
        return true;
      },
    );
  }
});

test("buildCardMeta handles null catalog without throwing and preserves card IDs", () => {
  const player = {
    _memberCards: [
      { _masterId: 101, _exp: 5000, _rank: 3, _liveSkillLevel: 4 },
      { _masterId: "102", _exp: 100 },
    ],
    _supportCards: [{ _masterId: 201, _rank: 2 }],
  };
  const meta = buildCardMeta(player, null);
  assert.deepEqual(Object.keys(meta.members), ["101", "102"]);
  assert.equal(meta.members["101"].id, 101);
  assert.equal(meta.members["101"].level, null);
  assert.equal(meta.members["101"].characterId, null);
  assert.equal(meta.members["101"].rank, 3);
  assert.equal(meta.members["102"].id, 102);
  assert.deepEqual(meta.supports["201"], {
    id: 201, characterIds: null, rank: 2,
  });
});

test("buildCardMeta truncates distinct member/support cards at 1000 entries without counting duplicates", () => {
  const memberCards = [{ _masterId: 1, _exp: 0 }];
  for (let id = 2; id <= 1201; id++) {
    memberCards.push({ _masterId: id, _exp: 0 });
    if (id % 50 === 0) memberCards.push({ _masterId: 1, _exp: 0 }); // duplicate IDs must not consume cap
  }
  const supportCards = [];
  for (let id = 5000; id < 5000 + 1250; id++) supportCards.push({ _masterId: id });
  const meta = buildCardMeta({ _memberCards: memberCards, _supportCards: supportCards }, null);
  assert.equal(Object.keys(meta.members).length, 1000);
  assert.equal(meta.members["1000"].id, 1000);
  assert.equal(meta.members["1001"], undefined);
  assert.equal(Object.keys(meta.supports).length, 1000);
  assert.equal(meta.supports["5999"].id, 5999);
  assert.equal(meta.supports["6000"], undefined);
});
