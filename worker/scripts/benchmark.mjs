// Reproducible worker-level benchmark for the ournotes-deck engine.
//
//   node scripts/benchmark.mjs --account box.json --dataset deck-data.json \
//     [--runtime-url URL] [--song-id N] [--event-id N] [--challenge-music-id N] \
//     [--time-limit-ms 10000] [--repeat 2] [--out report.json]
//
// The account may be a save JSON with `_player` or an `ournotes.account/1`
// envelope. A temporary music-data fixture is created around --dataset so the
// real loadDataset/loadRuntime path is exercised. With --runtime-url omitted
// the worker's default descriptor is used.
import crypto from "node:crypto";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { performance } from "node:perf_hooks";
import { pathToFileURL } from "node:url";
import { config as defaultConfig } from "../src/config.mjs";
import { createEngine } from "../src/engine.mjs";

function parseArgs(argv) {
  const args = {};
  for (let i = 0; i < argv.length; i++) {
    const key = argv[i];
    if (!key.startsWith("--")) throw new Error(`unexpected argument: ${key}`);
    const value = argv[i + 1];
    if (value === undefined || value.startsWith("--")) throw new Error(`${key} requires a value`);
    args[key.slice(2)] = value;
    i++;
  }
  return args;
}

function sha256(bytes) {
  return crypto.createHash("sha256").update(bytes).digest("hex");
}

const args = parseArgs(process.argv.slice(2));
if (!args.account || !args.dataset) {
  console.error(
    "usage: node scripts/benchmark.mjs --account ACCOUNT.json --dataset DECK_DATA.json [--runtime-url URL] [--song-id N] [--event-id N] [--challenge-music-id N] [--time-limit-ms 10000] [--repeat 2] [--out FILE]"
  );
  process.exit(2);
}

const accountRaw = JSON.parse(await fs.readFile(path.resolve(args.account), "utf8"));
const player = accountRaw._player ?? accountRaw.account?._player ?? accountRaw;
if (!player || typeof player !== "object") throw new Error("account JSON has no _player object");
const datasetBytes = await fs.readFile(path.resolve(args.dataset));
const dataset = JSON.parse(datasetBytes.toString("utf8"));
const datasetSha = sha256(datasetBytes);

const master = dataset.master ?? {};
const table = (name) => {
  const t = master[name];
  if (!t || !Array.isArray(t.columns) || !Array.isArray(t.rows)) return [];
  return t.rows.map((row) => Object.fromEntries(t.columns.map((c, i) => [c.replace(/^_/, ""), row[i]])));
};
const chartIds = new Set((dataset.charts ?? []).map((chart) => chart.scoreId).filter(Number.isInteger));
const musics = table("MasterLiveMusic");
const events = table("MasterEvent");
const challenges = table("MasterChallengeMusic");

function defaultSong() {
  for (const row of musics) {
    if (chartIds.has(Number(row.expertID))) return Number(row.id);
  }
  throw new Error("dataset has no expert chart");
}
const songId = Number(args["song-id"] ?? defaultSong());
const eventId = Number(args["event-id"] ?? events[0]?.id ?? 0);
const challengeMusicId = Number(
  args["challenge-music-id"] ?? challenges.find((row) => Number(row.eventId) === eventId)?.id ?? challenges[0]?.id ?? 0
);
const challengeRow = challenges.find((row) => Number(row.id) === challengeMusicId);
const challengeSongId = challengeRow ? Number(challengeRow.liveMusicId) : songId;
const challengeEventId = challengeRow ? Number(challengeRow.eventId) : eventId;
const eventRow = events.find((row) => Number(row.id) === eventId);
const timeLimitMs = Number(args["time-limit-ms"] ?? 10_000);
if (!Number.isInteger(timeLimitMs) || timeLimitMs < 1_000 || timeLimitMs > 10_000) {
  throw new Error("--time-limit-ms must be an integer between 1000 and 10000");
}
const repeatValue = Number(args.repeat ?? 2);
if (!Number.isInteger(repeatValue) || repeatValue < 1) {
  throw new Error("--repeat must be a positive integer");
}
const repeat = repeatValue;
const runtimeUrl = args["runtime-url"] ?? defaultConfig.runtimeUrl;

