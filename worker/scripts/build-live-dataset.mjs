// Builds a current self-contained deck dataset by merging the published
// nnnotes.deck-data/1 snapshot with MoeNotes' live MasterData/chart overlays.
// The published storage snapshot can lag behind the client master data; the
// pinned ournotes-deck engine reads 1.3.1 master tables (and newer cards/snaps),
// so the worker must load this merged bundle instead of the stale snapshot.
//
//   node scripts/build-live-dataset.mjs [--out DIR] [--lines intl,jp]
//
// Output layout per line (loadable through MUSIC_DATA_INTL / MUSIC_DATA_JP as
// file:///.../intl and file:///.../jp):
//   build.json, music-data.json, replay/manifest.json, deck-data.json
import { createHash } from "node:crypto";
import { mkdir, rm, writeFile } from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { MAX_DOWNLOAD_BYTES } from "../src/runtime.mjs";
import { ByteAccumulator } from "../src/bytes.mjs";
import { replaceDirectorySync } from "../src/atomic.mjs";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const args = process.argv.slice(2);
let outRoot = path.join(root, "engine/dataset");
let lines = ["intl", "jp"];
for (let i = 0; i < args.length; i++) {
  if (args[i] === "--out") {
    if (!args[i + 1]) throw new Error("--out requires a directory");
    outRoot = path.resolve(args[++i]);
  } else if (args[i] === "--lines") {
    if (!args[i + 1]) throw new Error("--lines requires a comma-separated list");
    lines = args[++i].split(",").map((line) => line.trim().toLowerCase()).filter(Boolean);
    if (lines.length === 0) throw new Error("--lines requires at least one dataset line");
  } else {
    throw new Error(`Unknown option: ${args[i]}`);
  }
}
for (const line of lines) {
  if (!["intl", "jp"].includes(line)) throw new Error(`Unsupported dataset line: ${line}`);
}

function nonRetryable(message) {
  const error = new Error(message);
  error.retryable = false;
  return error;
}

function httpRoot(value, label) {
  let url;
  try {
    url = new URL(value.endsWith("/") ? value : `${value}/`);
  } catch {
    throw new Error(`${label}: invalid base URL`);
  }
  if (url.username || url.password || !["http:", "https:"].includes(url.protocol)) {
    throw new Error(`${label}: base URL must be http(s) without credentials`);
  }
  if (url.search || url.hash) {
    throw new Error(`${label}: base URL must not contain a query or fragment`);
  }
  return url;
}

const STORAGE_BASE = (process.env.OURNOTES_DATASET_STORAGE_BASE || "https://storage-next.bdon.moe/moenotes-assets/current").replace(/\/+$/, "");
const SITE_BASE = (process.env.OURNOTES_DATASET_SITE_BASE || "https://bdon.moe").replace(/\/+$/, "");
const STORAGE_ROOT = httpRoot(STORAGE_BASE, "OURNOTES_DATASET_STORAGE_BASE");
const SITE_ROOT = httpRoot(SITE_BASE, "OURNOTES_DATASET_SITE_BASE");
const REQUIRED_NEW_TABLES = ["MasterArenaLeagueRegulation", "MasterTryMusic", "MasterTryMission"];
const CHART_OVERLAY_BATCH = 80;

const sha256Hex = (bytes) => createHash("sha256").update(bytes).digest("hex");
const jsonBytes = (value) => Buffer.from(JSON.stringify(value), "utf8");
const HEX64 = /^[0-9a-f]{64}$/i;

// Match the worker runtime's per-file download cap so a dataset that builds
// here is always loadable by worker startup.
const MAX_REDIRECTS = 4;

const PERCENT_ESCAPE_RE = /%[0-9a-f]{2}/i;

