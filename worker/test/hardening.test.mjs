import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";
import { AdapterError, buildEngineRequest, serverLine } from "../src/adapter.mjs";
import { buildCatalog } from "../src/catalog.mjs";
import { loadDataset, loadRuntime, RuntimeError } from "../src/runtime.mjs";

const DATASET_ID = "a".repeat(64);
const hash = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

function dataset() {
  const data = {
    format: "nnnotes.deck-data/1",
    provenance: { region: "tw" },
    master: {
      MasterVip: { columns: ["_id", "_vipRank"], rows: [[1, 1]] },
      MasterEvent: {
        columns: ["_id", "_eventItemId", "_startAt", "_endAt"],
        rows: [[1, 43, "2026/09/30 18:00:00", "2026/10/08 20:59:59"]],
      },
      MasterLiveMusic: {
        columns: [
          "_id",
          "_easyID",
          "_normalID",
          "_hardID",
          "_expertID",
          "_gekisouMission1",
          "_gekisouMission2",
          "_gekisouMission3",
        ],
        rows: [[100001, 10000100, 10000101, 10000102, 10000103, 1, 1, 1]],
      },
    },
    charts: [
      { scoreId: 10000100 },
      { scoreId: 10000101 },
      { scoreId: 10000102 },
      { scoreId: 10000103 },
    ],
  };
  return { datasetId: DATASET_ID, line: "intl", region: "tw", data, bytes: Buffer.from("{}") };
}

