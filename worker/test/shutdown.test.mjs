import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import fs from "node:fs/promises";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const workerDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const serverPath = path.join(workerDir, "src", "server.mjs");

async function freePort() {
  const server = net.createServer();
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = server.address().port;
  await new Promise((resolve) => server.close(resolve));
  return port;
}

async function runServerChild(t, emitScript) {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-shutdown-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const preloadPath = path.join(dir, "preload.mjs");
  await fs.writeFile(
    preloadPath,
    `import { EventEmitter } from "node:events";
import workerThreads from "node:worker_threads";
import { syncBuiltinESMExports } from "node:module";
class FakeWorker extends EventEmitter {
  postMessage() {}
  terminate() { return new Promise(() => {}); }
}
workerThreads.Worker = FakeWorker;
syncBuiltinESMExports();
${emitScript}
`
  );
  const port = await freePort();
  const started = Date.now();
  const child = spawn(
    process.execPath,
    ["--import", pathToFileURL(preloadPath).href, serverPath],
    {
      cwd: workerDir,
      env: {
        ...process.env,
        LISTEN_ADDR: `127.0.0.1:${port}`,
        WORKER_TOKEN: "test-token",
        WORKER_DATASETS: "intl",
        WORKER_MAX_QUEUE: "1",
        MUSIC_DATA_INTL: "file:///nonexistent/music-data",
        MUSIC_DATA_JP: "file:///nonexistent/music-data",
        DATA_DIR: path.join(dir, "data"),
        LOG_LEVEL: "error",
      },
      stdio: ["ignore", "pipe", "pipe"],
    }
  );
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk.toString("utf8");
  });
  const exited = new Promise((resolve) => {
    child.on("exit", (code, signal) => {
      resolve({ code, signal, elapsed: Date.now() - started, stderr });
    });
  });
  const guard = setTimeout(() => child.kill(), 8_000);
  guard.unref?.();
  const result = await exited;
  clearTimeout(guard);
  return result;
}

test("SIGTERM handler is registered before worker readiness and force deadline exits stuck pool", { timeout: 10_000 }, async (t) => {
  const result = await runServerChild(
    t,
    `setTimeout(() => process.emit("SIGTERM"), 400);`
  );
  assert.equal(result.code, 1, `expected forced deadline exit, stderr=${result.stderr}`);
  assert.ok(
    result.elapsed >= 1_800,
    `shutdown exited before the force deadline (${result.elapsed}ms)`
  );
});

test("a second SIGTERM forces exit immediately during stuck shutdown", { timeout: 10_000 }, async (t) => {
  const result = await runServerChild(
    t,
    `setTimeout(() => process.emit("SIGTERM"), 400);
setTimeout(() => process.emit("SIGTERM"), 600);`
  );
  assert.equal(result.code, 1, `expected forced exit, stderr=${result.stderr}`);
  assert.ok(
    result.elapsed < 1_600,
    `second signal did not force exit promptly (${result.elapsed}ms)`
  );
});

test("SIGTERM during startup retry exits cleanly without a second shutdown", { timeout: 12_000 }, async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-startup-sigterm-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const preloadPath = path.join(dir, "preload.mjs");
  await fs.writeFile(
    preloadPath,
    `import { EventEmitter } from "node:events";
import workerThreads from "node:worker_threads";
import { syncBuiltinESMExports } from "node:module";
class FakeWorker extends EventEmitter {
  constructor() {
    super();
    queueMicrotask(() => this.emit("message", { type: "fatal", message: "synthetic startup fatal" }));
  }
  postMessage() {}
  terminate() { return Promise.resolve(); }
}
workerThreads.Worker = FakeWorker;
syncBuiltinESMExports();
setTimeout(() => process.emit("SIGTERM"), 400);
`
  );
  const port = await freePort();
  const child = spawn(
    process.execPath,
    ["--import", pathToFileURL(preloadPath).href, serverPath],
    {
      cwd: workerDir,
      env: {
        ...process.env,
        LISTEN_ADDR: `127.0.0.1:${port}`,
        WORKER_TOKEN: "test-token",
        WORKER_CONCURRENCY: "1",
        WORKER_DATASETS: "intl",
        MUSIC_DATA_INTL: "file:///nonexistent/music-data",
        MUSIC_DATA_JP: "file:///nonexistent/music-data",
        DATA_DIR: path.join(dir, "data"),
        LOG_LEVEL: "info",
      },
      stdio: ["ignore", "pipe", "pipe"],
    }
  );
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk.toString("utf8");
  });
  const exited = new Promise((resolve) => {
    child.on("exit", (code, signal) => resolve({ code, signal, stderr }));
  });
  const guard = setTimeout(() => child.kill(), 8_000);
  guard.unref?.();
  const result = await exited;
  clearTimeout(guard);
  assert.equal(result.code, 0, `expected clean exit, stderr=${result.stderr}`);
  assert.doesNotMatch(result.stderr, /second signal/);
});

test("startup failure exhausts retries and exits non-zero instead of staying unhealthy", { timeout: 12_000 }, async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-startup-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const port = await freePort();
  const child = spawn(process.execPath, [serverPath], {
    cwd: workerDir,
    env: {
      ...process.env,
      LISTEN_ADDR: `127.0.0.1:${port}`,
      WORKER_TOKEN: "test-token",
      WORKER_CONCURRENCY: "1",
      WORKER_DATASETS: "intl",
      MUSIC_DATA_INTL: "file:///nonexistent/music-data",
      MUSIC_DATA_JP: "file:///nonexistent/music-data",
      OURNOTES_DECK_RUNTIME_URL: pathToFileURL(path.join(dir, "missing-runtime.json")).href,
      DATA_DIR: path.join(dir, "data"),
      LOG_LEVEL: "error",
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stderr = "";
  child.stderr.on("data", (chunk) => {
    stderr += chunk.toString("utf8");
  });
  const started = Date.now();
  const result = await new Promise((resolve) => {
    const guard = setTimeout(() => child.kill(), 9_000);
    guard.unref?.();
    child.on("exit", (code, signal) => {
      clearTimeout(guard);
      resolve({ code, signal, elapsed: Date.now() - started });
    });
  });
  assert.equal(
    result.code,
    1,
    `expected startup failure exit, got code=${result.code} signal=${result.signal} ` +
      `elapsed=${result.elapsed} stderr=${stderr}`
  );
  assert.match(stderr, /worker pool could not start after retries/);
});
