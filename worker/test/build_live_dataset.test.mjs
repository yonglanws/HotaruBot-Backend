import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);
const workerRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const script = path.join(workerRoot, "scripts", "build-live-dataset.mjs");
const hash = (bytes) => createHash("sha256").update(bytes).digest("hex");

const OLD_DECK = {
  format: "nnnotes.deck-data/1",
  provenance: { region: "tw" },
  master: {
    MasterLiveMusicScore: {
      columns: ["_id", "_musicScoreTextFileName"],
      rows: [[10000100, "10000100.txt"]],
    },
    MasterLiveMusic: {
      columns: ["_id", "_easyID", "_normalID", "_hardID", "_expertID"],
      rows: [[100001, 10000100, 0, 0, 0]],
    },
  },
  charts: [],
};
const OLD_DECK_BYTES = Buffer.from(JSON.stringify(OLD_DECK), "utf8");
const MANIFEST_BYTES = Buffer.from(
  JSON.stringify({
    format: "nnnotes.replay-manifest/1",
    deckData: {
      format: "nnnotes.deck-data/1",
      url: "deck-data.json",
      sha256: hash(OLD_DECK_BYTES),
      bytes: OLD_DECK_BYTES.length,
    },
  }),
  "utf8"
);
const META_BYTES = Buffer.from(
  JSON.stringify({ format: "moenotes.music-data/1", songs: [] }),
  "utf8"
);
const BUILD = {
  format: "moenotes.music-data-build/1",
  file: "music-data.json",
  sha256: hash(META_BYTES),
  bytes: META_BYTES.length,
  replay: {
    format: "nnnotes.replay-manifest/1",
    manifestUrl: "replay/manifest.json",
    sha256: hash(MANIFEST_BYTES),
  },
};
const OVERLAY = {
  format: "moenotes.deck-master-overlay/1",
  master: {},
  chartsOverlayUrl: "deck-charts",
  regionVersion: "region-1",
  dataVersion: "data-1",
  sha256: "a".repeat(64),
};
const CHART_OVERLAY = {
  format: "moenotes.deck-chart-overlay/1",
  charts: [
    {
      scoreId: 10000100,
      notes: [{ lane: 0 }],
      skillEvents: [],
      fevers: [],
      durationMs: 123456,
    },
  ],
  musicLengthsMs: { 10000100: 123456 },
};

function sendBytes(res, bytes, contentType = "application/json") {
  res.writeHead(200, {
    "content-type": contentType,
    "content-length": bytes.length,
  });
  res.end(bytes);
}

function sendJson(res, value) {
  sendBytes(res, Buffer.from(JSON.stringify(value), "utf8"));
}

function redirect(res, location) {
  res.writeHead(302, { location });
  res.end();
}

async function listen(server) {
  await new Promise((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", resolve);
  });
  return server.address().port;
}

