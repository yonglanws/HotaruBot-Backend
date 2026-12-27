import path from "node:path";

function intEnv(name, fallback, { min = 0, max = Number.MAX_SAFE_INTEGER } = {}) {
  const raw = process.env[name];
  if (raw === undefined || raw === "") return fallback;
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) {
    throw new Error(`${name} must be an integer between ${min} and ${max}`);
  }
  const value = Number(trimmed);
  if (!Number.isSafeInteger(value) || value < min || value > max) {
    throw new Error(`${name} must be an integer between ${min} and ${max}`);
  }
  return value;
}

function parseListenPort(raw) {
  const value = String(raw ?? "").trim();
  if (!/^\d+$/.test(value)) {
    throw new Error("LISTEN_ADDR must contain a valid port");
  }
  const port = Number(value);
  if (!Number.isInteger(port) || port <= 0 || port > 65535) {
    throw new Error("LISTEN_ADDR must contain a valid port");
  }
  return port;
}

function addrEnv(name, fallback) {
  const raw = (process.env[name]?.trim() || String(fallback ?? "").trim()).trim();
  if (!raw) {
    return { host: "127.0.0.1", port: parseListenPort("8082") };
  }
  if (raw.startsWith(":")) return { host: "0.0.0.0", port: parseListenPort(raw.slice(1)) };
  const index = raw.lastIndexOf(":");
  if (index < 0) return { host: "127.0.0.1", port: parseListenPort(raw) };
  const host = raw.slice(0, index).replace(/^\[|\]$/g, "") || "127.0.0.1";
  return { host, port: parseListenPort(raw.slice(index + 1)) };
}

const listen = addrEnv("LISTEN_ADDR", ":8082");
if (!Number.isInteger(listen.port) || listen.port <= 0 || listen.port > 65535) {
  throw new Error("LISTEN_ADDR must contain a valid port");
}

const datasetLines = [
  ...new Set(
    (process.env.WORKER_DATASETS || process.env.HANEOKA_WORKER_DATASETS || "intl,jp")
      .split(",")
      .map((line) => line.trim().toLowerCase())
      .filter(Boolean)
  ),
];
if (datasetLines.length === 0 || datasetLines.some((line) => !["intl", "jp"].includes(line))) {
  throw new Error("WORKER_DATASETS must be a comma-separated subset of intl,jp");
}

function isPlaceholderSecret(value) {
  const lower = String(value ?? "").trim().toLowerCase();
  if (!lower) return false;
  for (const marker of [
    "change-me",
    "changeme",
    "replace-me",
    "replace_me",
    "placeholder",
    "your-secret",
    "your-api-key",
    "your-token",
  ]) {
    if (lower.includes(marker)) return true;
  }
  if (lower.startsWith("sm_live_")) {
    const rest = lower.slice("sm_live_".length);
    return rest.length > 0 && /^x+$/.test(rest);
  }
  return false;
}

const requestTimeoutMs = intEnv("WORKER_REQUEST_TIMEOUT_MS", 30_000, {
  min: 1,
  max: 600_000,
});
const workerToken = process.env.WORKER_TOKEN || "";
if (workerToken && isPlaceholderSecret(workerToken)) {
  throw new Error("WORKER_TOKEN still contains a placeholder value; replace it before starting");
}

export const config = {
  listen,
  dataDir: path.resolve(process.env.DATA_DIR || "data"),
  workerToken,
  allowUnauthenticated: process.env.ALLOW_UNAUTHENTICATED === "1",
  // ournotes-deck runtime descriptor (model/js/wasm with bytes + sha256).
  // Local builds can use a file:// URL; see scripts/build-ournotes-engine.mjs.
  runtimeUrl:
    process.env.OURNOTES_DECK_RUNTIME_URL ||
    "https://bdon.moe/ournotes-deck-engine/runtime.json",
  musicData: {
    intl: process.env.MUSIC_DATA_INTL || "https://storage-next.bdon.moe/moenotes-assets/current/music/zh-cn",
    jp: process.env.MUSIC_DATA_JP || "https://storage-next.bdon.moe/moenotes-assets/current/music/ja-jp",
  },
  datasets: datasetLines,
  concurrency: intEnv("WORKER_CONCURRENCY", 2, { min: 1, max: 8 }),
  maxQueue: intEnv("WORKER_MAX_QUEUE", 32, { min: 1, max: 100_000 }),
  maxQueueBytes: intEnv("WORKER_MAX_QUEUE_BYTES", 128 << 20, { min: 1, max: 1 << 30 }),
  maxBodyBytes: intEnv("WORKER_MAX_BODY_BYTES", 40 << 20, { min: 1, max: 64 << 20 }),
  jobGraceMs: intEnv("WORKER_JOB_GRACE_MS", 2_000, { min: 0, max: 120_000 }),
  workerMaxOldGenerationSizeMb: intEnv("WORKER_MAX_OLD_GEN_MB", 0, { min: 0, max: 65_536 }),
  downloadTimeoutMs: intEnv("WORKER_DOWNLOAD_TIMEOUT_MS", 30_000, {
    min: 1,
    max: 600_000,
  }),
  initTimeoutMs: intEnv("WORKER_INIT_TIMEOUT_MS", 120_000, { min: 1, max: 600_000 }),
  metaRetryCooldownMs: intEnv("WORKER_META_RETRY_MS", 30_000, { min: 0, max: 600_000 }),
  requestTimeoutMs,
  logLevel: (process.env.LOG_LEVEL || "info").toLowerCase(),
};
