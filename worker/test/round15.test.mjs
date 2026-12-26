import assert from "node:assert/strict";
import { createHash, randomUUID } from "node:crypto";
import { EventEmitter } from "node:events";
import fs from "node:fs";
import fsp from "node:fs/promises";
import http from "node:http";
import { syncBuiltinESMExports } from "node:module";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import test, { after } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import { fileURLToPath, pathToFileURL } from "node:url";
import workerThreads from "node:worker_threads";

import { Pool, PoolError } from "../src/pool.mjs";
import { AdapterError, buildAccount, buildEngineRequest } from "../src/adapter.mjs";
import { buildCatalog, summarizeCatalog } from "../src/catalog.mjs";
import { loadDataset, loadMusicMeta, loadRuntime, sha256 } from "../src/runtime.mjs";
import { replaceDirectorySync } from "../src/atomic.mjs";
import * as runtimeMod from "../src/runtime.mjs";
import { OURNOTES_DECK_COMMIT, OURNOTES_DECK_VERSION } from "../src/engine-pin.mjs";

const RealWorker = workerThreads.Worker;
const createHttpServer = http.createServer;
const threads = [];

// Replace only the thread boundary for pool.mjs / server.mjs imports in this
// file's process. Individual tests that need a real thread use RealWorker.
class FakeWorker extends EventEmitter {
  static readyTemplate = { type: "ready" };
  static autoReady = true;

  constructor(filename, options = {}) {
    super();
    this.filename = filename;
    this.options = options ?? {};
    this.posted = [];
    this.postedPayloads = [];
    this.running = false;
    this.terminations = 0;
    this.dead = false;
    threads.push(this);
    if (FakeWorker.autoReady) {
      queueMicrotask(() => {
        if (!this.dead) this.emit("message", structuredClone(FakeWorker.readyTemplate));
      });
    }
  }

  postMessage(message) {
    this.postedPayloads.push(message?.payload);
    this.posted.push(message?.payload?.id);
    this.running = true;
  }

  finish(result) {
    this.running = false;
    this.emit("message", { type: "result", result });
  }

  async terminate() {
    this.terminations++;
    this.dead = true;
    this.running = false;
    return 0;
  }
}

const realWorkerBinding = workerThreads.Worker;
workerThreads.Worker = FakeWorker;
syncBuiltinESMExports();
after(() => {
  workerThreads.Worker = realWorkerBinding;
  syncBuiltinESMExports();
});

function makeTempDir(t, prefix = "r15-worker-") {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), prefix));
  t.after(() => {
    fs.rmSync(dir, { recursive: true, force: true });
  });
  return dir;
}

function makePool(t, overrides = {}) {
  const startIndex = threads.length;
  const pool = new Pool({ size: 1, jobGraceMs: 2_000, maxQueue: 8, ...overrides });
  const ownedThreads = threads.slice(startIndex);
  const pending = [];
  t.after(async () => {
    for (const p of pending) p.catch(() => {});
    for (const slot of pool.slots) {
      if (slot.restartTimer) {
        clearTimeout(slot.restartTimer);
        slot.restartTimer = null;
      }
    }
    for (let round = 0; round < 10; round++) {
      let anyRunning = false;
      for (const th of threads.slice(startIndex)) {
        if (th.running) {
          th.finish({});
          anyRunning = true;
        }
      }
      if (!anyRunning) break;
      await delay(5);
    }
    await pool.close();
    for (const th of threads.slice(startIndex)) await th.terminate();
  });
  return { pool, get thread() { return ownedThreads[0]; }, ownedThreads, pending };
}

let serverInstance = 0;
async function startServer(t, configOverrides = {}, readyTemplate = { type: "ready" }) {
  const savedEnv = process.env;
  let config;
  try {
    process.env = { LOG_LEVEL: "error", WORKER_CONCURRENCY: "1", WORKER_MAX_QUEUE: "8" };
    ({ config } = await import("../src/config.mjs"));
  } finally {
    process.env = savedEnv;
  }
  const token = randomUUID();
  Object.assign(config, {
    listen: { host: "127.0.0.1", port: 0 },
    workerToken: token,
    allowUnauthenticated: false,
    datasets: [],
    musicData: { intl: "http://127.0.0.1:9/unused", jp: "http://127.0.0.1:9/unused" },
    concurrency: 1,
    maxQueue: 8,
    maxQueueBytes: 128 << 20,
    maxBodyBytes: 40 << 20,
    jobGraceMs: 2_000,
    metaRetryCooldownMs: 30_000,
    requestTimeoutMs: 30_000,
    logLevel: "error",
    ...configOverrides,
  });
  FakeWorker.readyTemplate = readyTemplate;
  t.after(() => {
    FakeWorker.readyTemplate = { type: "ready" };
    FakeWorker.autoReady = true;
  });

  const beforeThreads = threads.length;
  let server;
  t.mock.method(http, "createServer", (handler) => {
    server = createHttpServer(handler);
    t.after(async () => {
      for (const th of threads.slice(beforeThreads)) await th.terminate();
      await new Promise((resolve) => {
        if (!server.listening) {
          resolve();
          return;
        }
        server.close(() => resolve());
        server.closeAllConnections?.();
      });
      await delay(10);
    });
    return server;
  });

  const signals = ["SIGINT", "SIGTERM"].map((signal) => [signal, process.listeners(signal)]);
  try {
    await import(`../src/server.mjs?round15=${++serverInstance}`);
  } finally {
    for (const [signal, before] of signals) {
      for (const listener of process.listeners(signal)) {
        if (!before.includes(listener)) process.off(signal, listener);
      }
    }
  }

  const createdThreads = threads.slice(beforeThreads);
  const port = server.address().port;
  function send(pathname, body, headers = {}) {
    const payload = body === undefined ? undefined : typeof body === "string" ? body : JSON.stringify(body);
    const finalHeaders = { authorization: `Bearer ${token}`, ...headers };
    if (payload !== undefined && !("content-type" in finalHeaders)) {
      finalHeaders["content-type"] = "application/json";
    }
    if (payload !== undefined) finalHeaders["content-length"] = Buffer.byteLength(payload);
    return new Promise((resolve, reject) => {
      const req = http.request(
        { host: "127.0.0.1", port, path: pathname, method: payload === undefined ? "GET" : "POST", headers: finalHeaders, agent: false },
        (res) => {
          const chunks = [];
          res.on("data", (c) => chunks.push(c));
          res.on("end", () => {
            const text = Buffer.concat(chunks).toString("utf8");
            let parsed = null;
            try { parsed = JSON.parse(text); } catch { /* non-json */ }
            resolve({ status: res.statusCode, headers: res.headers, text, body: parsed });
          });
        }
      );
      req.once("error", reject);
      req.end(payload);
    });
  }

  async function waitFor(check, label, timeoutMs = 3_000) {
    const start = Date.now();
    while (Date.now() - start < timeoutMs) {
      if (await check()) return;
      await delay(10);
    }
    assert.fail(`timed out waiting for ${label}`);
  }

  // If the server dispatches work to FakeWorker, complete it immediately so
  // characterization runs never stall when a guard fails to reject early.
  async function settleDispatched(promise, result = { ok: true }) {
    let done = false;
    promise.then(() => { done = true; }, () => { done = true; });
    for (let i = 0; i < 100 && !done; i++) {
      for (const th of createdThreads) {
        if (th.running) th.finish(result);
      }
      await delay(5);
    }
    return promise;
  }

  return { send, waitFor, settleDispatched, get thread() { return createdThreads[0]; }, createdThreads, server, port, token, config };
}

