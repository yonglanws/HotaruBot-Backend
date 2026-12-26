import { parentPort } from "node:worker_threads";
import { config } from "./config.mjs";
import { createEngine } from "./engine.mjs";
import { AdapterError } from "./adapter.mjs";

let engine;
let failed = false;

function boundedText(value, limit) {
  const text = typeof value === "string" ? value : String(value ?? "");
  return text.length > limit ? `${text.slice(0, limit)}...` : text;
}

function errorPacket(error) {
  const adapter = error instanceof AdapterError;
  if (!adapter) {
    // Keep raw WASM panics / host paths on thread stderr for operator logs; only
    // AdapterError carries curated client-facing messages.
    console.error(error?.stack || String(error));
  }
  return {
    code: boundedText(adapter ? error.code : "engine_error", 64),
    field: adapter && error.field != null ? boundedText(error.field, 128) : null,
    message: adapter ? boundedText(error?.message || "engine error", 512) : "engine error",
  };
}

parentPort.on("message", (message) => {
  if (message?.type !== "job" || failed) return;
  if (!engine) {
    parentPort.postMessage({
      type: "error",
      id: message.id,
      code: "unavailable",
      field: null,
      message: "engine is not initialized",
    });
    return;
  }
  try {
    const result = engine.recommend(message.payload);
    parentPort.postMessage({ type: "result", id: message.id, result });
  } catch (error) {
    parentPort.postMessage({
      type: "error",
      id: message.id,
      ...errorPacket(error),
    });
  }
});

createEngine(config)
  .then((created) => {
    if (failed) return;
    engine = created;
    parentPort.postMessage({ type: "ready", ...created.ready() });
  })
  .catch((error) => {
    failed = true;
    engine = undefined;
    parentPort.postMessage({ type: "fatal", message: boundedText(error?.message || String(error), 512) });
    // Exit the thread after fatal notification; pool supervision owns restarts.
    parentPort.close();
  });
