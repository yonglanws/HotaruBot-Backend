import crypto from "node:crypto";
import fs from "node:fs/promises";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { ByteAccumulator } from "./bytes.mjs";
import { OURNOTES_DECK_COMMIT, OURNOTES_DECK_VERSION } from "./engine-pin.mjs";

export const MAX_DOWNLOAD_BYTES = 64 << 20;
const MAX_DOWNLOAD = MAX_DOWNLOAD_BYTES;
const DEFAULT_RUNTIME_DESCRIPTOR_URL = "https://bdon.moe/ournotes-deck-engine/runtime.json";
const HEX64 = /^[0-9a-f]{64}$/i;
const MAX_REDIRECTS = 4;
const CACHE_KEEP = 3;
const cacheInFlight = new Map();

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

function isMissingResource(error) {
  return error instanceof RuntimeError && error.code === "network" && error.notFound === true;
}

function parseUrl(value, label) {
  try {
    return new URL(value);
  } catch {
    throw new RuntimeError("format", `${label}: invalid URL`);
  }
}

function filePathOf(url, label) {
  try {
    return fileURLToPath(url);
  } catch {
    throw new RuntimeError("format", `${label}: invalid file URL`);
  }
}

function resolveAgainst(baseUrl, reference, label) {
  try {
    return new URL(reference, baseUrl).href;
  } catch {
    throw new RuntimeError("format", `${label}: invalid URL`);
  }
}

const PERCENT_ESCAPE_RE = /%[0-9a-fA-F]{2}/;

function decodedPathname(url, label) {
  let value = url.pathname;
  // Decode repeatedly (bounded) so double-encoded separators such as
  // %252e%252e / %255c cannot slip past confinement checks. A literal '%' is
  // stable only when no valid %HH escape remains after a decode failure;
  // otherwise a permissive proxy could decode the remainder later.
  for (let round = 0; round < 5; round++) {
    let next;
    try {
      next = decodeURIComponent(value);
    } catch {
      if (round > 0) {
        if (PERCENT_ESCAPE_RE.test(value) || value.includes("\0")) {
          throw new RuntimeError("format", `${label}: ambiguous percent-encoding in URL path`);
        }
        return value;
      }
      throw new RuntimeError("format", `${label}: invalid percent-encoding in URL path`);
    }
    if (next.includes("\0")) {
      throw new RuntimeError("format", `${label}: NUL byte in URL path`);
    }
    if (next === value) return next;
    value = next;
  }
  throw new RuntimeError("format", `${label}: excessively nested percent-encoding in URL path`);
}

function assertHttpPathWithin(baseDirUrl, candidate, label) {
  const basePath = decodedPathname(baseDirUrl, label);
  const basePrefix = basePath.endsWith("/") ? basePath : `${basePath}/`;
  const candidatePath = decodedPathname(candidate, label);
  if (!candidatePath.startsWith(basePrefix)) {
    throw new RuntimeError("format", `${label}: path escapes the configured root`);
  }
  const rest = candidatePath.slice(basePrefix.length);
  if (rest.split("/").some((segment) => segment === "." || segment === ".." || segment.includes("\\"))) {
    throw new RuntimeError("format", `${label}: path escapes the configured root`);
  }
}

function dirPrefix(dirPath) {
  // Filesystem roots (e.g. "C:\" or "/") already end with the separator.
  return dirPath.endsWith(path.sep) ? dirPath : `${dirPath}${path.sep}`;
}

function isLoopbackHostname(hostname) {
  const h = String(hostname || "").toLowerCase().replace(/^\[|\]$/g, "");
  return h === "127.0.0.1" || h === "localhost" || h === "::1";
}

function resolveDatasetUrl(rootUrl, candidateUrl, label) {
  const base = parseUrl(rootUrl, label);
  const candidate = parseUrl(candidateUrl, label);
  if (candidate.username || candidate.password) {
    throw new RuntimeError("format", `${label}: URL must not contain credentials`);
  }
  if (base.protocol === "file:") {
    if (candidate.protocol !== "file:") {
      throw new RuntimeError("format", `${label}: must stay on the configured local dataset path`);
    }
    const basePath = path.resolve(filePathOf(base, label));
    const candidatePath = path.resolve(filePathOf(candidate, label));
    if (!candidatePath.startsWith(dirPrefix(basePath))) {
      throw new RuntimeError("format", `${label}: path escapes the configured dataset root`);
    }
    return candidate;
  }
  if (!["http:", "https:"].includes(base.protocol) || !["http:", "https:"].includes(candidate.protocol)) {
    throw new RuntimeError("format", `${label}: unsupported URL scheme`);
  }
  if (candidate.origin !== base.origin) {
    throw new RuntimeError("format", `${label}: must stay on the configured origin`);
  }
  assertHttpPathWithin(base, candidate, label);
  return candidate;
}

function validateRuntimeEntryUrl(descriptorUrl, entryUrl, label) {
  const base = parseUrl(descriptorUrl, label);
  const candidate = parseUrl(entryUrl, label);
  if (candidate.username || candidate.password) {
    throw new RuntimeError("format", `${label}: URL must not contain credentials`);
  }
  if (base.protocol === "file:") {
    if (candidate.protocol !== "file:") {
      throw new RuntimeError("format", `${label}: must stay a local file URL`);
    }
    const baseDir = path.dirname(path.resolve(filePathOf(base, label)));
    const candidatePath = path.resolve(filePathOf(candidate, label));
    if (!candidatePath.startsWith(dirPrefix(baseDir))) {
      throw new RuntimeError("format", `${label}: path escapes the runtime descriptor directory`);
    }
    return candidate;
  }
  if (!["http:", "https:"].includes(base.protocol)) {
    throw new RuntimeError("format", `${label}: unsupported descriptor URL scheme`);
  }
  if (!["http:", "https:"].includes(candidate.protocol)) {
    throw new RuntimeError("format", `${label}: unsupported URL scheme`);
  }
  if (candidate.origin !== base.origin) {
    throw new RuntimeError("format", `${label}: must stay on the configured origin`);
  }
  const baseDir = new URL("./", base);
  assertHttpPathWithin(baseDir, candidate, label);
  return candidate;
}

