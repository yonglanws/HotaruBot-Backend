import crypto from "node:crypto";
import http from "node:http";
import { config } from "./config.mjs";
import { Pool, PoolError } from "./pool.mjs";
import { loadMusicMeta } from "./runtime.mjs";

const AUTH_ERRORS = {
  invalid_region: 400,
  invalid_request: 400,
  unknown_event: 400,
  unknown_song: 400,
  unsupported_difficulty: 400,
  unknown_event_item: 400,
  unknown_challenge: 400,
  challenge_song_required: 400,
  dataset_unavailable: 503,
  unavailable: 503,
  busy: 429,
  timeout: 504,
  worker_failed: 502,
  engine_error: 502,
};

function log(level, message, fields = {}) {
  const order = { debug: 10, info: 20, warn: 30, error: 40 };
  if ((order[level] ?? 20) < (order[config.logLevel] ?? 20)) return;
  const line = JSON.stringify({ time: new Date().toISOString(), level, message, ...fields });
  if (level === "error") console.error(line);
  else console.log(line);
}

function writeJson(res, status, payload, requestId) {
  const body = Buffer.from(JSON.stringify(payload));
  res.writeHead(status, {
    "content-type": "application/json; charset=utf-8",
    "content-length": body.length,
    "x-request-id": requestId,
    "cache-control": "no-store",
  });
  res.end(body);
}

function writeError(res, status, code, message, requestId, field = null) {
  writeJson(res, status, { error: { code, message, ...(field ? { field } : {}) } }, requestId);
}

function authorized(req) {
  if (config.allowUnauthenticated) return true;
  if (!config.workerToken) return false;
  const header = req.headers.authorization ?? "";
  const prefix = "Bearer ";
  if (!header.startsWith(prefix)) return false;
  const provided = Buffer.from(header.slice(prefix.length));
  const expected = Buffer.from(config.workerToken);
  return provided.length === expected.length && crypto.timingSafeEqual(provided, expected);
}

async function readBody(req, limit) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > limit) {
      const error = new Error("request body too large");
      error.code = "too_large";
      throw error;
    }
    chunks.push(chunk);
  }
  return Buffer.concat(chunks);
}

const pool = new Pool({
  size: config.concurrency,
  jobGraceMs: config.jobGraceMs,
  maxQueue: config.maxQueue,
  maxQueueBytes: config.maxQueueBytes,
});

const meta = {};
const metaPromises = {};
for (const line of config.datasets) {
  metaPromises[line] = loadMusicMeta(line, config).then((value) => {
    meta[line] = value;
    return value;
  });
}
const metaPromise = Promise.allSettled(Object.values(metaPromises));

let shuttingDown = false;

function safeTimeLimit(payload) {
  const raw =
    payload && typeof payload === "object" && !Array.isArray(payload)
      ? payload.goal?.timeLimitMs
      : undefined;
  if (typeof raw === "number" && Number.isFinite(raw)) {
    return Math.min(120_000, Math.max(1_000, Math.trunc(raw)));
  }
  if (typeof raw === "string" && /^\d+$/.test(raw.trim())) {
    const parsed = Number(raw.trim());
    if (Number.isFinite(parsed)) return Math.min(120_000, Math.max(1_000, parsed));
  }
  return 20_000;
}

function enrichedCatalog(line) {
  const catalog = pool.catalog(line);
  if (!catalog) return null;
  const songs = new Map((meta[line]?.songs ?? []).map((song) => [song.id, song]));
  return {
    ...catalog,
    characters: meta[line]?.characters ?? [],
    bands: meta[line]?.bands ?? [],
    musics: catalog.musics.map((music) => {
      const song = songs.get(music.id);
      return {
        ...music,
        title: song?.title ?? null,
        phonetic: song?.phonetic ?? null,
        ruby: song?.ruby ?? null,
        jacket: song?.jacket ?? null,
        musicType: song?.musicType ?? null,
        bandIds: song?.bandIds ?? null,
      };
    }),
  };
}

