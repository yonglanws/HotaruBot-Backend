import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { loadDataset, loadMusicMeta, RuntimeError } from "../src/runtime.mjs";

const hash = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");
let configImport = 0;

async function loadConfigWith(env) {
  const keys = ["LISTEN_ADDR", "WORKER_TOKEN", "WORKER_CONCURRENCY"];
  const saved = new Map(keys.map((key) => [key, process.env[key]]));
  try {
    for (const [key, value] of Object.entries(env)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    const { config } = await import(`../src/config.mjs?round13=${++configImport}`);
    return config;
  } finally {
    for (const key of keys) {
      const value = saved.get(key);
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  }
}

async function tempDir(t, prefix = "ournotes-r13-") {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), prefix));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  return dir;
}

test("LISTEN_ADDR empty/whitespace uses the :8082 fallback and rejects non-decimal ports", async () => {
  const empty = await loadConfigWith({ LISTEN_ADDR: "", WORKER_TOKEN: "dev-token" });
  assert.deepEqual(empty.listen, { host: "0.0.0.0", port: 8082 });
  const spaces = await loadConfigWith({ LISTEN_ADDR: "   ", WORKER_TOKEN: "dev-token" });
  assert.deepEqual(spaces.listen, { host: "0.0.0.0", port: 8082 });
  const explicit = await loadConfigWith({ LISTEN_ADDR: "127.0.0.1:9090", WORKER_TOKEN: "dev-token" });
  assert.deepEqual(explicit.listen, { host: "127.0.0.1", port: 9090 });
  for (const bad of ["1e3", "8082.0", "abc", ":70100", "127.0.0.1:", "127.0.0.1:0", "+8082"]) {
    await assert.rejects(
      () => loadConfigWith({ LISTEN_ADDR: bad, WORKER_TOKEN: "dev-token" }),
      /LISTEN_ADDR must contain a valid port/,
      bad
    );
  }
});

test("runtime rejects ambiguous percent-encoded dataset references before fetching them", async (t) => {
  const requests = [];
  let manifestUrl = "%252e%252e/%25/x/manifest.json";
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/data/build.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(
        JSON.stringify({
          format: "moenotes.music-data-build/1",
          replay: {
            format: "nnnotes.replay-manifest/1",
            manifestUrl,
            sha256: "a".repeat(64),
          },
        })
      );
      return;
    }
    res.writeHead(404);
    res.end("missing");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data`;
  const dataDir = await tempDir(t, "ournotes-r13-percent-");
  for (const bad of [
    "%252e%252e/%25/x/manifest.json",
    "%252e%252e/%2500/x/manifest.json",
    "%252e%252e%25/x/manifest.json",
  ]) {
    manifestUrl = bad;
    await assert.rejects(
      () =>
        loadDataset("intl", {
          dataDir,
          musicData: { intl: `${base}/`, jp: `${base}/` },
          downloadTimeoutMs: 2_000,
          logLevel: "error",
        }),
      (error) => error instanceof RuntimeError && error.code === "format",
      bad
    );
  }
  assert.equal(
    requests.some((url) => url.includes("manifest.json")),
    false,
    "ambiguous reference must be rejected before any manifest request"
  );
});

test("runtime accepts a literal percent-encoded dataset root and confines requests under it", async (t) => {
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/data%25root/build.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ format: "moenotes.music-data-build/1", file: "music-data.json" }));
      return;
    }
    if (req.url === "/data%25root/music-data.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ songs: [], characters: [], bands: [] }));
      return;
    }
    res.writeHead(404);
    res.end("missing");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data%25root`;
  const dataDir = await tempDir(t);
  const meta = await loadMusicMeta("intl", {
    dataDir,
    musicData: { intl: base, jp: base },
    downloadTimeoutMs: 2_000,
    logLevel: "error",
  });
  assert.deepEqual(meta, { songs: [], characters: [], bands: [] });
  assert.deepEqual(requests, ["/data%25root/build.json", "/data%25root/music-data.json"]);
});

test("dataset roots reject query, fragment, credentials and unsupported schemes before HTTP", async (t) => {
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    res.writeHead(200, { "content-type": "application/json" });
    res.end("{}");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data`;
  const dataDir = await tempDir(t);
  for (const root of [
    `${base}?x=1`,
    `${base}?`,
    `${base}#frag`,
    `${base}#`,
    `http://user:secret@127.0.0.1:${server.address().port}/data`,
    "ftp://example.invalid/data",
  ]) {
    await assert.rejects(
      () =>
        loadMusicMeta("intl", {
          dataDir,
          musicData: { intl: root, jp: root },
          downloadTimeoutMs: 1_000,
          logLevel: "error",
        }),
      (error) => error instanceof RuntimeError && error.code === "format",
      root
    );
  }
  assert.equal(requests.length, 0, "invalid roots must not issue requests");
});

test("runtime reclaims stale coalesce locks and prunes old temporary files", async (t) => {
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/data/build.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ format: "moenotes.music-data-build/1", file: "music-data.json" }));
      return;
    }
    if (req.url === "/data/music-data.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify({ songs: [], characters: [], bands: [] }));
      return;
    }
    res.writeHead(404);
    res.end("missing");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data`;
  const dataDir = await tempDir(t);
  const coalesceDir = path.join(dataDir, "runtime-coalesce");
  await fs.mkdir(coalesceDir, { recursive: true });
  const buildUrl = `${base}/build.json`;
  const key = hash(Buffer.from(buildUrl, "utf8"));
  const staleLock = path.join(coalesceDir, `${key}.lock`);
  const staleTemp = path.join(coalesceDir, `leftover.json.tmp-old`);
  const staleRename = path.join(coalesceDir, `leftover.json.stale-old`);
  await fs.mkdir(staleLock);
  await fs.writeFile(staleTemp, "partial");
  await fs.writeFile(staleRename, "partial");
  const old = new Date(Date.now() - 120_000);
  await fs.utimes(staleLock, old, old);
  await fs.utimes(staleTemp, old, old);
  await fs.utimes(staleRename, old, old);

  const started = Date.now();
  const meta = await loadMusicMeta("intl", {
    dataDir,
    musicData: { intl: base, jp: base },
    downloadTimeoutMs: 2_000,
    logLevel: "error",
  });
  assert.deepEqual(meta, { songs: [], characters: [], bands: [] });
  assert.equal(Date.now() - started < 1500, true, "stale lock must not force a full wait budget");
  assert.equal(requests.filter((url) => url === "/data/build.json").length, 1);
  for (const stale of [staleLock, staleTemp, staleRename]) {
    await assert.rejects(fs.stat(stale), (error) => error.code === "ENOENT", stale);
  }
  const leftovers = await fs.readdir(coalesceDir);
  assert.equal(leftovers.some((name) => name.endsWith(".lock") || name.includes(".tmp-")), false);
});

test("concurrent waiters share one owner download failure instead of retrying serially", { timeout: 10_000 }, async (t) => {
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    res.writeHead(500, { "content-type": "text/plain" });
    res.end("broken");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data`;
  const dataDir = await tempDir(t);
  const config = {
    dataDir,
    musicData: { intl: base, jp: base },
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  };
  const results = await Promise.allSettled([
    loadMusicMeta("intl", config),
    loadMusicMeta("intl", config),
  ]);
  assert.equal(results.every((result) => result.status === "rejected"), true);
  assert.equal(
    requests.filter((url) => url === "/data/build.json").length,
    3,
    "owner retries three times; the waiter must reuse the recorded failure"
  );
});
