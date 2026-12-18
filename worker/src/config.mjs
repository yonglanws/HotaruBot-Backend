import path from "node:path";

function intEnv(name, fallback) {
  const raw = process.env[name];
  if (raw === undefined || raw === "") return fallback;
  const value = Number(raw);
  if (!Number.isInteger(value) || value < 0) {
    throw new Error(`${name} must be a non-negative integer`);
  }
  return value;
}

function addrEnv(name, fallback) {
  const raw = (process.env[name] ?? fallback).trim();
  if (!raw) return { host: "127.0.0.1", port: 8082 };
  if (raw.startsWith(":")) return { host: "0.0.0.0", port: Number(raw.slice(1)) };
  const index = raw.lastIndexOf(":");
  if (index < 0) return { host: "127.0.0.1", port: Number(raw) };
  const host = raw.slice(0, index).replace(/^\[|\]$/g, "") || "127.0.0.1";
  return { host, port: Number(raw.slice(index + 1)) };
}

const listen = addrEnv("LISTEN_ADDR", ":8082");
if (!Number.isInteger(listen.port) || listen.port <= 0 || listen.port > 65535) {
  throw new Error("LISTEN_ADDR must contain a valid port");
}

const datasetLines = [
  ...new Set(
    (process.env.WORKER_DATASETS || "intl,jp")
      .split(",")
      .map((line) => line.trim().toLowerCase())
      .filter(Boolean)
  ),
];
if (datasetLines.length === 0 || datasetLines.some((line) => !["intl", "jp"].includes(line))) {
  throw new Error("WORKER_DATASETS must be a comma-separated subset of intl,jp");
}

const requestTimeoutMs = intEnv("WORKER_REQUEST_TIMEOUT_MS", 30_000);
if (requestTimeoutMs <= 0) {
  throw new Error("WORKER_REQUEST_TIMEOUT_MS must be a positive integer");
}

export const config = {
  listen,
  dataDir: path.resolve(process.env.DATA_DIR || "data"),
  workerToken: process.env.WORKER_TOKEN || "",
  allowUnauthenticated: process.env.ALLOW_UNAUTHENTICATED === "1",
  // ournotes-deck runtime descriptor (model/js/wasm with bytes + sha256).
  // Local builds can use a file:// URL; see scripts/build-ournotes-engine.mjs.
  runtimeUrl:
    process.env.OURNOTES_DECK_RUNTIME_URL ||
    "https://bdon.moe/ournotes-deck-engine/runtime.json",
  musicData: {
    intl: process.env.MUSIC_DATA_INTL || "https://storage.bdon.moe/moenotes/music-data",
    jp: process.env.MUSIC_DATA_JP || "https://storage.bdon.moe/moenotes/jp/music-data",
  },
  datasets: datasetLines,
  concurrency: Math.max(1, Math.min(8, intEnv("WORKER_CONCURRENCY", 2))),
  maxQueue: Math.max(1, intEnv("WORKER_MAX_QUEUE", 32)),
  maxQueueBytes: Math.max(1, intEnv("WORKER_MAX_QUEUE_BYTES", 128 << 20)),
  maxBodyBytes: intEnv("WORKER_MAX_BODY_BYTES", 40 << 20),
  jobGraceMs: intEnv("WORKER_JOB_GRACE_MS", 15_000),
  downloadTimeoutMs: intEnv("WORKER_DOWNLOAD_TIMEOUT_MS", 30_000),
  initTimeoutMs: Math.max(1, intEnv("WORKER_INIT_TIMEOUT_MS", 120_000)),
  requestTimeoutMs,
  logLevel: (process.env.LOG_LEVEL || "info").toLowerCase(),
};