function syntheticDatasetAndCatalog() {
  const data = {
    master: {
      MasterVip: { columns: ["_id", "_vipRank"], rows: [[1, 1], [2, 2]] },
      MasterEvent: { columns: ["_id", "_eventItemId"], rows: [[1, 43]] },
      MasterLiveMusic: {
        columns: ["_id", "_musicType", "_easyID", "_normalID", "_hardID", "_expertID", "_gekisouMission1", "_gekisouMission2", "_gekisouMission3"],
        rows: [
          [100001, 2, 10000100, 10000101, 10000102, 10000103, 1, 1, 1],
          [100002, 3, 10000200, 10000201, 10000202, 10000203, 1, 1, 1],
        ],
      },
      MasterChallengeMusic: { columns: ["_id", "_eventId", "_liveMusicId"], rows: [[1, 1, 100001]] },
    },
    charts: [10000100, 10000101, 10000102, 10000103, 10000200, 10000201, 10000202, 10000203].map((scoreId) => ({ scoreId })),
  };
  return {
    dataset: { datasetId: "a".repeat(64), line: "intl", region: "tw", data, bytes: Buffer.from("{}") },
    catalog: buildCatalog(data),
  };
}

const BASE_PLAYER = {
  _memberCards: [{ _masterId: 1, _exp: 10, _rank: 1 }],
  _supportCards: [{ _masterId: 1, _exp: 10, _rank: 1 }],
  _characters: [{ _masterId: 1, _exp: 10 }],
  _memory: {},
};

// ---------------------------------------------------------------------------
// WK-02 ownedMax assumptions shape + real pinned WASM offline execution
// ---------------------------------------------------------------------------

test("ownedMax assumptions use upstream Assumption {path, reason} shape", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const account = buildAccount(
    { player: structuredClone(BASE_PLAYER), goal: { kind: "score", rosterPreset: "ownedMax" } },
    dataset,
    catalog
  );
  assert.ok(Array.isArray(account.assumptions) && account.assumptions.length > 0);
  for (const item of account.assumptions) {
    assert.deepEqual(Object.keys(item).sort(), ["path", "reason"]);
    assert.equal(typeof item.path, "string");
    assert.ok(item.path.length > 0 && item.reason.length > 0);
  }
});

test("pinned local WASM accepts ownedMax and allMax requests offline", async (t) => {
  const engineDir = fileURLToPath(new URL("../engine/", import.meta.url));
  const runtimeJson = path.join(engineDir, "runtime.json");
  const fixturePath =
    process.env.BDON_R15_DECK_FIXTURE ||
    "D:\\Users\\桌面\\StarMoe\\.tmp-scripts\\hotarubot-worker-fixture\\intl\\deck-data.json";
  if (!fs.existsSync(runtimeJson) || !fs.existsSync(fixturePath)) {
    t.skip("local pinned engine bundle or StarMoe public fixture is not present");
    return;
  }
  const tmpDir = makeTempDir(t);
  const runtime = await loadRuntime({
    runtimeUrl: pathToFileURL(runtimeJson).href,
    dataDir: tmpDir,
    downloadTimeoutMs: 10_000,
    logLevel: "error",
  });
  const bytes = fs.readFileSync(fixturePath);
  const datasetId = sha256(bytes);
  const data = JSON.parse(bytes.toString("utf8"));
  const dataset = { line: "intl", bytes, datasetId, data, region: data.provenance?.region ?? "intl" };
  const catalog = buildCatalog(data);
  const song = catalog.musics.find((m) => m.difficulties.includes("expert"));
  const card = catalog.memberCards[0];
  assert.ok(song && card, "fixture has a song with expert chart and a member card");

  const solver = new runtime.module.DeckSolver(bytes, { datasetId });
  t.after(() => { try { solver.free?.(); } catch { /* ignore */ } });

  const runGoal = (goal, player) => {
    const payload = { region: "tw", goal: { timeLimitMs: 2_000, ...goal }, ...(player ? { player } : {}) };
    const account = buildAccount(payload, dataset, catalog);
    const built = buildEngineRequest({ ...payload, songId: goal.songId }, dataset, catalog);
    const raw = JSON.parse(
      solver.recommend(JSON.stringify(account), built.requestText, undefined, 200, built.seedJson ?? undefined)
    );
    return { account, raw };
  };

  const ownedPlayer = {
    _memberCards: [{ _masterId: card.id, _exp: 0, _awakeCount: 0, _rank: 0 }],
    _supportCards: [],
    _characters: [],
    _bandItems: [],
    _memory: { _members: [], _supports: [], _musicGroups: [] },
  };
  const owned = runGoal({ kind: "score", songId: song.id, rosterPreset: "ownedMax" }, ownedPlayer);
  assert.equal(owned.raw.status, "ok", JSON.stringify(owned.raw.errors ?? owned.raw));

  const all = runGoal({ kind: "score", songId: song.id, rosterPreset: "allMax" });
  assert.equal(all.raw.status, "ok", JSON.stringify(all.raw.errors ?? all.raw));
});

// ---------------------------------------------------------------------------
// WK-03 / WK-04 goal combination constraints (verified against upstream rules)
// ---------------------------------------------------------------------------

test("skip and power goals reject play/accuracy parameters with 400 invalid_request", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const goals = [
    { kind: "skipScore", play: { greatFraction: 0.5 } },
    { kind: "skipScore", accuracy: { greatFraction: 0.5 } },
    { kind: "skipScore", play: { frameRate: 60 } },
    { kind: "eventPointsSkip", eventId: 1, play: { greatFraction: 0.5 } },
    { kind: "challengeSkip", challengeMusicId: 1, play: { kind: "stream", stream: { frames: [0], judged: [] } } },
    { kind: "power", play: { greatFraction: 0.5 } },
    { kind: "power", accuracy: { greatFraction: 0.5 } },
  ];
  for (const goal of goals) {
    assert.throws(
      () => buildEngineRequest({ eventId: 1, songId: 100001, goal }, dataset, catalog),
      (error) => error instanceof AdapterError && error.code === "invalid_request" && error.field === "goal.play",
      JSON.stringify(goal)
    );
  }
  for (const goal of [{ kind: "skipScore" }, { kind: "power" }, { kind: "power", play: {} }]) {
    const built = buildEngineRequest({ eventId: 1, songId: 100001, goal }, dataset, catalog);
    assert.equal("play" in built.request.goal, false);
  }
});