function decodedPathname(url, label) {
  let value = url.pathname;
  for (let round = 0; round < 5; round++) {
    let next;
    try {
      next = decodeURIComponent(value);
    } catch {
      if (round > 0) {
        if (PERCENT_ESCAPE_RE.test(value) || value.includes("\0")) {
          throw nonRetryable(`${label}: ambiguous percent-encoding in URL path`);
        }
        return value;
      }
      throw nonRetryable(`${label}: invalid percent-encoding in URL path`);
    }
    if (next.includes("\0")) {
      throw nonRetryable(`${label}: NUL byte in URL path`);
    }
    if (next === value) return next;
    value = next;
  }
  throw nonRetryable(`${label}: excessively nested percent-encoding in URL path`);
}

function pathWithinRoot(root, candidate, label) {
  const rootPath = decodedPathname(root, label);
  const prefix = rootPath.endsWith("/") ? rootPath : `${rootPath}/`;
  const candidatePath = decodedPathname(candidate, label);
  if (!candidatePath.startsWith(prefix)) return false;
  const rest = candidatePath.slice(prefix.length);
  return !rest
    .split("/")
    .some((segment) => segment === "." || segment === ".." || segment.includes("\\") || segment.includes("\0"));
}

function validateAllowedUrl(value, roots, label) {
  let parsed;
  try {
    parsed = new URL(value);
  } catch {
    throw nonRetryable(`${label}: invalid URL`);
  }
  if (parsed.username || parsed.password) {
    throw nonRetryable(`${label}: URL must not contain credentials`);
  }
  if (!["http:", "https:"].includes(parsed.protocol)) {
    throw nonRetryable(`${label}: unsupported URL scheme`);
  }
  for (const root of roots) {
    if (parsed.origin === root.origin && pathWithinRoot(root, parsed, label)) return parsed;
  }
  throw nonRetryable(`${label}: URL must stay within configured dataset roots`);
}

function resolveAllowedUrl(reference, baseUrl, roots, label) {
  if (typeof reference !== "string" || !reference) {
    throw nonRetryable(`${label}: URL is required`);
  }
  let resolved;
  try {
    resolved = new URL(reference, baseUrl);
  } catch {
    throw nonRetryable(`${label}: invalid URL`);
  }
  return validateAllowedUrl(resolved.href, roots, label).href;
}

async function download(url, { expectBytes, expectSha256, roots = [SITE_ROOT, STORAGE_ROOT], label = url } = {}) {
  const initial = validateAllowedUrl(url, roots, label);
  const deadlineMs = Date.now() + 90_000;
  let lastError;
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      let current = initial;
      for (let hops = 0; ; hops++) {
        const remaining = deadlineMs - Date.now();
        if (remaining <= 0) throw nonRetryable(`${url}: download timed out`);
        const response = await fetch(current, {
          signal: AbortSignal.timeout(remaining),
          redirect: "manual",
        });
        if ([301, 302, 303, 307, 308].includes(response.status)) {
          const location = response.headers.get("location");
          await response.body?.cancel?.().catch(() => {});
          if (!location) throw nonRetryable(`${url}: redirect without Location`);
          if (hops >= MAX_REDIRECTS) throw nonRetryable(`${url}: too many redirects`);
          let next;
          try {
            next = new URL(location, current);
          } catch {
            throw nonRetryable(`${url}: invalid redirect location`);
          }
          current = validateAllowedUrl(next.href, roots, `${label} redirect`);
          continue;
        }
        if (!response.ok) {
          await response.body?.cancel?.().catch(() => {});
          const error = new Error(`${url}: HTTP ${response.status}`);
          error.retryable = response.status === 429 || response.status >= 500;
          throw error;
        }
        const declared = Number(response.headers.get("content-length"));
        if (Number.isFinite(declared) && declared > MAX_DOWNLOAD_BYTES) {
          await response.body?.cancel?.().catch(() => {});
          throw nonRetryable(`${url}: body exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
        }
        const accumulator = new ByteAccumulator(MAX_DOWNLOAD_BYTES);
        let total = 0;
        if (response.body) {
          for await (const chunk of response.body) {
            total += chunk.length;
            if (total > MAX_DOWNLOAD_BYTES) {
              await response.body.cancel?.().catch(() => {});
              throw nonRetryable(`${url}: body exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
            }
            accumulator.append(chunk);
          }
        }
        const bytes = response.body ? accumulator.toBuffer() : Buffer.from(await response.arrayBuffer());
        if (expectBytes !== undefined && bytes.length !== expectBytes) {
          throw nonRetryable(`${url}: expected ${expectBytes} bytes, got ${bytes.length}`);
        }
        if (expectSha256 !== undefined && sha256Hex(bytes) !== expectSha256.toLowerCase()) {
          throw nonRetryable(`${url}: sha256 ${sha256Hex(bytes)} != ${expectSha256}`);
        }
        return { bytes, url: current.href };
      }
    } catch (error) {
      lastError = error;
      if (error?.retryable === false) throw error;
      if (Date.now() >= deadlineMs) throw nonRetryable(`${url}: download timed out`);
      if (attempt < 3) {
        const wait = Math.min(500 * attempt, Math.max(0, deadlineMs - Date.now()));
        if (wait <= 0) throw nonRetryable(`${url}: download timed out`);
        await new Promise((resolve) => setTimeout(resolve, wait));
      }
    }
  }
  throw lastError;
}