const server = http.createServer(async (req, res) => {
  const requestId = crypto.randomUUID();
  const started = Date.now();
  let path = "";
  let status = 500;

  try {
    let url;
    try {
      url = new URL(req.url ?? "/", "http://localhost");
    } catch {
      status = 400;
      writeError(res, status, "invalid_request", "invalid request target", requestId);
      return;
    }
    path = url.pathname;
    if (shuttingDown) {
      status = 503;
      writeError(res, status, "unavailable", "worker is shutting down", requestId);
      return;
    }
    if (path === "/healthz" && req.method === "GET") {
      const state = pool.status();
      status = state.ready > 0 ? 200 : 503;
      writeJson(res, status, { ok: state.ready > 0, workers: state.ready }, requestId);
      return;
    }

    if (!authorized(req)) {
      status = 401;
      writeError(res, status, "unauthorized", "missing or invalid worker token", requestId);
      return;
    }

    if (path === "/v1/status" && req.method === "GET") {
      status = 200;
      writeJson(
        res,
        status,
        {
          ok: pool.status().ready > 0,
          concurrency: config.concurrency,
          queue: config.maxQueue,
          runtime: config.runtimeUrl,
          meta: Object.keys(meta),
          memory: process.memoryUsage(),
          ...pool.status(),
        },
        requestId
      );
      return;
    }

    const catalogMatch = /^\/v1\/catalog\/([a-z]+)$/.exec(path);
    if (catalogMatch && req.method === "GET") {
      const line = catalogMatch[1];
      if (!config.datasets.includes(line)) {
        status = 404;
        writeError(res, status, "dataset_unavailable", `dataset ${line} is not configured`, requestId);
        return;
      }
      const pendingMeta = metaPromises[line];
      if (pendingMeta) await pendingMeta.catch(() => {});
      const catalog = enrichedCatalog(line);
      if (!catalog) {
        status = 503;
        writeError(res, status, "dataset_unavailable", `dataset ${line} is not loaded yet`, requestId);
        return;
      }
      status = 200;
      writeJson(res, status, catalog, requestId);
      return;
    }

    if (path === "/v1/recommend" && req.method === "POST") {
      const declaredLength = Number(req.headers["content-length"]);
      if (Number.isFinite(declaredLength) && declaredLength > config.maxBodyBytes) {
        status = 413;
        writeError(res, status, "invalid_request", "cannot read JSON body: request body too large", requestId);
        return;
      }
      let payload;
      let bodyLength = 0;
      try {
        const body = await readBody(req, config.maxBodyBytes);
        bodyLength = body.length;
        payload = JSON.parse(body.toString("utf8"));
      } catch (error) {
        status = error.code === "too_large" ? 413 : 400;
        writeError(res, status, "invalid_request", `cannot read JSON body: ${error.message}`, requestId);
        return;
      }
      const timeLimitMs = safeTimeLimit(payload);
      const controller = new AbortController();
      const socket = req.socket;
      // IncomingMessage can close after a normal upload. Watch the response, or
      // the socket if a preceding pipelined response still owns it.
      const closeTarget = res.socket ? res : socket;
      const onClose = () => controller.abort();
      const disconnected = () => controller.signal.aborted || res.destroyed || socket.destroyed;
      closeTarget.once("close", onClose);
      try {
        if (disconnected()) onClose();
        const result = await pool.submit(payload, timeLimitMs, controller.signal, bodyLength);
        status = disconnected() ? 499 : 200;
        if (status === 200) writeJson(res, status, result, requestId);
      } catch (error) {
        if (!disconnected()) throw error;
        status = 499; // For access logs only; the client is gone.
      } finally {
        closeTarget.off("close", onClose);
      }
      return;
    }

    status = 404;
    writeError(res, status, "not_found", "route not found", requestId);
  } catch (error) {
    if (error instanceof PoolError) {
      status = AUTH_ERRORS[error.code] ?? 500;
      writeError(res, status, error.code, error.message, requestId, error.field ?? null);
    } else {
      status = 500;
      log("error", "request failed", { requestId, error: error?.stack || String(error) });
      writeError(res, status, "internal_error", "internal error", requestId);
    }
  } finally {
    log(status >= 500 ? "warn" : "info", "http", {
      requestId,
      method: req.method,
      path,
      status,
      ms: Date.now() - started,
    });
  }
});

server.on("close", () => {
  void pool.close();
});

server.on("clientError", (_error, socket) => {
  if (socket.writable) {
    socket.end("HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n");
  }
});

await new Promise((resolve, reject) => {
  server.once("error", reject);
  server.listen(config.listen.port, config.listen.host, resolve);
});
log("info", "ournotes-deck worker listening", {
  address: `${config.listen.host}:${config.listen.port}`,
  concurrency: config.concurrency,
  dataDir: config.dataDir,
});

try {
  await pool.readyPromise;
  log("info", "worker pool ready", pool.status());
} catch (error) {
  log("error", "worker pool failed to start", { error: error.message });
}

metaPromise.then((results) => {
  const failed = results.filter((result) => result.status === "rejected");
  if (failed.length) {
    log("warn", "some music metadata failed to load", {
      errors: failed.map((result) => result.reason?.message ?? String(result.reason)),
    });
  }
  log("info", "music metadata ready", { lines: Object.keys(meta) });
});

async function shutdown(signal) {
  if (shuttingDown) return;
  shuttingDown = true;
  log("info", "shutting down", { signal });
  const serverClosed = new Promise((resolve) => server.close(() => resolve()));
  server.closeIdleConnections?.();
  await pool.close();
  server.closeIdleConnections?.();
  const forceTimer = setTimeout(() => server.closeAllConnections?.(), 2000);
  forceTimer.unref?.();
  await serverClosed;
  clearTimeout(forceTimer);
  process.exit(0);
}
process.on("SIGINT", () => shutdown("SIGINT"));
process.on("SIGTERM", () => shutdown("SIGTERM"));
