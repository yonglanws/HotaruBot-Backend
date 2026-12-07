import { parentPort } from "node:worker_threads";
import { config } from "./config.mjs";
import { createEngine } from "./engine.mjs";
import { AdapterError } from "./adapter.mjs";

let engine;

parentPort.on("message", (message) => {
  if (message?.type !== "job") return;
  try {
    const result = engine.recommend(message.payload);
    parentPort.postMessage({ type: "result", id: message.id, result });
  } catch (error) {
    parentPort.postMessage({
      type: "error",
      id: message.id,
      code: error instanceof AdapterError ? error.code : "engine_error",
      field: error instanceof AdapterError ? error.field ?? null : null,
      message: error?.message || String(error),
    });
  }
});

createEngine(config)
  .then((created) => {
    engine = created;
    parentPort.postMessage({ type: "ready", ...created.ready() });
  })
  .catch((error) => {
    parentPort.postMessage({ type: "fatal", message: error?.message || String(error) });
  });
