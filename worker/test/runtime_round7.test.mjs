import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";
import { loadDataset, loadMusicMeta, loadRuntime, RuntimeError } from "../src/runtime.mjs";

function hash(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

function deckBytes() {
  return Buffer.from(
    JSON.stringify({
      format: "nnnotes.deck-data/1",
      provenance: { region: "tw" },
      master: { MasterEvent: { columns: ["_id"], rows: [[1]] } },
      charts: [],
    })
  );
}

async function tempDir(t, prefix = "ournotes-r7-") {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), prefix));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  return dir;
}

async function writeLocalRuntime(dir) {
  const solver = Buffer.from(
    "export default async function init() {}; export class DeckSolver { constructor(bytes, options) { this.datasetId = options.datasetId; } }\n"
  );
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  await fs.writeFile(path.join(dir, "solver.js"), solver);
  await fs.writeFile(path.join(dir, "solver.wasm"), wasm);
  await fs.writeFile(
    path.join(dir, "runtime.json"),
    JSON.stringify({
      model: { name: "ournotes-deck", version: "0.0.12", commit: "c0ffee" },
      js: { url: "solver.js", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "solver.wasm", sha256: hash(wasm), bytes: wasm.length },
    })
  );
}

function upperFileUrl(href) {
  return `FILE:${href.slice("file:".length)}`;
}

test("loadRuntime and loadDataset accept uppercase FILE: URLs", async (t) => {
  const root = await tempDir(t);
  const runtimeDir = path.join(root, "runtime");
  const datasetDir = path.join(root, "dataset");
  await fs.mkdir(runtimeDir, { recursive: true });
  await fs.mkdir(path.join(datasetDir, "replay"), { recursive: true });
  await writeLocalRuntime(runtimeDir);

  const deck = deckBytes();
  const manifest = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: {
        format: "nnnotes.deck-data/1",
        url: "deck-data.json",
        sha256: hash(deck),
        bytes: deck.length,
      },
    })
  );
  await fs.writeFile(path.join(datasetDir, "replay", "deck-data.json"), deck);
  await fs.writeFile(path.join(datasetDir, "replay", "manifest.json"), manifest);
  await fs.writeFile(
    path.join(datasetDir, "build.json"),
    JSON.stringify({
      format: "moenotes.music-data-build/1",
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/manifest.json",
        sha256: hash(manifest),
      },
    })
  );

  const dataDir = path.join(root, "cache");
  const runtime = await loadRuntime({
    dataDir,
    runtimeUrl: upperFileUrl(pathToFileURL(path.join(runtimeDir, "runtime.json")).href),
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  assert.equal(typeof runtime.module.DeckSolver, "function");
  const dataset = await loadDataset("intl", {
    dataDir,
    musicData: {
      intl: `${upperFileUrl(pathToFileURL(datasetDir).href)}/`,
      jp: `${upperFileUrl(pathToFileURL(datasetDir).href)}/`,
    },
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  assert.equal(dataset.datasetId, hash(deck));
});

test("loadRuntime still succeeds when the cache cannot be written", async (t) => {
  const root = await tempDir(t);
  const runtimeDir = path.join(root, "runtime");
  await fs.mkdir(runtimeDir, { recursive: true });
  await writeLocalRuntime(runtimeDir);
  t.mock.method(fs, "writeFile", async () => {
    const error = new Error("ENOSPC: no space left on device");
    error.code = "ENOSPC";
    throw error;
  });
  const dataDir = path.join(root, "cache");
  const runtime = await loadRuntime({
    dataDir,
    runtimeUrl: pathToFileURL(path.join(runtimeDir, "runtime.json")).href,
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  const solver = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solver.datasetId, "d");
  const jsFile = path.join(dataDir, "runtime", `solver-${runtime.jsSha256}.mjs`);
  await assert.rejects(fs.stat(jsFile));
});

test("malformed nullable JSON produces format errors instead of TypeError", async (t) => {
  const root = await tempDir(t);
  const makeConfig = (dir) => ({
    dataDir: path.join(root, `cache-${path.basename(dir)}`),
    musicData: {
      intl: `${pathToFileURL(dir).href}/`,
      jp: `${pathToFileURL(dir).href}/`,
    },
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  const isFormat = (error) => error instanceof RuntimeError && error.code === "format";

  const manifestNullDir = path.join(root, "manifest-null");
  await fs.mkdir(path.join(manifestNullDir, "replay"), { recursive: true });
  const nullManifest = Buffer.from("null");
  await fs.writeFile(path.join(manifestNullDir, "replay", "manifest.json"), nullManifest);
  await fs.writeFile(
    path.join(manifestNullDir, "build.json"),
    JSON.stringify({
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/manifest.json",
        sha256: hash(nullManifest),
      },
    })
  );
  await assert.rejects(() => loadDataset("intl", makeConfig(manifestNullDir)), isFormat);

  const deckNullDir = path.join(root, "deck-null");
  await fs.mkdir(path.join(deckNullDir, "replay"), { recursive: true });
  const nullDeck = Buffer.from("null");
  const manifest = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: {
        format: "nnnotes.deck-data/1",
        url: "deck-data.json",
        sha256: hash(nullDeck),
        bytes: nullDeck.length,
      },
    })
  );
  await fs.writeFile(path.join(deckNullDir, "replay", "deck-data.json"), nullDeck);
  await fs.writeFile(path.join(deckNullDir, "replay", "manifest.json"), manifest);
  await fs.writeFile(
    path.join(deckNullDir, "build.json"),
    JSON.stringify({
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/manifest.json",
        sha256: hash(manifest),
      },
    })
  );
  await assert.rejects(() => loadDataset("intl", makeConfig(deckNullDir)), isFormat);

  const metaNullDir = path.join(root, "meta-null");
  await fs.mkdir(metaNullDir, { recursive: true });
  await fs.writeFile(path.join(metaNullDir, "music-data.json"), "null");
  await fs.writeFile(
    path.join(metaNullDir, "build.json"),
    JSON.stringify({ format: "moenotes.music-data-build/1", file: "music-data.json" })
  );
  await assert.rejects(() => loadMusicMeta("intl", makeConfig(metaNullDir)), isFormat);

  const songsNullDir = path.join(root, "songs-null");
  await fs.mkdir(songsNullDir, { recursive: true });
  await fs.writeFile(path.join(songsNullDir, "music-data.json"), JSON.stringify({ songs: null }));
  await fs.writeFile(
    path.join(songsNullDir, "build.json"),
    JSON.stringify({ format: "moenotes.music-data-build/1", file: "music-data.json" })
  );
  await assert.rejects(() => loadMusicMeta("intl", makeConfig(songsNullDir)), isFormat);
});

