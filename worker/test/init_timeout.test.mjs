import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { syncBuiltinESMExports } from "node:module";
import test, { after } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import workerThreads, { Worker } from "node:worker_threads";
import { Pool } from "../src/pool.mjs";

const created = [];

class FakeWorker extends EventEmitter {
  static silentInstances = 0;
  static readyDelays = [];
  static modes = [];
  posted = [];
  terminations = 0;

  constructor() {
    super();
    created.push(this);
    const mode = FakeWorker.modes.shift();
    if (mode === "silent") return;
    if (mode === "fatal") {
      queueMicrotask(() => this.emit("message", { type: "fatal", message: "synthetic initial fatal" }));
      return;
    }
    if (FakeWorker.silentInstances > 0) {
      FakeWorker.silentInstances -= 1;
      return;
    }
    const delay = FakeWorker.readyDelays.shift();
    if (delay !== undefined && delay > 0) {
      setTimeout(() => this.emit("message", { type: "ready" }), delay);
      return;
    }
    queueMicrotask(() => this.emit("message", { type: "ready" }));
  }

  postMessage(payload) {
    this.posted.push(payload);
  }

  async terminate() {
    this.terminations += 1;
  }
}

const realWorker = workerThreads.Worker;
workerThreads.Worker = FakeWorker;
syncBuiltinESMExports();
assert.equal(Worker, FakeWorker);
after(() => {
  workerThreads.Worker = realWorker;
  syncBuiltinESMExports();
});

async function waitFor(predicate, label, timeoutMs = 3_000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (predicate()) return;
    await delay(10);
  }
  assert.fail(`timed out waiting for ${label}`);
}

test("silent worker initialization times out, terminates, and restarts", { timeout: 6_000 }, async (t) => {
  FakeWorker.silentInstances = 1;
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1, initTimeoutMs: 40 });
  const first = created.at(-1);
  t.after(async () => {
    FakeWorker.silentInstances = 0;
    await pool.close();
  });

  const started = Date.now();
  const error = await pool.readyPromise.catch((err) => err);
  assert.equal(error.code, "unavailable");
  assert.match(error.message, /initialization timed out/);
  assert.ok(Date.now() - started < 1_000, "readyPromise must settle at the init timeout");
  assert.equal(first.terminations, 1);
  assert.equal(pool.status().ready, 0);

  const before = created.length;
  await waitFor(
    () => created.length > before && pool.status().ready === 1,
    "replacement worker ready",
    3_000
  );
  assert.equal(pool.settled, 1);
});

test("one silent slot does not prevent another ready slot from serving", { timeout: 6_000 }, async (t) => {
  FakeWorker.silentInstances = 1;
  const pool = new Pool({ size: 2, jobGraceMs: 0, maxQueue: 2, initTimeoutMs: 50 });
  t.after(async () => {
    FakeWorker.silentInstances = 0;
    await pool.close();
  });

  await pool.readyPromise;
  assert.equal(pool.status().ready, 1);
  const firstSilent = created[0];
  await waitFor(() => firstSilent.terminations === 1, "silent slot init timeout");

  await waitFor(() => pool.status().ready === 2, "timed-out slot restart", 3_000);
  assert.equal(pool.settled, 2);
});

test("readyPromise resolves when a retried slot serves while a sibling stays silent", { timeout: 6_000 }, async (t) => {
  FakeWorker.modes = ["fatal", "silent"];
  const pool = new Pool({ size: 2, jobGraceMs: 0, maxQueue: 2, initTimeoutMs: 5_000 });
  t.after(async () => {
    FakeWorker.modes = [];
    await pool.close();
  });

  const started = Date.now();
  await pool.readyPromise;
  assert.ok(Date.now() - started < 2_500, "readyPromise waited for the silent sibling");
  assert.equal(pool.status().ready, 1);
  assert.equal(pool.settled, 1);
});

test("ready slot clears its initialization timer", async (t) => {
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1, initTimeoutMs: 25 });
  t.after(async () => {
    await pool.close();
  });
  await pool.readyPromise;
  const worker = created.at(-1);
  await delay(80);
  assert.equal(pool.status().ready, 1);
  assert.equal(worker.terminations, 0);
});

test("queued work survives sibling init timeout while another slot is still starting", { timeout: 3_000 }, async (t) => {
  FakeWorker.silentInstances = 1;
  FakeWorker.readyDelays = [80];
  const pool = new Pool({ size: 2, jobGraceMs: 0, maxQueue: 2, initTimeoutMs: 40 });
  t.after(async () => {
    FakeWorker.silentInstances = 0;
    FakeWorker.readyDelays = [];
    await pool.close();
  });
  // Keep slot 1 eligible to finish after slot 0's 40ms timeout so a queued job
  // can wait for the starting sibling instead of being rejected immediately.
  clearTimeout(pool.slots[1].initTimer);
  pool.slots[1].initTimer = null;
  const job = pool.submit({ id: "wait-for-sibling" }, 5_000);
  await waitFor(() => created.at(-1).posted.length === 1, "sibling dispatched queued job", 2_000);
  created.at(-1).emit("message", { type: "result", result: { id: "served" } });
  assert.deepEqual(await job, { id: "served" });
  assert.equal(pool.status().ready, 1);
});

test("post-startup init timeout fails queued work immediately instead of at deadline", { timeout: 3_000 }, async (t) => {
  FakeWorker.silentInstances = 0;
  FakeWorker.readyDelays = [];
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1, initTimeoutMs: 40 });
  t.after(async () => {
    FakeWorker.silentInstances = 0;
    FakeWorker.readyDelays = [];
    await pool.close();
  });
  await pool.readyPromise;
  FakeWorker.silentInstances = 1;
  const before = created.length;
  pool.recycleStaleSlot(pool.slots[0]);
  await waitFor(() => created.length === before + 1, "replacement worker spawned");
  const started = Date.now();
  const error = await pool.submit({ id: "queued" }, 60_000).catch((err) => err);
  assert.equal(error.code, "unavailable");
  assert.match(error.message, /initialization timed out/);
  assert.ok(Date.now() - started < 1_000, "queued work must fail at init timeout");
});
