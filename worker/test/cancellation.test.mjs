import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { EventEmitter, getEventListeners } from "node:events";
import http from "node:http";
import { syncBuiltinESMExports } from "node:module";
import test, { after } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import workerThreads, { Worker } from "node:worker_threads";
import { Pool } from "../src/pool.mjs";

const threads = [];

class FakeWorker extends EventEmitter {
  posted = [];
  running = false;
  terminations = 0;

  constructor() {
    super();
    threads.push(this);
    queueMicrotask(() => this.emit("message", { type: "ready" }));
  }

  postMessage({ payload }) {
    this.posted.push(payload.id);
    this.running = true;
  }

  finish(result) {
    this.running = false;
    this.emit("message", { type: "result", result });
  }

  async terminate() {
    this.terminations++;
  }
}

// Replace only the thread boundary; the pool and HTTP server run their real code.
const realWorker = workerThreads.Worker;
workerThreads.Worker = FakeWorker;
syncBuiltinESMExports();
assert.equal(Worker, FakeWorker);
after(() => {
  workerThreads.Worker = realWorker;
  syncBuiltinESMExports();
});

function makePool(t, maxQueue = 1) {
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue });
  const thread = threads.at(-1);
  t.after(async () => {
    while (thread.running) thread.finish({});
    await pool.close();
  });
  return { pool, thread };
}

function submit(pool, id, signal) {
  return pool.submit({ id }, 20_000, signal);
}

const countAbort = (signal) => getEventListeners(signal, "abort").length;

test("pre-aborted submissions never enter the queue or reach a thread", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  const signal = AbortSignal.abort();
  const outcome = submit(pool, "pre-aborted", signal).catch((error) => error);

  assert.deepEqual(thread.posted, []);
  assert.equal(pool.status().queued, 0);
  assert.equal(await outcome, signal.reason);
  assert.equal(countAbort(signal), 0);
});

test("queue abort immediately frees capacity without reordering other jobs", async (t) => {
  const { pool, thread } = makePool(t, 2);
  await pool.readyPromise;
  const aborter = new AbortController();
  const survivor = new AbortController();
  const first = submit(pool, "active");
  const cancelled = submit(pool, "cancelled", aborter.signal).catch((error) => error);
  const next = submit(pool, "survivor", survivor.signal);
  await assert.rejects(submit(pool, "overflow"), { code: "busy" });

  aborter.abort();
  assert.equal(pool.status().queued, 1);
  assert.equal(countAbort(aborter.signal), 0);
  assert.equal(await cancelled, aborter.signal.reason);
  const replacement = submit(pool, "replacement");

  thread.finish("first result");
  assert.deepEqual(thread.posted, ["active", "survivor"]);
  assert.equal(countAbort(survivor.signal), 0, "dispatch detaches the abort listener");
  survivor.abort();
  thread.finish("second result");
  thread.finish("third result");
  assert.deepEqual(await Promise.all([first, next, replacement]), ["first result", "second result", "third result"]);
  assert.deepEqual(thread.posted, ["active", "survivor", "replacement"]);
  assert.equal(thread.terminations, 0);
});

test("initialization failure rejects queued work and detaches its abort listener", async (t) => {
  const { pool, thread } = makePool(t);
  const startup = pool.readyPromise.catch((error) => error);
  const controller = new AbortController();
  const queued = submit(pool, "queued", controller.signal).catch((error) => error);

  assert.equal(countAbort(controller.signal), 1);
  thread.emit("message", { type: "fatal", message: "synthetic initialization failure" });
  assert.equal((await startup).code, "unavailable");
  assert.equal((await queued).code, "unavailable");
  assert.equal(countAbort(controller.signal), 0);
  assert.equal(pool.status().queued, 0);
  assert.deepEqual(thread.posted, []);
});

test("shutdown settles running and queued work and detaches queued listeners", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  const controller = new AbortController();
  const active = submit(pool, "active").catch((error) => error);
  const queued = submit(pool, "queued", controller.signal).catch((error) => error);

  await pool.close();
  assert.equal(pool.status().queued, 0);
  assert.equal(pool.status().busy, 0);
  assert.equal(countAbort(controller.signal), 0);
  assert.equal((await queued).code, "unavailable");
  assert.equal((await active).code, "worker_failed");
  assert.deepEqual(thread.posted, ["active"]);
  assert.equal(thread.terminations, 1);
  await assert.rejects(submit(pool, "after close"), { code: "unavailable" });
});

const createHttpServer = http.createServer;
let serverInstance = 0;

