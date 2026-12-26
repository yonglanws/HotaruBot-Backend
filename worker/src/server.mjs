import crypto from "node:crypto";
import http from "node:http";
import { config } from "./config.mjs";
import { ByteAccumulator } from "./bytes.mjs";
import { Pool, PoolError } from "./pool.mjs";
import { loadMusicMeta } from "./runtime.mjs";

const MAX_RESPONSE_BYTES = 8 << 20;
const RESPONSE_TOO_LARGE_BODY = Buffer.from(
  JSON.stringify({ error: { code: "response_too_large", message: "response exceeds size limit" } })
);
const INTERNAL_RESPONSE_BODY = Buffer.from(
  JSON.stringify({ error: { code: "internal_error", message: "internal error" } })
);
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

function writeJsonBody(res, status, body, requestId, headers = {}) {
  res.writeHead(status, {
    "content-type": "application/json; charset=utf-8",
    "content-length": body.length,
    "x-request-id": requestId,
    "cache-control": "no-store",
    "x-content-type-options": "nosniff",
    ...headers,
  });
  res.end(body);
}

function boundedText(value, limit) {
  const text = typeof value === "string" ? value : String(value ?? "");
  return text.length > limit ? `${text.slice(0, limit)}...` : text;
}

function stripUrlQueryAndHash(value) {
  const text = typeof value === "string" ? value : "";
  const q = text.indexOf("?");
  const h = text.indexOf("#");
  let end = text.length;
  if (q >= 0) end = Math.min(end, q);
  if (h >= 0) end = Math.min(end, h);
  return text.slice(0, end);
}

function writeJson(res, status, payload, requestId, headers = {}) {
  let body;
  try {
    body = Buffer.from(JSON.stringify(payload));
  } catch {
    writeJsonBody(res, 500, INTERNAL_RESPONSE_BODY, requestId);
    return;
  }
  if (body.length > MAX_RESPONSE_BYTES) {
    writeJsonBody(res, 502, RESPONSE_TOO_LARGE_BODY, requestId);
    return;
  }
  writeJsonBody(res, status, body, requestId, headers);
}

function writeError(res, status, code, message, requestId, field = null, headers = {}) {
  writeJson(
    res,
    status,
    {
      error: {
        code: boundedText(code, 64),
        message: boundedText(message, 512),
        ...(field ? { field: boundedText(field, 128) } : {}),
      },
    },
    requestId,
    headers
  );
}

function drainRequest(req) {
  // Keep a sink listener so an aborted client during drain cannot surface as
  // an unhandled request error; data is simply discarded.
  req.on("error", () => {});
  req.resume();
}