async function readJson(url, options = {}) {
  const result = await download(url, options);
  let value;
  try {
    value = JSON.parse(result.bytes.toString("utf8"));
  } catch {
    throw nonRetryable(`${url}: invalid JSON response`);
  }
  return { bytes: result.bytes, value, url: result.url };
}

function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function validateMasterTables(master, label) {
  for (const [name, table] of Object.entries(master)) {
    if (
      !isPlainObject(table) ||
      !Array.isArray(table.columns) ||
      !table.columns.every((column) => typeof column === "string") ||
      !Array.isArray(table.rows) ||
      !table.rows.every((row) => Array.isArray(row))
    ) {
      throw new Error(`${label}: master.${name} must have string columns and array rows`);
    }
  }
}

function missingScoreIds(master, charts) {
  const score = master.MasterLiveMusicScore;
  const music = master.MasterLiveMusic;
  if (!score || !music) return [];
  const scoreIdCol = score.columns.indexOf("_id");
  const fileCol = score.columns.indexOf("_musicScoreTextFileName");
  if (scoreIdCol < 0 || fileCol < 0) return [];
  const exportable = new Set();
  for (const row of score.rows) {
    if (!Array.isArray(row) || row.length !== score.columns.length) continue;
    const id = row[scoreIdCol];
    const fileName = row[fileCol];
    if (Number.isInteger(id) && id > 0 && typeof fileName === "string" && fileName.trim()) exportable.add(id);
  }
  const existing = new Set(
    charts.filter((chart) => Number.isInteger(chart?.scoreId) && chart.scoreId > 0).map((chart) => chart.scoreId)
  );
  const diffCols = ["_easyID", "_normalID", "_hardID", "_expertID"]
    .map((col) => music.columns.indexOf(col))
    .filter((index) => index >= 0);
  const missing = new Set();
  for (const row of music.rows) {
    if (!Array.isArray(row) || row.length !== music.columns.length) continue;
    for (const col of diffCols) {
      const scoreId = row[col];
      if (Number.isInteger(scoreId) && scoreId > 0 && exportable.has(scoreId) && !existing.has(scoreId)) {
        missing.add(scoreId);
      }
    }
  }
  return [...missing].sort((a, b) => a - b);
}

