import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { EventEmitter, getEventListeners } from "node:events";
import http from "node:http";
import net from "node:net";
import { syncBuiltinESMExports } from "node:module";
import test, { after } from "node:test";
import { setTimeout as delay } from "node:timers/promises";
import workerThreads, { Worker } from "node:worker_threads";
import { Pool } from "../src/pool.mjs";

const threads = [];

class FakeWorker extends EventEmitter {
  static readyTemplate = { type: "ready" };
  posted = [];
  running = false;
  terminations = 0;

  constructor() {
    super();
    threads.push(this);
    queueMicrotask(() => this.emit("message", structuredClone(FakeWorker.readyTemplate)));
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

async function startServer(t, configOverrides = {}) {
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
  Object.assign(config, {
    listen: { host: "127.0.0.1", port: 0 },
    workerToken: token,
    datasets: [],
    ...configOverrides,
  });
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
  return { send, status, received, thread: threads.at(-1), server, token, config };
}

async function waitFor(check, description) {
  for (let attempt = 0; attempt < 500; attempt++) {
    if (await check()) return;
    await delay(10);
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

test("oversized chunked request gets a clean 413 and keeps serving", { timeout: 5_000 }, async (t) => {
  const { server, token, config, send } = await startServer(t);
  const previousLimit = config.maxBodyBytes;
  config.maxBodyBytes = 1024;
  t.after(() => {
    config.maxBodyBytes = previousLimit;
  });
  const response = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "transfer-encoding": "chunked",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.write(Buffer.alloc(1024, "a"));
    req.write(Buffer.alloc(16, "b"));
    req.end();
  });
  assert.equal(response.status, 413);
  assert.equal(response.headers.connection, "close");
  assert.equal(response.body.error.code, "invalid_request");
  assert.match(response.body.error.message, /too large/);
  const next = await send("/v1/status").response;
  assert.equal(next.status, 200);
});

test("oversized declared body gets a clean 413 without hanging the connection", { timeout: 5_000 }, async (t) => {
  const { server, token, config } = await startServer(t);
  const previousLimit = config.maxBodyBytes;
  config.maxBodyBytes = 1024;
  t.after(() => {
    config.maxBodyBytes = previousLimit;
  });
  const response = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "content-type": "application/json",
          "content-length": "1040",
          connection: "close",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.write(Buffer.alloc(1040, "a"));
    req.end();
  });
  assert.equal(response.status, 413);
  assert.equal(response.headers.connection, "close");
  assert.equal(response.headers["x-content-type-options"], "nosniff");
  assert.equal(response.body.error.code, "invalid_request");
});

test("JSON responses include X-Content-Type-Options nosniff", { timeout: 5_000 }, async (t) => {
  const { server, token } = await startServer(t);
  const response = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/status",
        method: "GET",
        headers: { authorization: `Bearer ${token}` },
        agent: false,
      },
      (res) => {
        res.resume();
        res.on("end", () =>
          resolve({ status: res.statusCode, headers: res.headers })
        );
      }
    );
    req.on("error", reject);
    req.end();
  });
  assert.equal(response.status, 200);
  assert.equal(response.headers["x-content-type-options"], "nosniff");
});

test("oversized chunked upload is rejected before the client finishes sending", { timeout: 5_000 }, async (t) => {
  const { server, token, config } = await startServer(t);
  const previousLimit = config.maxBodyBytes;
  config.maxBodyBytes = 1024;
  t.after(() => {
    config.maxBodyBytes = previousLimit;
  });
  const result = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "transfer-encoding": "chunked",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.write(Buffer.alloc(2048, "a"));
    // Deliberately do not end the request: the server must still answer and close.
    setTimeout(() => {
      try {
        req.destroy();
      } catch {
        // ignore cleanup failure
      }
    }, 1_000).unref();
  });
  assert.equal(result.status, 413);
  assert.equal(result.body.error.code, "invalid_request");
});

