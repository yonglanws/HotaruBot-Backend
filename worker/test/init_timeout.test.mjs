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
  posted = [];
  terminations = 0;

  constructor() {
    super();
    created.push(this);
    if (FakeWorker.silentInstances > 0) {
      FakeWorker.silentInstances -= 1;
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
  assert.equal(firstSilent.terminations, 1);

  await waitFor(() => pool.status().ready === 2, "timed-out slot restart", 3_000);
  assert.equal(pool.settled, 2);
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