test("cumulativeTiming and multiSong=mean enforce upstream metric/aggregation/venue rules", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const bad = [
    { songId: 100001, goal: { kind: "score", play: { cumulativeTiming: "best" } } },
    { songId: 100001, goal: { kind: "eventPoints", eventId: 1, aggregation: "maximum", play: { cumulativeTiming: "best" } } },
    { songId: 100001, goal: { kind: "battle", aggregation: "maximum", play: { cumulativeTiming: "best" } } },
    { songId: 100001, goal: { kind: "mission", aggregation: "maximum", play: { cumulativeTiming: "worst" } } },
    { songId: 100001, goal: { kind: "skipScore", aggregation: "maximum", play: { cumulativeTiming: "best" } } },
  ];
  for (const req of bad) {
    assert.throws(
      () => buildEngineRequest(req, dataset, catalog),
      (error) =>
        error instanceof AdapterError &&
        error.code === "invalid_request" &&
        ["goal.play.cumulativeTiming", "goal.play"].includes(error.field),
      JSON.stringify(req)
    );
  }
  const ok = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", aggregation: "maximum", play: { cumulativeTiming: "best" } } },
    dataset,
    catalog
  );
  assert.equal(ok.request.goal.play.cumulativeTiming, "best");

  assert.throws(
    () =>
      buildEngineRequest(
        { goal: { kind: "score", musicIds: [100001, 100002], multiSong: "mean", aggregation: "maximum" } },
        dataset,
        catalog
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request" && error.field === "goal.multiSong"
  );
  const meanOk = buildEngineRequest(
    { goal: { kind: "score", musicIds: [100001, 100002], multiSong: "mean" } },
    dataset,
    catalog
  );
  assert.equal(meanOk.request.goal.multiSong, "mean");
});

// ---------------------------------------------------------------------------
// WK-05 stream shape and i32 element validation
// ---------------------------------------------------------------------------

test("stream play requires integer frames and 4-tuple judged rows", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const invalid = [
    { frames: null },
    {},
    { frames: ["0"], judged: [] },
    { frames: [1.5] },
    { frames: [2147483648] },
    { frames: [-2147483649] },
    { frames: Array(5) },
    { frames: [0], judged: [[1, 2]] },
    { frames: [0], judged: [[0, "x", 1, 2]] },
    { frames: [0], judged: Array(3) },
  ];
  for (const stream of invalid) {
    assert.throws(
      () =>
        buildEngineRequest(
          { songId: 100001, goal: { kind: "score", play: { kind: "stream", stream } } },
          dataset,
          catalog
        ),
      (error) => error instanceof AdapterError && error.code === "invalid_request" && error.field.startsWith("goal.play.stream."),
      JSON.stringify(stream)
    );
  }
  const ok = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", play: { kind: "stream", stream: { frames: [0, 16, -1], judged: [[0, 1, 0, 1]] } } } },
    dataset,
    catalog
  );
  assert.deepEqual(ok.request.goal.play.stream, { frames: [0, 16, -1], judged: [[0, 1, 0, 1]] });
});

// ---------------------------------------------------------------------------
// WK-06 sparse arrays must never become [null, ...]
// ---------------------------------------------------------------------------

test("sparse arrays are rejected instead of producing [null, ...]", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const sparse3 = Array(3);
  const cases = [
    [{ kind: "battle", ranks: sparse3 }, "goal.ranks"],
    [{ kind: "score", includeMembers: sparse3 }, "goal.includeMembers"],
    [{ kind: "score", bindings: sparse3 }, "constraints.bindings"],
    [{ kind: "score", bindings: [[1]] }, "constraints.bindings"],
    [{ kind: "mission", minMissionMembers: Array(3) }, "constraints.minMissionMembers"],
  ];
  for (const [goal, fieldPrefix] of cases) {
    assert.throws(
      () => buildEngineRequest({ songId: 100001, eventId: 1, goal }, dataset, catalog),
      (error) => error instanceof AdapterError && error.code === "invalid_request" && error.field.startsWith(fieldPrefix),
      JSON.stringify(goal)
    );
  }
});

// ---------------------------------------------------------------------------
// WK-07 _player nested container types (explicit null stays valid per null_vec)
// ---------------------------------------------------------------------------

test("buildAccount validates _player element and nested container types while allowing null", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const bad = [
    { _bandItems: 123 },
    { _bandItems: [null] },
    { _memory: "bad" },
    { _memory: { _members: "x" } },
    { _memory: { _supports: [null] } },
    { _memory: { _musicGroups: [123] } },
    { _memberCards: [123] },
    { _memberCards: [null] },
    { _memberCards: Array(2) },
    { _supportCards: ["card"] },
    { _characters: [[]] },
  ];
  for (const patch of bad) {
    const player = { ...structuredClone(BASE_PLAYER), ...patch };
    assert.throws(
      () => buildAccount({ player, goal: { kind: "score" } }, dataset, catalog),
      (error) => error instanceof AdapterError && error.code === "invalid_request" && error.field.startsWith("player"),
      JSON.stringify(patch)
    );
  }
  for (const patch of [
    { _bandItems: null },
    { _memory: null },
    { _memory: { _members: null, _supports: null, _musicGroups: null } },
    { _bandItems: [{ _bandItemId: 1, _count: 1 }] },
  ]) {
    const account = buildAccount(
      { player: { ...structuredClone(BASE_PLAYER), ...patch }, goal: { kind: "score" } },
      dataset,
      catalog
    );
    assert.equal(account.format, "ournotes.account/1");
  }
});

// ---------------------------------------------------------------------------
// WK-01 deep JSON + postMessage serialization failure isolation
// ---------------------------------------------------------------------------

test("postMessage RangeError rejects invalid_request without killing healthy worker or leaking bytes", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  const originalPost = thread.postMessage.bind(thread);
  thread.postMessage = () => { throw new RangeError("Maximum call stack size exceeded"); };
  const outcome = await pool.submit({ pad: "x".repeat(100) }, 10_000, undefined, 512).catch((e) => e);
  assert.ok(outcome instanceof PoolError);
  assert.equal(outcome.code, "invalid_request");
  assert.equal(outcome.message.includes("Maximum call stack"), false);
  assert.equal(thread.terminations, 0);
  assert.equal(pool.slots[0].dead, false);
  assert.equal(pool.status().busy, 0);
  assert.equal(pool.status().activeBytes, 0);

  thread.postMessage = originalPost;
  const good = pool.submit({ id: "healthy" }, 10_000);
  assert.deepEqual(thread.posted, ["healthy"]);
  thread.finish({ ok: true });
  assert.deepEqual(await good, { ok: true });
  assert.equal(thread.terminations, 0);
});

test("HTTP rejects deeply nested JSON and ignores brackets inside strings", { timeout: 10_000 }, async (t) => {
  const srv = await startServer(t);
  const deep = `{"songId":100001,"goal":{"kind":"power"},"pad":${"[".repeat(1_500)}1${"]".repeat(1_500)}}`;
  const res = await srv.settleDispatched(srv.send("/v1/recommend", deep), { ok: true });
  assert.equal(res.status, 400);
  assert.equal(res.body.error.code, "invalid_request");
  assert.equal(res.text.includes("Maximum call stack"), false);
  assert.equal(srv.thread.terminations, 0);

  // Brackets and quotes escaped inside a JSON string must not trip depth scan.
  const tricky = { goal: { kind: "power" }, s: `"${"\\".repeat(4)}"${"[".repeat(500)}${"}".repeat(500)}` };
  const okPromise = srv.send("/v1/recommend", tricky);
  const okRes = await srv.settleDispatched(okPromise, { ok: true });
  assert.equal(okRes.status, 200);
  assert.equal(okRes.body.ok, true);
});

