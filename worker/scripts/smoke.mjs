import fs from "node:fs";
import path from "node:path";
import { config } from "../src/config.mjs";
import { createEngine } from "../src/engine.mjs";

const [playerFile, ...rest] = process.argv.slice(2);
if (!playerFile) {
  console.error(
    "usage: node scripts/smoke.mjs <player.json> [region] [eventId] [songId] [difficulty] [kind]"
  );
  process.exit(2);
}
const [region = "tw", eventId = "1", songId = "100001", difficulty = "expert", kind = "eventPoints"] =
  rest;

const raw = JSON.parse(fs.readFileSync(path.resolve(playerFile), "utf8"));
const player = raw._player ?? raw;
const engine = await createEngine(config);
const result = engine.recommend({
  region,
  profileId: String(player._profileId ?? player._accountid ?? "0"),
  player,
  eventId: Number(eventId),
  songId: Number(songId),
  difficulty,
  goal: { kind, consumption: 0, k: 5, timeLimitMs: 20_000 },
});
console.log(JSON.stringify(result, null, 2));
