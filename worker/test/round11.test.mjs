import assert from "node:assert/strict";
import { execFile } from "node:child_process";
import crypto from "node:crypto";
import { EventEmitter } from "node:events";
import fs from "node:fs/promises";
import http from "node:http";
import { syncBuiltinESMExports } from "node:module";
import os from "node:os";
import path from "node:path";
import test, { after } from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";
import { promisify } from "node:util";
import workerThreads, { Worker } from "node:worker_threads";
import { Pool } from "../src/pool.mjs";
import { buildAccount, buildEngineRequest } from "../src/adapter.mjs";
import { buildCatalog } from "../src/catalog.mjs";
import { loadDataset, RuntimeError } from "../src/runtime.mjs";

const execFileAsync = promisify(execFile);
const workerRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const script = path.join(workerRoot, "scripts", "build-live-dataset.mjs");
const hash = (bytes) => crypto.createHash("sha256").update(bytes).digest("hex");

class FakeWorker extends EventEmitter {
  static mode = "ready";
  async terminate() {
    this.terminated = true;
  }
}

const realWorker = workerThreads.Worker;
workerThreads.Worker = class extends FakeWorker {
  constructor() {
    super();
    queueMicrotask(() => {
      if (FakeWorker.mode === "ready") this.emit("message", { type: "ready" });
    });
  }
};
syncBuiltinESMExports();
after(() => {
  workerThreads.Worker = realWorker;
  syncBuiltinESMExports();
});

test("pool.close resolves startupOutcome waiters when a failed pool is retrying", { timeout: 3_000 }, async () => {
  // A pool whose first slot is dead but whose restart timer is still pending.
  const pool = new Pool({ size: 1, jobGraceMs: 0, maxQueue: 1, initTimeoutMs: 5_000 });
  const slot = pool.slots[0];
  slot.dead = true;
  slot.ready = false;
  slot.fatal = null;
  slot.restartTimer = setTimeout(() => {}, 10_000);
  const outcome = pool.startupOutcome();
  await pool.close();
  const result = await outcome;
  assert.equal(result.ok, false);
  assert.equal(result.error.code, "unavailable");
  assert.match(result.error.message, /closed/);
  const afterClose = await pool.startupOutcome();
  assert.equal(afterClose.ok, false);
  assert.match(afterClose.error.message, /closed/);
});

function unsortedDataset() {
  const data = {
    format: "nnnotes.deck-data/1",
    provenance: { region: "tw" },
    master: {
      MasterVip: { columns: ["_id", "_vipRank"], rows: [[1, 1], [2, 2]] },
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
      MasterMemberCard: {
        columns: ["_id", "_characterID", "_rarity", "_cardType", "_memberCardLevelGroup", "_memberCardAwakeGroup", "_memberCardRankGroup"],
        rows: [[1, 1, 4, 5, 1, 1, 1]],
      },
      MasterMemberCardLevel: {
        columns: ["_id", "_group", "_level", "_exp"],
        // Deliberately unsorted: a level above the limit appears first.
        rows: [
          [1, 1, 90, 1500000],
          [2, 1, 1, 0],
          [3, 1, 60, 400000],
          [4, 1, 80, 900000],
        ],
      },
      MasterMemberCardLevelLimit: {
        columns: ["_id", "_rarity", "_awakeCount", "_limitLevel"],
        rows: [[1, 4, 1, 60], [2, 4, 2, 80]],
      },
      MasterMemberCardAwake: {
        columns: ["_id", "_group", "_awakeCount"],
        rows: [[1, 1, 1], [2, 1, 2]],
      },
      MasterMemberCardRank: {
        columns: ["_id", "_group", "_rank"],
        rows: [[1, 1, 1], [2, 1, 5]],
      },
      MasterSupportCard: {
        columns: ["_id", "_characterIDs", "_rarity", "_cardType", "_supportCardLevelGroup", "_supportCardRankGroup"],
        rows: [[1, [1], 4, 5, 1, 1]],
      },
      MasterSupportCardLevel: {
        columns: ["_id", "_group", "_level", "_exp"],
        rows: [[1, 1, 1, 0], [2, 1, 70, 721000]],
      },
      MasterSupportCardRank: {
        columns: ["_id", "_group", "_rank", "_limitLevel"],
        rows: [[1, 1, 1, 40], [2, 1, 5, 70]],
      },
    },
    charts: [{ scoreId: 10000100 }, { scoreId: 10000101 }, { scoreId: 10000102 }, { scoreId: 10000103 }],
  };
  return {
    datasetId: "a".repeat(64),
    line: "intl",
    region: "tw",
    data,
    bytes: Buffer.from("{}"),
  };
}