const fixtureRoot = await fs.mkdtemp(path.join(os.tmpdir(), "ournotes-deck-bench-"));
const musicRoot = path.join(fixtureRoot, "music-data");
const dataDir = path.join(fixtureRoot, "data");
try {
  await fs.mkdir(path.join(musicRoot, "replay"), { recursive: true });
  await fs.writeFile(path.join(musicRoot, "deck-data.json"), datasetBytes);
  const manifest = Buffer.from(
    JSON.stringify({
      format: "nnnotes.replay-manifest/1",
      deckData: {
        format: "nnnotes.deck-data/1",
        url: "../deck-data.json",
        sha256: datasetSha,
        bytes: datasetBytes.length,
      },
    })
  );
  await fs.writeFile(path.join(musicRoot, "replay", "manifest.json"), manifest);
  await fs.writeFile(
    path.join(musicRoot, "build.json"),
    JSON.stringify({
      format: "moenotes.music-data-build/1",
      replay: {
        format: "nnnotes.replay-manifest/1",
        manifestUrl: "replay/manifest.json",
        sha256: sha256(manifest),
      },
    })
  );
  await fs.writeFile(path.join(musicRoot, "music-data.json"), JSON.stringify({ songs: [], characters: [], bands: [] }));

  const started = performance.now();
  const engine = await createEngine({
    dataDir,
    runtimeUrl,
    musicData: { intl: pathToFileURL(musicRoot).href, jp: pathToFileURL(musicRoot).href },
    datasets: ["intl"],
    downloadTimeoutMs: 30_000,
    logLevel: "error",
  });
  const loadMs = performance.now() - started;
  const base = { region: "tw", profileId: "1", player, difficulty: "expert" };
  const goal = (extra) => ({ k: 5, timeLimitMs, ...extra });
  const cases = [
    ["power", { ...base, goal: goal({ kind: "power" }) }],
    ["free", { ...base, songId, goal: goal({ kind: "score" }) }],
    ["free-maximum", { ...base, songId, goal: goal({ kind: "score", aggregation: "maximum" }) }],
    ["battle", { ...base, songId, goal: goal({ kind: "battle" }) }],
    ["mission", { ...base, songId, goal: goal({ kind: "mission" }) }],
    ...(eventId
      ? [
          ["eventPoints", { ...base, eventId, songId, goal: goal({ kind: "eventPoints", consumption: 0 }) }],
          ...(eventRow?.eventItemId
            ? [["eventItems", { ...base, eventId, songId, goal: goal({ kind: "eventItems", consumption: 0 }) }]]
            : []),
          ["eventPointsSkip", { ...base, eventId, songId, goal: goal({ kind: "eventPointsSkip", consumption: 0 }) }],
          ["challengePoints", { ...base, eventId, songId, goal: goal({ kind: "cp", consumption: 1 }) }],
        ]
      : []),
    ...(challengeMusicId
      ? [
          [
            "challenge",
            {
              ...base,
              eventId: challengeEventId,
              songId: challengeSongId,
              goal: goal({ kind: "challenge", challengeMusicId, consumption: 0 }),
            },
          ],
          [
            "challengeSkip",
            {
              ...base,
              eventId: challengeEventId,
              songId: challengeSongId,
              goal: goal({ kind: "challengeSkip", challengeMusicId, consumption: 400 }),
            },
          ],
        ]
      : []),
  ];

  const rows = [];
  for (const [name, payload] of cases) {
    const timesMs = [];
    let lastResult = null;
    let lastError = null;
    for (let i = 0; i < repeat; i++) {
      const t0 = performance.now();
      try {
        lastResult = engine.recommend(payload);
        lastError = null;
      } catch (caught) {
        lastError = { code: caught.code ?? null, message: caught.message };
        lastResult = null;
      }
      timesMs.push(Math.round((performance.now() - t0) * 10) / 10);
    }
    const inner = lastResult?.result;
    rows.push({
      name,
      timesMs,
      status: lastResult?.status ?? null,
      error: lastError,
      proven: inner?.proven ?? null,
      exitReason: inner?.exitReason ?? null,
      engineMs: inner?.elapsedMs != null ? Math.round(inner.elapsedMs * 10) / 10 : null,
      top: inner?.teams?.[0]
        ? {
            power: inner.teams[0].power,
            score: inner.teams[0].score,
            payoff: inner.teams[0].payoff,
          }
        : null,
      responseBytes: lastResult ? Buffer.byteLength(JSON.stringify(lastResult)) : 0,
    });
  }
  const memory = process.memoryUsage();
  const report = {
    engine: engine.ready().engine,
    dataset: { sha256: datasetSha, bytes: datasetBytes.length },
    songId,
    eventId,
    challengeMusicId,
    timeLimitMs,
    repeat,
    loadMs: Math.round(loadMs * 10) / 10,
    memoryMb: Object.fromEntries(
      ["rss", "heapUsed", "external", "arrayBuffers"].map((key) => [key, Math.round((memory[key] / 1048576) * 10) / 10])
    ),
    rows,
  };
  const text = JSON.stringify(report, null, 2) + "\n";
  if (args.out) await fs.writeFile(path.resolve(args.out), text);
  else process.stdout.write(text);
} finally {
  await fs.rm(fixtureRoot, { recursive: true, force: true });
}