test("stalled request body times out, releases its reservation and keeps serving", { timeout: 5_000 }, async (t) => {
  const { send, status, server, token, config, thread } = await startServer(t);
  const previousTimeout = config.requestTimeoutMs;
  config.requestTimeoutMs = 300;
  t.after(() => {
    config.requestTimeoutMs = previousTimeout;
  });

  let slowReq;
  const slowResponse = new Promise((resolve, reject) => {
    slowReq = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?slow",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "content-type": "application/json",
          "content-length": "1000",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    slowReq.on("error", reject);
    slowReq.write('{"partial":');
  });

  await waitFor(async () => (await status()).reservedBytes === 1000, "slow upload reservation");
  const blocked = await send("/v1/recommend?blocked", { id: "blocked" }).response;
  assert.equal(blocked.status, 429);
  assert.equal(blocked.body.error.code, "busy");

  const timedOut = await slowResponse;
  slowReq.destroy();
  assert.equal(timedOut.status, 408);
  assert.equal(timedOut.headers.connection, "close");
  assert.equal(timedOut.body.error.code, "request_timeout");
  assert.match(timedOut.body.error.message, /timed out/);
  await waitFor(async () => (await status()).reservedBytes === 0, "reservation release");

  const after = send("/v1/recommend?after", { id: "after" });
  await waitFor(() => thread.running, "follow-up request dispatch");
  thread.finish({ id: "after result" });
  assert.deepEqual(await after.response, { status: 200, body: { id: "after result" } });
});

test("HTTP endpoints enforce bearer auth and report health transitions", { timeout: 5_000 }, async (t) => {
  const { server, token, thread } = await startServer(t);
  const request = (path, headers = {}) =>
    new Promise((resolve, reject) => {
      const req = http.request(
        {
          host: "127.0.0.1",
          port: server.address().port,
          path,
          method: "GET",
          headers,
          agent: false,
        },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => {
            resolve({
              status: res.statusCode,
              body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
            });
          });
        }
      );
      req.on("error", reject);
      req.end();
    });
  assert.deepEqual(await request("/healthz"), { status: 200, body: { ok: true, workers: 1 } });
  const missing = await request("/v1/status");
  assert.equal(missing.status, 401);
  assert.equal(missing.body.error.code, "unauthorized");
  const wrong = await request("/v1/status", { authorization: "Bearer wrong-token" });
  assert.equal(wrong.status, 401);
  const authorized = await request("/v1/status", { authorization: `Bearer ${token}` });
  assert.equal(authorized.status, 200);
  assert.equal(authorized.body.ok, true);

  thread.emit("exit", 1);
  await waitFor(async () => (await request("/healthz")).status === 503, "healthz 503 after exit");
  assert.deepEqual(await request("/healthz"), { status: 503, body: { ok: false, workers: 0 } });
});

test("catalog endpoint reports unavailable datasets and enriches loaded catalogs", { timeout: 5_000 }, async (t) => {
  const { server, token, config, thread } = await startServer(t);
  const requestCatalog = () =>
    new Promise((resolve, reject) => {
      const req = http.request(
        {
          host: "127.0.0.1",
          port: server.address().port,
          path: "/v1/catalog/intl",
          method: "GET",
          headers: { authorization: `Bearer ${token}` },
          agent: false,
        },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => {
            resolve({
              status: res.statusCode,
              body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
            });
          });
        }
      );
      req.on("error", reject);
      req.end();
    });

  const disabled = await requestCatalog();
  assert.equal(disabled.status, 404);
  assert.equal(disabled.body.error.code, "dataset_unavailable");
  config.datasets.push("intl");
  t.after(() => {
    config.datasets = [];
  });
  const notLoaded = await requestCatalog();
  assert.equal(notLoaded.status, 503);
  assert.match(notLoaded.body.error.message, /not loaded yet/);

  thread.emit("message", {
    type: "ready",
    datasets: {
      intl: {
        sha256: "a".repeat(64),
        catalog: {
          events: [{ id: 1 }],
          musics: [{ id: 100001, difficulties: ["expert"], scoreIds: { expert: 10000103 }, hasLuck: null }],
          challengeMusics: [],
          arenaMusics: [],
          memberCards: [],
          supportCards: [],
        },
      },
    },
  });
  const loaded = await requestCatalog();
  assert.equal(loaded.status, 200);
  assert.deepEqual(loaded.body.events, [{ id: 1 }]);
  assert.deepEqual(loaded.body.characters, []);
  assert.deepEqual(loaded.body.bands, []);
  assert.equal(loaded.body.musics[0].id, 100001);
  assert.deepEqual(loaded.body.musics[0].scoreIds, { expert: 10000103 });
  assert.equal(loaded.body.musics[0].title, null);
  assert.equal(loaded.body.metadataReady, false);
});

