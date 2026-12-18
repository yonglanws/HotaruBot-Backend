import assert from "node:assert/strict";
import test from "node:test";
import { AdapterError, buildAccount, buildCardMeta, buildEngineRequest, serverLine } from "../src/adapter.mjs";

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

test("adapter errors bound user-derived region and key text", () => {
  assert.throws(
    () => serverLine("x".repeat(20 * 1024 * 1024)),
    (error) => error instanceof AdapterError && error.message.length < 160 && !error.message.includes("x".repeat(100))
  );
  assert.throws(
    () =>
      buildEngineRequest(
        { goal: { kind: "power", play: { kind: "stream", stream: { frames: [] }, [("k".repeat(10_000))]: 1 } } },
        { datasetId: "a".repeat(64), line: "intl", data: { master: {}, charts: [] } },
        null
      ),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.message.length < 200 &&
      !error.message.includes("k".repeat(100))
  );
});

test("buildCardMeta handles a missing catalog", () => {
  const meta = buildCardMeta(
    { _memberCards: [{ _masterId: 1, _exp: 0, _rank: 1 }], _supportCards: [{ _masterId: 2, _exp: 0 }] },
    null
  );
  assert.equal(Object.keys(meta.members).length, 1);
  assert.equal(Object.keys(meta.supports).length, 1);
});

test("worker numeric config only accepts decimal ranges and rejects zero counts", async () => {
  const names = ["WORKER_CONCURRENCY", "WORKER_MAX_QUEUE", "WORKER_MAX_BODY_BYTES"];
  const saved = Object.fromEntries(names.map((name) => [name, process.env[name]]));
  async function load(env, query) {
    for (const name of names) delete process.env[name];
    Object.assign(process.env, env);
    try {
      return await import(`../src/config.mjs?bounds2=${query}-${Date.now()}-${Math.random()}`);
    } finally {
      for (const name of names) {
        if (saved[name] === undefined) delete process.env[name];
        else process.env[name] = saved[name];
      }
    }
  }
  try {
    for (const [query, env] of [
      ["zero-concurrency", { WORKER_CONCURRENCY: "0" }],
      ["zero-queue", { WORKER_MAX_QUEUE: "0" }],
      ["hex", { WORKER_MAX_BODY_BYTES: "0x100000" }],
      ["exponent", { WORKER_MAX_BODY_BYTES: "1e3" }],
      ["whitespace", { WORKER_MAX_BODY_BYTES: " " }],
    ]) {
      await assert.rejects(() => load(env, query), /must be an integer between/);
    }
    const { config } = await load({ WORKER_CONCURRENCY: " 2 ", WORKER_MAX_QUEUE: " 3 " }, "trimmed");
    assert.equal(config.concurrency, 2);
    assert.equal(config.maxQueue, 3);
  } finally {
    for (const name of names) {
      if (saved[name] === undefined) delete process.env[name];
      else process.env[name] = saved[name];
    }
  }
});
