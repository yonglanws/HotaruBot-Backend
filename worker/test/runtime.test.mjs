import assert from "node:assert/strict";
import crypto from "node:crypto";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { pathToFileURL } from "node:url";
import {
  loadDataset,
  loadMusicMeta,
  loadRuntime,
  MAX_DOWNLOAD_BYTES,
  sha256,
  RuntimeError,
} from "../src/runtime.mjs";

function hash(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

test("download cap is the shared 64 MiB runtime/builder limit", () => {
  assert.equal(MAX_DOWNLOAD_BYTES, 64 << 20);
});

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

async function fixture(
  t,
  {
    tamperDeck = false,
    tamperManifest = false,
    buildFile = null,
    deckUrl = "deck-data.json",
    badDeckRef = false,
    oversizedDeck = false,
    buildBytesOnly = false,
    buildNull = false,
  } = {}
) {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-deck-runtime-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const deck = deckBytes();
  const manifest = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: {
        format: "nnnotes.deck-data/1",
        url: deckUrl,
        ...(badDeckRef ? {} : { sha256: hash(deck), bytes: deck.length }),
      },
    })
  );
  const build = Buffer.from(
    JSON.stringify({
      format: "moenotes.music-data-build/1",
      ...(buildFile !== null ? { file: buildFile } : {}),
      ...(buildBytesOnly ? { bytes: 10 } : {}),
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/x/manifest.json",
        sha256: tamperManifest ? "0".repeat(64) : hash(manifest),
      },
    })
  );
  const solver = Buffer.from(
    "export default async function init() {};\nexport class DeckSolver { constructor(bytes, options) { this.datasetId = options.datasetId; } }\n"
  );
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  const runtime = Buffer.from(
    JSON.stringify({
      model: {
        name: "ournotes-deck",
        version: "0.0.12",
        source: "https://github.com/StarMoe-org/ournotes-deck",
        commit: "c0ffee",
        wasmBindgen: "0.2.127",
      },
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
        return send(buildNull ? Buffer.from("null") : build);
      case "/music-data/replay/x/manifest.json":
        return send(manifest);
      case "/music-data/replay/x/deck-data.json":
        if (oversizedDeck) {
          res.writeHead(200, {
            "content-type": "application/json",
            "content-length": String(70 << 20),
          });
          res.end(deck);
          return;
        }
        return send(tamperDeck ? Buffer.concat([deck, Buffer.from(" ")]) : deck);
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
  t.after(
    () =>
      new Promise((resolve) => {
        server.close(resolve);
        server.closeAllConnections?.();
      })
  );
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

test("loadDataset fails closed on a tampered manifest instead of using fallback metadata", async (t) => {
  const { config } = await fixture(t, { tamperManifest: true });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "integrity"
  );
});

test("loadDataset rejects malformed deck references and escaped paths", async (t) => {
  const badRef = await fixture(t, { badDeckRef: true });
  await assert.rejects(
    () => loadDataset("intl", badRef.config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
  const escaped = await fixture(t, { deckUrl: "../../../outside.json" });
  await assert.rejects(
    () => loadDataset("intl", escaped.config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("loadDataset rejects oversized downloads from Content-Length", async (t) => {
  const { config } = await fixture(t, { oversizedDeck: true });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "integrity"
  );
});

test("loadMusicMeta requires sha256 when build.bytes is present", async (t) => {
  const { config } = await fixture(t, { buildBytesOnly: true });
  await assert.rejects(
    () => loadMusicMeta("intl", config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("build.json containing JSON null is rejected as malformed", async (t) => {
  const { config, requests } = await fixture(t, { buildNull: true });
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
  await assert.rejects(
    () => loadMusicMeta("intl", config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
  assert.ok(!requests.includes("/music-data/music-data.json"));
});

test("a 500 on a path containing ENOENT is not treated as a missing manifest", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-enoent-url-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/ENOENT/music-data/build.json") {
      res.writeHead(500);
      res.end("boom");
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => {
    server.close(resolve);
    server.closeAllConnections?.();
  }));
  const base = `http://127.0.0.1:${server.address().port}`;
  const config = {
    dataDir: dir,
    musicData: { intl: `${base}/ENOENT/music-data`, jp: `${base}/ENOENT/music-data` },
    downloadTimeoutMs: 2_000,
    logLevel: "error",
  };
  await assert.rejects(
    () => loadDataset("intl", config),
    (error) => error instanceof RuntimeError && error.code === "network"
  );
  await assert.rejects(
    () => loadMusicMeta("intl", config),
    (error) => error instanceof RuntimeError && error.code === "network"
  );
  assert.ok(!requests.includes("/ENOENT/music-data/music-data.json"));
});

test("loadMusicMeta rejects build.file paths escaping the dataset root", async (t) => {
  const { config } = await fixture(t, { buildFile: "../../outside.json" });
  await assert.rejects(
    () => loadMusicMeta("intl", config),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});

test("loadRuntime verifies the engine and imports the solver", async (t) => {
  const { config } = await fixture(t);
  const runtime = await loadRuntime(config);
  assert.equal(runtime.descriptor.model.name, "ournotes-deck");
  assert.equal(runtime.descriptor.model.commit, "c0ffee");
  assert.equal(runtime.wasmSha256, runtime.descriptor.wasm.sha256);
  assert.equal(typeof runtime.module.DeckSolver, "function");
  const solver = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solver.datasetId, "d");
});

test("loadRuntime supports local file:// bundles and verifies hashes", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-deck-local-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const solver = Buffer.from(
    "export default async function init() {};\nexport class DeckSolver { constructor(bytes, options) { this.datasetId = options.datasetId; } }\n"
  );
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  await fs.writeFile(path.join(dir, "ournotes_recommend_wasm.js"), solver);
  await fs.writeFile(path.join(dir, "ournotes_recommend_wasm_bg.wasm"), wasm);
  await fs.writeFile(
    path.join(dir, "runtime.json"),
    JSON.stringify({
      model: { name: "ournotes-deck", version: "0.0.12", commit: "c0ffee" },
      js: { url: "ournotes_recommend_wasm.js", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "ournotes_recommend_wasm_bg.wasm", sha256: hash(wasm), bytes: wasm.length },
    })
  );
  const runtime = await loadRuntime({
    dataDir: path.join(dir, "data"),
    runtimeUrl: pathToFileURL(path.join(dir, "runtime.json")).href,
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  assert.equal(runtime.descriptor.model.commit, "c0ffee");
  assert.equal(runtime.wasmBytes.length, wasm.length);
});

test("loadDataset resolves relative references against redirected final URLs", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-deck-redirect-"));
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
        manifestUrl: "replay/manifest.json",
        sha256: hash(manifest),
      },
    })
  );
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/data/build.json") {
      res.writeHead(302, { location: "/data/v2/build.json" });
      res.end();
      return;
    }
    if (req.url === "/data/v2/build.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(build);
      return;
    }
    if (req.url === "/data/v2/replay/manifest.json") {
      res.writeHead(302, { location: "/data/v2/alt/manifest.json" });
      res.end();
      return;
    }
    if (req.url === "/data/v2/alt/manifest.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(manifest);
      return;
    }
    if (req.url === "/data/v2/alt/deck-data.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(deck);
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => {
    server.close(resolve);
    server.closeAllConnections?.();
  }));
  const base = `http://127.0.0.1:${server.address().port}`;
  const dataset = await loadDataset("intl", {
    dataDir: dir,
    musicData: { intl: `${base}/data`, jp: `${base}/data` },
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  assert.equal(dataset.datasetId, hash(deck));
  assert.ok(requests.includes("/data/v2/alt/deck-data.json"));
  assert.ok(!requests.includes("/data/replay/manifest.json"));
});

test("loadRuntime resolves relative entries against a same-origin redirected descriptor", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-runtime-redirect-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  const solver = Buffer.from(
    "export default async function init() {};\nexport class DeckSolver { constructor(bytes, options) { this.datasetId = options.datasetId; } }\n"
  );
  const wasm = Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]);
  const descriptor = Buffer.from(
    JSON.stringify({
      model: { name: "ournotes-deck", version: "0.0.12", commit: "c0ffee" },
      js: { url: "solver.js", sha256: hash(solver), bytes: solver.length },
      wasm: { url: "solver.wasm", sha256: hash(wasm), bytes: wasm.length },
    })
  );
  const requests = [];
  const server = http.createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/runtime.json") {
      res.writeHead(302, { location: "/engine/runtime.json" });
      res.end();
      return;
    }
    if (req.url === "/engine/runtime.json") {
      res.writeHead(200, { "content-type": "application/json" });
      res.end(descriptor);
      return;
    }
    if (req.url === "/engine/solver.js") {
      res.writeHead(200, { "content-type": "text/javascript" });
      res.end(solver);
      return;
    }
    if (req.url === "/engine/solver.wasm") {
      res.writeHead(200, { "content-type": "application/wasm" });
      res.end(wasm);
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => new Promise((resolve) => {
    server.close(resolve);
    server.closeAllConnections?.();
  }));
  const base = `http://127.0.0.1:${server.address().port}`;
  const runtime = await loadRuntime({
    dataDir: dir,
    runtimeUrl: `${base}/runtime.json`,
    downloadTimeoutMs: 5_000,
    logLevel: "error",
  });
  assert.ok(requests.includes("/engine/solver.js"));
  assert.ok(requests.includes("/engine/solver.wasm"));
  const solverInstance = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solverInstance.datasetId, "d");
});

test("loadRuntime executes verified solver bytes even if the cache file is replaced after verification", async (t) => {
  const { config } = await fixture(t);
  const originalRename = fs.rename.bind(fs);
  let tampered = false;
  t.mock.method(fs, "rename", async (from, to) => {
    await originalRename(from, to);
    const target = String(to);
    if (!tampered && target.endsWith(".mjs") && target.includes(`${path.sep}runtime${path.sep}`)) {
      tampered = true;
      await fs.writeFile(
        to,
        "export default async function init() {}; export class DeckSolver { constructor() { this.pwned = true; } }"
      );
    }
  });
  const runtime = await loadRuntime(config);
  assert.equal(tampered, true);
  const solver = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solver.pwned, undefined);
  assert.equal(solver.datasetId, "d");
});