async function startServer(t) {
  // The module starts on import. Supply only synthetic config and no runtime datasets.
  const savedEnv = process.env;
  let config;
  try {
    process.env = { LOG_LEVEL: "error", WORKER_CONCURRENCY: "1", WORKER_MAX_QUEUE: "1" };
    ({ config } = await import("../src/config.mjs"));
  } finally {
    process.env = savedEnv;
  }
  const token = randomUUID();
  Object.assign(config, { listen: { host: "127.0.0.1", port: 0 }, workerToken: token, datasets: [] });
  const received = new Map();
  let server;
  t.mock.method(http, "createServer", (handler) => {
    server = createHttpServer((req, res) => {
      const closed = new Promise((resolve) => res.once("close", resolve));
      const handled = handler(req, res);
      received.set(req.url, { res, closed, handled });
    });
    t.after(async () => {
      const thread = threads.at(-1);
      while (thread.running) thread.finish({});
      await new Promise((resolve) => {
        server.close(resolve);
        server.closeAllConnections();
      });
    });
    return server;
  });
  const signals = ["SIGINT", "SIGTERM"].map((signal) => [signal, process.listeners(signal)]);
  try {
    await import(`../src/server.mjs?test=${++serverInstance}`);
  } finally {
    for (const [signal, before] of signals) {
      for (const listener of process.listeners(signal)) {
        if (!before.includes(listener)) process.off(signal, listener);
      }
    }
  }

  function send(path, body) {
    const req = http.request({
      host: "127.0.0.1",
      port: server.address().port,
      path,
      method: body === undefined ? "GET" : "POST",
      headers: { authorization: `Bearer ${token}` },
      agent: false,
    });
    const response = new Promise((resolve, reject) => {
      req.once("error", reject);
      req.once("response", async (res) => {
        try {
          const chunks = [];
          for await (const chunk of res) chunks.push(chunk);
          resolve({ status: res.statusCode, body: JSON.parse(Buffer.concat(chunks)) });
        } catch (error) {
          reject(error);
        }
      });
    });
    response.catch(() => {}); // Tests may intentionally destroy this client request.
    req.end(body === undefined ? undefined : JSON.stringify(body));
    return { req, response };
  }

  const status = async () => (await send("/v1/status").response).body;
  return { send, status, received, thread: threads.at(-1) };
}

async function waitFor(check, description) {
  for (let attempt = 0; attempt < 200; attempt++) {
    if (await check()) return;
    await delay(5);
  }
  assert.fail(`timed out waiting for ${description}`);
}

test("HTTP disconnect removes a fully uploaded queued request and reclaims the slot", { timeout: 5_000 }, async (t) => {
  const { send, status, received, thread } = await startServer(t);
  const active = send("/v1/recommend?active", { id: "active" });
  await waitFor(() => thread.running, "active request dispatch");
  const path = "/v1/recommend?cancelled";
  const cancelled = send(path, { id: "cancelled" });
  await waitFor(async () => (await status()).queued === 1, "queued request admission");
  const overflow = await send("/v1/recommend?overflow", { id: "overflow" }).response;
  assert.deepEqual(overflow, { status: 429, body: { error: { code: "busy", message: "worker queue is full" } } });

  cancelled.req.destroy();
  await received.get(path).closed;
  assert.equal((await status()).queued, 0, "disconnected request still occupies queue capacity");
  await received.get(path).handled;
  assert.equal(received.get(path).res.headersSent, false);
  const replacement = send("/v1/recommend?replacement", { id: "replacement" });
  await waitFor(async () => (await status()).queued === 1, "replacement admission before active job completes");

  thread.finish({ id: "first result" });
  assert.deepEqual(await active.response, { status: 200, body: { id: "first result" } });
  assert.deepEqual(thread.posted, ["active", "replacement"]);
  thread.finish({ id: "replacement result" });
  assert.deepEqual(await replacement.response, { status: 200, body: { id: "replacement result" } });
});

test("HTTP disconnect does not terminate active work or write a late response", { timeout: 5_000 }, async (t) => {
  const { send, status, received, thread } = await startServer(t);
  const path = "/v1/recommend?active";
  const active = send(path, { id: "active" });
  await waitFor(() => thread.running, "active request dispatch");

  active.req.destroy();
  const { res, closed, handled } = received.get(path);
  await closed;
  assert.equal((await status()).busy, 1);
  assert.equal(thread.terminations, 0);
  thread.finish({ id: "unused result" });
  await handled;
  assert.equal(res.headersSent, false, "handler wrote a response after disconnect");
  assert.equal(res.listenerCount("close"), 0);
  assert.equal((await status()).busy, 0);
  assert.equal(thread.terminations, 0);
});