test("failed music metadata load retries on a later catalog request", { timeout: 5_000 }, async (t) => {
  const fs = await import("node:fs/promises");
  const os = await import("node:os");
  const path = await import("node:path");
  const { pathToFileURL } = await import("node:url");
  const metaDir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-meta-retry-"));
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-meta-cache-"));
  t.after(async () => {
    await fs.rm(metaDir, { recursive: true, force: true });
    await fs.rm(dataDir, { recursive: true, force: true });
  });
  const metaBase = `${pathToFileURL(metaDir).href}/`;
  const { server, token, thread } = await startServer(t, {
    datasets: ["intl"],
    musicData: { intl: metaBase, jp: metaBase },
    dataDir,
    metaRetryCooldownMs: 0,
  });
  const requestCatalog = () =>
    new Promise((resolve, reject) => {
      const req = http.request(
        {
          host: "127.0.0.1",
          port: server.address().port,
          path: "/v1/catalog/intl",
          method: "GET",
          headers: { authorization: `Bearer ${token}` },
          agent: false,
        },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => {
            resolve({
              status: res.statusCode,
              body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
            });
          });
        }
      );
      req.on("error", reject);
      req.end();
    });
  thread.emit("message", {
    type: "ready",
    datasets: {
      intl: {
        sha256: "a".repeat(64),
        catalog: {
          events: [],
          musics: [{ id: 100001, difficulties: ["expert"], scoreIds: {} }],
          challengeMusics: [],
          arenaMusics: [],
          memberCards: [],
          supportCards: [],
        },
      },
    },
  });
  const first = await requestCatalog();
  assert.equal(first.status, 200);
  assert.equal(first.body.musics[0].title, null);
  assert.equal(first.body.metadataReady, false);

  await fs.writeFile(
    path.join(metaDir, "music-data.json"),
    JSON.stringify({ format: "moenotes.music-data/1", songs: [{ id: 100001, title: "Retry Song" }] })
  );
  const second = await requestCatalog();
  assert.equal(second.status, 200);
  assert.equal(second.body.musics[0].title, "Retry Song");
  assert.equal(second.body.metadataReady, true);
});

test("failed metadata retries honor the cooldown before fetching again", { timeout: 5_000 }, async (t) => {
  const requests = [];
  const metaServer = http.createServer((req, res) => {
    requests.push(req.url);
    res.writeHead(404);
    res.end("missing");
  });
  await new Promise((resolve) => metaServer.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => metaServer.close(resolve)));
  const base = `http://127.0.0.1:${metaServer.address().port}/meta`;
  const { send } = await startServer(t, {
    datasets: ["intl"],
    musicData: { intl: base, jp: base },
    metaRetryCooldownMs: 30_000,
  });
  await waitFor(() => requests.length >= 2, "initial metadata failure");
  const before = requests.length;
  const first = await send("/v1/catalog/intl").response;
  const second = await send("/v1/catalog/intl").response;
  assert.equal(first.status, 503);
  assert.equal(second.status, 503);
  await delay(50);
  assert.equal(requests.length, before);
});

test("non-recommend routes reject request bodies and stay serving", { timeout: 5_000 }, async (t) => {
  const { server, send } = await startServer(t);
  const response = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/healthz",
        method: "GET",
        headers: { "transfer-encoding": "chunked" },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.write(Buffer.alloc(1024, "x"));
    req.end();
  });
  assert.equal(response.status, 413);
  assert.equal(response.headers.connection, "close");
  assert.equal(response.body.error.code, "invalid_request");
  const after = await send("/v1/status").response;
  assert.equal(after.status, 200);
});