async function realpathForCheck(filePath) {
  try {
    return await fs.realpath(filePath);
  } catch {
    const parent = await fs.realpath(path.dirname(filePath)).catch(() => path.resolve(path.dirname(filePath)));
    return path.join(parent, path.basename(filePath));
  }
}

async function assertLocalWithin(baseDir, candidatePath, label) {
  const baseResolved = path.resolve(await realpathForCheck(baseDir));
  const candidateResolved = path.resolve(await realpathForCheck(candidatePath));
  if (!candidateResolved.startsWith(dirPrefix(baseResolved))) {
    throw new RuntimeError("format", `${label}: path escapes the configured root`);
  }
}

async function assertLocalUrlWithin(rootUrl, candidateUrl, label) {
  const baseUrl = parseUrl(rootUrl, label);
  const candidate = parseUrl(candidateUrl, label);
  if (baseUrl.protocol !== "file:" && candidate.protocol !== "file:") return;
  const basePath = filePathOf(baseUrl, label);
  const candidatePath = filePathOf(candidate, label);
  await assertLocalWithin(basePath, candidatePath, label);
}

async function discardResponseBody(response) {
  try {
    if (response.body?.cancel) await response.body.cancel();
    else if (typeof response.arrayBuffer === "function") await response.arrayBuffer();
  } catch {
    // ignore cancellation/read failures while rejecting a response
  }
}

async function readResponseBytes(response, url) {
  const header = response.headers?.get?.("content-length");
  if (header) {
    const declared = Number(header);
    if (Number.isFinite(declared) && declared > MAX_DOWNLOAD) {
      await discardResponseBody(response);
      throw new RuntimeError("integrity", `${url}: body exceeds 64 MiB`);
    }
  }
  if (!response.body) {
    const bytes = Buffer.from(await response.arrayBuffer());
    if (bytes.length > MAX_DOWNLOAD) {
      throw new RuntimeError("integrity", `${url}: body exceeds 64 MiB`);
    }
    return bytes;
  }
  const reader = response.body.getReader();
  const accumulator = new ByteAccumulator(MAX_DOWNLOAD);
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      total += value.byteLength;
      if (total > MAX_DOWNLOAD) {
        try {
          await reader.cancel();
        } catch {
          // ignore cancellation failure while rejecting oversized input
        }
        throw new RuntimeError("integrity", `${url}: body exceeds 64 MiB`);
      }
      accumulator.append(value);
    }
  } finally {
    try {
      reader.releaseLock();
    } catch {
      // ignore
    }
  }
  return accumulator.toBuffer();
}

function isRedirectStatus(status) {
  return status === 301 || status === 302 || status === 303 || status === 307 || status === 308;
}

function downloadBudgetMs(config) {
  const raw = Number(config.downloadTimeoutMs);
  return Number.isFinite(raw) && raw > 0 ? Math.trunc(raw) : 30_000;
}

function downloadTimeoutError(url) {
  const error = new RuntimeError("network", `${url}: download timed out`);
  error.retryable = false;
  return error;
}

async function fetchWithRedirects(url, config, options = {}, deadline = Date.now() + downloadBudgetMs(config)) {
  let current = new URL(url);
  for (let hops = 0; ; hops++) {
    const remaining = deadline - Date.now();
    if (remaining <= 0) throw downloadTimeoutError(url);
    let response;
    try {
      response = await fetch(current.href, {
        signal: AbortSignal.timeout(remaining),
        headers: { accept: "*/*" },
        redirect: "manual",
      });
    } catch (error) {
      if (error?.name === "TimeoutError" || error?.name === "AbortError") {
        throw downloadTimeoutError(url);
      }
      throw error;
    }
    if (isRedirectStatus(response.status)) {
      const location = response.headers.get("location");
      await discardResponseBody(response);
      if (!location) {
        throw new RuntimeError("format", `${url}: HTTP ${response.status} redirect without Location`);
      }
      if (hops >= MAX_REDIRECTS) {
        throw new RuntimeError("format", `${url}: too many redirects`);
      }
      let next;
      try {
        next = new URL(location, current);
      } catch {
        throw new RuntimeError("format", `${url}: invalid redirect location`);
      }
      if (next.username || next.password) {
        throw new RuntimeError("format", `${url}: redirect URL must not contain credentials`);
      }
      if (!["http:", "https:"].includes(next.protocol)) {
        throw new RuntimeError("format", `${url}: unsupported redirect scheme`);
      }
      if (options.validateUrl) {
        options.validateUrl(next.href);
      } else if (next.origin !== current.origin) {
        throw new RuntimeError("format", `${url}: redirect must stay on the configured origin`);
      }
      current = next;
      continue;
    }
    if (!response.ok) {
      await discardResponseBody(response);
      const retryable = response.status === 429 || response.status >= 500;
      const error = new RuntimeError("network", `${url}: HTTP ${response.status}`);
      error.retryable = retryable;
      error.notFound = response.status === 404;
      throw error;
    }
    return { bytes: await readResponseBytes(response, url), url: current.href };
  }
}

