import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { loadDataset, loadRuntime, sha256, RuntimeError } from "../src/runtime.mjs";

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

async function fixture(t, { tamperDeck = false } = {}) {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "haneoka-runtime-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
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
  const build = Buffer.from(
    JSON.stringify({
      format: "moenotes.music-data-build/1",
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/x/manifest.json",
        sha256: hash(manifest),
      },
    })
  );
  const solver = Buffer.from(
    "export default async function init() {};\nexport class DeckSolver { constructor(bytes, options) { this.datasetId = options.datasetId; } }\n"
  );
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  const runtime = Buffer.from(
    JSON.stringify({
      model: { name: "Haneoka", commit: "c0ffee", patchSha256: "patch" },
      js: { url: "solver.mjs", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "team-engine.wasm", sha256: hash(wasm), bytes: wasm.length },
    })
  );
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    const send = (body, type = "application/json") => {
      res.writeHead(200, { "content-type": type });
      res.end(body);
    };
    switch (req.url) {
      case "/music-data/build.json":
        return send(build);
      case "/music-data/replay/x/manifest.json":
        return send(manifest);
      case "/music-data/replay/x/deck-data.json":
        return send(tamperDeck ? Buffer.concat([deck, Buffer.from(" ")]) : deck);
      case "/runtime.json":
        return send(runtime);
      case "/solver.mjs":
        return send(solver, "text/javascript");
      case "/team-engine.wasm":
        return send(wasm, "application/wasm");
      default:
        res.writeHead(404);
        res.end("not found");
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}`;
  const config = {
    dataDir: dir,
    musicData: { intl: `${base}/music-data`, jp: `${base}/music-data` },
    runtimeUrl: `${base}/runtime.json`,
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  };
  return { config, requests, base };
}

test("sha256 hashes bytes", () => {
  assert.equal(
    sha256(Buffer.from("abc")),
    "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
  );
});

test("loadDataset verifies build, manifest and deck data", async (t) => {
  const { config, requests } = await fixture(t);
  const dataset = await loadDataset("intl", config);
  assert.equal(dataset.line, "intl");
  assert.equal(dataset.region, "tw");
  assert.equal(dataset.datasetId, sha256(deckBytes()));
  assert.equal(dataset.data.format, "nnnotes.deck-data/1");

  const cached = await loadDataset("intl", config);
  assert.equal(cached.datasetId, dataset.datasetId);
  assert.equal(
    requests.filter((url) => url === "/music-data/replay/x/deck-data.json").length,
    1,
    "cached dataset should not be downloaded again"
  );
});

test("loadDataset rejects tampered deck data", async (t) => {
  const { config } = await fixture(t, { tamperDeck: true });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "integrity"
  );
});

test("loadRuntime verifies the engine and imports the solver", async (t) => {
  const { config } = await fixture(t);
  const runtime = await loadRuntime(config);
  assert.equal(runtime.descriptor.model.commit, "c0ffee");
  assert.equal(runtime.wasmSha256, runtime.descriptor.wasm.sha256);
  assert.equal(typeof runtime.module.DeckSolver, "function");
  const solver = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solver.datasetId, "d");
});