test("chunked upload exceeding byte budget returns 429, releases bytes, and keeps serving", { timeout: 5_000 }, async (t) => {
  const { server, token, config, status, send, thread } = await startServer(t, {
    maxQueueBytes: 64,
  });
  t.after(() => {
    config.maxQueueBytes = 128 << 20;
  });
  let requestRef;
  const response = new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?budget",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "transfer-encoding": "chunked",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    requestRef = req;
    req.on("error", reject);
    req.write(Buffer.alloc(10, "a"));
    waitFor(async () => (await status()).reservedBytes === 10, "first chunk reservation").then(() => {
      req.write(Buffer.alloc(100, "b"));
    }, reject);
  });
  t.after(() => {
    try {
      requestRef?.destroy();
    } catch {
      // ignore cleanup failure
    }
  });

  const result = await response;
  assert.equal(result.status, 429);
  assert.equal(result.headers.connection, "close");
  assert.equal(result.body.error.code, "busy");
  await waitFor(async () => {
    const current = await status();
    return current.reservedBytes === 0 && current.bufferedBytes === 0;
  }, "reservation bytes released");

  const after = send("/v1/recommend?after-budget", { id: "after" });
  await waitFor(() => thread.running, "follow-up job dispatched");
  thread.finish({ id: "after result" });
  assert.deepEqual(await after.response, { status: 200, body: { id: "after result" } });
});

test("queue admission rejects malformed JSON before parsing when the pool is full", { timeout: 5_000 }, async (t) => {
  const { send, status, server, token, thread } = await startServer(t);
  const active = send("/v1/recommend?active", { id: "active" });
  await waitFor(() => thread.running, "active request dispatch");
  const queued = send("/v1/recommend?queued", { id: "queued" });
  await waitFor(async () => (await status()).queued === 1, "queued request admission");
  const overflow = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?overflow",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "content-type": "application/json",
          "content-length": "4",
          connection: "close",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.end("{bad");
  });
  assert.equal(overflow.status, 429);
  assert.equal(overflow.body.error.code, "busy");
  thread.finish({ id: "active result" });
  assert.deepEqual(await active.response, { status: 200, body: { id: "active result" } });
  thread.finish({ id: "queued result" });
  assert.deepEqual(await queued.response, { status: 200, body: { id: "queued result" } });
});

test("heap budget rejects >4 MiB invalid JSON before parsing it", { timeout: 10_000 }, async (t) => {
  // maxQueueBytes lies between the raw 4.5 MiB body and its 2x heap estimate.
  const { server, token, config, thread } = await startServer(t, {
    maxQueueBytes: 6 << 20,
  });
  t.after(() => {
    config.maxQueueBytes = 128 << 20;
  });
  const result = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?heap-budget",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "transfer-encoding": "chunked",
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            headers: res.headers,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", (error) => {
      // The server may close the connection after the 429 while the client is
      // still writing; the response promise still resolves if received.
      if (!req.destroyed) reject(error);
    });
    req.end(Buffer.alloc(4.5 * 1024 * 1024, "x"));
  });
  assert.equal(result.status, 429);
  assert.equal(result.headers.connection, "close");
  assert.equal(result.body.error.code, "busy");
  assert.equal(thread.posted.length, 0, "oversized invalid JSON must not reach a worker");
  await waitFor(async () => (await sendStatus()).bufferedBytes === 0, "heap reservation released");

  async function sendStatus() {
    return new Promise((resolve, reject) => {
      const req = http.request(
        {
          host: "127.0.0.1",
          port: server.address().port,
          path: "/v1/status",
          method: "GET",
          headers: { authorization: `Bearer ${token}` },
          agent: false,
        },
        (res) => {
          const chunks = [];
          res.on("data", (chunk) => chunks.push(chunk));
          res.on("end", () => resolve(JSON.parse(Buffer.concat(chunks).toString("utf8"))));
        }
      );
      req.on("error", reject);
      req.end();
    });
  }
});

