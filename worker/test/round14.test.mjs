import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { ByteAccumulator } from "../src/bytes.mjs";
import { loadMusicMeta } from "../src/runtime.mjs";

const hash = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

test("ByteAccumulator coalesces tiny chunks with bounded growth and rejects overflow", () => {
  const accumulator = new ByteAccumulator(100_000);
  for (let i = 0; i < 5000; i++) accumulator.append(Buffer.from([i % 251]));
  assert.equal(accumulator.length, 5000);
  assert.equal(accumulator.toBuffer().length, 5000);
  assert.equal(accumulator.toBuffer()[0], 0);
  assert.equal(accumulator.toBuffer()[4999], 4999 % 251);
  assert.ok(accumulator.capacity <= 8192, `capacity ${accumulator.capacity} should grow geometrically`);

  const typed = new ByteAccumulator(8);
  assert.equal(typed.append(new Uint8Array([65, 66])), 2);
  assert.equal(typed.toBuffer().toString(), "AB");

  const limited = new ByteAccumulator(1000);
  for (let i = 0; i < 1000; i++) limited.append(Buffer.from("x"));
  assert.equal(limited.toBuffer().length, 1000);
  assert.throws(
    () => limited.append(Buffer.from("y")),
    (error) => error?.code === "too_large"
  );
  assert.equal(limited.toBuffer().length, 1000);
});

test("runtime waiter reclaims a fresh-looking lock after it ages past the stale threshold", { timeout: 10_000 }, async (t) => {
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
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-r14-"));
  t.after(() => fs.rm(dataDir, { recursive: true, force: true }));
  const coalesceDir = path.join(dataDir, "runtime-coalesce");
  await fs.mkdir(coalesceDir, { recursive: true });
  const lockPath = path.join(coalesceDir, `${hash(Buffer.from(`${base}/build.json`, "utf8"))}.lock`);
  await fs.mkdir(lockPath);
  await fs.writeFile(path.join(lockPath, "owner"), "a".repeat(32));

  const pending = loadMusicMeta("intl", {
    dataDir,
    musicData: { intl: base, jp: base },
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  // Let downloadHttpCoalesced prune fresh state and enter its waiter loop,
  // then age the lock so reclaimStaleCoalesceLock runs from that loop.
  await new Promise((resolve) => setTimeout(resolve, 80));
  const old = new Date(Date.now() - 120_000);
  await fs.utimes(lockPath, old, old);

  const meta = await pending;
  assert.deepEqual(meta, { songs: [], characters: [], bands: [] });
  assert.equal(requests.filter((url) => url === "/data/build.json").length, 1);
  await assert.rejects(fs.stat(lockPath), (error) => error.code === "ENOENT");
  const leftovers = await fs.readdir(coalesceDir);
  assert.equal(leftovers.some((name) => name.endsWith(".lock")), false);
});