const COALESCE_TTL_MS = 10_000;
const COALESCE_LOCK_STALE_MS = 30_000;
const COALESCE_LOCK_HEARTBEAT_MS = 5_000;
const COALESCE_WAIT_GRACE_MS = 5_000;

function coalescePaths(config, url) {
  const directory = path.join(config.dataDir, "runtime-coalesce");
  const key = sha256(Buffer.from(url, "utf8"));
  return {
    directory,
    file: path.join(directory, `${key}.json`),
    bytesFile: path.join(directory, `${key}.bin`),
    errorFile: path.join(directory, `${key}.error.json`),
    lock: path.join(directory, `${key}.lock`),
  };
}

async function pruneCoalesceDirectory(directory, now = Date.now()) {
  const names = await fs.readdir(directory).catch(() => []);
  const oldCutoff = now - COALESCE_TTL_MS * 6;
  for (const name of names) {
    const full = path.join(directory, name);
    const stat = await fs.stat(full).catch(() => null);
    if (!stat) continue;
    if (name.endsWith(".lock")) {
      if (stat.isDirectory() && now - stat.mtimeMs > COALESCE_LOCK_STALE_MS) {
        // Verify ownership token before deleting; never remove a lock that a
        // live owner replaced while this scan was in flight.
        await reclaimStaleCoalesceLock(full).catch(() => {});
      }
      continue;
    }
    const isTemp = name.includes(".tmp-") || name.includes(".stale-");
    if (isTemp) {
      if (stat.mtimeMs < oldCutoff) {
        await fs.rm(full, { recursive: true, force: true }).catch(() => {});
      }
      continue;
    }
    if ((name.endsWith(".json") || name.endsWith(".bin")) && stat.isFile() && stat.mtimeMs < oldCutoff) {
      await fs.rm(full, { force: true }).catch(() => {});
    }
  }
}

const COALESCE_OWNER_FILE = "owner";

async function readCoalesceLock(lockPath) {
  const stat = await fs.stat(lockPath).catch(() => null);
  if (!stat || !stat.isDirectory()) return null;
  let token = null;
  try {
    const raw = (await fs.readFile(path.join(lockPath, COALESCE_OWNER_FILE), "utf8")).trim();
    if (/^[0-9a-f]{32}$/.test(raw)) token = raw;
  } catch {
    // The owner may not have written its token yet (or crashed right after mkdir).
  }
  return { token, mtimeMs: stat.mtimeMs };
}

async function createCoalesceLock(lockPath) {
  await fs.mkdir(lockPath);
  const token = crypto.randomBytes(16).toString("hex");
  try {
    await fs.writeFile(path.join(lockPath, COALESCE_OWNER_FILE), token, { mode: 0o600 });
  } catch (error) {
    // Only remove our lock directory if it is still empty. Non-recursive rmdir
    // never touches an owner file (ours or a replacement owner's), and simply
    // fails with ENOTEMPTY if another actor wrote into/replaced the directory.
    await fs.rmdir(lockPath).catch(() => {});
    throw error;
  }
  return token;
}

async function releaseCoalesceLock(lockPath, token) {
  // Only the current token holder may release. Verify before and after
  // atomically moving the directory aside so an old owner whose lock was
  // reclaimed never deletes a replacement owner's lock.
  const current = await readCoalesceLock(lockPath);
  if (!current || current.token !== token) return;
  const aside = `${lockPath}.stale-release-${process.pid}-${crypto.randomBytes(4).toString("hex")}`;
  try {
    await fs.rename(lockPath, aside);
  } catch {
    return;
  }
  const claimed = await readCoalesceLock(aside);
  if (claimed && claimed.token === token) {
    await fs.rm(aside, { recursive: true, force: true }).catch(() => {});
    return;
  }
  // We moved a foreign replacement lock; restore it and never delete it.
  try {
    await fs.rename(aside, lockPath);
  } catch {
    // A newer lock already occupies the path; leave the foreign copy alone.
  }
}

async function reclaimStaleCoalesceLock(lockPath) {
  const before = await readCoalesceLock(lockPath);
  if (!before || Date.now() - before.mtimeMs <= COALESCE_LOCK_STALE_MS) return false;
  // Re-check immediately before the rename so a lock refreshed/replaced after
  // the first stat is not stolen.
  const current = await readCoalesceLock(lockPath);
  if (
    !current ||
    current.token !== before.token ||
    Date.now() - current.mtimeMs <= COALESCE_LOCK_STALE_MS
  ) {
    return false;
  }
  const stalePath = `${lockPath}.stale-${process.pid}-${crypto.randomBytes(4).toString("hex")}`;
  try {
    await fs.rename(lockPath, stalePath);
  } catch {
    return false;
  }
  const claimed = await readCoalesceLock(stalePath);
  if (!claimed || claimed.token !== before.token) {
    // The path was replaced with a fresh lock between the check and rename.
    // Put the foreign lock back instead of deleting it.
    try {
      await fs.rename(stalePath, lockPath);
    } catch {
      // Leave the foreign copy in place; never recursively delete it.
    }
    return false;
  }
  await fs.rm(stalePath, { recursive: true, force: true }).catch(() => {});
  return true;
}