test("hashed deck data with malformed master tables fails with format error", async (t) => {
  const root = await tempDir(t);
  const malformed = [
    { MasterEvent: { columns: [1], rows: [] } },
    { MasterEvent: { columns: ["_id"], rows: [null] } },
    { MasterEvent: { columns: ["_id"], rows: ["row"] } },
    { MasterEvent: { columns: "columns", rows: [] } },
    { MasterEvent: null },
  ];
  for (const [index, master] of malformed.entries()) {
    const dir = path.join(root, `malformed-${index}`);
    await fs.mkdir(path.join(dir, "replay"), { recursive: true });
    const deck = Buffer.from(
      JSON.stringify({
        format: "nnnotes.deck-data/1",
        provenance: { region: "tw" },
        master,
        charts: [],
      })
    );
    const manifest = Buffer.from(
      JSON.stringify({
        format: "nnnotes.replay-manifest/1",
        deckData: {
          format: "nnnotes.deck-data/1",
          url: "deck-data.json",
          sha256: hash(deck),
          bytes: deck.length,
        },
      })
    );
    await fs.writeFile(path.join(dir, "replay", "deck-data.json"), deck);
    await fs.writeFile(path.join(dir, "replay", "manifest.json"), manifest);
    await fs.writeFile(
      path.join(dir, "build.json"),
      JSON.stringify({
        format: "moenotes.music-data-build/1",
        replay: {
          format: "nnnotes.replay-manifest/1",
          manifestUrl: "replay/manifest.json",
          sha256: hash(manifest),
        },
      })
    );
    await assert.rejects(
      () =>
        loadDataset("intl", {
          dataDir: path.join(root, `cache-${index}`),
          musicData: {
            intl: `${pathToFileURL(dir).href}/`,
            jp: `${pathToFileURL(dir).href}/`,
          },
          downloadTimeoutMs: 5_000,
          logLevel: "error",
        }),
      (error) =>
        error instanceof RuntimeError &&
        error.code === "format" &&
        /master\.MasterEvent/.test(error.message),
      JSON.stringify(master)
    );
  }
});

test("missing redirect Location fails immediately without retries", async (t) => {
  let requests = 0;
  const server = http.createServer((_req, res) => {
    requests += 1;
    res.writeHead(302);
    res.end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => { server.close(resolve); server.closeAllConnections?.(); }));
  const base = `http://127.0.0.1:${server.address().port}`;
  const dir = await tempDir(t);
  await assert.rejects(
    () => loadDataset("intl", {
      dataDir: dir,
      musicData: { intl: `${base}/data`, jp: `${base}/data` },
      downloadTimeoutMs: 2_000,
      logLevel: "error",
    }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
  assert.equal(requests, 1);
});

test("download deadline covers the whole redirect chain instead of every hop", async (t) => {
  let requests = 0;
  const server = http.createServer((_req, res) => {
    requests += 1;
    setTimeout(() => {
      res.writeHead(302, { location: "/data/loop" });
      res.end();
    }, 80);
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => { server.close(resolve); server.closeAllConnections?.(); }));
  const base = `http://127.0.0.1:${server.address().port}`;
  const dir = await tempDir(t);
  await assert.rejects(
    () => loadDataset("intl", {
      dataDir: dir,
      musicData: { intl: `${base}/data`, jp: `${base}/data` },
      downloadTimeoutMs: 160,
      logLevel: "error",
    }),
    (error) => error instanceof RuntimeError && error.code === "network"
  );
  assert.ok(requests <= 6, `redirect timeout allowed too many requests: ${requests}`);
});