test("stream play cannot inject or smuggle arbitrary fields into the tick placeholder", () => {
  const base = dataset();
  const catalog = buildCatalog(base.data);
  const built = buildEngineRequest(
    {
      eventId: 1,
      songId: 100001,
      goal: {
        kind: "eventPoints",
        play: { kind: "stream", stream: { frames: [0, 16], judged: [] } },
      },
    },
    base,
    catalog,
    1_700_000_000_000
  );
  assert.match(built.requestText, /"serverNowJstTicks":\d{18}/);
  assert.match(built.requestText, /"frames":\[0,16\]/);
  assert.throws(
    () =>
      buildEngineRequest(
        {
          eventId: 1,
          songId: 100001,
          goal: {
            kind: "eventPoints",
            play: { kind: "stream", stream: { frames: ["__TICKS__"], judged: [] } },
          },
        },
        base,
        catalog
      ),
    (error) =>
      error instanceof AdapterError &&
      error.code === "invalid_request" &&
      error.field === "goal.play.stream.frames"
  );
  assert.throws(
    () =>
      buildEngineRequest(
        {
          songId: 100001,
          goal: { kind: "score", play: { kind: "stream", stream: { frames: [], extra: 1 } } },
        },
        base,
        catalog
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
  assert.throws(
    () =>
      buildEngineRequest(
        {
          songId: 100001,
          goal: { kind: "score", play: { kind: "stream", stream: { frames: [] }, extra: 1 } },
        },
        base,
        catalog
      ),
    (error) => error instanceof AdapterError && error.code === "invalid_request"
  );
});

test("untrusted JSON values produce AdapterError instead of TypeError", () => {
  const base = dataset();
  const catalog = buildCatalog(base.data);
  const weird = { toString: null, valueOf: null };
  assert.throws(() => serverLine(weird), AdapterError);
  const payloads = [
    { songId: 100001, difficulty: weird, goal: { kind: "score" } },
    { songId: 100001, goal: { kind: weird } },
    { songId: 100001, goal: { kind: "score", metric: weird } },
    { songId: 100001, goal: { kind: "score", aggregation: weird } },
    { songId: 100001, goal: { kind: "score", multiSong: weird } },
    { songId: 100001, goal: { kind: "score", play: { greatFraction: weird } } },
    { songId: 100001, goal: { kind: "score", play: { cumulativeTiming: weird } } },
    { songId: 100001, goal: { kind: "battle", room: { mode: weird } } },
    { songId: 100001, goal: [] },
  ];
  for (const payload of payloads) {
    assert.throws(
      () => buildEngineRequest(payload, base, catalog),
      (error) => error instanceof AdapterError,
      JSON.stringify(payload)
    );
  }
});

async function runtimeFixture(t, { missingDeck = false, redirectDeck = null } = {}) {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-hardening-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const deck = Buffer.from(
    JSON.stringify({
      format: "nnnotes.deck-data/1",
      provenance: { region: "tw" },
      master: {},
      charts: [],
    })
  );
  const manifest = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: { format: "nnnotes.deck-data/1", url: "deck-data.json", sha256: hash(deck), bytes: deck.length },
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
      model: { name: "ournotes-deck", version: "0.0.12", commit: "c0ffee" },
      js: { url: "ournotes_recommend_wasm.js", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "ournotes_recommend_wasm_bg.wasm", sha256: hash(wasm), bytes: wasm.length },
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
        if (missingDeck) {
          res.writeHead(404);
          res.end("missing");
          return;
        }
        if (redirectDeck) {
          res.writeHead(302, { location: redirectDeck });
          res.end();
          return;
        }
        return send(deck);
      case "/runtime.json":
        return send(runtime);
      case "/ournotes_recommend_wasm.js":
        return send(solver, "text/javascript");
      case "/ournotes_recommend_wasm_bg.wasm":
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

test("404 deck data is not retried", async (t) => {
  const { config, requests } = await runtimeFixture(t, { missingDeck: true });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "network"
  );
  assert.equal(requests.filter((url) => url === "/music-data/replay/x/deck-data.json").length, 1);
});

test("dataset redirects cannot escape the configured root or origin", async (t) => {
  const other = http.createServer((_req, res) => {
    res.writeHead(200);
    res.end("{}");
  });
  await new Promise((resolve) => other.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => other.close(resolve)));
  const otherUrl = `http://127.0.0.1:${other.address().port}/deck-data.json`;
  const { config } = await runtimeFixture(t, { redirectDeck: otherUrl });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
  const escaped = await runtimeFixture(t, { redirectDeck: "/other/deck-data.json" });
  await assert.rejects(
    () => loadDataset("intl", escaped.config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("runtime descriptor redirects and entries must stay confined", async (t) => {
  const other = http.createServer((_req, res) => {
    res.writeHead(200, { "content-type": "text/javascript" });
    res.end("export default async function init() {};\nexport class DeckSolver {}\n");
  });
  await new Promise((resolve) => other.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => other.close(resolve)));
  const otherBase = `http://127.0.0.1:${other.address().port}`;
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-runtime-hardening-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));

  const redirectServer = http.createServer((req, res) => {
    if (req.url === "/runtime.json") {
      res.writeHead(302, { location: `${otherBase}/runtime.json` });
      res.end();
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise((resolve) => redirectServer.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => redirectServer.close(resolve)));
  const redirectBase = `http://127.0.0.1:${redirectServer.address().port}`;
  await assert.rejects(
    () =>
      loadRuntime({
        dataDir: path.join(dir, "data"),
        runtimeUrl: `${redirectBase}/runtime.json`,
        downloadTimeoutMs: 5_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );

  const solver = Buffer.from("export default async function init() {};\nexport class DeckSolver {}\n");
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  const crossOrigin = http.createServer((req, res) => {
    if (req.url === "/runtime.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(
        JSON.stringify({
          js: { url: `${otherBase}/solver.js`, sha256: hash(solver), bytes: solver.length },
          wasm: { url: `${otherBase}/solver.wasm`, sha256: hash(wasm), bytes: wasm.length },
        })
      );
      return;
    }
    res.writeHead(404);
    res.end();
  });
  await new Promise((resolve) => crossOrigin.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => crossOrigin.close(resolve)));
  const crossBase = `http://127.0.0.1:${crossOrigin.address().port}`;
  await assert.rejects(
    () =>
      loadRuntime({
        dataDir: path.join(dir, "data2"),
        runtimeUrl: `${crossBase}/runtime.json`,
        downloadTimeoutMs: 5_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );

  await fs.writeFile(path.join(dir, "outside.js"), solver);
  await fs.writeFile(path.join(dir, "outside.wasm"), wasm);
  const sub = path.join(dir, "runtime");
  await fs.mkdir(sub);
  await fs.writeFile(
    path.join(sub, "runtime.json"),
    JSON.stringify({
      js: { url: "../outside.js", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "../outside.wasm", sha256: hash(wasm), bytes: wasm.length },
    })
  );
  await assert.rejects(
    () =>
      loadRuntime({
        dataDir: path.join(dir, "data3"),
        runtimeUrl: pathToFileURL(path.join(sub, "runtime.json")).href,
        downloadTimeoutMs: 5_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("concurrent dataset loads share one cached deck download", async (t) => {
  const { config, requests } = await runtimeFixture(t);
  const [a, b] = await Promise.all([loadDataset("intl", config), loadDataset("intl", config)]);
  assert.equal(a.datasetId, b.datasetId);
  assert.equal(requests.filter((url) => url === "/music-data/replay/x/deck-data.json").length, 1);
});

test("concurrent engine and dataset loads coalesce every upstream asset request", async (t) => {
  const { config, requests } = await runtimeFixture(t);
  await Promise.all([loadRuntime(config), loadRuntime(config)]);
  assert.equal(requests.filter((url) => url === "/runtime.json").length, 1);
  assert.equal(requests.filter((url) => url === "/ournotes_recommend_wasm.js").length, 1);
  assert.equal(requests.filter((url) => url === "/ournotes_recommend_wasm_bg.wasm").length, 1);
  await Promise.all([loadDataset("intl", config), loadDataset("intl", config)]);
  assert.equal(requests.filter((url) => url === "/music-data/build.json").length, 1);
  assert.equal(requests.filter((url) => url === "/music-data/replay/x/manifest.json").length, 1);
  assert.equal(requests.filter((url) => url === "/music-data/replay/x/deck-data.json").length, 1);
});