test("ownedMax filters levels above the limit regardless of table order", () => {
  const dataset = unsortedDataset();
  const catalog = buildCatalog(dataset.data);
  const account = buildAccount(
    {
      player: {
        _memberCards: [{ _masterId: 1, _exp: 0, _awakeCount: 1, _rank: 1 }],
        _supportCards: [{ _masterId: 1, _exp: 0, _rank: 1 }],
        _characters: [{ _masterId: 1 }],
      },
      goal: { kind: "score", rosterPreset: "ownedMax" },
    },
    dataset,
    catalog
  );
  assert.equal(account.account._player._memberCards[0]._exp, 900000);
});

test("buildEngineRequest falls back to goal ids when top-level ids are zero", () => {
  const dataset = unsortedDataset();
  const built = buildEngineRequest(
    {
      eventId: 0,
      songId: "0",
      difficulty: "ex",
      goal: { kind: "eventPoints", eventId: 1, songId: 100001, consumption: 3 },
    },
    dataset,
    buildCatalog(dataset.data),
    1_700_000_000_000
  );
  assert.deepEqual(built.request.eventIds, [1]);
  assert.equal(built.request.goal.musicId, 100001);
});

test("runtime rejects double-encoded dot traversal outside the dataset root", async (t) => {
  const build = {
    format: "moenotes.music-data-build/1",
    replay: {
      format: "nnnotes.replay-manifest/1",
      manifestUrl: "%252e%252e/%252e%252e/evil/manifest.json",
      sha256: "a".repeat(64),
    },
  };
  const server = http.createServer((req, res) => {
    if (req.url === "/data/build.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify(build));
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data`;
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-r11-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  await assert.rejects(
    () =>
      loadDataset("intl", {
        dataDir: dir,
        musicData: { intl: `${base}/`, jp: `${base}/` },
        downloadTimeoutMs: 2_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("runtime accepts a literal percent path that stays inside the dataset root", async (t) => {
  const server = http.createServer((_req, res) => {
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}/data%25root`;
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-percent-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  await assert.rejects(
    () =>
      loadDataset("intl", {
        dataDir: dir,
        musicData: { intl: `${base}/`, jp: `${base}/` },
        downloadTimeoutMs: 2_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && !/percent-encoding/.test(error.message)
  );
});

test("build-live-dataset rejects nested-encoded paths and empty --lines", async (t) => {
  const build = {
    format: "moenotes.music-data-build/1",
    replay: {
      format: "nnnotes.replay-manifest/1",
      manifestUrl: "%252e%252e/%252e%252e/evil/manifest.json",
      sha256: "a".repeat(64),
    },
  };
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url?.endsWith("/build.json")) {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(JSON.stringify(build));
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => server.close(resolve)));
  const base = `http://127.0.0.1:${server.address().port}`;
  const out = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-r11-build-"));
  t.after(() => fs.rm(out, { recursive: true, force: true }));
  const env = {
    ...process.env,
    OURNOTES_DATASET_STORAGE_BASE: `${base}/storage`,
    OURNOTES_DATASET_SITE_BASE: `${base}/site`,
  };
  await assert.rejects(
    execFileAsync(process.execPath, [script, "--out", out, "--lines", "intl"], {
      cwd: workerRoot,
      env,
      timeout: 10_000,
      maxBuffer: 1 << 20,
    }),
    (error) => /URL must stay within configured dataset roots/.test(error.stderr)
  );
  assert.equal(
    requests.some((url) => url?.includes("/evil/")),
    false,
    "nested-encoded path must be rejected before requesting the escaped URL"
  );
  await assert.rejects(
    execFileAsync(process.execPath, [script, "--out", out, "--lines", " "], {
      cwd: workerRoot,
      env,
      timeout: 10_000,
      maxBuffer: 1 << 20,
    }),
    (error) => /at least one dataset line/.test(error.stderr)
  );
  await assert.rejects(
    execFileAsync(process.execPath, [script, "--out", out, "--lines", "intl"], {
      cwd: workerRoot,
      env: { ...env, OURNOTES_DATASET_STORAGE_BASE: `${base}/stor%25age` },
      timeout: 10_000,
      maxBuffer: 1 << 20,
    }),
    (error) => !/invalid percent-encoding/.test(error.stderr)
  );
});
