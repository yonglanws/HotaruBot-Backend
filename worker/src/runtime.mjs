import crypto from "node:crypto";
import fs from "node:fs/promises";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const MAX_DOWNLOAD = 64 << 20;
const HEX64 = /^[0-9a-f]{64}$/i;

export function sha256(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

export class RuntimeError extends Error {
  constructor(code, message) {
    super(message);
    this.code = code;
  }
}

function log(config, level, message, fields = {}) {
  const order = { debug: 10, info: 20, warn: 30, error: 40 };
  if ((order[level] ?? 20) < (order[config.logLevel] ?? 20)) return;
  const line = JSON.stringify({ time: new Date().toISOString(), level, message, ...fields });
  if (level === "error") console.error(line);
  else console.log(line);
}

function verifyBytes(url, bytes, { expectBytes, expectSha256 } = {}) {
  if (bytes.length > MAX_DOWNLOAD) {
    throw new RuntimeError("integrity", `${url}: body exceeds 64 MiB`);
  }
  if (expectBytes !== undefined && bytes.length !== expectBytes) {
    throw new RuntimeError("integrity", `${url}: expected ${expectBytes} bytes, got ${bytes.length}`);
  }
  if (expectSha256 !== undefined) {
    const actual = sha256(bytes);
    if (actual !== expectSha256.toLowerCase()) {
      throw new RuntimeError("integrity", `${url}: sha256 ${actual} != ${expectSha256}`);
    }
  }
  return bytes;
}

async function download(url, config, options = {}) {
  // Local bundles built by scripts/build-ournotes-engine.mjs use file:// URLs.
  // They still pass through the same size/SHA-256 verification as downloads.
  if (url.startsWith("file:")) {
    let bytes;
    try {
      bytes = await fs.readFile(fileURLToPath(url));
    } catch (error) {
      throw new RuntimeError("network", `${url}: ${error?.message || "cannot read file"}`);
    }
    return verifyBytes(url, bytes, options);
  }
  let lastError;
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      const response = await fetch(url, {
        signal: AbortSignal.timeout(config.downloadTimeoutMs),
        headers: { accept: "*/*" },
      });
      if (response.status === 429 || response.status >= 500) {
        throw new RuntimeError("network", `${url}: HTTP ${response.status}`);
      }
      if (!response.ok) {
        throw new RuntimeError("network", `${url}: HTTP ${response.status}`);
      }
      const bytes = Buffer.from(await response.arrayBuffer());
      return verifyBytes(url, bytes, options);
    } catch (error) {
      lastError = error;
      if (error instanceof RuntimeError && error.code === "integrity") throw error;
      if (attempt < 3) {
        await new Promise((resolve) => setTimeout(resolve, 500 * attempt));
      }
    }
  }
  throw lastError instanceof RuntimeError
    ? lastError
    : new RuntimeError("network", `${url}: ${lastError?.message || "download failed"}`);
}

async function readJson(url, config, options) {
  const bytes = await download(url, config, options);
  try {
    return JSON.parse(bytes.toString("utf8"));
  } catch {
    throw new RuntimeError("format", `${url}: invalid JSON`);
  }
}

async function cachedFile(file, config, url, { bytes, sha256: hash }) {
  try {
    const existing = await fs.readFile(file);
    if (existing.length === bytes && sha256(existing) === hash.toLowerCase()) {
      log(config, "debug", "runtime cache hit", { file });
      return existing;
    }
  } catch {
    // missing or unreadable: download below
  }
  const downloaded = await download(url, config, { expectBytes: bytes, expectSha256: hash });
  await fs.mkdir(path.dirname(file), { recursive: true });
  const temp = `${file}.tmp-${crypto.randomBytes(6).toString("hex")}`;
  await fs.writeFile(temp, downloaded);
  await fs.rename(temp, file);
  log(config, "info", "runtime cached", { file, bytes: downloaded.length });
  return downloaded;
}

function validateRuntimeDescriptor(url, descriptor) {
  if (!descriptor || typeof descriptor !== "object") {
    throw new RuntimeError("format", `${url}: runtime descriptor must be an object`);
  }
  for (const key of ["js", "wasm"]) {
    const entry = descriptor[key];
    if (!entry || typeof entry.url !== "string" || !entry.url) {
      throw new RuntimeError("format", `${url}: missing ${key}.url entry`);
    }
    if (!Number.isSafeInteger(entry.bytes) || entry.bytes < 1) {
      throw new RuntimeError("format", `${url}: ${key}.bytes must be a positive integer`);
    }
    if (typeof entry.sha256 !== "string" || !HEX64.test(entry.sha256)) {
      throw new RuntimeError("format", `${url}: ${key}.sha256 must be a 64-character hex digest`);
    }
  }
}

