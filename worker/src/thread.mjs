import { parentPort } from "node:worker_threads";
import { config } from "./config.mjs";
import { createEngine } from "./engine.mjs";
import { AdapterError } from "./adapter.mjs";

let engine;

function boundedText(value, limit) {
  const text = typeof value === "string" ? value : String(value ?? "");
  return text.length > limit ? `${text.slice(0, limit)}...` : text;
}

function errorPacket(error) {
  const adapter = error instanceof AdapterError;
  return {
    code: boundedText(adapter ? error.code : "engine_error", 64),
    field: adapter && error.field != null ? boundedText(error.field, 128) : null,
    message: boundedText(error?.message || String(error), 512),
  };
}

parentPort.on("message", (message) => {
  if (message?.type !== "job") return;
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
    engine = created;
    parentPort.postMessage({ type: "ready", ...created.ready() });
  })
  .catch((error) => {
    parentPort.postMessage({ type: "fatal", message: boundedText(error?.message || String(error), 512) });
  });