// ---------------------------------------------------------------------------
// WK-10 wide unique-key JSON heap estimate
// ---------------------------------------------------------------------------

test("wide unique-key JSON is accounted for heap before reaching worker", { timeout: 10_000 }, async (t) => {
  const parts = [];
  for (let i = 0; i < 35_000; i++) parts.push(`"k${String(i).padStart(6, "0")}":0`);
  const raw = `{${parts.join(",")}}`;
  assert.ok(Buffer.byteLength(raw) > (256 << 10) && Buffer.byteLength(raw) < (4 << 20));
  const srv = await startServer(t, { maxQueueBytes: 2_500_000 });
  const res = await srv.settleDispatched(srv.send("/v1/recommend", raw), { ok: true });
  assert.equal(res.status, 429, `wide unique-key body must be rejected by heap budget, got ${res.status}`);
  assert.equal(res.body.error.code, "busy");
  assert.equal(srv.thread.posted.length, 0);
});

// ---------------------------------------------------------------------------
// WK-11 runtime URL plain-HTTP loopback restriction + default pin verification
// ---------------------------------------------------------------------------

test("loadRuntime rejects non-loopback plain HTTP descriptor before fetching", async (t) => {
  const tmpDir = makeTempDir(t);
  const originalFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async () => {
    calls++;
    throw new Error("offline test fetch blocked");
  };
  t.after(() => { globalThis.fetch = originalFetch; });

  await assert.rejects(
    loadRuntime({ runtimeUrl: "http://example.invalid/runtime.json?sig=secret", dataDir: tmpDir, logLevel: "error" }),
    (error) => error?.code === "format"
  );
  assert.equal(calls, 0, "non-loopback plain HTTP must fail before any network fetch");

  // Loopback plain HTTP is still permitted (for local dev/test descriptors).
  await assert.rejects(
    loadRuntime({ runtimeUrl: "http://127.0.0.1:1/runtime.json", dataDir: tmpDir, logLevel: "error" }),
    (error) => error?.code !== "format"
  );
});

test("official default runtime URL enforces pinned model commit/version before fetching entries", async (t) => {
  const tmpDir = makeTempDir(t);
  const jsBytes = Buffer.from("export default async function init() { return {}; } export class DeckSolver {}");
  const wasmBytes = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  const officialUrl = "https://bdon.moe/ournotes-deck-engine/runtime.json";
  const originalFetch = globalThis.fetch;
  let entryFetches = 0;
  t.after(() => { globalThis.fetch = originalFetch; });

  const makeDescriptor = (commit, version) => ({
    model: { name: "ournotes-deck", version, commit },
    js: { url: "solver.mjs", bytes: jsBytes.length, sha256: sha256(jsBytes) },
    wasm: { url: "solver.wasm", bytes: wasmBytes.length, sha256: sha256(wasmBytes) },
  });
  const jsonResponse = (obj) =>
    new Response(JSON.stringify(obj), { status: 200, headers: { "content-type": "application/json" } });

  globalThis.fetch = async (url) => {
    const href = String(url);
    if (href === officialUrl) return jsonResponse(makeDescriptor("0".repeat(40), "0.0.0"));
    entryFetches++;
    if (href.endsWith("solver.mjs")) return new Response(jsBytes, { status: 200 });
    if (href.endsWith("solver.wasm")) return new Response(wasmBytes, { status: 200 });
    throw new Error("unexpected fetch in offline test");
  };
  await assert.rejects(
    loadRuntime({ runtimeUrl: officialUrl, dataDir: tmpDir, logLevel: "error", downloadTimeoutMs: 5_000 }),
    (error) => error?.code === "integrity"
  );
  assert.equal(entryFetches, 0, "pin mismatch must be rejected before downloading js/wasm entries");

  // Correct pin on official URL loads (and uses isolated subdir so no cache reuse).
  globalThis.fetch = async (url) => {
    const href = String(url);
    if (href === officialUrl) {
      return jsonResponse(makeDescriptor(OURNOTES_DECK_COMMIT, OURNOTES_DECK_VERSION));
    }
    if (href.endsWith("solver.mjs")) return new Response(jsBytes, { status: 200 });
    if (href.endsWith("solver.wasm")) return new Response(wasmBytes, { status: 200 });
    throw new Error("unexpected fetch in offline test");
  };
  const loaded = await loadRuntime({
    runtimeUrl: officialUrl,
    dataDir: makeTempDir(t),
    logLevel: "error",
    downloadTimeoutMs: 5_000,
  });
  assert.equal(loaded.descriptor.model.commit, OURNOTES_DECK_COMMIT);
});

// ---------------------------------------------------------------------------
// WK-12 internal error / path / query text never leaks over HTTP
// ---------------------------------------------------------------------------

test("HTTP worker error and /v1/status never leak internal paths or query secrets", { timeout: 10_000 }, async (t) => {
  const srv = await startServer(t);
  const secretPath = "C:\\Users\\synthetic\\private\\deck.json?token=leakmarker123";

  const first = srv.send("/v1/recommend", { goal: { kind: "power" } });
  await srv.waitFor(() => srv.thread.posted.length >= 1, "first job dispatch");
  srv.thread.emit("message", {
    type: "error",
    code: "engine_error",
    message: `RuntimeError: failed to open ${secretPath}`,
  });
  const res1 = await first;
  assert.equal(res1.status, 502);
  assert.equal(res1.body.error.code, "engine_error");
  assert.equal(JSON.stringify(res1.body).includes("leakmarker123"), false);
  assert.equal(JSON.stringify(res1.body).includes("private"), false);

  // Static adapter validation messages remain informative.
  const second = srv.send("/v1/recommend", { goal: { kind: "power" } });
  await srv.waitFor(() => srv.thread.posted.length >= 2, "second job dispatch");
  srv.thread.emit("message", {
    type: "error",
    code: "invalid_request",
    field: "songId",
    message: "song 100001 is not in the current dataset",
  });
  const res2 = await second;
  assert.equal(res2.status, 400);
  assert.equal(res2.body.error.message, "song 100001 is not in the current dataset");

  // dataset_unavailable messages must not echo datasetReason with local paths.
  const third = srv.send("/v1/recommend", { goal: { kind: "power" } });
  await srv.waitFor(() => srv.thread.posted.length >= 3, "third job dispatch");
  srv.thread.emit("message", {
    type: "error",
    code: "dataset_unavailable",
    field: "region",
    message: `dataset intl is not available: ${secretPath}`,
  });
  const res3 = await third;
  assert.equal(res3.status, 503);
  assert.equal(JSON.stringify(res3.body).includes("leakmarker123"), false);

  // Worker crash after ready: /v1/status must not echo raw fatal path text.
  // Checked last because slot recovery spawns a replacement thread after 1s.
  srv.thread.emit("error", new Error(`ENOENT: no such file or directory, open '${secretPath}'`));
  const status = await srv.send("/v1/status");
  assert.equal(status.status, 200);
  assert.equal(status.text.includes("leakmarker123"), false);
  assert.equal(status.text.includes("synthetic"), false);
});

