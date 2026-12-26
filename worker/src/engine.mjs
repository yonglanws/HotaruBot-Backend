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
import { OURNOTES_DECK_REPOSITORY } from "./engine-pin.mjs";

function log(config, level, message, fields = {}) {
  const order = { debug: 10, info: 20, warn: 30, error: 40 };
  if ((order[level] ?? 20) < (order[config.logLevel] ?? 20)) return;
  const line = JSON.stringify({ time: new Date().toISOString(), level, message, ...fields });
  if (level === "error") console.error(line);
  else console.log(line);
}

// createEngine loads the verified ournotes-deck WASM runtime and every configured
// dataset, then exposes a synchronous recommend() that the thread pool calls one
// job at a time.
export async function createEngine(config) {
  const runtime = await loadRuntime(config);
  const datasets = {};
  const catalogs = {};
  const datasetErrors = {};
  const solvers = {};
  const solverErrors = {};

  for (const line of config.datasets) {
    try {
      const dataset = await loadDataset(line, config);
      const catalog = buildCatalog(dataset.data);
      datasets[line] = dataset;
      catalogs[line] = catalog;
    } catch (error) {
      delete datasets[line];
      delete catalogs[line];
      // Keep full error details in server-side logs only; ready()/status()
      // expose a short non-path category code.
      datasetErrors[line] = `dataset load failed (${String(error?.code || "error").slice(0, 32)})`;
      log(config, "error", "dataset load failed", { line, error: error.message });
    }
  }
  if (Object.keys(datasets).length === 0) {
    throw new Error("no deck dataset could be loaded");
  }

  const model = runtime.descriptor.model ?? {};
  const engineMeta = {
    engineName: model.name ?? "ournotes-deck",
    engineVersion: model.version ?? null,
    engineSource: model.source ?? OURNOTES_DECK_REPOSITORY,
    commit: model.commit ?? null,
    patchSha256: model.patchSha256 ?? null,
    wasmBindgen: model.wasmBindgen ?? null,
    jsSha256: runtime.jsSha256,
    wasmSha256: runtime.wasmSha256,
  };

  function solverFor(line) {
    if (!datasets[line]) {
      throw new AdapterError("dataset_unavailable", `dataset ${line} is not available`, "region");
    }
    if (solverErrors[line]) {
      throw new AdapterError(
        "dataset_unavailable",
        `dataset ${line} solver is unavailable`,
        "region"
      );
    }
    if (!solvers[line]) {
      try {
        solvers[line] = new runtime.module.DeckSolver(datasets[line].bytes, {
          datasetId: datasets[line].datasetId,
        });
      } catch (error) {
        // Memoize constructor failures (e.g. missing WASM table) so every request
        // does not re-parse the full master dataset and re-throw internal names.
        solverErrors[line] = true;
        log(config, "error", "solver init failed", { line, error: error?.message || String(error) });
        throw new AdapterError(
          "dataset_unavailable",
          `dataset ${line} solver is unavailable`,
          "region"
        );
      }
      log(config, "info", "solver created", { line, datasetId: datasets[line].datasetId });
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
        `dataset ${line} is not available`,
        "region"
      );
    }
    const account = buildAccount(payload, dataset, catalogs[line]);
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
      ...engineMeta,
      venue: built.venue,
      rosterPreset: built.rosterPreset,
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
        name: engineMeta.engineName,
        version: engineMeta.engineVersion,
        source: engineMeta.engineSource,
        commit: engineMeta.commit,
        patchSha256: engineMeta.patchSha256,
        wasmBindgen: engineMeta.wasmBindgen,
        jsSha256: engineMeta.jsSha256,
        wasmSha256: engineMeta.wasmSha256,
      },
    };
  }

  return { runtime, datasets, catalogs, datasetErrors, recommend, ready, solverFor };
}