function requestHasBody(req) {
  const transferEncoding = req.headers["transfer-encoding"];
  if (typeof transferEncoding === "string" && transferEncoding.trim() !== "") return true;
  const declared = req.headers["content-length"];
  if (typeof declared !== "string" || declared.trim() === "") return false;
  const value = Number(declared);
  return Number.isFinite(value) && value > 0;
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

function readBody(req, limit, onChunk, timeoutMs = config.requestTimeoutMs) {
  if (req.readableEnded) return Promise.resolve(Buffer.alloc(0));
  return new Promise((resolve, reject) => {
    const accumulator = new ByteAccumulator(limit);
    let size = 0;
    let settled = false;
    let timer = null;
    const cleanup = () => {
      if (timer) {
        clearTimeout(timer);
        timer = null;
      }
      req.off("data", onData);
      req.off("end", onEnd);
      req.off("error", onError);
      req.off("aborted", onAborted);
      req.off("close", onClose);
    };
    const finish = (error) => {
      if (settled) return;
      settled = true;
      cleanup();
      if (error) {
        req.on("error", () => {});
        reject(error);
      } else {
        resolve(accumulator.toBuffer());
      }
    };
    const discardRest = () => {
      // Keep the socket alive long enough to deliver a clean 413/408/429
      // instead of letting the async iterator destroy it while unwinding.
      drainRequest(req);
    };
    const onData = (chunk) => {
      if (settled) return;
      const nextSize = size + chunk.length;
      if (nextSize > limit) {
        const error = new Error("request body too large");
        error.code = "too_large";
        finish(error);
        discardRest();
        return;
      }
      if (onChunk) {
        try {
          onChunk(nextSize);
        } catch (error) {
          finish(error);
          discardRest();
          return;
        }
      }
      try {
        accumulator.append(chunk);
      } catch (error) {
        finish(error);
        discardRest();
        return;
      }
      size = nextSize;
    };
    const onEnd = () => finish();
    const onError = (error) => finish(error);
    const onAborted = () => {
      const error = new Error("request aborted");
      error.code = "aborted";
      finish(error);
    };
    const onClose = () => {
      if (!settled) onAborted();
    };
    req.on("data", onData);
    req.once("end", onEnd);
    req.once("error", onError);
    req.once("aborted", onAborted);
    req.once("close", onClose);
    const timeout = Number(timeoutMs);
    if (Number.isFinite(timeout) && timeout > 0) {
      timer = setTimeout(() => {
        if (settled) return;
        const error = new Error("request body timed out");
        error.code = "timeout";
        finish(error);
        discardRest();
      }, Math.trunc(timeout));
      timer.unref?.();
    }
  });
}

const pool = new Pool({
  size: config.concurrency,
  jobGraceMs: config.jobGraceMs,
  maxQueue: config.maxQueue,
  maxQueueBytes: config.maxQueueBytes,
  initTimeoutMs: config.initTimeoutMs,
  workerMaxOldGenerationSizeMb: config.workerMaxOldGenerationSizeMb,
});

const META_RETRY_DEFAULT_MS = 30_000;
const HEAP_ACCOUNTING_THRESHOLD_BYTES = 4 << 20;
const POST_PARSE_HEAP_THRESHOLD_BYTES = 256 << 10;
const JSON_STRUCTURAL_HEAP_BYTES = 64;
const MAX_JSON_STRUCTURAL_TOKENS = 4_000_000;
const MAX_JSON_DEPTH = 128;

function accountedBodyBytes(size) {
  return size > HEAP_ACCOUNTING_THRESHOLD_BYTES ? size * 2 : size;
}

// Cheap structural token count (outside strings) gives a conservative parsed
// heap estimate for dense JSON such as [0,0,...] or wide objects with many ':'
// separators before JSON.parse runs.
function jsonHeapEstimate(body) {
  if (body.length <= POST_PARSE_HEAP_THRESHOLD_BYTES) return 0;
  let structural = 0;
  let inString = false;
  let escaped = false;
  for (let i = 0; i < body.length; i++) {
    const byte = body[i];
    if (inString) {
      if (escaped) escaped = false;
      else if (byte === 0x5c) escaped = true;
      else if (byte === 0x22) inString = false;
      continue;
    }
    if (byte === 0x22) {
      inString = true;
      continue;
    }
    if (byte === 0x7b || byte === 0x5b || byte === 0x2c || byte === 0x3a) {
      structural++;
      if (structural > MAX_JSON_STRUCTURAL_TOKENS) {
        const error = new Error("request body JSON is too complex");
        error.code = "too_large";
        throw error;
      }
    }
  }
  return structural * JSON_STRUCTURAL_HEAP_BYTES;
}

// V8 JSON.parse is iterative and accepts far deeper nesting than the structured
// clone serializer used by postMessage (~2k levels throws RangeError). Bound
// nesting outside strings before parse/postMessage ever sees the payload.
function jsonExceedsDepthLimit(body, maxDepth = MAX_JSON_DEPTH) {
  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let i = 0; i < body.length; i++) {
    const byte = body[i];
    if (inString) {
      if (escaped) escaped = false;
      else if (byte === 0x5c) escaped = true;
      else if (byte === 0x22) inString = false;
      continue;
    }
    if (byte === 0x22) {
      inString = true;
      continue;
    }
    if (byte === 0x7b || byte === 0x5b) {
      depth++;
      if (depth > maxDepth) return true;
    } else if (byte === 0x7d || byte === 0x5d) {
      if (depth > 0) depth--;
    }
  }
  return false;
}