async function fetchOverlayCharts(overlay, overlayBaseUrl, ids) {
  if (ids.length === 0) return { charts: [], lengths: {} };
  if (!overlay.chartsOverlayUrl) throw new Error("master overlay has no chartsOverlayUrl");
  const base = resolveAllowedUrl(
    overlay.chartsOverlayUrl,
    overlayBaseUrl,
    [SITE_ROOT],
    "master overlay chartsOverlayUrl"
  );
  const charts = [];
  const lengths = {};
  for (let offset = 0; offset < ids.length; offset += CHART_OVERLAY_BATCH) {
    const chunk = ids.slice(offset, offset + CHART_OVERLAY_BATCH);
    const url = new URL(base);
    url.searchParams.set("ids", chunk.join(","));
    url.hash = "";
    const chartUrl = validateAllowedUrl(url.href, [SITE_ROOT], "chart overlay URL").href;
    const parsed = (
      await readJson(chartUrl, { roots: [SITE_ROOT], label: "chart overlay" })
    ).value;
    if (!isPlainObject(parsed)) {
      throw new Error(`${chartUrl}: chart overlay must be an object`);
    }
    if (parsed.format !== "moenotes.deck-chart-overlay/1") {
      throw new Error(`${chartUrl}: unexpected format ${parsed.format}`);
    }
    const parsedCharts = parsed.charts ?? [];
    if (!Array.isArray(parsedCharts)) {
      throw new Error(`${chartUrl}: chart overlay charts must be an array`);
    }
    if (
      parsed.musicLengthsMs !== undefined &&
      parsed.musicLengthsMs !== null &&
      !isPlainObject(parsed.musicLengthsMs)
    ) {
      throw new Error(`${chartUrl}: chart overlay musicLengthsMs must be an object`);
    }
    const got = new Map();
    for (const chart of parsedCharts) {
      if (!isPlainObject(chart)) continue;
      const scoreId = chart.scoreId;
      if (!Number.isInteger(scoreId) || scoreId <= 0 || got.has(scoreId)) continue;
      got.set(scoreId, {
        scoreId,
        notes: chart.notes,
        skillEvents: chart.skillEvents,
        fevers: chart.fevers,
      });
      const length = parsed.musicLengthsMs?.[String(scoreId)] ?? chart.durationMs;
      if (Number.isInteger(length) && length > 0) lengths[String(scoreId)] = length;
    }
    for (const scoreId of chunk) {
      if (!got.has(scoreId)) throw new Error(`chart overlay is missing score ${scoreId}`);
      charts.push(got.get(scoreId));
    }
  }
  return { charts, lengths };
}