async function fixture(t, overrides = {}) {
  const requests = [];
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, "http://fixture.local");
    requests.push({ path: url.pathname, search: url.search });
    if (Object.hasOwn(overrides, url.pathname)) {
      return overrides[url.pathname](req, res, url);
    }
    switch (url.pathname) {
      case "/storage/music/zh-cn/build.json":
        return redirect(res, "/storage/music/zh-cn/v2/build.json");
      case "/storage/music/zh-cn/v2/build.json":
        return sendJson(res, BUILD);
      case "/storage/music/zh-cn/v2/music-data.json":
        return sendBytes(res, META_BYTES);
      case "/storage/music/zh-cn/v2/replay/manifest.json":
        return redirect(res, "/storage/music/zh-cn/v2/replay/v3/manifest.json");
      case "/storage/music/zh-cn/v2/replay/v3/manifest.json":
        return sendBytes(res, MANIFEST_BYTES);
      case "/storage/music/zh-cn/v2/replay/v3/deck-data.json":
        return sendBytes(res, OLD_DECK_BYTES);
      case "/site/api/v1/meta/deck-master":
        return redirect(res, "/site/api/v2/deck-master?server=tw");
      case "/site/api/v2/deck-master":
        return sendJson(res, OVERLAY);
      case "/site/api/v2/deck-charts":
        return redirect(res, "/site/api/v2/deck-charts-v2");
      case "/site/api/v2/deck-charts-v2":
        return sendJson(res, CHART_OVERLAY);
      default:
        res.writeHead(404);
        res.end("not found");
    }
  });
  const port = await listen(server);
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${port}`;
  return {
    base,
    requests,
    storageBase: `${base}/storage`,
    siteBase: `${base}/site`,
  };
}

async function runScript(fx, outRoot) {
  return execFileAsync(
    process.execPath,
    [script, "--out", outRoot, "--lines", "intl"],
    {
      cwd: workerRoot,
      env: {
        ...process.env,
        OURNOTES_DATASET_STORAGE_BASE: fx.storageBase,
        OURNOTES_DATASET_SITE_BASE: fx.siteBase,
      },
      timeout: 15_000,
      maxBuffer: 1 << 20,
    }
  );
}

test("build-live-dataset resolves relative refs and redirects against final response URLs", async (t) => {
  const fx = await fixture(t);
  const outRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-live-dataset-"));
  t.after(() => fs.rm(outRoot, { recursive: true, force: true }));

  const { stdout, stderr } = await runScript(fx, outRoot);
  assert.equal(stderr, "");
  assert.match(stdout, /intl: charts=1 hydrated=1/);

  const outBuild = JSON.parse(await fs.readFile(path.join(outRoot, "intl/build.json"), "utf8"));
  const outDeck = JSON.parse(
    await fs.readFile(path.join(outRoot, "intl/deck-data.json"), "utf8")
  );
  const outManifest = JSON.parse(
    await fs.readFile(path.join(outRoot, "intl/replay/manifest.json"), "utf8")
  );
  const outMeta = await fs.readFile(path.join(outRoot, "intl/music-data.json"));

  assert.deepEqual(outMeta, META_BYTES);
  assert.equal(outBuild.sources.oldDeckDataSha256, hash(OLD_DECK_BYTES));
  assert.equal(outBuild.sources.overlay.sha256, OVERLAY.sha256);
  assert.equal(outBuild.replay.charts, 1);
  assert.equal(outBuild.songs, 1);
  assert.equal(outBuild.replay.sha256, hash(await fs.readFile(path.join(outRoot, "intl/replay/manifest.json"))));
  assert.equal(outManifest.deckData.sha256, hash(await fs.readFile(path.join(outRoot, "intl/deck-data.json"))));
  assert.deepEqual(outDeck.charts.map((chart) => chart.scoreId), [10000100]);
  assert.equal(outDeck.provenance.liveOverlay.server, "tw");
  assert.equal(outDeck.provenance.liveOverlay.hydratedCharts, 1);
  assert.equal(outDeck.provenance.replay.musicLengthsMs["10000100"], 123456);
  for (const table of ["MasterArenaLeagueRegulation", "MasterTryMusic", "MasterTryMission"]) {
    assert.ok(table in outDeck.master, table);
  }

  const paths = fx.requests.map((entry) => entry.path);
  for (const expected of [
    "/storage/music/zh-cn/v2/build.json",
    "/storage/music/zh-cn/v2/music-data.json",
    "/storage/music/zh-cn/v2/replay/v3/manifest.json",
    "/storage/music/zh-cn/v2/replay/v3/deck-data.json",
    "/site/api/v2/deck-master",
    "/site/api/v2/deck-charts-v2",
  ]) {
    assert.ok(paths.includes(expected), expected);
  }
  for (const stale of [
    "/storage/music/zh-cn/music-data.json",
    "/storage/music/zh-cn/replay/manifest.json",
    "/storage/music/zh-cn/replay/deck-data.json",
  ]) {
    assert.equal(paths.includes(stale), false, stale);
  }
  const chartRequest = fx.requests.find((entry) => entry.path === "/site/api/v2/deck-charts");
  assert.equal(chartRequest?.search, "?ids=10000100");
});

test("build-live-dataset rejects redirects outside the configured dataset roots", async (t) => {
  const externalRequests = [];
  const external = http.createServer((req, res) => {
    externalRequests.push(req.url);
    res.writeHead(200);
    res.end("{}");
  });
  const externalPort = await listen(external);
  t.after(() => new Promise((resolve) => external.close(resolve)));
  const outRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-live-redirect-"));
  t.after(() => fs.rm(outRoot, { recursive: true, force: true }));

  for (const location of [
    `http://127.0.0.1:${externalPort}/evil`,
    "/storage/other/build.json",
    "/storage/music/zh-cn/../other/build.json",
  ]) {
    const fx = await fixture(t, {
      "/storage/music/zh-cn/build.json": (_req, res) => redirect(res, location),
    });
    await assert.rejects(runScript(fx, outRoot), (error) => {
      assert.notEqual(error.code, 0);
      assert.match(error.stderr, /must stay within configured dataset roots/);
      return true;
    });
  }
  assert.deepEqual(externalRequests, []);
});