// PoolError messages from worker crashes/load failures can embed host file
// paths, queries or WASM panics; only parameter-validation codes carry static,
// user-facing adapter messages.
const PARAMETER_ERROR_CODES = new Set([
  "invalid_request",
  "invalid_region",
  "unknown_event",
  "unknown_song",
  "unsupported_difficulty",
  "unknown_event_item",
  "unknown_challenge",
  "challenge_song_required",
]);
const POOL_ERROR_MESSAGES = {
  dataset_unavailable: "requested dataset is unavailable",
  worker_failed: "deck worker failed",
  engine_error: "deck engine error",
  unavailable: "worker pool is unavailable",
  busy: "worker queue is full",
  timeout: "deck search timed out",
};

function safePoolErrorMessage(code, message) {
  if (PARAMETER_ERROR_CODES.has(code)) return message;
  return POOL_ERROR_MESSAGES[code] ?? "request failed";
}

const meta = {};
const metaPromises = {};
const metaFailed = new Map();
function startMusicMeta(line) {
  let promise;
  promise = loadMusicMeta(line, config).then(
    (value) => {
      meta[line] = value;
      metaFailed.delete(line);
      return value;
    },
    (error) => {
      // Clear the rejected one-shot promise so /v1/catalog/:line can retry
      // after a cooldown instead of degrading permanently or hammering upstream.
      if (metaPromises[line] === promise) delete metaPromises[line];
      metaFailed.set(line, Date.now() + (config.metaRetryCooldownMs ?? META_RETRY_DEFAULT_MS));
      throw error;
    }
  );
  metaPromises[line] = promise;
  return promise;
}
for (const line of config.datasets) startMusicMeta(line);
const metaPromise = Promise.allSettled(Object.values(metaPromises));

let shuttingDown = false;

function safeTimeLimit(payload) {
  const raw =
    payload && typeof payload === "object" && !Array.isArray(payload)
      ? payload.goal?.timeLimitMs
      : undefined;
  if (typeof raw === "number" && Number.isFinite(raw)) {
    return Math.min(10_000, Math.max(1_000, Math.trunc(raw)));
  }
  if (typeof raw === "string" && /^\d+$/.test(raw.trim())) {
    const parsed = Number(raw.trim());
    if (Number.isFinite(parsed)) return Math.min(10_000, Math.max(1_000, parsed));
  }
  return 10_000;
}