async function readCoalescedFailure(config, url, lockMtimeMs = 0) {
  const paths = coalescePaths(config, url);
  try {
    const stat = await fs.stat(paths.errorFile);
    if (Date.now() - stat.mtimeMs > COALESCE_TTL_MS) return null;
    if (lockMtimeMs && stat.mtimeMs < lockMtimeMs) return null;
    const raw = JSON.parse(await fs.readFile(paths.errorFile, "utf8"));
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
    const error = new RuntimeError(
      typeof raw.code === "string" && raw.code ? raw.code : "network",
      typeof raw.message === "string" && raw.message ? raw.message : `${url}: download failed`
    );
    if (raw.retryable === true) error.retryable = true;
    else if (raw.retryable === false) error.retryable = false;
    if (raw.notFound === true) error.notFound = true;
    return error;
  } catch {
    return null;
  }
}

async function writeCoalescedFailure(config, url, error) {
  const paths = coalescePaths(config, url);
  const suffix = `${process.pid}-${Date.now()}-${crypto.randomBytes(4).toString("hex")}`;
  const temp = `${paths.errorFile}.tmp-${suffix}`;
  try {
    await fs.mkdir(paths.directory, { recursive: true });
    await fs.writeFile(
      temp,
      JSON.stringify({
        code: error instanceof RuntimeError ? error.code : "network",
        message: typeof error?.message === "string" ? error.message : "download failed",
        retryable: error?.retryable === true,
        notFound: error?.notFound === true,
      })
    );
    await fs.rename(temp, paths.errorFile);
  } catch {
    // Failure coalescing is best-effort; waiters still observe the missing lock.
  } finally {
    await fs.rm(temp, { force: true }).catch(() => {});
  }
}

async function readCoalescedDownload(config, url, options) {
  const paths = coalescePaths(config, url);
  try {
    const metaStat = await fs.stat(paths.file);
    if (Date.now() - metaStat.mtimeMs > COALESCE_TTL_MS) return null;
    const meta = JSON.parse(await fs.readFile(paths.file, "utf8"));
    if (!meta || typeof meta.finalUrl !== "string" || typeof meta.length !== "number") {
      return null;
    }
    if (options.validateUrl) {
      try {
        options.validateUrl(meta.finalUrl);
      } catch {
        return null;
      }
    }
    const bytes = await fs.readFile(paths.bytesFile);
    if (bytes.length !== meta.length) return null;
    const verified = verifyBytes(url, bytes, options);
    return { bytes: verified, url: meta.finalUrl };
  } catch {
    return null;
  }
}

async function writeCoalescedDownload(config, url, result) {
  const paths = coalescePaths(config, url);
  const suffix = `${process.pid}-${Date.now()}-${crypto.randomBytes(4).toString("hex")}`;
  const tempBytes = `${paths.bytesFile}.tmp-${suffix}`;
  const tempMeta = `${paths.file}.tmp-${suffix}`;
  try {
    await fs.mkdir(paths.directory, { recursive: true });
    await fs.writeFile(tempBytes, result.bytes);
    await fs.rename(tempBytes, paths.bytesFile);
    await fs.writeFile(
      tempMeta,
      JSON.stringify({ finalUrl: result.url, length: result.bytes.length })
    );
    await fs.rename(tempMeta, paths.file);
    // Keep the short-lived coalescing cache bounded across restarts.
    await pruneCoalesceDirectory(paths.directory);
  } catch {
    // Coalescing is a best-effort optimization; verified downloads still work.
  } finally {
    await fs.rm(tempBytes, { force: true }).catch(() => {});
    await fs.rm(tempMeta, { force: true }).catch(() => {});
  }
}

export function coalesceWaitBudgetMs(config) {
  // Non-owner waiters must outlast a healthy owner's lock stale horizon so they
  // do not fall back to duplicate direct downloads before stale reclamation.
  return Math.max(downloadBudgetMs(config), COALESCE_LOCK_STALE_MS) + COALESCE_WAIT_GRACE_MS;
}

async function downloadHttpCoalesced(url, config, options) {
  const paths = coalescePaths(config, url);
  await pruneCoalesceDirectory(paths.directory);
  const cached = await readCoalescedDownload(config, url, options);
  if (cached) return cached;
  let owner = false;
  let ownerToken = null;
  try {
    await fs.mkdir(paths.directory, { recursive: true });
    ownerToken = await createCoalesceLock(paths.lock);
    owner = true;
    await fs.rm(paths.errorFile, { force: true }).catch(() => {});
  } catch (error) {
    if (error?.code !== "EEXIST") {
      return downloadDirect(url, config, options);
    }
  }
  if (!owner) {
    const deadline = Date.now() + coalesceWaitBudgetMs(config);
    while (Date.now() < deadline) {
      const shared = await readCoalescedDownload(config, url, options);
      if (shared) return shared;
      let lockStat = await readCoalesceLock(paths.lock);
      const failure = await readCoalescedFailure(config, url, lockStat?.mtimeMs ?? 0);
      if (failure) throw failure;
      if (lockStat && Date.now() - lockStat.mtimeMs > COALESCE_LOCK_STALE_MS) {
        if (await reclaimStaleCoalesceLock(paths.lock)) {
          lockStat = null;
        } else {
          await new Promise((resolve) => setTimeout(resolve, 25));
          continue;
        }
      }
      if (!lockStat) {
        const again = await readCoalescedDownload(config, url, options);
        if (again) return again;
        try {
          ownerToken = await createCoalesceLock(paths.lock);
          owner = true;
          await fs.rm(paths.errorFile, { force: true }).catch(() => {});
          break;
        } catch (error) {
          if (error?.code !== "EEXIST") {
            return downloadDirect(url, config, options);
          }
        }
      }
      await new Promise((resolve) => setTimeout(resolve, 25));
    }
    if (!owner) return downloadDirect(url, config, options);
  }
  let heartbeatBusy = false;
  const heartbeat = setInterval(() => {
    if (heartbeatBusy) return;
    heartbeatBusy = true;
    readCoalesceLock(paths.lock)
      .then(async (state) => {
        if (!state || state.token !== ownerToken) {
          clearInterval(heartbeat);
          return;
        }
        const now = new Date();
        await fs.utimes(paths.lock, now, now).catch(() => {});
      })
      .finally(() => {
        heartbeatBusy = false;
      });
  }, COALESCE_LOCK_HEARTBEAT_MS);
  heartbeat.unref?.();
  try {
    const result = await downloadDirect(url, config, options);
    await writeCoalescedDownload(config, url, result);
    await fs.rm(paths.errorFile, { force: true }).catch(() => {});
    return result;
  } catch (error) {
    clearInterval(heartbeat);
    await writeCoalescedFailure(config, url, error);
    throw error;
  } finally {
    clearInterval(heartbeat);
    await releaseCoalesceLock(paths.lock, ownerToken);
  }
}