// ---------------------------------------------------------------------------
// WK-21 HTTP Content-Type enforcement and clientError clean close
// ---------------------------------------------------------------------------

test("POST /v1/recommend rejects non-JSON Content-Type and allows parameters", { timeout: 10_000 }, async (t) => {
  const srv = await startServer(t);
  const bad = await srv.settleDispatched(
    srv.send("/v1/recommend", '{"goal":{"kind":"power"}}', { "content-type": "text/plain" }),
    { ok: true }
  );
  assert.equal(bad.status, 400);
  assert.equal(bad.body.error.code, "invalid_request");
  assert.equal(srv.thread.posted.length, 0);

  const ok = await srv.settleDispatched(
    srv.send("/v1/recommend", '{"goal":{"kind":"power"}}', { "content-type": "Application/JSON; charset=utf-8" }),
    { ok: true }
  );
  assert.equal(ok.status, 200);

  // Malformed HTTP request line triggers clientError and closes cleanly with 400.
  const raw400 = await new Promise((resolve, reject) => {
    const sock = net.createConnection({ host: "127.0.0.1", port: srv.port });
    let text = "";
    const timer = setTimeout(() => { sock.destroy(); reject(new Error("clientError socket did not close")); }, 3_000);
    sock.on("connect", () => sock.write("NOT_A_METHOD / HTTP/1.1\r\nHost: localhost\r\n\r\n"));
    sock.on("data", (c) => { text += c.toString("utf8"); });
    sock.on("error", () => {});
    sock.on("close", () => { clearTimeout(timer); resolve(text); });
  });
  assert.match(raw400, /^HTTP\/1\.1 400 Bad Request/);
});

// ---------------------------------------------------------------------------
// WK-08 queued job execution timer is not shortened by queue wait
// ---------------------------------------------------------------------------

test("dispatched job timer uses full execution budget independent of queue wait", async (t) => {
  const { pool, thread } = makePool(t, { jobGraceMs: 2_000 });
  await pool.readyPromise;
  const first = pool.submit({ id: "first" }, 10_000, undefined, 128);
  const second = pool.submit({ id: "second" }, 10_000, undefined, 256);
  t.after(() => { second.catch(() => {}); });
  assert.equal(pool.status().queued, 1);

  // Simulate 8s spent waiting in queue without actually sleeping.
  pool.queue[0].deadline -= 8_000;
  thread.finish({ ok: "first" });
  await first;
  assert.deepEqual(thread.posted, ["first", "second"]);
  const timerMs = pool.slots[0].timer?._idleTimeout;
  assert.equal(timerMs, 12_000, `expected full 10s+2s grace timer after queueing, got ${timerMs}`);

  thread.finish({ ok: "second" });
  assert.deepEqual(await second, { ok: "second" });
});

// ---------------------------------------------------------------------------
// WK-14 pool stays queue-admissible while timed-out worker terminate is pending
// ---------------------------------------------------------------------------

test("queued submissions are accepted while timed-out worker termination is pending", async (t) => {
  const { pool, thread, pending } = makePool(t, { jobGraceMs: 2_000 });
  await pool.readyPromise;
  const active = pool.submit({ id: "slow" }, 10_000).then((v) => ({ v }), (e) => ({ e }));
  pending.push(active);

  let releaseTerminate;
  let released = false;
  const release = () => {
    if (!released) {
      released = true;
      releaseTerminate();
    }
  };
  const gate = new Promise((resolve) => { releaseTerminate = resolve; });
  const safetyTimer = setTimeout(release, 3_000);
  safetyTimer.unref?.();
  thread.terminate = () => gate.then(() => 0);

  try {
    const timeoutPromise = pool.onJobTimeout(pool.slots[0]);
    assert.equal(pool.slots[0].dead, true);
    assert.equal(pool.slots[0].stopping, true);

    const nextPromise = pool.submit({ id: "next" }, 10_000).then((v) => ({ v }), (e) => ({ e }));
    pending.push(nextPromise);
    assert.equal(pool.status().queued, 1, "submission must queue instead of failing 503 during terminate");

    release();
    await timeoutPromise;
    await active;
    await delay(20);
    const currentWorker = pool.slots[0].worker;
    assert.notEqual(currentWorker, null, "slot respawned a replacement worker");
    assert.notEqual(currentWorker, thread, "slot spawned a fresh FakeWorker instance");
    assert.equal(currentWorker.running, true, "queued job should dispatch to respawned worker");
    currentWorker.finish({ served: true });
    const settled = await nextPromise;
    assert.deepEqual(settled, { v: { served: true } });
  } finally {
    release();
    clearTimeout(safetyTimer);
    await delay(10);
  }
});

// ---------------------------------------------------------------------------
// WK-19 restart timer unref + job id correlation
// ---------------------------------------------------------------------------

test("scheduleRestart uses unref timer and mismatched result ids are ignored", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;

  pool.scheduleRestart(pool.slots[0]);
  assert.ok(pool.slots[0].restartTimer, "restartTimer scheduled");
  assert.equal(pool.slots[0].restartTimer.hasRef(), false, "restartTimer must be unref'd");
  clearTimeout(pool.slots[0].restartTimer);
  pool.slots[0].restartTimer = null;

  let settled = null;
  const jobPromise = pool.submit({ id: "correlated" }, 10_000).then(
    (value) => { settled = { value }; return value; },
    (error) => { settled = { error }; return null; }
  );
  t.after(() => jobPromise.catch(() => {}));
  assert.equal(pool.slots[0].busy, true);

  pool.slots[0].worker.emit("message", { type: "result", id: 987_654_321, result: "wrong-job" });
  await delay(5);
  assert.equal(settled, null, "mismatched message id must not settle the active job");
  assert.equal(pool.slots[0].busy, true);

  const expectedId = pool.slots[0].job?.id;
  assert.notEqual(expectedId, undefined, "pool jobs carry explicit correlation id");
  pool.slots[0].worker.emit("message", { type: "result", id: expectedId, result: "right-job" });
  assert.equal(await jobPromise, "right-job");
});

test("Pool forwards optional maxOldGenerationSizeMb resourceLimits to Worker", async (t) => {
  const { pool } = makePool(t, { workerMaxOldGenerationSizeMb: 256 });
  await pool.readyPromise;
  assert.deepEqual(pool.slots[0].worker.options?.resourceLimits, { maxOldGenerationSizeMb: 256 });

  const plain = makePool(t);
  await plain.pool.readyPromise;
  assert.equal(plain.thread.options?.resourceLimits, undefined);
});

// ---------------------------------------------------------------------------
// WK-15 coalesce lock cleanup ownership + waiter budget floor
// ---------------------------------------------------------------------------