function enrichedCatalog(line) {
  const catalog = pool.catalog(line);
  if (!catalog) return null;
  const songs = new Map((meta[line]?.songs ?? []).map((song) => [song.id, song]));
  return {
    ...catalog,
    metadataReady: Boolean(meta[line]),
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
        musicType: song?.musicType ?? music.musicType ?? null,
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
    if (!(path === "/v1/recommend" && req.method === "POST") && requestHasBody(req)) {
      status = 413;
      drainRequest(req);
      writeError(
        res,
        status,
        "invalid_request",
        "request body is not accepted for this route",
        requestId,
        null,
        { connection: "close" }
      );
      res.once("finish", () => req.destroy());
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
          runtime: stripUrlQueryAndHash(config.runtimeUrl),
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
      let pendingMeta = metaPromises[line];
      const retryAt = metaFailed.get(line);
      if (!pendingMeta && retryAt !== undefined && Date.now() >= retryAt && !meta[line]) {
        // Metadata failed earlier and the failed promise was cleared; retry
        // after the per-line cooldown. Concurrent catalog requests share it.
        pendingMeta = startMusicMeta(line);
      }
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
      const contentType = req.headers["content-type"];
      if (
        typeof contentType === "string" &&
        contentType.trim() !== "" &&
        contentType.split(";")[0].trim().toLowerCase() !== "application/json"
      ) {
        status = 400;
        drainRequest(req);
        writeError(
          res,
          status,
          "invalid_request",
          "cannot read JSON body: content-type must be application/json",
          requestId
        );
        return;
      }
      const declaredHeader = req.headers["content-length"];
      const declaredLength = Number(declaredHeader);
      const hasDeclaredLength =
        typeof declaredHeader === "string" &&
        declaredHeader.trim() !== "" &&
        Number.isFinite(declaredLength) &&
        declaredLength >= 0;
      if (hasDeclaredLength && declaredLength > config.maxBodyBytes) {
        status = 413;
        drainRequest(req);
        writeError(
          res,
          status,
          "invalid_request",
          "cannot read JSON body: request body too large",
          requestId,
          null,
          { connection: "close" }
        );
        return;
      }
      let reservation = null;
      try {
        const declaredSize = hasDeclaredLength
          ? accountedBodyBytes(Math.min(Math.trunc(declaredLength), config.maxBodyBytes))
          : 0;
        try {
          reservation = pool.reserve(declaredSize);
        } catch (error) {
          if (error instanceof PoolError) {
            drainRequest(req);
            status = AUTH_ERRORS[error.code] ?? 500;
            writeError(
              res,
              status,
              error.code,
              safePoolErrorMessage(error.code, error.message),
              requestId,
              error.field ?? null,
              { connection: "close" }
            );
            return;
          }
          throw error;
        }
        let body;
        try {
          body = await readBody(req, config.maxBodyBytes, (size) => {
            const accounted = accountedBodyBytes(size);
            if (accounted > reservation.sizeBytes) reservation.resize(accounted);
          });
        } catch (error) {
          if (res.destroyed || req.destroyed) {
            status = 499;
            return;
          }
          drainRequest(req);
          if (error instanceof PoolError) {
            status = AUTH_ERRORS[error.code] ?? 500;
            writeError(
              res,
              status,
              error.code,
              safePoolErrorMessage(error.code, error.message),
              requestId,
              error.field ?? null,
              { connection: "close" }
            );
            return;
          }
          if (error?.code === "aborted") {
            status = 499;
            return;
          }
          if (error?.code === "timeout") {
            status = 408;
            writeError(
              res,
              status,
              "request_timeout",
              "cannot read JSON body: request timed out",
              requestId,
              null,
              { connection: "close" }
            );
            return;
          }
          status = error?.code === "too_large" ? 413 : 400;
          const message =
            status === 413
              ? "cannot read JSON body: request body too large"
              : "cannot read JSON body: invalid request body";
          writeError(
            res,
            status,
            "invalid_request",
            message,
            requestId,
            null,
            status === 413 ? { connection: "close" } : undefined
          );
          return;
        }
        const bodyLength = body.length;
        if (jsonExceedsDepthLimit(body)) {
          body = null;
          status = 400;
          writeError(
            res,
            status,
            "invalid_request",
            "cannot read JSON body: JSON nesting is too deep",
            requestId
          );
          return;
        }
        let jsonHeapBytes = 0;
        try {
          jsonHeapBytes = jsonHeapEstimate(body);
        } catch (error) {
          status = 413;
          writeError(
            res,
            status,
            "invalid_request",
            "cannot read JSON body: request body is too complex",
            requestId,
            null,
            { connection: "close" }
          );
          return;
        }
        const accountedLength = Math.max(
          accountedBodyBytes(bodyLength),
          bodyLength > POST_PARSE_HEAP_THRESHOLD_BYTES ? bodyLength * 2 : bodyLength,
          jsonHeapBytes
        );
        if (accountedLength !== reservation.sizeBytes) {
          try {
            reservation.resize(accountedLength);
          } catch (error) {
            if (error instanceof PoolError) {
              status = AUTH_ERRORS[error.code] ?? 500;
              writeError(
                res,
                status,
                error.code,
                safePoolErrorMessage(error.code, error.message),
                requestId,
                error.field ?? null,
                { connection: "close" }
              );
              return;
            }
            throw error;
          }
        }
        let payload;
        try {
          payload = JSON.parse(body.toString("utf8"));
        } catch {
          status = 400;
          writeError(res, status, "invalid_request", "cannot read JSON body: invalid JSON", requestId);
          return;
        } finally {
          // Release the raw upload buffer as soon as the parsed object exists;
          // JSON.parse has already copied the fields it needs.
          body = null;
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
          const submitted = pool.submit(
            payload,
            timeLimitMs,
            controller.signal,
            accountedLength,
            reservation
          );
          // pool.submit keeps its own reference to payload while queued; the
          // request handler does not need to keep a second one alive.
          payload = null;
          const result = await submitted;
          reservation = null;
          status = disconnected() ? 499 : 200;
          if (status === 200) {
            const responseBody = Buffer.from(JSON.stringify(result));
            if (responseBody.length > MAX_RESPONSE_BYTES) {
              status = 502;
              writeError(
                res,
                status,
                "engine_error",
                "worker result exceeds size limit",
                requestId
              );
            } else {
              writeJsonBody(res, status, responseBody, requestId);
            }
          }
        } catch (error) {
          if (!disconnected()) throw error;
          status = 499; // For access logs only; the client is gone.
        } finally {
          closeTarget.off("close", onClose);
        }
      } finally {
        reservation?.release();
      }
      return;
    }

    const knownAllow = path === "/healthz" || path === "/v1/status" || catalogMatch
      ? "GET"
      : path === "/v1/recommend"
        ? "POST"
        : "";
    if (knownAllow) {
      status = 405;
      writeError(res, status, "method_not_allowed", "method not allowed", requestId, null, { Allow: knownAllow });
      return;
    }

    status = 404;
    writeError(res, status, "not_found", "route not found", requestId);
  } catch (error) {
    if (res.destroyed) {
      status = 499;
    } else if (error instanceof PoolError) {
      status = AUTH_ERRORS[error.code] ?? 500;
      writeError(
        res,
        status,
        error.code,
        safePoolErrorMessage(error.code, error.message),
        requestId,
        error.field ?? null
      );
    } else {
      status = 500;
      log("error", "request failed", { requestId, error: error?.stack || String(error) });
      writeError(res, status, "internal_error", "internal error", requestId);
    }
  } finally {
    const loggedStatus = res.headersSent ? res.statusCode : status;
    log(loggedStatus >= 500 ? "warn" : "info", "http", {
      requestId,
      method: req.method,
      path,
      status: loggedStatus,
      ms: Date.now() - started,
    });
  }
});