test("pool startup settled count ignores post-ready crashes and transient respawn stays available", { timeout: 5_000 }, async (t) => {
  const pool = new Pool({ size: 2, jobGraceMs: 0, maxQueue: 2 });
  t.after(async () => {
    await pool.close();
  });
  const [slot0Worker, slot1Worker] = threads.slice(-2);

  // Crash slot0 before slot1 sends ready; once slot1 serves, readyPromise
  // resolves even though slot0 has not completed its initial settlement.
  slot0Worker.emit("exit", 1);
  let readyResolved = false;
  pool.readyPromise.then(() => {
    readyResolved = true;
  });
  await delay(20);
  assert.equal(readyResolved, true, "the serving slot must resolve readyPromise");
  assert.equal(pool.settled, 1, "only slot1 has settled initially");

  // During the 1s respawn window, slot0 has restartTimer active;
  // crash slot1 so both slots are transiently dead with restartTimer active, and verify submit() queues.
  slot1Worker.emit("exit", 1);
  const queuedDuringRespawn = pool.submit({ id: "during-respawn" }, 20_000);
  assert.equal(pool.status().queued, 1);

  // Respawn occurs after ~1s; FakeWorker emits ready, readyPromise resolves, and the queued job runs cleanly.
  await waitFor(() => threads.at(-1) !== slot1Worker && threads.at(-1)?.running, "respawned worker picks up queued job");
  assert.equal(pool.settled, 2);
  await pool.readyPromise;
  threads.at(-1).finish({ id: "respawned-ok" });
  assert.deepEqual(await queuedDuringRespawn, { id: "respawned-ok" });
});

test("fatal initialization terminates the worker thread", async (t) => {
  const { pool, thread } = makePool(t);
  const startup = pool.readyPromise.catch((error) => error);
  thread.emit("message", { type: "fatal", message: "synthetic initialization failure" });
  assert.equal((await startup).code, "unavailable");
  assert.equal(thread.terminations, 1);
});

test("exhausted startup failures reject readyPromise", async (t) => {
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1 });
  t.after(async () => {
    await pool.close();
  });
  const slot = pool.slots[0];
  for (let i = 0; i < 4; i++) {
    if (slot.restartTimer) {
      clearTimeout(slot.restartTimer);
      slot.restartTimer = null;
    }
    pool.onWorkerFailure(slot, new Error("crash"));
  }
  const error = await pool.readyPromise.catch((err) => err);
  assert.equal(error.code, "unavailable");
  assert.equal(pool.settled, 1);
});

test("validation error field is preserved from worker to caller", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  const pending = submit(pool, "bad-field").catch((error) => error);
  assert.deepEqual(thread.posted, ["bad-field"]);
  thread.emit("message", {
    type: "error",
    code: "invalid_request",
    field: "goal.kind",
    message: "goal.kind is invalid",
  });
  const error = await pending;
  assert.equal(error.code, "invalid_request");
  assert.equal(error.field, "goal.kind");
});

test("malformed request target returns 400 without crashing the server", { timeout: 5_000 }, async (t) => {
  const { server, token, status } = await startServer(t);
  const raw = await new Promise((resolve, reject) => {
    const socket = net.connect(server.address().port, "127.0.0.1", () => {
      socket.write(`GET // HTTP/1.1

Host: 127.0.0.1

Authorization: Bearer ${token}

Connection: close



`);
    });
    const chunks = [];
    socket.on("data", (chunk) => chunks.push(chunk));
    socket.on("end", () => resolve(Buffer.concat(chunks).toString("utf8")));
    socket.on("error", reject);
  });
  assert.match(raw, /^HTTP\/1\.1 400 /);
  assert.equal((await status()).ok, true);
});

test("dead worker pool maps unavailable to 503", { timeout: 5_000 }, async (t) => {
  const { send, thread } = await startServer(t);
  thread.emit("message", { type: "fatal", message: "synthetic initialization failure" });
  const response = await send("/v1/recommend", { region: "tw" }).response;
  assert.equal(response.status, 503);
  assert.equal(response.body.error.code, "unavailable");
});

test("queued jobs expire at their submission deadline", async (t) => {
  const { pool, thread } = makePool(t, 2);
  await pool.readyPromise;
  const active = submit(pool, "active");
  const queued = submit(pool, "queued").catch((error) => error);
  assert.equal(pool.status().queued, 1);
  pool.queue[0].deadline = Date.now() - 1;
  thread.finish("first result");
  assert.equal(await active, "first result");
  const error = await queued;
  assert.equal(error.code, "timeout");
  assert.deepEqual(thread.posted, ["active"]);
});