test("failed coalesce lock creation never deletes a replacement owner's lock directory", async (t) => {
  const tmpDir = makeTempDir(t);
  const base = "http://127.0.0.1:9/music";
  const buildUrl = `${base}/build.json`;
  const expectedToken = "f".repeat(32);
  const realWriteFile = fsp.writeFile;
  let triggered = false;
  const foreignLockDirRef = { dir: "" };

  t.mock.method(fsp, "writeFile", async (target, ...rest) => {
    const text = String(target);
    if (!triggered && text.endsWith(path.join(".lock", "owner"))) {
      triggered = true;
      const lockDir = path.dirname(text);
      foreignLockDirRef.dir = lockDir;
      // Simulate another process replacing our freshly mkdir'd lock before our
      // owner write fails.
      await fsp.rm(lockDir, { recursive: true, force: true }).catch(() => {});
      await fsp.mkdir(lockDir, { recursive: true });
      await realWriteFile.call(fsp, path.join(lockDir, "owner"), expectedToken, "utf8");
      throw Object.assign(new Error("synthetic owner write failure"), { code: "EACCES" });
    }
    return realWriteFile.call(fsp, target, ...rest);
  });
  t.after(() => { t.mock.reset(); });

  const originalFetch = globalThis.fetch;
  globalThis.fetch = async () => { throw new Error("offline fetch blocked"); };
  t.after(() => { globalThis.fetch = originalFetch; });

  await loadMusicMeta("intl", {
    musicData: { intl: base },
    dataDir: tmpDir,
    downloadTimeoutMs: 150,
    logLevel: "error",
  }).then(
    () => assert.fail("expected loadMusicMeta to fail offline"),
    (error) => assert.ok(error instanceof Error)
  );

  assert.equal(triggered, true, "coalesce lock creation attempted");
  const ownerPath = path.join(foreignLockDirRef.dir, "owner");
  assert.equal(fs.existsSync(ownerPath), true, "replacement owner's lock must survive failed mkdir owner write");
  assert.equal(fs.readFileSync(ownerPath, "utf8"), expectedToken);
  // Suppress unused variable warning for clarity of computed buildUrl intent.
  assert.ok(buildUrl.startsWith(base));
});

test("coalesce non-owner wait budget covers stale lock horizon plus grace", () => {
  assert.equal(typeof runtimeMod.coalesceWaitBudgetMs, "function");
  assert.ok(runtimeMod.coalesceWaitBudgetMs({ downloadTimeoutMs: 100 }) >= 35_000);
  assert.ok(runtimeMod.coalesceWaitBudgetMs({ downloadTimeoutMs: 60_000 }) >= 65_000);
});

// ---------------------------------------------------------------------------
// WK-22C file:// root path prefix never double-appends path.sep
// ---------------------------------------------------------------------------

test("file:// filesystem-root dataset roots do not fail confinement with double separator", async (t) => {
  const tmpDir = makeTempDir(t);
  const driveRoot = path.parse(tmpDir).root; // e.g. C:\ on Windows, / on POSIX
  const rootUrl = pathToFileURL(driveRoot).href;
  await assert.rejects(
    loadDataset("intl", {
      musicData: { intl: rootUrl },
      dataDir: tmpDir,
      downloadTimeoutMs: 150,
      logLevel: "error",
    }),
    (error) => error?.code === "network" // missing build.json/music-data.json, NOT "path escapes" format error
  );
});

// ---------------------------------------------------------------------------
// WK-16 solver construction failure cached + internal details hidden
// ---------------------------------------------------------------------------

function writeLocalRuntimeBundle(root, { solverSource, initDelayMs = 0 } = {}) {
  const jsSource = solverSource ?? [
    `export default async function init() { ${initDelayMs ? `await new Promise((r) => setTimeout(r, ${initDelayMs}));` : ""} return {}; }`,
    "export class DeckSolver { constructor() { throw new Error('unused'); } }",
  ].join("\n");
  const jsBytes = Buffer.from(jsSource);
  const wasmBytes = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  fs.writeFileSync(path.join(root, "solver.mjs"), jsBytes);
  fs.writeFileSync(path.join(root, "engine.wasm"), wasmBytes);
  const descriptor = {
    model: { name: "synthetic-local", version: "0.0.0", commit: "synthetic" },
    js: { url: "solver.mjs", bytes: jsBytes.length, sha256: sha256(jsBytes) },
    wasm: { url: "engine.wasm", bytes: wasmBytes.length, sha256: sha256(wasmBytes) },
  };
  const runtimePath = path.join(root, "runtime.json");
  fs.writeFileSync(runtimePath, JSON.stringify(descriptor));
  return { runtimePath, jsBytes, wasmBytes };
}

function writeLocalDatasetBundle(root) {
  const musicDir = path.join(root, "music");
  fs.mkdirSync(musicDir, { recursive: true });
  const deck = {
    format: "nnnotes.deck-data/1",
    provenance: { region: "tw" },
    master: {},
    charts: [],
  };
  const deckBytes = Buffer.from(JSON.stringify(deck));
  const deckSha = sha256(deckBytes);
  fs.writeFileSync(path.join(musicDir, "deck-data.json"), deckBytes);
  const manifestBytes = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: { url: "deck-data.json", bytes: deckBytes.length, sha256: deckSha },
    })
  );
  const manifestSha = sha256(manifestBytes);
  fs.writeFileSync(path.join(musicDir, "manifest.json"), manifestBytes);
  fs.writeFileSync(
    path.join(musicDir, "build.json"),
    JSON.stringify({
      format: "moenotes.music-data-build/1",
      replay: { manifestUrl: "manifest.json", sha256: manifestSha },
    })
  );
  return pathToFileURL(musicDir).href + "/";
}

test("DeckSolver constructor failures are cached once and surfaced as sanitized dataset_unavailable", async (t) => {
  const root = makeTempDir(t, "r15-solver-cache-");
  const counterKey = `__r15SolverCtor_${randomUUID().replace(/-/g, "")}`;
  globalThis[counterKey] = 0;
  t.after(() => { delete globalThis[counterKey]; });

  const solverSource = [
    `const KEY = ${JSON.stringify(counterKey)};`,
    "export default async function init() { return {}; }",
    "export class DeckSolver {",
    "  constructor() { globalThis[KEY] = (globalThis[KEY] || 0) + 1; throw new Error('missing MasterArenaLeagueRegulation at C:\\\\private\\\\build\\\\tables?token=xyz'); }",
    "  recommend() { return '{}'; }",
    "}",
  ].join("\n");
  const { runtimePath } = writeLocalRuntimeBundle(root, { solverSource });
  const musicRootUrl = writeLocalDatasetBundle(root);
  const { createEngine } = await import("../src/engine.mjs");
  const engine = await createEngine({
    runtimeUrl: pathToFileURL(runtimePath).href,
    musicData: { intl: musicRootUrl },
    datasets: ["intl"],
    dataDir: path.join(root, "data"),
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });

  const payload = {
    region: "tw",
    player: { _memberCards: [], _supportCards: [], _characters: [] },
    goal: { kind: "power" },
  };
  for (let round = 0; round < 2; round++) {
    assert.throws(
      () => engine.recommend(payload),
      (error) =>
        error instanceof AdapterError &&
        error.code === "dataset_unavailable" &&
        !error.message.includes("private") &&
        !error.message.includes("MasterArenaLeagueRegulation") &&
        !error.message.includes("token=")
    );
  }
  assert.equal(globalThis[counterKey], 1, "solver constructor must not re-run after a failed construction");
  assert.equal(JSON.stringify(engine.ready().datasetErrors).includes("private"), false);
});