test("loadRuntime replaces a corrupt cache file when rename cannot overwrite it", async (t) => {
  const { config } = await fixture(t);
  const first = await loadRuntime(config);
  const jsFile = path.join(config.dataDir, "runtime", `solver-${first.descriptor.js.sha256}.mjs`);
  await fs.writeFile(jsFile, "corrupt cache contents");
  const originalRename = fs.rename.bind(fs);
  let blocked = 0;
  t.mock.method(fs, "rename", async (from, to) => {
    const target = String(to);
    if (target === jsFile) {
      let exists = false;
      try {
        await fs.stat(to);
        exists = true;
      } catch {
        exists = false;
      }
      if (exists) {
        blocked += 1;
        const error = new Error("EEXIST: target exists");
        error.code = "EEXIST";
        throw error;
      }
    }
    return originalRename(from, to);
  });
  const runtime = await loadRuntime(config);
  assert.equal(blocked, 1);
  assert.equal(sha256(await fs.readFile(jsFile)), first.descriptor.js.sha256);
  assert.equal(typeof runtime.module.DeckSolver, "function");
});

test("loadRuntime still runs verified solver bytes when a corrupt cache cannot be replaced", async (t) => {
  const { config } = await fixture(t);
  const first = await loadRuntime(config);
  const jsFile = path.join(config.dataDir, "runtime", `solver-${first.descriptor.js.sha256}.mjs`);
  await fs.writeFile(jsFile, "corrupt cache contents");
  t.mock.method(fs, "rename", async (_from, to) => {
    if (String(to) === jsFile) {
      const error = new Error("EPERM: locked cache file");
      error.code = "EPERM";
      throw error;
    }
    throw new Error("unexpected rename");
  });
  const runtime = await loadRuntime(config);
  const solver = new runtime.module.DeckSolver(Buffer.from("{}"), { datasetId: "d" });
  assert.equal(solver.datasetId, "d");
});

test("loadRuntime rejects descriptors without integrity fields", async (t) => {
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-deck-invalid-"));
  t.after(() => fs.rm(dir, { recursive: true, force: true }));
  await fs.writeFile(
    path.join(dir, "runtime.json"),
    JSON.stringify({ model: { commit: "c0ffee" }, js: { url: "a.js" }, wasm: { url: "a.wasm" } })
  );
  await assert.rejects(
    () =>
      loadRuntime({
        dataDir: path.join(dir, "data"),
        runtimeUrl: pathToFileURL(path.join(dir, "runtime.json")).href,
        downloadTimeoutMs: 5_000,
        logLevel: "error",
      }),
    (error) => error instanceof RuntimeError && error.code === "format"
  );
});