test("queue byte budget rejects oversized queued work and releases bytes", async (t) => {
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 4, maxQueueBytes: 10 });
  const thread = threads.at(-1);
  t.after(async () => {
    while (thread.running) thread.finish({});
    await pool.close();
  });
  await pool.readyPromise;
  const active = pool.submit({ id: "active" }, 20_000);
  const queued = pool.submit({ id: "queued" }, 20_000, undefined, 8);
  await assert.rejects(pool.submit({ id: "too-big" }, 20_000, undefined, 5), {
    code: "busy",
  });
  assert.equal(pool.status().queuedBytes, 8);
  thread.finish("first");
  await active;
  thread.finish("second");
  assert.equal(await queued, "second");
  assert.equal(pool.status().queuedBytes, 0);
});

test("byte budget accounts active and reserved payload bytes", async (t) => {
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 4, maxQueueBytes: 10 });
  const thread = threads.at(-1);
  t.after(async () => {
    while (thread.running) thread.finish({});
    await pool.close();
  });
  await pool.readyPromise;
  const active = pool.submit({ id: "active" }, 20_000, undefined, 8);
  assert.equal(pool.status().activeBytes, 8);
  assert.equal(pool.status().bufferedBytes, 8);
  await assert.rejects(pool.submit({ id: "too-large" }, 20_000, undefined, 3), {
    code: "busy",
  });
  const reservation = pool.reserve(2);
  assert.equal(pool.status().reservedBytes, 2);
  assert.throws(() => pool.reserve(1), { code: "busy" });
  assert.throws(() => reservation.resize(3), { code: "busy" });
  assert.equal(pool.status().reservedBytes, 2);
  const queued = pool.submit({ id: "queued" }, 20_000, undefined, 2, reservation);
  assert.equal(pool.status().queuedBytes, 2);
  assert.equal(pool.status().reservedBytes, 0);
  thread.finish("active result");
  assert.equal(await active, "active result");
  assert.equal(pool.status().activeBytes, 2);
  thread.finish("queued result");
  assert.equal(await queued, "queued result");
  assert.equal(pool.status().activeBytes, 0);
  assert.equal(pool.status().bufferedBytes, 0);
});

test("pool close waits for termination started by a job timeout and does not respawn", { timeout: 5_000 }, async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  let release;
  const gate = new Promise((resolve) => {
    release = resolve;
  });
  let terminateCalls = 0;
  thread.terminate = () => {
    terminateCalls += 1;
    return gate;
  };
  const job = submit(pool, "active").catch((error) => error);
  const timingOut = pool.onJobTimeout(pool.slots[0]);
  assert.equal(terminateCalls, 1);
  const spawned = threads.length;
  let closed = false;
  const closing = pool.close().then(() => {
    closed = true;
  });
  await delay(20);
  assert.equal(closed, false, "close must wait for an in-flight termination");
  release();
  await timingOut;
  await closing;
  assert.equal(closed, true);
  assert.equal((await job).code, "timeout");
  assert.equal(pool.slots[0].worker, null);
  assert.equal(threads.length, spawned, "closing pool must not respawn the timed-out slot");
});

test("post-ready fatal failures reject assigned work and retry the slot", { timeout: 5_000 }, async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  const before = threads.length;
  const active = submit(pool, "active").catch((error) => error);
  thread.emit("message", { type: "fatal", message: "transient initialization failure" });
  const error = await active;
  assert.equal(error.code, "worker_failed");
  assert.equal(pool.slots[0].dead, true);
  await assert.rejects(submit(pool, "during-restart"), { code: "unavailable" });
  await waitFor(() => threads.length > before && pool.status().ready === 1, "slot restart");
  const nextWorker = threads.at(-1);
  const pending = submit(pool, "after-restart");
  nextWorker.finish("recovered");
  assert.equal(await pending, "recovered");
});

