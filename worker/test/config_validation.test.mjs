import assert from "node:assert/strict";
import test from "node:test";

test("worker config rejects placeholder WORKER_TOKEN values", async () => {
  const saved = process.env.WORKER_TOKEN;
  let sequence = 0;
  const freshConfig = () => import(`../src/config.mjs?case=${Date.now()}-${++sequence}`);
  try {
    process.env.WORKER_TOKEN = "change-me-to-a-long-random-key";
    await assert.rejects(freshConfig(), /WORKER_TOKEN still contains a placeholder value/);
    process.env.WORKER_TOKEN = "sm_live_xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx";
    await assert.rejects(freshConfig(), /WORKER_TOKEN still contains a placeholder value/);
    process.env.WORKER_TOKEN = "dev-token";
    const { config } = await freshConfig();
    assert.equal(config.workerToken, "dev-token");
  } finally {
    if (saved === undefined) delete process.env.WORKER_TOKEN;
    else process.env.WORKER_TOKEN = saved;
  }
});