async function buildLine(line) {
  const server = line === "jp" ? "jp" : "tw";
  const lineRoot = new URL(`${line === "jp" ? "music/ja-jp" : "music/zh-cn"}/`, STORAGE_ROOT);
  const roots = [lineRoot];
  const buildUrl = new URL("build.json", lineRoot).href;
  const buildResult = await readJson(buildUrl, { roots, label: "deck build" });
  const oldBuild = buildResult.value;
  if (!isPlainObject(oldBuild)) {
    throw new Error(`${buildUrl}: build metadata must be an object`);
  }
  if (
    oldBuild.file !== undefined &&
    (typeof oldBuild.file !== "string" || !oldBuild.file.trim())
  ) {
    throw new Error(`${buildUrl}: file must be a non-empty string`);
  }
  if (oldBuild.sha256 !== undefined && (typeof oldBuild.sha256 !== "string" || !HEX64.test(oldBuild.sha256))) {
    throw new Error(`${buildUrl}: sha256 must be a 64-character hex digest`);
  }
  if (oldBuild.bytes !== undefined && (!Number.isSafeInteger(oldBuild.bytes) || oldBuild.bytes < 1)) {
    throw new Error(`${buildUrl}: bytes must be a positive integer`);
  }
  if ((oldBuild.sha256 === undefined) !== (oldBuild.bytes === undefined)) {
    throw new Error(`${buildUrl}: bytes and sha256 must be provided together`);
  }
  const replayRef = oldBuild.replay;
  if (
    !isPlainObject(replayRef) ||
    typeof replayRef.manifestUrl !== "string" ||
    !replayRef.manifestUrl ||
    typeof replayRef.sha256 !== "string" ||
    !HEX64.test(replayRef.sha256)
  ) {
    throw new Error(`${buildUrl}: no replay reference`);
  }
  const manifestUrl = resolveAllowedUrl(
    replayRef.manifestUrl,
    buildResult.url,
    roots,
    `${buildUrl}: replay.manifestUrl`
  );
  const manifestResult = await readJson(manifestUrl, {
    expectSha256: replayRef.sha256,
    roots,
    label: "replay manifest",
  });
  const manifest = manifestResult.value;
  if (!isPlainObject(manifest) || manifest.format !== "nnnotes.replay-manifest/1") {
    throw new Error(`${manifestUrl}: unexpected replay manifest format`);
  }
  const deckRef = manifest.deckData;
  if (
    !isPlainObject(deckRef) ||
    typeof deckRef.url !== "string" ||
    !deckRef.url ||
    !Number.isSafeInteger(deckRef.bytes) ||
    deckRef.bytes < 1 ||
    typeof deckRef.sha256 !== "string" ||
    !HEX64.test(deckRef.sha256)
  ) {
    throw new Error(`${manifestUrl}: no deckData`);
  }
  const deckUrl = resolveAllowedUrl(deckRef.url, manifestResult.url, roots, `${manifestUrl}: deckData.url`);
  const { bytes: oldDeckBytes, value: old } = await readJson(deckUrl, {
    expectBytes: deckRef.bytes,
    expectSha256: deckRef.sha256,
    roots,
    label: "deck data",
  });
  if (
    !isPlainObject(old) ||
    old.format !== "nnnotes.deck-data/1" ||
    !isPlainObject(old.master) ||
    !Array.isArray(old.charts) ||
    old.charts.some((chart) => !isPlainObject(chart)) ||
    (old.provenance !== undefined && !isPlainObject(old.provenance))
  ) {
    throw new Error(`${deckUrl}: invalid deck data shape`);
  }
  const metaUrl = resolveAllowedUrl(
    oldBuild.file || "music-data.json",
    buildResult.url,
    roots,
    `${buildUrl}: file`
  );
  const { bytes: metaBytes } = await download(metaUrl, {
    expectBytes: oldBuild.bytes,
    expectSha256: oldBuild.sha256,
    roots,
    label: "music metadata",
  });
  const overlayUrl = new URL(`api/v1/meta/deck-master?server=${server}`, SITE_ROOT).href;
  const overlayResult = await readJson(overlayUrl, {
    roots: [SITE_ROOT],
    label: "master overlay",
  });
  const overlay = overlayResult.value;
  if (
    !isPlainObject(overlay) ||
    overlay.format !== "moenotes.deck-master-overlay/1" ||
    !isPlainObject(overlay.master)
  ) {
    throw new Error(
      `${overlayUrl}: unexpected master overlay format ${isPlainObject(overlay) ? overlay.format : typeof overlay}`
    );
  }

  const master = { ...old.master, ...overlay.master };
  validateMasterTables(master, `${line} merged deck`);
  for (const table of REQUIRED_NEW_TABLES) {
    if (!(table in master)) master[table] = { columns: [], rows: [] };
  }
  const oldCharts = old.charts;
  const missing = missingScoreIds(master, oldCharts);
  const hydrated = await fetchOverlayCharts(overlay, overlayResult.url, missing);
  const charts = [...oldCharts, ...hydrated.charts].sort((a, b) => a.scoreId - b.scoreId);
  const ids = charts.map((chart) => chart.scoreId);
  if (new Set(ids).size !== ids.length) throw new Error(`${line}: duplicate chart score ids after merge`);

  const provenance = JSON.parse(JSON.stringify(old.provenance ?? {}));
  if (!isPlainObject(provenance)) {
    throw new Error(`${deckUrl}: provenance must be an object`);
  }
  if (provenance.replay !== undefined && !isPlainObject(provenance.replay)) {
    throw new Error(`${deckUrl}: provenance.replay must be an object`);
  }
  provenance.replay ??= {};
  if (
    provenance.replay.musicLengthsMs !== undefined &&
    !isPlainObject(provenance.replay.musicLengthsMs)
  ) {
    throw new Error(`${deckUrl}: provenance.replay.musicLengthsMs must be an object`);
  }
  provenance.replay.musicLengthsMs = {
    ...(provenance.replay.musicLengthsMs ?? {}),
    ...hydrated.lengths,
  };
  provenance.liveOverlay = {
    server,
    regionVersion: overlay.regionVersion ?? null,
    dataVersion: overlay.dataVersion ?? null,
    sha256: overlay.sha256 ?? null,
    hydratedCharts: hydrated.charts.length,
  };

  const deck = { format: old.format, provenance, master, charts };
  const outDir = path.join(outRoot, line);
  const tempDir = path.join(
    outRoot,
    `.${line}.tmp-${process.pid}-${Date.now()}-${Math.random().toString(16).slice(2)}`
  );
  const replayDir = path.join(tempDir, "replay");
  try {
    await mkdir(replayDir, { recursive: true });
    const deckBytes = jsonBytes(deck);
    if (deckBytes.length > MAX_DOWNLOAD_BYTES) {
      throw new Error(`${line}: deck data exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
    }
    await writeFile(path.join(tempDir, "deck-data.json"), deckBytes);

    const manifestOut = {
      format: "nnnotes.replay-manifest/1",
      deckData: {
        format: "nnnotes.deck-data/1",
        url: "../deck-data.json",
        sha256: sha256Hex(deckBytes),
        bytes: deckBytes.length,
      },
    };
    const manifestBytes = jsonBytes(manifestOut);
    if (manifestBytes.length > MAX_DOWNLOAD_BYTES) {
      throw new Error(`${line}: replay manifest exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
    }
    await writeFile(path.join(replayDir, "manifest.json"), manifestBytes);

    if (metaBytes.length > MAX_DOWNLOAD_BYTES) {
      throw new Error(`${line}: music data exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
    }
    await writeFile(path.join(tempDir, "music-data.json"), metaBytes);
    const musicCols = master.MasterLiveMusic?.columns ?? [];
    const musicIdCol = musicCols.indexOf("_id");
    const songs =
      musicIdCol >= 0 && master.MasterLiveMusic?.rows
        ? new Set(master.MasterLiveMusic.rows.map((row) => row[musicIdCol])).size
        : 0;
    const buildOut = {
      format: "moenotes.music-data-build/1",
      file: "music-data.json",
      sha256: sha256Hex(metaBytes),
      bytes: metaBytes.length,
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/manifest.json",
        sha256: sha256Hex(manifestBytes),
        charts: charts.length,
      },
      songs,
      charts: charts.length,
      sources: {
        oldDeckDataSha256: sha256Hex(oldDeckBytes),
        overlay: provenance.liveOverlay,
      },
    };
    const buildBytes = Buffer.from(JSON.stringify(buildOut, null, 2) + String.fromCharCode(10), "utf8");
    if (buildBytes.length > MAX_DOWNLOAD_BYTES) {
      throw new Error(`${line}: build manifest exceeds ${MAX_DOWNLOAD_BYTES} bytes`);
    }
    await writeFile(path.join(tempDir, "build.json"), buildBytes);
    replaceDirectorySync(tempDir, outDir);
    console.log(
      `${line}: charts=${charts.length} hydrated=${hydrated.charts.length} tables=${Object.keys(master).length} ` +
        `deck_bytes=${deckBytes.length} sha=${sha256Hex(deckBytes)} -> ${outDir}`
    );
  } catch (error) {
    await rm(tempDir, { recursive: true, force: true }).catch(() => {});
    throw error;
  }
}

for (const line of lines) await buildLine(line);
