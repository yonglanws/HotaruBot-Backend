import assert from "node:assert/strict";
import test from "node:test";
import { AdapterError, buildAccount, buildCardMeta } from "../src/adapter.mjs";

test("buildAccount rejects oversized player collections before copying", () => {
  const cards = Array.from({ length: 10_001 }, (_, index) => ({ _masterId: index + 1 }));
  const request = {
    player: { _memberCards: cards, _supportCards: [], _characters: [] },
    goal: {},
  };
  assert.throws(
    () => buildAccount(request, { datasetId: "a".repeat(64), line: "intl" }),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "player._memberCards"
  );
});

test("worker numeric config rejects out-of-range or unsafe values", async () => {
  const saved = process.env.WORKER_MAX_BODY_BYTES;
  try {
    process.env.WORKER_MAX_BODY_BYTES = String((64 << 20) + 1);
    await assert.rejects(
      import(`../src/config.mjs?bounds=${Date.now()}`),
      /WORKER_MAX_BODY_BYTES must be an integer between/
    );
    process.env.WORKER_MAX_BODY_BYTES = "9007199254740992";
    await assert.rejects(
      import(`../src/config.mjs?unsafe=${Date.now()}`),
      /WORKER_MAX_BODY_BYTES must be an integer between/
    );
  } finally {
    if (saved === undefined) delete process.env.WORKER_MAX_BODY_BYTES;
    else process.env.WORKER_MAX_BODY_BYTES = saved;
  }
});

test("buildCardMeta caps emitted member and support card maps", () => {
  const cards = Array.from({ length: 1_200 }, (_, index) => ({
    _masterId: index + 1,
    _exp: 0,
    _rank: 1,
  }));
  const meta = buildCardMeta(
    { _memberCards: cards, _supportCards: cards },
    {
      memberCardById: new Map(),
      memberLevelByGroup: new Map(),
      supportCardById: new Map(),
    }
  );
  assert.equal(Object.keys(meta.members).length, 1_000);
  assert.equal(Object.keys(meta.supports).length, 1_000);
});