export async function loadRuntime(config) {
  const descriptorUrl = config.runtimeUrl;
  const descriptor = await readJson(descriptorUrl, config);
  validateRuntimeDescriptor(descriptorUrl, descriptor);
  const resolve = (entry) => new URL(entry.url, descriptorUrl).href;
  const jsUrl = resolve(descriptor.js);
  const wasmUrl = resolve(descriptor.wasm);
  const runtimeDir = path.join(config.dataDir, "runtime");
  const jsFile = path.join(runtimeDir, `solver-${descriptor.js.sha256}.mjs`);
  const wasmFile = path.join(runtimeDir, `ournotes-deck-${descriptor.wasm.sha256}.wasm`);

  const [solverBytes, wasmBytes] = await Promise.all([
    cachedFile(jsFile, config, jsUrl, descriptor.js),
    cachedFile(wasmFile, config, wasmUrl, descriptor.wasm),
  ]);

  const module = await import(`${pathToFileURL(jsFile).href}?v=${descriptor.js.sha256}`);
  await module.default({ module_or_path: wasmBytes });

  const model = descriptor.model ?? {};
  log(config, "info", "ournotes-deck engine loaded", {
    name: model.name ?? "ournotes-deck",
    version: model.version ?? null,
    source: model.source ?? null,
    commit: model.commit ?? null,
    wasmBindgen: model.wasmBindgen ?? null,
    wasm: descriptor.wasm.sha256,
  });
  return {
    descriptor,
    module,
    wasmBytes,
    jsSha256: descriptor.js.sha256,
    wasmSha256: descriptor.wasm.sha256,
  };
}

async function resolveReplay(entry, baseUrl, config) {
  const manifestUrl = new URL(entry.manifestUrl, baseUrl).href;
  const manifest = await readJson(manifestUrl, config, {
    expectSha256: entry.sha256,
  });
  if (manifest.format !== "nnnotes.replay-manifest/1") {
    throw new RuntimeError("format", `${manifestUrl}: unexpected format ${manifest.format}`);
  }
  if (!manifest.deckData?.url) {
    throw new RuntimeError("format", `${manifestUrl}: no deckData entry`);
  }
  const deckUrl = new URL(manifest.deckData.url, manifestUrl).href;
  return { manifestUrl, deckUrl, deckData: manifest.deckData };
}

export async function loadMusicMeta(line, config) {
  const base = config.musicData[line];
  if (!base) throw new RuntimeError("format", `unknown dataset line ${line}`);
  const root = base.replace(/\/$/, "");
  let build = null;
  try {
    build = await readJson(`${root}/build.json`, config);
  } catch {
    // build.json is optional for metadata; fall back to the plain file name
  }
  const file = build?.file || "music-data.json";
  const url = `${root}/${file}`;
  const metaFile = build?.sha256
    ? path.join(config.dataDir, "meta", `${line}-${build.sha256}.json`)
    : null;
  const bytes = metaFile
    ? await cachedFile(metaFile, config, url, { bytes: build.bytes, sha256: build.sha256 })
    : await download(url, config);
  let data;
  try {
    data = JSON.parse(bytes.toString("utf8"));
  } catch {
    throw new RuntimeError("format", `${url}: invalid JSON`);
  }
  const meta = {
    songs: (data.songs ?? []).map((song) => ({
      id: song.id,
      title: song.title ?? null,
      phonetic: song.phonetic ?? null,
      ruby: song.ruby ?? null,
      jacket: song.jacket ?? null,
      musicType: song.musicType ?? null,
      bandIds: song.bandIds ?? null,
    })),
    characters: (data.characters ?? []).map((character) => ({
      id: character.id,
      bandId: character.bandId ?? null,
      name: character.name ?? null,
      shortName: character.shortName ?? null,
      color: character.mainColor ?? null,
    })),
    bands: (data.bands ?? []).map((band) => ({
      id: band.id,
      name: band.name ?? null,
      mainColor: band.mainColor ?? null,
      subColor: band.subColor ?? null,
    })),
  };
  log(config, "info", "music metadata loaded", {
    line,
    songs: meta.songs.length,
    characters: meta.characters.length,
  });
  return meta;
}

export async function loadDataset(line, config) {
  const base = config.musicData[line];
  if (!base) throw new RuntimeError("format", `unknown dataset line ${line}`);
  const buildUrl = `${base.replace(/\/$/, "")}/build.json`;
  let source;
  let build;
  try {
    build = await readJson(buildUrl, config);
    source = build.replay ? resolveReplay(build.replay, buildUrl, config) : null;
  } catch (error) {
    log(config, "warn", "build.json unavailable, falling back to music-data.json", {
      line,
      error: error.message,
    });
    source = null;
  }
  if (!source) {
    const musicUrl = `${base.replace(/\/$/, "")}/music-data.json`;
    const music = await readJson(musicUrl, config);
    if (!music.replay) throw new RuntimeError("format", `${musicUrl}: no replay manifest`);
    source = await resolveReplay(music.replay, musicUrl, config);
  }
  const resolved = await source;
  const deckFile = path.join(
    config.dataDir,
    "dataset",
    `${line}-${resolved.deckData.sha256}.json`
  );
  const bytes = await cachedFile(deckFile, config, resolved.deckUrl, {
    bytes: resolved.deckData.bytes,
    sha256: resolved.deckData.sha256,
  });
  const datasetId = sha256(bytes);
  if (datasetId !== resolved.deckData.sha256.toLowerCase()) {
    throw new RuntimeError("integrity", `${line}: dataset sha256 mismatch`);
  }
  let data;
  try {
    data = JSON.parse(bytes.toString("utf8"));
  } catch {
    throw new RuntimeError("format", `${line}: deck data is not valid JSON`);
  }
  if (data.format !== "nnnotes.deck-data/1") {
    throw new RuntimeError("format", `${line}: unexpected deck format ${data.format}`);
  }
  if (!data.master || !Array.isArray(data.charts)) {
    throw new RuntimeError("format", `${line}: deck data lacks master/charts`);
  }
  log(config, "info", "deck data loaded", {
    line,
    region: data.provenance?.region,
    datasetId,
    bytes: bytes.length,
    charts: data.charts.length,
  });
  return { line, bytes, datasetId, data, region: data.provenance?.region ?? null };
}
