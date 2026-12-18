import assert from "node:assert/strict";
import test from "node:test";

async function loadConfigWith(env, query) {
  const names = ["WORKER_DATASETS", "HANEOKA_WORKER_DATASETS"];
  const previous = Object.fromEntries(names.map((name) => [name, process.env[name]]));
  for (const name of names) {
    delete process.env[name];
    if (env[name] !== undefined) process.env[name] = env[name];
  }
  try {
    const module = await import(`../src/config.mjs?${query}`);
    return module.config;
  } finally {
    for (const name of names) {
      if (previous[name] === undefined) delete process.env[name];
      else process.env[name] = previous[name];
    }
  }
}

test("WORKER_DATASETS takes precedence and legacy HANEOKA_WORKER_DATASETS still works", async () => {
  assert.deepEqual((await loadConfigWith({}, "default")).datasets, ["intl", "jp"]);
  assert.deepEqual(
    (await loadConfigWith({ WORKER_DATASETS: "intl" }, "native")).datasets,
    ["intl"]
  );
  assert.deepEqual(
    (await loadConfigWith({ HANEOKA_WORKER_DATASETS: "jp" }, "legacy")).datasets,
    ["jp"]
  );
  assert.deepEqual(
    (
      await loadConfigWith(
        { WORKER_DATASETS: "intl", HANEOKA_WORKER_DATASETS: "jp" },
        "precedence"
      )
    ).datasets,
    ["intl"]
  );
});