// ---------------------------------------------------------------------------
// WK-20 thread.mjs: pre-ready job gets unavailable; non-AdapterError sanitized
// (uses a real worker_threads.Worker with local file:// runtime & dataset only)
// ---------------------------------------------------------------------------

test("thread worker answers pre-init jobs with unavailable and hides raw engine panic paths", { timeout: 20_000 }, async (t) => {
  const root = makeTempDir(t, "r15-thread-");
  const solverSource = [
    "export default async function init() { await new Promise((r) => setTimeout(r, 350)); return {}; }",
    "export class DeckSolver {",
    "  constructor() {}",
    "  recommend() { throw new Error('wasm panic unreachable at C:\\\\secret\\\\engine\\\\lib.rs:42?key=topsecret'); }",
    "}",
  ].join("\n");
  const { runtimePath } = writeLocalRuntimeBundle(root, { solverSource });
  const musicRootUrl = writeLocalDatasetBundle(root);

  const worker = new RealWorker(new URL("../src/thread.mjs", import.meta.url), {
    stderr: true,
    env: {
      ...process.env,
      DATA_DIR: path.join(root, "data"),
      OURNOTES_DECK_RUNTIME_URL: pathToFileURL(runtimePath).href,
      MUSIC_DATA_INTL: musicRootUrl,
      WORKER_DATASETS: "intl",
      WORKER_TOKEN: "",
      ALLOW_UNAUTHENTICATED: "1",
      LOG_LEVEL: "error",
    },
  });
  worker.stderr.resume();
  t.after(async () => { await worker.terminate(); });

  const inbox = [];
  let fatalMessage = null;
  let readyMessage = null;
  worker.on("message", (msg) => {
    inbox.push(msg);
    if (msg?.type === "fatal") fatalMessage = msg.message;
    if (msg?.type === "ready") readyMessage = msg;
  });
  worker.on("error", (err) => { fatalMessage = String(err?.message || err); });

  const waitMsg = async (predicate, label, timeoutMs = 8_000) => {
    const start = Date.now();
    while (Date.now() - start < timeoutMs) {
      const found = inbox.find(predicate);
      if (found) return found;
      if (fatalMessage) assert.fail(`worker fatal: ${String(fatalMessage).replace(/topsecret/g, "[redacted]")}`);
      await delay(10);
    }
    assert.fail(`timed out waiting for ${label}`);
  };

  // Sent immediately: engine initialization is deliberately delayed by 350ms in init().
  worker.postMessage({ type: "job", id: 77_001, payload: { region: "tw", goal: { kind: "power" } } });
  const early = await waitMsg((m) => m?.id === 77_001, "pre-init job reply");
  assert.equal(early.type, "error");
  assert.equal(early.code, "unavailable");
  assert.equal(readyMessage, null, "pre-init reply arrived before engine became ready");

  await waitMsg((m) => m?.type === "ready", "worker ready");
  worker.postMessage({
    type: "job",
    id: 77_002,
    payload: {
      region: "tw",
      player: { _memberCards: [], _supportCards: [], _characters: [] },
      goal: { kind: "power" },
    },
  });
  const panicked = await waitMsg((m) => m?.id === 77_002, "panicking job reply");
  assert.equal(panicked.type, "error");
  assert.equal(panicked.code, "engine_error");
  assert.equal(JSON.stringify(panicked).includes("topsecret"), false);
  assert.equal(JSON.stringify(panicked).includes("lib.rs"), false);
  assert.equal(JSON.stringify(panicked).includes("C:\\\\secret"), false);
});

// ---------------------------------------------------------------------------
// WK-13 smoke/benchmark/docs timeLimitMs & grace defaults alignment
// ---------------------------------------------------------------------------

test("worker scripts and README document pinned default 10s limit and 2s grace", () => {
  const root = fileURLToPath(new URL("../", import.meta.url));
  const read = (rel) => fs.readFileSync(path.join(root, rel), "utf8");

  const smoke = read("scripts/smoke.mjs");
  assert.equal(/timeLimitMs:\s*10_000\b/.test(smoke), true, "smoke default timeLimitMs must be 10_000");
  assert.equal(/timeLimitMs:\s*20_000\b/.test(smoke), false);

  const bench = read("scripts/benchmark.mjs");
  assert.equal(/15_000/.test(bench), false, "benchmark must not default to old 15s limit");
  assert.equal(/10_000/.test(bench), true);

  const readme = read("README.md");
  assert.equal(
    readme.split("\n").some((line) => line.includes("timeLimitMs") && line.includes("120000")),
    false,
    "README must not list old 120s default timeLimitMs"
  );
  const graceLines = readme.split("\n").filter((line) => line.includes("WORKER_JOB_GRACE_MS"));
  assert.ok(graceLines.length > 0);
  for (const line of graceLines) assert.equal(line.includes("15000"), false, line);

  // Runtime behavior: the documented defaults are accepted by adapter without edits.
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const built = buildEngineRequest(
    { songId: 100001, goal: { kind: "score", timeLimitMs: 10_000 } },
    dataset,
    catalog
  );
  assert.equal(built.timeLimitMs, 10_000);
});

// ---------------------------------------------------------------------------
// WK-17 atomic directory replace: random suffix, stale cleanup, safe rollback
// ---------------------------------------------------------------------------

test("replaceDirectorySync cleans stale .old- siblings and never deletes preserved backup on failed rollback", (t) => {
  const root = makeTempDir(t, "r15-atomic-");
  const target = path.join(root, "engine");
  const temp = path.join(root, "engine.tmp");
  fs.mkdirSync(target);
  fs.writeFileSync(path.join(target, "old.txt"), "previous-good");
  fs.mkdirSync(temp);
  fs.writeFileSync(path.join(temp, "new.txt"), "new-good");

  const staleLeftover = path.join(root, "engine.old-12345-1700000000000");
  fs.mkdirSync(staleLeftover);
  fs.writeFileSync(path.join(staleLeftover, "stale.txt"), "stale");
  const oldTime = new Date(Date.now() - 60 * 60 * 1000);
  fs.utimesSync(staleLeftover, oldTime, oldTime);

  replaceDirectorySync(temp, target);
  assert.equal(fs.readFileSync(path.join(target, "new.txt"), "utf8"), "new-good");
  assert.equal(fs.existsSync(staleLeftover), false, "stale .old- leftovers older than 10m are cleaned");
  assert.deepEqual(fs.readdirSync(root).filter((name) => name.includes(".old-")), []);

  // Failed second rename where target reappears concurrently: backup must not be deleted.
  const temp2 = path.join(root, "engine.tmp2");
  fs.mkdirSync(temp2);
  fs.writeFileSync(path.join(temp2, "newer.txt"), "newer");
  const realRenameSync = fs.renameSync;
  let renameCalls = 0;
  t.mock.method(fs, "renameSync", (from, to) => {
    renameCalls++;
    if (renameCalls === 2) {
      // Simulate another actor recreating target before rollback runs.
      fs.mkdirSync(to, { recursive: true });
      fs.writeFileSync(path.join(to, "intruder.txt"), "intruder");
      throw Object.assign(new Error("synthetic EPERM on second rename"), { code: "EPERM" });
    }
    return realRenameSync(from, to);
  });

  assert.throws(
    () => replaceDirectorySync(temp2, target),
    (error) => error?.code === "EPERM"
  );
  const survivingBackups = fs.readdirSync(root).filter((name) => name.startsWith("engine.old-"));
  assert.equal(survivingBackups.length, 1, "old bundle backup must be preserved when target already exists during rollback");
  assert.equal(
    fs.readFileSync(path.join(root, survivingBackups[0], "new.txt"), "utf8"),
    "new-good",
    "preserved backup still contains the previous good bundle"
  );
});