async function downloadDirect(url, config, options = {}) {
  const deadline = Date.now() + downloadBudgetMs(config);
  let lastError;
  for (let attempt = 1; attempt <= 3; attempt++) {
    try {
      const result = await fetchWithRedirects(url, config, options, deadline);
      return { bytes: verifyBytes(url, result.bytes, options), url: result.url };
    } catch (error) {
      lastError = error;
      if (
        error instanceof RuntimeError &&
        (error.code === "integrity" || error.code === "format" || error.retryable === false)
      ) {
        throw error;
      }
      if (attempt < 3) {
        const remaining = deadline - Date.now();
        if (remaining <= 0) break;
        await new Promise((resolve) => setTimeout(resolve, Math.min(500 * attempt, remaining)));
        if (Date.now() >= deadline) throw downloadTimeoutError(url);
      }
    }
  }
  throw lastError instanceof RuntimeError
    ? lastError
    : new RuntimeError("network", `${url}: ${lastError?.message || "download failed"}`);
}

async function downloadWithUrl(url, config, options = {}) {
  // Local bundles built by scripts/build-ournotes-engine.mjs use file:// URLs.
  // They still pass through the same size/SHA-256 verification as downloads.
  let parsed = parseUrl(url, url);
  if (options.validateUrl) {
    const validated = options.validateUrl(parsed.href);
    if (typeof validated === "string" && validated) parsed = parseUrl(validated, url);
  }
  if (parsed.protocol === "file:") {
    const filePath = filePathOf(parsed, url);
    if (options.validateLocalPath) await options.validateLocalPath(filePath);
    let stat;
    try {
      stat = await fs.stat(filePath);
    } catch (error) {
      const missing = new RuntimeError("network", `${url}: ${error?.message || "cannot read file"}`);
      missing.notFound = error?.code === "ENOENT";
      throw missing;
    }
    if (!stat.isFile()) {
      throw new RuntimeError("network", `${url}: not a regular file`);
    }
    if (stat.size > MAX_DOWNLOAD) {
      throw new RuntimeError("integrity", `${url}: body exceeds 64 MiB`);
    }
    if (options.expectBytes !== undefined && stat.size !== options.expectBytes) {
      throw new RuntimeError("integrity", `${url}: expected ${options.expectBytes} bytes, got ${stat.size}`);
    }
    let bytes;
    try {
      bytes = await fs.readFile(filePath);
    } catch (error) {
      const failure = new RuntimeError("network", `${url}: ${error?.message || "cannot read file"}`);
      failure.notFound = error?.code === "ENOENT";
      throw failure;
    }
    return { bytes: verifyBytes(url, bytes, options), url: parsed.href };
  }
  return downloadHttpCoalesced(parsed.href, config, options);
}

async function download(url, config, options = {}) {
  return (await downloadWithUrl(url, config, options)).bytes;
}

async function readJsonWithUrl(url, config, options = {}) {
  const result = await downloadWithUrl(url, config, options);
  try {
    return { value: JSON.parse(result.bytes.toString("utf8")), url: result.url };
  } catch {
    throw new RuntimeError("format", `${url}: invalid JSON`);
  }
}

async function readJson(url, config, options = {}) {
  return (await readJsonWithUrl(url, config, options)).value;
}

async function pruneOldCache(file) {
  const dir = path.dirname(file);
  const base = path.basename(file);
  const match = /^(.+)-[0-9a-f]{64}(\.[^.]+)$/i.exec(base);
  if (!match) return;
  const prefix = `${match[1]}-`;
  const ext = match[2];
  let names;
  try {
    names = await fs.readdir(dir);
  } catch {
    return;
  }
  const entries = [];
  for (const name of names) {
    if (name === base || !name.startsWith(prefix) || !name.endsWith(ext)) continue;
    const middle = name.slice(prefix.length, name.length - ext.length);
    if (!HEX64.test(middle)) continue;
    const full = path.join(dir, name);
    const stat = await fs.stat(full).catch(() => null);
    if (stat?.isFile()) entries.push({ full, mtimeMs: stat.mtimeMs });
  }
  entries.sort((a, b) => b.mtimeMs - a.mtimeMs);
  for (const entry of entries.slice(CACHE_KEEP - 1)) {
    await fs.rm(entry.full, { force: true }).catch(() => {});
  }
}