server.on("close", () => {
  void pool.close();
});

server.requestTimeout = config.requestTimeoutMs + 5_000;
server.headersTimeout = Math.min(60_000, config.requestTimeoutMs);

server.on("clientError", (_error, socket) => {
  if (socket.writable && !socket.writableEnded) {
    socket.end("HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n");
    socket.destroySoon?.();
  }
});

// Register signal handlers before waiting on worker startup so a slow or
// stuck pool initialization can still be shut down gracefully.
process.on("SIGINT", () => void shutdown("SIGINT"));
process.on("SIGTERM", () => void shutdown("SIGTERM"));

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
  // The pool retries initial slot failures in the background. Wait for either a
  // recovered serving slot or retry exhaustion; an unrecoverable worker must
  // exit non-zero so the container/orchestrator restarts it instead of staying
  // alive and permanently unhealthy on /healthz.
  const outcome = await pool.startupOutcome();
  if (outcome.ok) {
    log("info", "worker pool recovered during startup retries", pool.status());
  } else if (!shuttingDown) {
    log("error", "worker pool could not start after retries", {
      error: outcome.error.message,
    });
    await shutdown("startup_failure", 1);
  }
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

async function shutdown(signal, exitCode = 0) {
  if (shuttingDown) {
    log("warn", "received second signal, forcing exit", { signal });
    server.closeAllConnections?.();
    process.exit(1);
  }
  shuttingDown = true;
  log("info", "shutting down", { signal });
  const serverClosed = new Promise((resolve) => {
    if (!server.listening) {
      resolve();
      return;
    }
    server.close(() => resolve());
  });
  server.closeIdleConnections?.();
  // Arm the hard deadline before awaiting pool.close() so a stuck worker
  // termination cannot keep the process alive indefinitely.
  const forceTimer = setTimeout(() => {
    log("warn", "shutdown deadline reached, forcing exit", { signal });
    server.closeAllConnections?.();
    process.exit(1);
  }, 2000);
  await Promise.allSettled([pool.close(), serverClosed]);
  clearTimeout(forceTimer);
  server.closeIdleConnections?.();
  process.exit(exitCode);
}