// ---------------------------------------------------------------------------
// WK-22B musicType preserved in summarizeCatalog and enrichedCatalog fallback
// ---------------------------------------------------------------------------

test("summarizeCatalog keeps musicType and /v1/catalog falls back when metadata lacks musicType", { timeout: 10_000 }, async (t) => {
  const { dataset } = syntheticDatasetAndCatalog();
  const catalog = buildCatalog(dataset.data);
  const summary = summarizeCatalog(catalog);
  assert.equal(summary.musics[0].musicType, 2);
  assert.equal(summary.musics[1].musicType, 3);

  // End-to-end /v1/catalog with metadata whose songs have musicType=null.
  const metaRoot = makeTempDir(t, "r15-meta-");
  fs.writeFileSync(
    path.join(metaRoot, "music-data.json"),
    JSON.stringify({ songs: [{ id: 100001, title: "Song A" }, { id: 100002, title: "Song B" }], characters: [], bands: [] })
  );
  const readyTemplate = {
    type: "ready",
    datasets: {
      intl: {
        region: "tw",
        sha256: "a".repeat(64),
        bytes: 2,
        events: catalog.events.length,
        musics: catalog.musics.length,
        challenges: catalog.challengeMusics.length,
        catalog: summary,
      },
    },
  };
  const srv = await startServer(
    t,
    {
      datasets: ["intl"],
      musicData: { intl: pathToFileURL(metaRoot).href + "/", jp: "http://127.0.0.1:9/unused" },
    },
    readyTemplate
  );
  await srv.waitFor(async () => (await srv.send("/v1/catalog/intl")).status === 200, "catalog metadata ready");
  const res = await srv.send("/v1/catalog/intl");
  assert.equal(res.status, 200);
  assert.equal(res.body.musics[0].musicType, 2, "falls back to catalog musicType when song metadata has none");
  assert.equal(res.body.musics[1].musicType, 3);
});

// test_r15_wk07_musics_array_check
test("WK-07 rejects non-array _memory._musicGroups._musics and accepts array/null", () => {
  const { dataset, catalog } = syntheticDatasetAndCatalog();
  const bad = structuredClone(BASE_PLAYER);
  bad._memory = { _musicGroups: [{ _musics: "x" }] };
  assert.throws(
    () => buildAccount({ player: bad, goal: { kind: "score" } }, dataset, catalog),
    (err) => {
      assert.equal(err.code, "invalid_request");
      assert.equal(err.field, "player._memory._musicGroups");
      return true;
    },
  );
  for (const okMusics of [null, undefined, [{ _musicId: 1 }]]) {
    const good = structuredClone(BASE_PLAYER);
    good._memory = { _musicGroups: [{ _musics: okMusics }] };
    const account = buildAccount({ player: good, goal: { kind: "score" } }, dataset, catalog);
    assert.equal(account.format, "ournotes.account/1");
  }
});

// test_r15_wk12_status_runtime_strips_query
test("WK-12 /v1/status runtime omits signed query and fragment", async (t) => {
  const srv = await startServer(t, { runtimeUrl: "https://cdn.example.invalid/engine/runtime.json?sig=secret-signature-value&token=abc#frag" });
  const res = await srv.send("/v1/status");
  assert.equal(res.status, 200);
  assert.equal(res.body.runtime, "https://cdn.example.invalid/engine/runtime.json");
  assert.equal(res.text.includes("secret-signature-value"), false);
  assert.equal(res.text.includes("token=abc"), false);
});

// test_r15_wk13_benchmark_integer_limit
test("WK-13 benchmark rejects fractional --time-limit-ms in precheck", async () => {
  const { spawnSync } = await import("node:child_process");
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "r15-bench-int-"));
  try {
    const accPath = path.join(dir, "account.json");
    const dsPath = path.join(dir, "dataset.json");
    fs.writeFileSync(accPath, JSON.stringify({ _player: BASE_PLAYER }), "utf8");
    fs.writeFileSync(dsPath, JSON.stringify({
      master: {
        MasterLiveMusic: { columns: ["_id", "_expertID"], rows: [[100001, 10000103]] },
      },
      charts: [{ scoreId: 10000103 }],
    }), "utf8");
    const benchPath = fileURLToPath(new URL("../scripts/benchmark.mjs", import.meta.url));
    for (const bad of ["1500.5", "0.5"]) {
      const r = spawnSync(process.execPath, [benchPath, "--account", accPath, "--dataset", dsPath, "--time-limit-ms", bad], { encoding: "utf8", timeout: 15_000 });
      assert.notEqual(r.status, 0);
      assert.match(String(r.stderr), /--time-limit-ms must be an integer between 1000 and 10000/);
    }
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

// test_r15_wk21_405_method_not_allowed
test("WK-21 known routes with wrong method return 405 + Allow, unknown stays 404", async (t) => {
  const srv = await startServer(t, {});
  for (const [pathname, expectedAllow] of [["/healthz", "GET"], ["/v1/status", "GET"], ["/v1/recommend", "POST"], ["/v1/catalog/intl", "GET"]]) {
    const res = await new Promise((resolve, reject) => {
      const req = http.request({ host: "127.0.0.1", port: srv.port, path: pathname, method: "DELETE", headers: { authorization: `Bearer ${srv.token}` }, agent: false }, (resp) => {
        const chunks = [];
        resp.on("data", (c) => chunks.push(c));
        resp.on("end", () => resolve({ status: resp.statusCode, headers: resp.headers, text: Buffer.concat(chunks).toString("utf8") }));
      });
      req.once("error", reject);
      req.end();
    });
    assert.equal(res.status, 405, `${pathname} got ${res.status}: ${res.text}`);
    assert.equal(String(res.headers.allow), expectedAllow);
    assert.match(res.text, /method_not_allowed/);
  }
  const missing = await srv.send("/v1/definitely-not-a-route");
  assert.equal(missing.status, 404);
  const health = await srv.send("/healthz");
  assert.notEqual(health.status, 405);
});