async function cachedFile(file, config, url, { bytes, sha256: hash, ...options }) {
  const pending = cacheInFlight.get(file);
  if (pending) return pending;
  const task = (async () => {
    try {
      const stat = await fs.stat(file);
      if (stat.size <= MAX_DOWNLOAD && stat.size === bytes && HEX64.test(String(hash))) {
        const existing = await fs.readFile(file);
        if (existing.length === bytes && sha256(existing) === hash.toLowerCase()) {
          log(config, "debug", "runtime cache hit", { file });
          return existing;
        }
      }
    } catch {
      // missing or unreadable: download below
    }
    const downloaded = await download(url, config, {
      ...options,
      expectBytes: bytes,
      expectSha256: hash,
    });
    // Cache persistence is a best-effort optimization: a read-only DATA_DIR,
    // ENOSPC or an unrenamable stale file must never fail a verified load.
    try {
      await fs.mkdir(path.dirname(file), { recursive: true });
      const temp = `${file}.tmp-${process.pid}-${crypto.randomBytes(8).toString("hex")}`;
      try {
        await fs.writeFile(temp, downloaded);
        try {
          await fs.rename(temp, file);
        } catch (error) {
          // Multiple worker threads can cache the same content concurrently.
          // On platforms where rename cannot replace an existing file, accept
          // the winner only when it has identical verified content.
          const winner = await fs.readFile(file).catch(() => null);
          const winnerMatches =
            winner && winner.length === bytes && sha256(winner) === hash.toLowerCase();
          if (!winnerMatches) {
            // The existing cache entry is corrupt or unreadable; replace it if
            // possible. The cache is only an optimization, so a verified
            // download still succeeds even when the file cannot be replaced.
            try {
              await fs.rm(file, { force: true });
              await fs.rename(temp, file);
            } catch (replaceError) {
              log(config, "warn", "runtime cache file could not be replaced", {
                file,
                error: replaceError?.message || String(replaceError),
              });
            }
          }
        }
      } finally {
        await fs.rm(temp, { force: true }).catch(() => {});
      }
      await pruneOldCache(file).catch(() => {});
      log(config, "info", "runtime cached", { file, bytes: downloaded.length });
    } catch (error) {
      log(config, "warn", "runtime cache write failed", {
        file,
        error: error?.message || String(error),
      });
    }
    return downloaded;
  })();
  cacheInFlight.set(file, task);
  try {
    return await task;
  } finally {
    if (cacheInFlight.get(file) === task) cacheInFlight.delete(file);
  }
}