test("dense JSON below 4 MiB is charged by structural heap estimate before parsing", { timeout: 10_000 }, async (t) => {
  const { server, token, config, thread } = await startServer(t, {
    maxQueueBytes: 20 << 20,
  });
  t.after(() => {
    config.maxQueueBytes = 128 << 20;
  });
  const count = 1_000_000;
  const payload = Buffer.from("[" + "0,".repeat(count - 1) + "0]");
  const result = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?dense-json",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "content-type": "application/json",
          "content-length": String(payload.length),
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.end(payload);
  });
  assert.equal(result.status, 429);
  assert.equal(result.body.error.code, "busy");
  assert.equal(thread.posted.length, 0, "dense JSON must be rejected before parsing");
});

test("pathological JSON token count is rejected before parsing", { timeout: 10_000 }, async (t) => {
  const { server, token, thread } = await startServer(t);
  const count = 4_000_001;
  const payload = Buffer.from("[" + "0,".repeat(count - 1) + "0]");
  const result = await new Promise((resolve, reject) => {
    const req = http.request(
      {
        host: "127.0.0.1",
        port: server.address().port,
        path: "/v1/recommend?too-many-tokens",
        method: "POST",
        headers: {
          authorization: `Bearer ${token}`,
          "content-type": "application/json",
          "content-length": String(payload.length),
        },
        agent: false,
      },
      (res) => {
        const chunks = [];
        res.on("data", (chunk) => chunks.push(chunk));
        res.on("end", () => {
          resolve({
            status: res.statusCode,
            body: JSON.parse(Buffer.concat(chunks).toString("utf8")),
          });
        });
      }
    );
    req.on("error", reject);
    req.end(payload);
  });
  assert.equal(result.status, 413);
  assert.equal(result.body.error.code, "invalid_request");
  assert.match(result.body.error.message, /too complex/);
  assert.equal(thread.posted.length, 0, "pathological JSON must not be parsed");
});

test("postMessage failures reject the job instead of crashing the pool", async (t) => {
  const { pool, thread } = makePool(t);
  await pool.readyPromise;
  thread.postMessage = () => {
    throw new Error("synthetic postMessage failure");
  };
  const error = await submit(pool, "job").catch((caught) => caught);
  assert.equal(error.code, "worker_failed");
  assert.equal(pool.status().busy, 0);
  assert.equal(pool.slots[0].dead, true);
});

test("Worker constructor failures are contained", async (t) => {
  const saved = workerThreads.Worker;
  t.after(() => {
    workerThreads.Worker = saved;
    syncBuiltinESMExports();
  });
  workerThreads.Worker = class {
    constructor() {
      throw new Error("synthetic spawn failure");
    }
  };
  syncBuiltinESMExports();
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1 });
  t.after(async () => {
    await pool.close();
  });
  assert.equal(pool.slots[0].dead, true);
  assert.match(pool.slots[0].fatal, /spawn failure/);
});

test("slots with a different dataset generation are drained and recycled", async (t) => {
  const oldTemplate = FakeWorker.readyTemplate;
  const catalogA = { events: [{ id: 1 }] };
  const catalogB = { events: [{ id: 2 }] };
  FakeWorker.readyTemplate = {
    type: "ready",
    datasets: { intl: { sha256: "a".repeat(64), catalog: catalogA } },
  };
  const pool = new Pool({ size: 2, jobGraceMs: 0, maxQueue: 2 });
  t.after(async () => {
    FakeWorker.readyTemplate = oldTemplate;
    await pool.close();
  });
  await waitFor(() => pool.status().ready === 2, "initial slots");
  assert.deepEqual(pool.catalog("intl"), catalogA);
  const [, secondWorker] = threads.slice(-2);
  FakeWorker.readyTemplate = {
    type: "ready",
    datasets: { intl: { sha256: "b".repeat(64), catalog: catalogB } },
  };
  secondWorker.emit("message", structuredClone(FakeWorker.readyTemplate));
  assert.deepEqual(pool.catalog("intl"), catalogB);
  assert.equal(pool.slots[0].stale || !pool.slots[0].ready, true);
  await waitFor(() => pool.status().ready === 2, "both slots on the new generation");
  assert.deepEqual(pool.catalog("intl"), catalogB);
});
