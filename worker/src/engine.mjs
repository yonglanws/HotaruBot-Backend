import { loadRuntime, loadDataset } from "./runtime.mjs";
import { buildCatalog, summarizeCatalog } from "./catalog.mjs";
import {
  AdapterError,
  buildAccount,
  buildCardMeta,
  buildEngineRequest,
  compactResult,
  serverLine,
} from "./adapter.mjs";

function log(level, message, fields = {}) {
  const order = { debug: 10, info: 20, warn: 30, error: 40 };
  if ((order[level] ?? 20) < (order[process.env.LOG_LEVEL || "info"] ?? 20)) return;
  console.log(JSON.stringify({ time: new Date().toISOString(), level, message, ...fields }));
}

// createEngine loads the verified WASM runtime and every configured dataset,
// then exposes a synchronous recommend() that the thread pool calls one job at
// a time.
export async function createEngine(config) {
  const runtime = await loadRuntime(config);
  const datasets = {};
  const catalogs = {};
  const datasetErrors = {};
  const solvers = {};

  for (const line of config.datasets) {
    try {
      const dataset = await loadDataset(line, config);
      datasets[line] = dataset;
      catalogs[line] = buildCatalog(dataset.data);
    } catch (error) {
      datasetErrors[line] = error.message;
      log("error", "dataset load failed", { line, error: error.message });
    }
  }
  if (Object.keys(datasets).length === 0) {
    throw new Error("no deck dataset could be loaded");
  }

  function datasetReason(line) {
    if (datasetErrors[line]) return datasetErrors[line];
    return config.datasets.includes(line) ? "not loaded" : "disabled by WORKER_DATASETS";
  }

  function solverFor(line) {
    if (!datasets[line]) {
      throw new AdapterError(
        "dataset_unavailable",
        `dataset ${line} is not available: ${datasetReason(line)}`,
        "region"
      );
    }
    if (!solvers[line]) {
      solvers[line] = new runtime.module.DeckSolver(datasets[line].bytes, {
        datasetId: datasets[line].datasetId,
      });
      log("info", "solver created", { line, datasetId: datasets[line].datasetId });
    }
    return solvers[line];
  }

  function recommend(payload) {
    if (!payload || typeof payload !== "object" || Array.isArray(payload)) {
      throw new AdapterError("invalid_request", "request body must be a JSON object", "body");
    }
    const line = serverLine(payload.region);
    const dataset = datasets[line];
    if (!dataset) {
      throw new AdapterError(
        "dataset_unavailable",
        `dataset ${line} is not available: ${datasetReason(line)}`,
        "region"
      );
    }
    const account = buildAccount(payload, dataset);
    const built = buildEngineRequest(payload, dataset, catalogs[line]);
    const cards = buildCardMeta(account.account._player, catalogs[line]);
    const raw = solverFor(line).recommend(
      JSON.stringify(account),
      built.requestText,
      undefined,
      250,
      built.seedJson ?? undefined
    );
    return compactResult(JSON.parse(raw), {
      line,
      region: dataset.region,
      datasetId: dataset.datasetId,
      commit: runtime.descriptor.model?.commit ?? null,
      patchSha256: runtime.descriptor.model?.patchSha256 ?? null,
      venue: built.venue,
      cards,
    });
  }

  function ready() {
    return {
      datasets: Object.fromEntries(
        Object.entries(datasets).map(([line, dataset]) => [
          line,
          {
            region: dataset.region,
            sha256: dataset.datasetId,
            bytes: dataset.bytes.length,
            events: catalogs[line].events.length,
            musics: catalogs[line].musics.length,
            challenges: catalogs[line].challengeMusics.length,
            catalog: summarizeCatalog(catalogs[line]),
          },
        ])
      ),
      datasetErrors,
      engine: {
        commit: runtime.descriptor.model?.commit ?? null,
        patchSha256: runtime.descriptor.model?.patchSha256 ?? null,
        wasmSha256: runtime.wasmSha256,
      },
    };
  }

  return { runtime, datasets, catalogs, datasetErrors, recommend, ready, solverFor };
}