function validateRuntimeDescriptor(url, descriptor) {
  if (!descriptor || typeof descriptor !== "object" || Array.isArray(descriptor)) {
    throw new RuntimeError("format", `${url}: runtime descriptor must be an object`);
  }
  for (const key of ["js", "wasm"]) {
    const entry = descriptor[key];
    if (!entry || typeof entry !== "object" || Array.isArray(entry) || typeof entry.url !== "string" || !entry.url) {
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
  let parsedDescriptor;
  try {
    parsedDescriptor = parseUrl(descriptorUrl, "runtime descriptor");
    if (
      parsedDescriptor.username ||
      parsedDescriptor.password ||
      !["http:", "https:", "file:"].includes(parsedDescriptor.protocol)
    ) {
      throw new Error("unsupported descriptor URL");
    }
  } catch {
    throw new RuntimeError("format", "runtime descriptor URL is invalid");
  }
  if (parsedDescriptor.protocol === "http:" && !isLoopbackHostname(parsedDescriptor.hostname)) {
    throw new RuntimeError("format", "runtime descriptor plain HTTP is only allowed on loopback");
  }
  const descriptorResult = await readJsonWithUrl(descriptorUrl, config);
  const descriptor = descriptorResult.value;
  const descriptorBaseUrl = descriptorResult.url;
  validateRuntimeDescriptor(descriptorUrl, descriptor);
  if (parsedDescriptor.href === DEFAULT_RUNTIME_DESCRIPTOR_URL) {
    const model = descriptor.model ?? {};
    if (model.commit !== OURNOTES_DECK_COMMIT || model.version !== OURNOTES_DECK_VERSION) {
      throw new RuntimeError(
        "integrity",
        "runtime descriptor model commit/version does not match the pinned ournotes-deck release"
      );
    }
  }
  const resolve = (entry, label) => {
    const absolute = resolveAgainst(descriptorBaseUrl, entry.url, label);
    return validateRuntimeEntryUrl(descriptorBaseUrl, absolute, label);
  };
  const jsUrl = resolve(descriptor.js, "js").href;
  const wasmUrl = resolve(descriptor.wasm, "wasm").href;
  const descriptorParsed = parseUrl(descriptorBaseUrl, "runtime descriptor");
  const localBaseDir =
    descriptorParsed.protocol === "file:"
      ? path.dirname(path.resolve(filePathOf(descriptorParsed, "runtime descriptor")))
      : null;
  const validateLocalPath = localBaseDir
    ? async (filePath) => assertLocalWithin(localBaseDir, filePath, "runtime entry")
    : undefined;
  const runtimeDir = path.join(config.dataDir, "runtime");
  const jsFile = path.join(runtimeDir, `solver-${descriptor.js.sha256}.mjs`);
  const wasmFile = path.join(runtimeDir, `ournotes-deck-${descriptor.wasm.sha256}.wasm`);
  const entryOptions = (label) => ({
    validateUrl: (href) => validateRuntimeEntryUrl(descriptorBaseUrl, href, label).href,
    validateLocalPath,
  });

  const [solverBytes, wasmBytes] = await Promise.all([
    cachedFile(jsFile, config, jsUrl, {
      bytes: descriptor.js.bytes,
      sha256: descriptor.js.sha256,
      ...entryOptions("js"),
    }),
    cachedFile(wasmFile, config, wasmUrl, {
      bytes: descriptor.wasm.bytes,
      sha256: descriptor.wasm.sha256,
      ...entryOptions("wasm"),
    }),
  ]);

  // Import the verified bytes directly from a data: URL so a later file
  // replacement cannot swap the code between integrity verification and
  // evaluation (the disk cache remains only a cache).
  const module = await import(
    `data:text/javascript;base64,${solverBytes.toString("base64")}#${descriptor.js.sha256}`
  );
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

function datasetRootUrl(rootUrl, label) {
  const raw = String(rootUrl ?? "");
  if (raw.includes("?") || raw.includes("#")) {
    throw new RuntimeError("format", `${label}: dataset root must not contain query or fragment`);
  }
  const parsed = parseUrl(raw, label);
  if (parsed.username || parsed.password) {
    throw new RuntimeError("format", `${label}: URL must not contain credentials`);
  }
  if (!["http:", "https:", "file:"].includes(parsed.protocol)) {
    throw new RuntimeError("format", `${label}: unsupported dataset root scheme`);
  }
  if (parsed.search || parsed.hash) {
    throw new RuntimeError("format", `${label}: dataset root must not contain query or fragment`);
  }
  if (!parsed.pathname.endsWith("/")) parsed.pathname = `${parsed.pathname}/`;
  return parsed.href;
}

function datasetOptions(rootUrl, label) {
  const parsedRoot = parseUrl(datasetRootUrl(rootUrl, label), label);
  const options = {
    validateUrl: (href) => resolveDatasetUrl(parsedRoot.href, href, label).href,
  };
  if (parsedRoot.protocol === "file:") {
    const rootPath = filePathOf(parsedRoot, label);
    options.validateLocalPath = async (filePath) => assertLocalWithin(rootPath, filePath, label);
  }
  return options;
}

async function resolveReplay(entry, baseUrl, config, rootUrl) {
  if (!entry || typeof entry !== "object" || Array.isArray(entry)) {
    throw new RuntimeError("format", `${baseUrl}: replay reference must be an object`);
  }
  if (typeof entry.manifestUrl !== "string" || !entry.manifestUrl) {
    throw new RuntimeError("format", `${baseUrl}: replay.manifestUrl is required`);
  }
  if (typeof entry.sha256 !== "string" || !HEX64.test(entry.sha256)) {
    throw new RuntimeError("format", `${baseUrl}: replay.sha256 must be a 64-character hex digest`);
  }
  const manifestLabel = `${baseUrl}: replay.manifestUrl`;
  const manifestUrl = resolveDatasetUrl(
    rootUrl,
    resolveAgainst(baseUrl, entry.manifestUrl, manifestLabel),
    manifestLabel
  ).href;
  await assertLocalUrlWithin(rootUrl, manifestUrl, manifestLabel);
  const manifestResult = await readJsonWithUrl(manifestUrl, config, {
    expectSha256: entry.sha256,
    ...datasetOptions(rootUrl, `${manifestUrl}: replay manifest`),
  });
  const manifest = manifestResult.value;
  const manifestBaseUrl = manifestResult.url;
  if (!manifest || typeof manifest !== "object" || Array.isArray(manifest)) {
    throw new RuntimeError("format", `${manifestUrl}: replay manifest must be an object`);
  }
  if (manifest.format !== "nnnotes.replay-manifest/1") {
    throw new RuntimeError("format", `${manifestUrl}: unexpected format ${manifest.format}`);
  }
  const deckData = manifest.deckData;
  if (
    !deckData ||
    typeof deckData !== "object" ||
    Array.isArray(deckData) ||
    typeof deckData.url !== "string" ||
    !deckData.url
  ) {
    throw new RuntimeError("format", `${manifestUrl}: no deckData entry`);
  }
  if (!Number.isSafeInteger(deckData.bytes) || deckData.bytes < 1) {
    throw new RuntimeError("format", `${manifestUrl}: deckData.bytes must be a positive integer`);
  }
  if (typeof deckData.sha256 !== "string" || !HEX64.test(deckData.sha256)) {
    throw new RuntimeError("format", `${manifestUrl}: deckData.sha256 must be a 64-character hex digest`);
  }
  const deckLabel = `${manifestUrl}: deckData.url`;
  const deckUrl = resolveDatasetUrl(
    rootUrl,
    resolveAgainst(manifestBaseUrl, deckData.url, deckLabel),
    deckLabel
  ).href;
  await assertLocalUrlWithin(rootUrl, deckUrl, deckLabel);
  return { manifestUrl: manifestBaseUrl, deckUrl, deckData };
}

export async function loadMusicMeta(line, config) {
  const base = config.musicData[line];
  if (!base) throw new RuntimeError("format", `unknown dataset line ${line}`);
  const rootUrl = datasetRootUrl(base, `${line}: music data`);
  const buildUrl = resolveAgainst(rootUrl, "build.json", `${line}: build.json`);
  const options = datasetOptions(rootUrl, `${line}: metadata`);
  let build = null;
  let buildPresent = false;
  let buildBaseUrl = buildUrl;
  try {
    const result = await readJsonWithUrl(buildUrl, config, options);
    build = result.value;
    buildBaseUrl = result.url;
    buildPresent = true;
  } catch (error) {
    // build.json is optional for metadata; only a missing manifest falls back.
    if (!isMissingResource(error)) throw error;
  }
  let file = "music-data.json";
  if (buildPresent) {
    if (!build || typeof build !== "object" || Array.isArray(build)) {
      throw new RuntimeError("format", `${buildUrl}: build manifest must be an object`);
    }
    if (build.file !== undefined) {
      if (typeof build.file !== "string" || !build.file.trim()) {
        throw new RuntimeError("format", `${buildUrl}: file must be a non-empty string`);
      }
      file = build.file;
    }
    if (build.sha256 !== undefined && (typeof build.sha256 !== "string" || !HEX64.test(build.sha256))) {
      throw new RuntimeError("format", `${buildUrl}: sha256 must be a 64-character hex digest`);
    }
    if (build.bytes !== undefined && (!Number.isSafeInteger(build.bytes) || build.bytes < 1)) {
      throw new RuntimeError("format", `${buildUrl}: bytes must be a positive integer`);
    }
    if (build.sha256 !== undefined && build.bytes === undefined) {
      throw new RuntimeError("format", `${buildUrl}: bytes is required with sha256`);
    }
    if (build.bytes !== undefined && build.sha256 === undefined) {
      throw new RuntimeError("format", `${buildUrl}: sha256 is required with bytes`);
    }
  }
  const url = resolveDatasetUrl(
    rootUrl,
    resolveAgainst(buildBaseUrl, file, `${buildUrl}: file`),
    `${buildUrl}: file`
  ).href;
  await assertLocalUrlWithin(rootUrl, url, `${buildUrl}: file`);
  const metaFile = build?.sha256
    ? path.join(config.dataDir, "meta", `${line}-${build.sha256}.json`)
    : null;
  const bytes = metaFile
    ? await cachedFile(metaFile, config, url, { bytes: build.bytes, sha256: build.sha256, ...options })
    : await download(url, config, options);
  let data;
  try {
    data = JSON.parse(bytes.toString("utf8"));
  } catch {
    throw new RuntimeError("format", `${url}: invalid JSON`);
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    throw new RuntimeError("format", `${url}: music metadata must be an object`);
  }
  const objectList = (value, field) => {
    if (value === undefined) return [];
    if (!Array.isArray(value)) {
      throw new RuntimeError("format", `${url}: ${field} must be an array`);
    }
    return value.map((entry) => {
      if (!entry || typeof entry !== "object" || Array.isArray(entry)) {
        throw new RuntimeError("format", `${url}: ${field} entries must be objects`);
      }
      return entry;
    });
  };
  const songs = objectList(data.songs, "songs");
  const characters = objectList(data.characters, "characters");
  const bands = objectList(data.bands, "bands");
  const meta = {
    songs: songs.map((song) => ({
      id: song.id,
      title: song.title ?? null,
      phonetic: song.phonetic ?? null,
      ruby: song.ruby ?? null,
      jacket: song.jacket ?? null,
      musicType: song.musicType ?? null,
      bandIds: song.bandIds ?? null,
    })),
    characters: characters.map((character) => ({
      id: character.id,
      bandId: character.bandId ?? null,
      name: character.name ?? null,
      shortName: character.shortName ?? null,
      color: character.mainColor ?? null,
    })),
    bands: bands.map((band) => ({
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
  const rootUrl = datasetRootUrl(base, `${line}: dataset`);
  const buildUrl = resolveAgainst(rootUrl, "build.json", `${line}: build.json`);
  const options = datasetOptions(rootUrl, `${line}: dataset`);
  let build = null;
  let buildPresent = false;
  let buildBaseUrl = buildUrl;
  try {
    const result = await readJsonWithUrl(buildUrl, config, options);
    build = result.value;
    buildBaseUrl = result.url;
    buildPresent = true;
  } catch (error) {
    if (!isMissingResource(error)) throw error;
    log(config, "warn", "build.json unavailable, falling back to music-data.json", {
      line,
      error: error.message,
    });
  }
  let source = null;
  if (buildPresent) {
    if (!build || typeof build !== "object" || Array.isArray(build)) {
      throw new RuntimeError("format", `${buildUrl}: build manifest must be an object`);
    }
    if (build.replay !== undefined) {
      source = await resolveReplay(build.replay, buildBaseUrl, config, rootUrl);
    }
  }
  if (!source) {
    const musicUrl = resolveAgainst(rootUrl, "music-data.json", `${line}: music-data.json`);
    const musicResult = await readJsonWithUrl(musicUrl, config, options);
    const music = musicResult.value;
    if (!music || typeof music !== "object" || Array.isArray(music)) {
      throw new RuntimeError("format", `${musicUrl}: music data must be an object`);
    }
    if (!music.replay) throw new RuntimeError("format", `${musicUrl}: no replay manifest`);
    source = await resolveReplay(music.replay, musicResult.url, config, rootUrl);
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
    ...options,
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
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    throw new RuntimeError("format", `${line}: deck data must be an object`);
  }
  if (data.format !== "nnnotes.deck-data/1") {
    throw new RuntimeError("format", `${line}: unexpected deck format ${data.format}`);
  }
  if (
    !data.master ||
    typeof data.master !== "object" ||
    Array.isArray(data.master) ||
    !Array.isArray(data.charts) ||
    data.charts.some((chart) => !chart || typeof chart !== "object" || Array.isArray(chart))
  ) {
    throw new RuntimeError("format", `${line}: deck data lacks master/charts`);
  }
  for (const [name, table] of Object.entries(data.master)) {
    if (
      !table ||
      typeof table !== "object" ||
      Array.isArray(table) ||
      !Array.isArray(table.columns) ||
      !table.columns.every((column) => typeof column === "string") ||
      !Array.isArray(table.rows) ||
      !table.rows.every((row) => Array.isArray(row))
    ) {
      throw new RuntimeError(
        "format",
        `${line}: master.${name} must have string columns and array rows`
      );
    }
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