test("build-live-dataset reports malformed overlay JSON without TypeErrors", async (t) => {
  const outRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-live-shape-"));
  t.after(() => fs.rm(outRoot, { recursive: true, force: true }));
  const cases = [
    {
      overrides: {
        "/site/api/v2/deck-master": (_req, res) => sendBytes(res, Buffer.from("null")),
      },
      expected: /unexpected master overlay format/,
    },
    {
      overrides: {
        "/site/api/v2/deck-master": (_req, res) => sendBytes(res, Buffer.from("{")),
      },
      expected: /invalid JSON response/,
    },
    {
      overrides: {
        "/site/api/v2/deck-charts-v2": (_req, res) => sendBytes(res, Buffer.from("null")),
      },
      expected: /chart overlay must be an object/,
    },
    {
      overrides: {
        "/site/api/v2/deck-charts-v2": (_req, res) =>
          sendJson(res, { format: "moenotes.deck-chart-overlay/1", charts: "not-an-array" }),
      },
      expected: /chart overlay charts must be an array/,
    },
  ];
  for (const testCase of cases) {
    const fx = await fixture(t, testCase.overrides);
    await assert.rejects(runScript(fx, outRoot), (error) => {
      assert.notEqual(error.code, 0);
      assert.match(error.stderr, testCase.expected);
      assert.doesNotMatch(error.stderr, /TypeError/);
      return true;
    });
  }
});

test("build-live-dataset confines overlay fetches and chart overlay URLs to site root", async (t) => {
  const externalRequests = [];
  const external = http.createServer((req, res) => {
    externalRequests.push(req.url);
    res.writeHead(200);
    res.end("{}");
  });
  const externalPort = await listen(external);
  t.after(() => new Promise((resolve) => external.close(resolve)));
  const outRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-live-overlay-"));
  t.after(() => fs.rm(outRoot, { recursive: true, force: true }));

  const cases = [
    {
      "/site/api/v1/meta/deck-master": (_req, res) =>
        redirect(res, `http://127.0.0.1:${externalPort}/evil`),
    },
    {
      "/site/api/v2/deck-master": (_req, res) =>
        sendJson(res, { ...OVERLAY, chartsOverlayUrl: `http://127.0.0.1:${externalPort}/evil` }),
    },
    {
      "/site/api/v2/deck-master": (_req, res) =>
        sendJson(res, { ...OVERLAY, chartsOverlayUrl: "../../../evil" }),
    },
  ];
  for (const overrides of cases) {
    const fx = await fixture(t, overrides);
    await assert.rejects(runScript(fx, outRoot), (error) => {
      assert.notEqual(error.code, 0);
      assert.match(error.stderr, /must stay within configured dataset roots/);
      return true;
    });
  }
  assert.deepEqual(externalRequests, []);
});

test("build-live-dataset keeps the previous output when a rebuild fails", async (t) => {
  const fx = await fixture(t);
  const outRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-live-dataset-atomic-"));
  t.after(() => fs.rm(outRoot, { recursive: true, force: true }));
  await runScript(fx, outRoot);
  const beforeDeck = await fs.readFile(path.join(outRoot, "intl/deck-data.json"));
  const beforeBuild = await fs.readFile(path.join(outRoot, "intl/build.json"));

  const broken = await fixture(t, {
    "/site/api/v2/deck-master": (_req, res) => sendJson(res, { format: "unexpected", master: {} }),
  });
  await assert.rejects(() => runScript(broken, outRoot));
  assert.deepEqual(await fs.readFile(path.join(outRoot, "intl/deck-data.json")), beforeDeck);
  assert.deepEqual(await fs.readFile(path.join(outRoot, "intl/build.json")), beforeBuild);
  assert.deepEqual(await fs.readdir(outRoot), ["intl"]);
});
