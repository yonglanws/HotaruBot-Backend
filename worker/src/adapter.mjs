import { randomUUID } from "node:crypto";
import { DIFFICULTIES } from "./catalog.mjs";
import { DECK_ATTRIBUTION, OURNOTES_DECK_REPOSITORY } from "./engine-pin.mjs";

const EPOCH_TICKS = 621355968000000000n;
const ATTRIBUTION = DECK_ATTRIBUTION;
const MAX_ENGINE_INT = 2_147_483_647;
const CHALLENGE_COSTS = new Set([200, 400, 800, 1600]);
const FRAME_RATES = new Set([30, 60, 90, 120]);
const MAX_LIST_ITEMS = 500;
const MAX_MUSIC_IDS = 100;
const MAX_BINDINGS = 50;
const MAX_STREAM_FRAMES = 200_000;
const MAX_STREAM_JUDGED = 200_000;
const MAX_SEED_JSON_BYTES = 1 << 20;
const MAX_PLAYER_COLLECTION_ITEMS = 10_000;
const MAX_CARD_META_ENTRIES = 1_000;

export class AdapterError extends Error {
  constructor(code, message, field) {
    super(message);
    this.code = code;
    this.field = field;
  }
}

function clipText(value, max = 64) {
  const text = typeof value === "string" ? value : String(value);
  return text.length > max ? `${text.slice(0, max)}...` : text;
}

function primitiveText(value, field, { fallback = "" } = {}) {
  if (value === undefined || value === null) return fallback;
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  throw new AdapterError("invalid_request", `${field} must be a string`, field);
}

export function serverLine(region) {
  if (typeof region !== "string") {
    throw new AdapterError("invalid_region", "region must be a string", "region");
  }
  if (region.length > 64) {
    throw new AdapterError("invalid_region", "unsupported region", "region");
  }
  const value = region.trim().toLowerCase();
  if (value === "jp") return "jp";
  if (value === "intl" || value === "tw" || value === "en" || value === "kr") return "intl";
  throw new AdapterError("invalid_region", `unsupported region ${clipText(value, 32) || "(empty)"}`, "region");
}

function integer(value, field, { min = 0, max = Number.MAX_SAFE_INTEGER } = {}) {
  const number = typeof value === "string" && /^\d+$/.test(value) ? Number(value) : value;
  if (!Number.isInteger(number) || number < min || number > max) {
    throw new AdapterError("invalid_request", `${field} must be an integer in [${min}, ${max}]`, field);
  }
  return number;
}

function optionalInteger(value, field, options) {
  if (value === undefined || value === null || value === "") return null;
  return integer(value, field, options);
}

function integerList(value, field, { maxItems = MAX_LIST_ITEMS } = {}) {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value)) {
    throw new AdapterError("invalid_request", `${field} must be an array`, field);
  }
  if (value.length > maxItems) {
    throw new AdapterError(
      "invalid_request",
      `${field} must contain at most ${maxItems} entries`,
      field
    );
  }
  return Array.from(value, (entry, index) => integer(entry, `${field}[${index}]`, { min: 1 }));
}

function normalizeDifficulty(value) {
  const raw = primitiveText(value, "difficulty").trim().toLowerCase() || "expert";
  const aliases = { ez: "easy", nm: "normal", hd: "hard", ex: "expert" };
  const difficulty = aliases[raw] ?? raw;
  if (!DIFFICULTIES.includes(difficulty)) {
    throw new AdapterError(
      "invalid_request",
      `difficulty must be one of ${DIFFICULTIES.join(", ")}`,
      "difficulty"
    );
  }
  return difficulty;
}

const GOAL_ALIASES = {
  pt: "eventPoints",
  eventpoints: "eventPoints",
  eventPoints: "eventPoints",
  items: "eventItems",
  item: "eventItems",
  eventItems: "eventItems",
  score: "score",
  free: "freeLive",
  freeLive: "freeLive",
  skip: "skip",
  skipScore: "skipScore",
  skippt: "eventPointsSkip",
  eventPointsSkip: "eventPointsSkip",
  power: "power",
  battle: "battleLive",
  battleLive: "battleLive",
  mission: "missionLive",
  missionLive: "missionLive",
  challenge: "challengeLive",
  challengeLive: "challengeLive",
  cp: "challengePoints",
  challengePoints: "challengePoints",
  challengeSkip: "challengeSkip",
};

const METRIC_ALIASES = {
  score: "score",
  pt: "eventPoints",
  eventpoints: "eventPoints",
  eventPoints: "eventPoints",
  items: "eventItems",
  item: "eventItems",
  eventItems: "eventItems",
  cp: "challengePoints",
  challengePoints: "challengePoints",
};

const METRICS = new Set(["score", "eventPoints", "eventItems", "challengePoints"]);
const EVENT_METRICS = new Set(["eventPoints", "eventItems", "challengePoints"]);

function challengeMusicIdOf(goalInput) {
  const raw = goalInput.challengeMusicId;
  if (raw === undefined || raw === null || raw === 0 || raw === "0") return null;
  if (typeof raw === "string" && raw.trim() === "") return null;
  return optionalInteger(raw, "goal.challengeMusicId", { min: 1 });
}

function hasChallengeMusicId(goalInput) {
  const raw = goalInput.challengeMusicId;
  if (raw === undefined || raw === null || raw === 0 || raw === "0") return false;
  return !(typeof raw === "string" && raw.trim() === "");
}

function normalizeGoal(goalInput) {
  const rawKind = primitiveText(goalInput.kind, "goal.kind", { fallback: "eventPoints" }).trim();
  const kind = GOAL_ALIASES[rawKind] ?? rawKind;
  const rawMetric =
    goalInput.metric === undefined || goalInput.metric === null
      ? null
      : primitiveText(goalInput.metric, "goal.metric").trim();
  const metric = rawMetric === null ? null : (METRIC_ALIASES[rawMetric] ?? rawMetric);
  if (metric !== null && !METRICS.has(metric)) {
    throw new AdapterError(
      "invalid_request",
      `goal.metric must be one of ${[...METRICS].join(", ")}`,
      "goal.metric"
    );
  }
  switch (kind) {
    case "eventPoints":
      return { venue: "freeLive", metric: "eventPoints" };
    case "eventItems":
      return { venue: "freeLive", metric: "eventItems" };
    case "eventPointsSkip":
      return { venue: "skip", metric: "eventPoints", challenge: false };
    case "challengePoints":
      return { venue: "freeLive", metric: "challengePoints", challenge: false };
    case "challengeSkip":
      return { venue: "skip", metric: "eventPoints", challenge: true };
    case "score":
      return { venue: "freeLive", metric: "score" };
    case "skipScore":
      return { venue: "skip", metric: "score", challenge: false };
    case "power":
      return { venue: "power", metric: null };
    case "skip":
      return {
        venue: "skip",
        metric: metric ?? "score",
        challenge: hasChallengeMusicId(goalInput),
      };
    case "freeLive":
    case "battleLive":
    case "missionLive":
    case "challengeLive":
      return {
        venue: kind,
        metric: metric ?? "score",
        challenge: kind === "challengeLive",
      };
    default:
      throw new AdapterError(
        "invalid_request",
        `goal.kind must be one of ${[...new Set(Object.values(GOAL_ALIASES))].join(", ")}`,
        "goal.kind"
      );
  }
}

function vipRankOf(request, dataset) {
  const raw = request.goal?.vipRank ?? request.vipRank ?? 1;
  const rank = integer(raw, "vipRank", { min: 1, max: 100 });
  const rows = dataset.data.master?.MasterVip;
  if (rows?.columns && rows?.rows) {
    const index = rows.columns.indexOf("_vipRank");
    if (index >= 0) {
      const ranks = new Set(rows.rows.map((row) => row[index]));
      if (!ranks.has(rank)) {
        throw new AdapterError("invalid_request", `unknown vipRank ${rank}`, "vipRank");
      }
    }
  }
  return rank;
}

function parseRosterPreset(goalInput) {
  const raw = goalInput?.rosterPreset;
  if (raw === undefined || raw === null || raw === "") return "default";
  const value = primitiveText(raw, "goal.rosterPreset").trim();
  if (value === "" || value === "default") return "default";
  if (value === "ownedMax") return "ownedMax";
  if (value === "allMax") return "allMax";
  throw new AdapterError(
    "invalid_request",
    "goal.rosterPreset must be default, ownedMax or allMax",
    "goal.rosterPreset"
  );
}

function maxExpForLevel(levels, limitLevel) {
  if (!Array.isArray(levels)) return null;
  let best = null;
  for (const entry of levels) {
    if (!entry || typeof entry !== "object") continue;
    if (limitLevel !== null && entry.level > limitLevel) continue;
    if (typeof entry.exp !== "number" || !Number.isFinite(entry.exp)) continue;
    best = best === null ? entry.exp : Math.max(best, entry.exp);
  }
  return best;
}

function upgradeOwnedCardsForPreset(player, catalog) {
  const memberCards = (player._memberCards ?? []).map((entry) => {
    if (!entry || typeof entry !== "object" || Array.isArray(entry)) return entry;
    const copy = { ...entry };
    const id = scalarId(copy._masterId ?? copy.masterId ?? copy.id);
    if (id === null) return copy;
    const card = catalog?.memberCardById?.get(id) ?? null;
    const currentAwake = scalarInt(copy._awakeCount) ?? 0;
    const maxAwake =
      (card && catalog?.memberAwakeMaxByGroup?.get(card.awakeGroup)) ??
      Math.max(currentAwake, (card?.rarity ?? 0) >= 3 ? 2 : 1);
    const currentRank = scalarInt(copy._rank) ?? 0;
    const maxRank =
      (card && catalog?.memberRankMaxByGroup?.get(card.rankGroup)) ??
      Math.max(currentRank, 5);
    const limitLevel =
      (card &&
        catalog?.memberLevelLimitByRarityAwake?.get(`${card.rarity}:${maxAwake}`)) ??
      null;
    const levels = (card && catalog?.memberLevelByGroup?.get(card.levelGroup)) ?? [];
    const maxExp = maxExpForLevel(levels, limitLevel);
    if (maxExp !== null) {
      copy._exp = Math.max(scalarInt(copy._exp) ?? 0, maxExp);
    }
    copy._awakeCount = Math.max(currentAwake, maxAwake);
    copy._rank = Math.max(currentRank, maxRank);
    copy._liveSkillLevel = Math.max(scalarInt(copy._liveSkillLevel) ?? 0, 5);
    copy._performanceSkillLevel = Math.max(scalarInt(copy._performanceSkillLevel) ?? 0, 5);
    return copy;
  });

  const supportCards = (player._supportCards ?? []).map((entry) => {
    if (!entry || typeof entry !== "object" || Array.isArray(entry)) return entry;
    const copy = { ...entry };
    const id = scalarId(copy._masterId ?? copy.masterId ?? copy.id);
    if (id === null) return copy;
    const card = catalog?.supportCardById?.get(id) ?? null;
    const currentRank = scalarInt(copy._rank) ?? 0;
    const rankMeta = (card && catalog?.supportRankMaxByGroup?.get(card.rankGroup)) ?? null;
    const maxRank = rankMeta?.rank ?? Math.max(currentRank, 5);
    const levels = (card && catalog?.supportLevelByGroup?.get(card.levelGroup)) ?? [];
    const maxExp = maxExpForLevel(levels, rankMeta?.limitLevel ?? null);
    if (maxExp !== null) {
      copy._exp = Math.max(scalarInt(copy._exp) ?? 0, maxExp);
    }
    copy._rank = Math.max(currentRank, maxRank);
    return copy;
  });

  return {
    ...player,
    _memberCards: memberCards,
    _supportCards: supportCards,
  };
}

function buildAllMaxPlayer(catalog) {
  if (!catalog) {
    throw new AdapterError(
      "dataset_unavailable",
      "catalog is required for allMax preset",
      "goal.rosterPreset"
    );
  }
  const memberCards = (catalog.memberCards ?? [])
    .filter((card) => Number.isInteger(card?.id))
    .map((card) => ({
      _masterId: card.id,
      _exp: 0,
      _awakeCount: 0,
      _rank: 0,
      _liveSkillLevel: 5,
      _performanceSkillLevel: 5,
    }));
  const supportCards = (catalog.supportCards ?? [])
    .filter((card) => Number.isInteger(card?.id))
    .map((card) => ({
      _masterId: card.id,
      _exp: 0,
      _rank: 0,
    }));
  const charIds = new Set();
  for (const card of catalog.memberCards ?? []) {
    if (Number.isInteger(card?.characterId)) charIds.add(card.characterId);
  }
  for (const card of catalog.supportCards ?? []) {
    if (Array.isArray(card?.characterIds)) {
      for (const cid of card.characterIds) {
        if (Number.isInteger(cid)) charIds.add(cid);
      }
    }
  }
  const characters = [...charIds]
    .sort((a, b) => a - b)
    .map((id) => ({ _masterId: id, _exp: 0 }));
  return upgradeOwnedCardsForPreset(
    {
      _memberCards: memberCards,
      _supportCards: supportCards,
      _characters: characters,
      _bandItems: [],
      _memory: { _members: [], _supports: [], _musicGroups: [] },
    },
    catalog
  );
}

function isPlainObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function assertPlayerObjectArray(value, field) {
  if (!Array.isArray(value) || value.length > MAX_PLAYER_COLLECTION_ITEMS) {
    throw new AdapterError(
      "invalid_request",
      `${field} must be an array with at most ${MAX_PLAYER_COLLECTION_ITEMS} objects`,
      field
    );
  }
  for (let i = 0; i < value.length; i++) {
    if (!isPlainObject(value[i])) {
      throw new AdapterError("invalid_request", `${field}[${i}] must be an object`, field);
    }
  }
}

export function buildAccount(request, dataset, catalog = null) {
  const rosterPreset = parseRosterPreset(request.goal);
  let effectivePlayer;
  let assumptions = [];
  if (rosterPreset === "allMax") {
    effectivePlayer = buildAllMaxPlayer(catalog);
    assumptions = [
      {
        path: "_player",
        reason: "allMax: synthesized full catalog at max level, awake, rank, and skill",
      },
    ];
  } else {
    let player = request.player;
    if (player && typeof player === "object" && !Array.isArray(player) && player._player) {
      player = player._player;
    }
    if (!player || typeof player !== "object" || Array.isArray(player)) {
      throw new AdapterError("invalid_request", "player must be the save's _player object", "player");
    }
    for (const field of ["_memberCards", "_supportCards", "_characters"]) {
      if (!Array.isArray(player[field])) {
        throw new AdapterError("invalid_request", `player.${field} must be an array`, "player");
      }
      if (player[field].length > MAX_PLAYER_COLLECTION_ITEMS) {
        throw new AdapterError(
          "invalid_request",
          `player.${field} has too many items (at most ${MAX_PLAYER_COLLECTION_ITEMS})`,
          `player.${field}`
        );
      }
      for (let i = 0; i < player[field].length; i++) {
        if (!isPlainObject(player[field][i])) {
          throw new AdapterError(
            "invalid_request",
            `player.${field}[${i}] must be an object`,
            `player.${field}`
          );
        }
      }
    }
    if (player._bandItems !== undefined && player._bandItems !== null) {
      assertPlayerObjectArray(player._bandItems, "player._bandItems");
    }
    if (player._memory !== undefined && player._memory !== null) {
      if (!isPlainObject(player._memory)) {
        throw new AdapterError("invalid_request", "player._memory must be an object", "player._memory");
      }
      for (const key of ["_members", "_supports", "_musicGroups"]) {
        const value = player._memory[key];
        if (value !== undefined && value !== null) {
          assertPlayerObjectArray(value, `player._memory.${key}`);
        }
      }
      const groups = player._memory._musicGroups;
      if (Array.isArray(groups)) {
        for (let i = 0; i < groups.length; i++) {
          const group = groups[i];
          if (isPlainObject(group) && group._musics !== undefined && group._musics !== null && !Array.isArray(group._musics)) {
            throw new AdapterError("invalid_request", `player._memory._musicGroups[${i}]._musics must be an array`, "player._memory._musicGroups");
          }
        }
      }
    }
    effectivePlayer =
      rosterPreset === "ownedMax" ? upgradeOwnedCardsForPreset(player, catalog) : player;
    assumptions =
      rosterPreset === "ownedMax"
        ? [
            {
              path: "_player",
              reason: "ownedMax: upgraded owned cards to maximum allowed level, awake, rank, and skill",
            },
          ]
        : [];
  }
  const account = {
    format: "ournotes.account/1",
    datasetId: dataset.datasetId,
    server: dataset.line,
    revision: rosterPreset === "allMax" ? "simulated-all-max" : "cloud-save",
    account: { _player: effectivePlayer },
    declared: { _vip: { _rank: vipRankOf(request, dataset) } },
    assumptions,
    coverage: {
      "_player._memberCards": "complete",
      "_player._supportCards": "complete",
      "_player._characters": "complete",
      "_player._bandItems": "complete",
      "_player._memory._members": "complete",
      "_player._memory._supports": "complete",
      "_player._memory._musicGroups": "complete",
    },
  };
  return account;
}

function requireEvent(catalog, eventId) {
  const event = catalog.eventById.get(eventId);
  if (!event) {
    throw new AdapterError("unknown_event", `event ${eventId} is not in the current dataset`, "eventId");
  }
  return event;
}

function requireMusic(catalog, musicId, difficulty) {
  const music = catalog.musicById.get(musicId);
  if (!music) {
    throw new AdapterError("unknown_song", `song ${musicId} is not in the current dataset`, "songId");
  }
  if (!music.difficulties.includes(difficulty)) {
    throw new AdapterError(
      "unsupported_difficulty",
      `song ${musicId} has no ${difficulty} chart`,
      "difficulty"
    );
  }
  return music;
}

function resolveChallenge(catalog, goalInput, eventId, songId) {
  const challengeId = challengeMusicIdOf(goalInput);
  let challenge = challengeId === null ? null : (catalog.challengeById.get(challengeId) ?? null);
  if (challengeId !== null && !challenge) {
    throw new AdapterError(
      "unknown_challenge",
      `challenge song ${challengeId} is not in the current dataset`,
      "goal.challengeMusicId"
    );
  }
  if (!challenge && eventId !== null) {
    const list = catalog.challengeByEvent.get(eventId) ?? [];
    challenge = songId === null ? null : (list.find((item) => item.musicId === songId) ?? null);
    if (!challenge && list.length === 1) challenge = list[0];
  }
  if (!challenge) {
    throw new AdapterError(
      "challenge_song_required",
      "challenge goals need a challenge song; pass goal.challengeMusicId or a challenge song id",
      "goal.challengeMusicId"
    );
  }
  return challenge;
}

function parseBindings(value) {
  if (value === undefined || value === null) return [];
  if (!Array.isArray(value)) {
    throw new AdapterError("invalid_request", "constraints.bindings must be an array", "constraints.bindings");
  }
  if (value.length > MAX_BINDINGS) {
    throw new AdapterError(
      "invalid_request",
      `constraints.bindings must contain at most ${MAX_BINDINGS} entries`,
      "constraints.bindings"
    );
  }
  return Array.from(value, (pair, index) => {
    if (!Array.isArray(pair) || pair.length !== 2) {
      throw new AdapterError(
        "invalid_request",
        `constraints.bindings[${index}] must be [memberId, snapId|null]`,
        "constraints.bindings"
      );
    }
    const member = integer(pair[0], `constraints.bindings[${index}][0]`, { min: 1 });
    const snap =
      pair[1] === null || pair[1] === undefined || pair[1] === 0
        ? null
        : integer(pair[1], `constraints.bindings[${index}][1]`, { min: 1 });
    return [member, snap];
  });
}

function parseMinMissionMembers(value) {
  if (value === undefined || value === null) return null;
  if (!Array.isArray(value) || value.length !== 3) {
    throw new AdapterError(
      "invalid_request",
      "constraints.minMissionMembers must be [n, n, n]",
      "constraints.minMissionMembers"
    );
  }
  const tuple = Array.from(value, (entry, index) =>
    integer(entry, `constraints.minMissionMembers[${index}]`, { min: 0, max: 5 })
  );
  if (tuple[0] + tuple[1] + tuple[2] > 5) {
    throw new AdapterError(
      "invalid_request",
      "constraints.minMissionMembers must sum to at most 5",
      "constraints.minMissionMembers"
    );
  }
  return tuple.some((entry) => entry > 0) ? tuple : null;
}

function parsePlay(goalInput, venue) {
  const readObject = (value, field) => {
    if (value === undefined || value === null) return {};
    if (typeof value !== "object" || Array.isArray(value)) {
      throw new AdapterError("invalid_request", `${field} must be an object`, field);
    }
    return value;
  };
  const accuracy = readObject(goalInput.accuracy, "goal.accuracy");
  const rawPlay = readObject(goalInput.play, "goal.play");
  if (rawPlay.kind === "stream") {
    if (Object.keys(accuracy).length > 0) {
      throw new AdapterError(
        "invalid_request",
        "goal.accuracy and goal.play.kind=stream are mutually exclusive",
        "goal.play"
      );
    }
    const stream = rawPlay.stream;
    if (!stream || typeof stream !== "object" || Array.isArray(stream)) {
      throw new AdapterError("invalid_request", "goal.play.stream must be an object", "goal.play.stream");
    }
    if (!Array.isArray(stream.frames) || stream.frames.length > MAX_STREAM_FRAMES) {
      throw new AdapterError(
        "invalid_request",
        `goal.play.stream.frames must be an array with at most ${MAX_STREAM_FRAMES} entries`,
        "goal.play.stream.frames"
      );
    }
    for (let i = 0; i < stream.frames.length; i++) {
      const frame = stream.frames[i];
      if (!Number.isInteger(frame) || frame < -MAX_ENGINE_INT - 1 || frame > MAX_ENGINE_INT) {
        throw new AdapterError(
          "invalid_request",
          "goal.play.stream.frames entries must be i32 integers",
          "goal.play.stream.frames"
        );
      }
    }
    if (stream.judged !== undefined && stream.judged !== null) {
      if (!Array.isArray(stream.judged) || stream.judged.length > MAX_STREAM_JUDGED) {
        throw new AdapterError(
          "invalid_request",
          `goal.play.stream.judged must be an array with at most ${MAX_STREAM_JUDGED} entries`,
          "goal.play.stream.judged"
        );
      }
      for (let i = 0; i < stream.judged.length; i++) {
        const row = stream.judged[i];
        if (!Array.isArray(row) || row.length !== 4) {
          throw new AdapterError(
            "invalid_request",
            "goal.play.stream.judged rows must be arrays of 4 i32 integers",
            "goal.play.stream.judged"
          );
        }
        for (let j = 0; j < 4; j++) {
          const cell = row[j];
          if (!Number.isInteger(cell) || cell < -MAX_ENGINE_INT - 1 || cell > MAX_ENGINE_INT) {
            throw new AdapterError(
              "invalid_request",
              "goal.play.stream.judged rows must be arrays of 4 i32 integers",
              "goal.play.stream.judged"
            );
          }
        }
      }
    }
    for (const key of Object.keys(rawPlay)) {
      if (key !== "kind" && key !== "stream") {
        throw new AdapterError("invalid_request", `goal.play.${clipText(key)} is not supported for stream play`, "goal.play");
      }
    }
    const cleanStream = {};
    for (const key of Object.keys(stream)) {
      if (key !== "frames" && key !== "judged") {
        throw new AdapterError(
          "invalid_request",
          `goal.play.stream.${clipText(key)} is not supported`,
          "goal.play.stream"
        );
      }
    }
    cleanStream.frames = Array.from(stream.frames);
    if (stream.judged !== undefined && stream.judged !== null) {
      cleanStream.judged = stream.judged.map((row) => Array.from(row));
    }
    return { kind: "stream", stream: cleanStream };
  }
  if (rawPlay.kind !== undefined && rawPlay.kind !== null && rawPlay.kind !== "pattern") {
    throw new AdapterError("invalid_request", "goal.play.kind must be pattern or stream", "goal.play.kind");
  }
  const input = { ...accuracy, ...rawPlay };
  const gekisou = ["battleLive", "missionLive", "arenaLive"].includes(venue);
  const fractions = {};
  for (const key of ["greatFraction", "goodFraction", "badFraction", "missFraction", "justFraction"]) {
    if (input[key] === undefined || input[key] === null) continue;
    const rawValue = input[key];
    let value;
    if (typeof rawValue === "number") {
      value = rawValue;
    } else if (typeof rawValue === "string") {
      const text = rawValue.trim();
      if (!/^(?:\d+(?:\.\d+)?|\.\d+)(?:[eE][+-]?\d+)?$/.test(text)) {
        throw new AdapterError(
          "invalid_request",
          `goal.play.${key} must be a number in [0,1]`,
          "goal.play"
        );
      }
      value = Number(text);
    } else {
      throw new AdapterError("invalid_request", `goal.play.${key} must be a number in [0,1]`, "goal.play");
    }
    if (!Number.isFinite(value) || value < 0 || value > 1) {
      throw new AdapterError("invalid_request", `goal.play.${key} must be in [0,1]`, "goal.play");
    }
    fractions[key] = value;
  }
  const great = fractions.greatFraction ?? 0;
  const good = fractions.goodFraction ?? 0;
  const bad = fractions.badFraction ?? 0;
  const miss = fractions.missFraction ?? 0;
  const explicitJust = fractions.justFraction ?? 0;
  if (great + good + bad + miss + (gekisou ? explicitJust : 0) > 1 + 1e-9) {
    throw new AdapterError(
      "invalid_request",
      gekisou
        ? "greatFraction + goodFraction + badFraction + missFraction + justFraction must not exceed 1"
        : "greatFraction + goodFraction + badFraction + missFraction must not exceed 1",
      "goal.play"
    );
  }
  if (gekisou && (good > 0 || bad > 0 || miss > 0)) {
    throw new AdapterError(
      "invalid_request",
      "goodFraction, badFraction and missFraction are only supported when Gekisou is off",
      "goal.play"
    );
  }
  if (!gekisou && (fractions.justFraction ?? 0) > 0) {
    // The AstrBot plugin fills justFraction as 1 - accuracy; non-Gekisou venues
    // have no Just judgement, so drop it instead of failing the request.
    delete fractions.justFraction;
  }
  const play = {};
  const hasMissEvery = input.missEvery !== undefined && input.missEvery !== null;
  const pattern = rawPlay.kind === "pattern" || hasMissEvery;
  if (pattern) {
    if (rawPlay.kind === "pattern" && !hasMissEvery) {
      throw new AdapterError(
        "invalid_request",
        "goal.play.missEvery is required for pattern play",
        "goal.play.missEvery"
      );
    }
    const just = fractions.justFraction ?? (gekisou ? Math.max(0, 1 - great - good - bad - miss) : 0);
    play.kind = "pattern";
    play.greatFraction = great;
    play.justFraction = just;
    play.missEvery = hasMissEvery
      ? integer(input.missEvery, "goal.play.missEvery", {
          min: 0,
          max: MAX_ENGINE_INT,
        })
      : 0;
    for (const [key, value] of [["goodFraction", good], ["badFraction", bad], ["missFraction", miss]]) {
      if (value > 0) play[key] = value;
    }
  } else {
    if (fractions.greatFraction !== undefined) play.greatFraction = great;
    for (const [key, value] of [["goodFraction", good], ["badFraction", bad], ["missFraction", miss]]) {
      if (value > 0) play[key] = value;
    }
    if (gekisou && fractions.justFraction !== undefined) play.justFraction = fractions.justFraction;
  }
  if (input.frameRate !== undefined && input.frameRate !== null) {
    const frameRate = integer(input.frameRate, "goal.play.frameRate", { min: 30, max: 120 });
    if (!FRAME_RATES.has(frameRate)) {
      throw new AdapterError(
        "invalid_request",
        "goal.play.frameRate must be one of 30, 60, 90, 120",
        "goal.play.frameRate"
      );
    }
    play.frameRate = frameRate;
  }
  if (input.cumulativeTiming !== undefined && input.cumulativeTiming !== null) {
    const timing = primitiveText(input.cumulativeTiming, "goal.play.cumulativeTiming").trim();
    if (!["nominal", "best", "worst"].includes(timing)) {
      throw new AdapterError(
        "invalid_request",
        "goal.play.cumulativeTiming must be nominal, best or worst",
        "goal.play.cumulativeTiming"
      );
    }
    if (timing !== "nominal") play.cumulativeTiming = timing;
  }
  return play;
}

function parseRoom(goalInput, eventMetric, venue) {
  if (goalInput.room !== undefined && goalInput.room !== null) {
    const raw = goalInput.room;
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      throw new AdapterError("invalid_request", "goal.room must be an object", "goal.room");
    }
    const mode = primitiveText(raw.mode, "goal.room.mode", { fallback: "battle" }).trim();
    if (!["battle", "solo"].includes(mode)) {
      throw new AdapterError("invalid_request", "goal.room.mode must be battle or solo", "goal.room.mode");
    }
    const players = integer(raw.players ?? 5, "goal.room.players", { min: 1, max: 5 });
    const othersAverageScore =
      raw.othersAverageScore === undefined || raw.othersAverageScore === null
        ? null
        : integer(raw.othersAverageScore, "goal.room.othersAverageScore", {
            min: 0,
            max: MAX_ENGINE_INT,
          });
    return { mode, players, othersAverageScore };
  }
  if (eventMetric && (venue === "battleLive" || venue === "arenaLive")) {
    return { mode: "battle", players: 5, othersAverageScore: null };
  }
  return null;
}

export function buildEngineRequest(request, dataset, catalog, nowMs = Date.now()) {
  if (!request || typeof request !== "object" || Array.isArray(request)) {
    throw new AdapterError("invalid_request", "request body must be a JSON object", "body");
  }
  if (request.goal !== undefined && request.goal !== null && (typeof request.goal !== "object" || Array.isArray(request.goal))) {
    throw new AdapterError("invalid_request", "goal must be an object", "goal");
  }
  const goalInput = request.goal && typeof request.goal === "object" ? request.goal : {};
  const rosterPreset = parseRosterPreset(goalInput);
  const { venue, metric: metricKind, challenge: challengeHint } = normalizeGoal(goalInput);
  const difficulty = normalizeDifficulty(request.difficulty ?? goalInput.difficulty);
  const k = integer(goalInput.k ?? 5, "goal.k", { min: 1, max: 20 });
  const timeLimitMs = integer(goalInput.timeLimitMs ?? 10_000, "goal.timeLimitMs", {
    min: 1_000,
    max: 10_000,
  });
  const aggregation = primitiveText(goalInput.aggregation, "goal.aggregation", { fallback: "expected" }).trim();
  if (!["expected", "maximum"].includes(aggregation)) {
    throw new AdapterError(
      "invalid_request",
      "goal.aggregation must be expected or maximum",
      "goal.aggregation"
    );
  }
  const multiSong = primitiveText(goalInput.multiSong, "goal.multiSong", { fallback: "individual" }).trim();
  if (!["individual", "mean"].includes(multiSong)) {
    throw new AdapterError(
      "invalid_request",
      "goal.multiSong must be individual or mean",
      "goal.multiSong"
    );
  }

  let eventId = null;
  const pickId = (primary, fallback) => {
    const isAbsent = (v) => v === undefined || v === null || v === 0 || v === "0";
    return !isAbsent(primary) ? primary : !isAbsent(fallback) ? fallback : null;
  };
  const rawEventId = pickId(request.eventId, goalInput.eventId);
  if (rawEventId !== null) {
    eventId = integer(rawEventId, "eventId", { min: 1 });
  }
  let songId = null;
  const rawSongId = pickId(request.songId, goalInput.songId);
  if (rawSongId !== null) {
    songId = integer(rawSongId, "songId", { min: 1 });
  }
  const musicIds = integerList(goalInput.musicIds, "goal.musicIds", { maxItems: MAX_MUSIC_IDS });
  if (musicIds.length > 0 && songId !== null) {
    throw new AdapterError(
      "invalid_request",
      "use either songId or goal.musicIds, not both",
      "songId"
    );
  }
  if (musicIds.length > 0 && venue === "power") {
    throw new AdapterError("invalid_request", `goal.musicIds is not supported for ${venue}`, "goal.musicIds");
  }
  if (musicIds.length > 0 && metricKind !== "score") {
    throw new AdapterError(
      "invalid_request",
      "goal.musicIds is only supported for score goals",
      "goal.musicIds"
    );
  }
  if (
    musicIds.length > 1 &&
    multiSong === "mean" &&
    (!["freeLive", "battleLive", "missionLive", "challengeLive"].includes(venue) ||
      metricKind !== "score" ||
      aggregation !== "expected")
  ) {
    throw new AdapterError(
      "invalid_request",
      "goal.multiSong=mean applies only to expected score on played live goals",
      "goal.multiSong"
    );
  }
  if (musicIds.length > 0 && venue === "challengeLive") {
    throw new AdapterError(
      "invalid_request",
      "cross-song challenge goals are not supported yet; pass a single song",
      "goal.musicIds"
    );
  }
  if (musicIds.length > 0 && venue === "skip" && challengeHint) {
    throw new AdapterError(
      "invalid_request",
      "goal.musicIds cannot be combined with a challenge song",
      "goal.musicIds"
    );
  }

  const needsChallenge = challengeHint;
  const challenge = needsChallenge
    ? resolveChallenge(catalog, goalInput, eventId, songId)
    : null;
  if (challenge) {
    if (eventId !== null && eventId !== challenge.eventId) {
      throw new AdapterError(
        "invalid_request",
        `challenge song ${challenge.id} belongs to event ${challenge.eventId}`,
        "eventId"
      );
    }
    eventId = eventId ?? challenge.eventId;
    if (songId !== null && songId !== challenge.musicId) {
      throw new AdapterError(
        "invalid_request",
        `challenge song ${challenge.id} is song ${challenge.musicId}`,
        "songId"
      );
    }
    songId = songId ?? challenge.musicId;
  }

  const eventMetric = EVENT_METRICS.has(metricKind);
  if (eventMetric && eventId === null) {
    throw new AdapterError("invalid_request", `${metricKind} requires eventId`, "eventId");
  }
  if (venue === "challengeLive" && metricKind === "challengePoints") {
    throw new AdapterError(
      "invalid_request",
      "challenge live spends CP; use freeLive/battle/mission for challengePoints",
      "goal.kind"
    );
  }
  if (venue !== "power" && songId === null && musicIds.length === 0) {
    throw new AdapterError("invalid_request", `${venue} requires songId`, "songId");
  }

  const event = eventId === null ? null : requireEvent(catalog, eventId);
  const songs = musicIds.length > 0 ? musicIds : songId === null ? [] : [songId];
  for (const id of songs) requireMusic(catalog, id, difficulty);

  const challengeScene = Boolean(challenge) && eventMetric;
  const consumption = integer(
    goalInput.consumption ?? (challengeScene ? 200 : 0),
    "goal.consumption",
    challengeScene ? { min: 0, max: 1600 } : { min: 0, max: 10 }
  );
  if (challengeScene && !CHALLENGE_COSTS.has(consumption)) {
    throw new AdapterError(
      "invalid_request",
      `challenge consumption must be one of ${[...CHALLENGE_COSTS].join(", ")}`,
      "goal.consumption"
    );
  }

  const goal = { kind: venue };
  if (venue !== "power") {
    goal.difficulty = difficulty;
    // ournotes-deck resolves the live song from challengeMusicId for
    // challengeLive, and treats musicId + challengeMusicId as exclusive on
    // skip. Only regular live/skip goals carry musicId/musicIds.
    if (venue === "challengeLive" || (venue === "skip" && challenge)) {
      // no musicId/musicIds here
    } else if (musicIds.length > 0) {
      goal.musicIds = musicIds;
    } else {
      goal.musicId = songId;
    }
  }
  if (challenge) goal.challengeMusicId = challenge.id;
  if (venue === "battleLive") {
    const rank = optionalInteger(goalInput.rank, "goal.rank", { min: 1, max: 5 }) ?? 1;
    if (goalInput.ranks !== undefined && goalInput.ranks !== null) {
      const ranks = integerList(goalInput.ranks, "goal.ranks");
      if (ranks.length !== 3 || ranks.some((value) => value < 1 || value > 5)) {
        throw new AdapterError("invalid_request", "goal.ranks must be three values in [1,5]", "goal.ranks");
      }
      goal.ranks = ranks;
    } else {
      goal.rank = rank;
    }
  }
  if (venue === "missionLive") {
    if (goalInput.ranks !== undefined && goalInput.ranks !== null) {
      const ranks = integerList(goalInput.ranks, "goal.ranks");
      if (ranks.length !== 3 || ranks.some((value) => value !== 1)) {
        throw new AdapterError("invalid_request", "missionLive only supports rank 1", "goal.ranks");
      }
    }
  }
  if (venue === "power") {
    if (goalInput.powerSong === true && songId !== null) {
      // Power reads only the song's attribute/tag bonuses; difficulty is not a Power field.
      goal.musicId = songId;
    }
    if (goalInput.eventParameter === true) goal.eventParameter = true;
  }
  if (musicIds.length > 1 && multiSong === "mean") goal.multiSong = "mean";

  const play = parsePlay(goalInput, venue);
  if ((venue === "skip" || venue === "power") && Object.keys(play).length > 0) {
    throw new AdapterError(
      "invalid_request",
      "play/accuracy are only supported for live goals",
      "goal.play"
    );
  }
  if (
    play.cumulativeTiming !== undefined &&
    (!["freeLive", "battleLive", "missionLive", "challengeLive"].includes(venue) ||
      ["battleLive", "missionLive", "arenaLive"].includes(venue) ||
      metricKind !== "score" ||
      aggregation !== "maximum")
  ) {
    throw new AdapterError(
      "invalid_request",
      "goal.play.cumulativeTiming applies only to maximum-aggregation score on non-Gekisou live goals",
      "goal.play.cumulativeTiming"
    );
  }
  if (Object.keys(play).length > 0) goal.play = play;

  let metric = null;
  if (metricKind === "score") {
    metric = { kind: "score" };
  } else if (metricKind === "eventPoints") {
    metric = { kind: "eventPoints", eventId, consumption };
  } else if (metricKind === "eventItems") {
    if (!event?.itemId) {
      throw new AdapterError("unknown_event_item", `event ${eventId} has no event item`, "eventId");
    }
    metric = {
      kind: "eventItems",
      eventId,
      resourceType: 1,
      resourceId: event.itemId,
      consumption,
    };
  } else if (metricKind === "challengePoints") {
    metric = { kind: "challengePoints", eventId, consumption };
  } else if (metricKind !== null) {
    throw new AdapterError("invalid_request", `unsupported metric ${metricKind}`, "goal.metric");
  }

  const room = parseRoom(goalInput, eventMetric, venue);

  const constraints = {};
  const leader = optionalInteger(goalInput.leader, "goal.leader", { min: 1 });
  if (leader !== null) constraints.leader = leader;
  const includeMembers = integerList(goalInput.includeMembers, "goal.includeMembers");
  if (includeMembers.length) constraints.includeMembers = includeMembers;
  const excludeMembers = integerList(goalInput.excludeMembers, "goal.excludeMembers");
  if (excludeMembers.length) constraints.excludeMembers = excludeMembers;
  const includeSnaps = integerList(goalInput.includeSnaps, "goal.includeSnaps");
  if (includeSnaps.length) constraints.includeSnaps = includeSnaps;
  const excludeSnaps = integerList(goalInput.excludeSnaps, "goal.excludeSnaps");
  if (excludeSnaps.length) constraints.excludeSnaps = excludeSnaps;
  if (goalInput.noSnaps === true) constraints.noSnaps = true;
  const bindings = parseBindings(goalInput.bindings);
  if (bindings.length) constraints.bindings = bindings;
  const minMissionMembers = parseMinMissionMembers(goalInput.minMissionMembers);
  if (minMissionMembers) constraints.minMissionMembers = minMissionMembers;

  const eventIds =
    event && (eventMetric || (venue === "skip" && challenge && metricKind === "score") || (venue === "power" && goal.eventParameter))
      ? [event.id]
      : null;
  const tickSentinel = `__TICKS_${randomUUID().replace(/-/g, "")}__`;
  const eventContext =
    event && eventMetric
      ? {
          rewardProjection: true,
          resultClock: {
            kind: venue === "skip" ? "skip" : "played",
            ...(venue === "skip" ? {} : { liveStartJstTicks: null }),
            serverNowJstTicks: tickSentinel,
          },
        }
      : null;

  const engineRequest = {
    format: "ournotes-deck.recommendation-request/2",
    goal,
    ...(metric ? { metric } : {}),
    aggregation,
    ...(eventIds ? { eventIds } : {}),
    ...(eventMetric ? { manualEvent: true } : {}),
    ...(eventContext ? { eventContext } : {}),
    ...(room ? { room } : {}),
    k,
    limits: { timeLimitMs },
    constraints,
  };

  let seedJson = null;
  if (goalInput.seedJson !== undefined && goalInput.seedJson !== null) {
    if (typeof goalInput.seedJson !== "string") {
      throw new AdapterError("invalid_request", "goal.seedJson must be a string", "goal.seedJson");
    }
    if (Buffer.byteLength(goalInput.seedJson, "utf8") > MAX_SEED_JSON_BYTES) {
      throw new AdapterError(
        "invalid_request",
        `goal.seedJson must be at most ${MAX_SEED_JSON_BYTES} bytes`,
        "goal.seedJson"
      );
    }
    seedJson = goalInput.seedJson;
  }
  const serialized = JSON.stringify(engineRequest);
  const token = JSON.stringify(tickSentinel);
  if (eventContext && !serialized.includes(token)) {
    throw new Error("eventContext tick placeholder was not serialized");
  }
  const text = eventContext ? serialized.replace(token, ticks(nowMs)) : serialized;
  return {
    request: engineRequest,
    requestText: text,
    timeLimitMs,
    kind: metricKind ?? venue,
    venue,
    skip: venue === "skip",
    rosterPreset,
    seedJson,
  };
}

function ticks(ms) {
  return (BigInt(Math.trunc(ms)) * 10000n + EPOCH_TICKS).toString();
}

function scalarId(value) {
  if (typeof value === "number") {
    return Number.isSafeInteger(value) && value > 0 ? value : null;
  }
  if (typeof value === "string" && /^\d+$/.test(value)) {
    const number = Number(value);
    return Number.isSafeInteger(number) && number > 0 ? number : null;
  }
  return null;
}

function scalarInt(value) {
  if (typeof value === "number" && Number.isFinite(value)) {
    const truncated = Math.trunc(value);
    return Number.isSafeInteger(truncated) ? truncated : null;
  }
  if (typeof value === "string" && /^-?\d+$/.test(value)) {
    const number = Number(value);
    return Number.isSafeInteger(number) ? number : null;
  }
  return null;
}

// buildCardMeta reads the player's card growth state so the bot can show
// Lv/R/Sk/Gk on the result image without shipping the whole save.
export function buildCardMeta(player, catalog) {
  const members = {};
  let memberEntries = 0;
  for (const card of player._memberCards ?? []) {
    const id = scalarId(card?._masterId ?? card?.masterId ?? card?.id);
    if (id === null) continue;
    if (!Object.hasOwn(members, id)) {
      if (memberEntries >= MAX_CARD_META_ENTRIES) break;
      memberEntries++;
    }
    const catalogCard = catalog?.memberCardById?.get(id) ?? null;
    const levels = catalog?.memberLevelByGroup?.get(catalogCard?.levelGroup) ?? [];
    const exp = scalarInt(card?._exp) ?? 0;
    let level = null;
    for (const entry of levels) {
      if (entry.exp <= exp) level = entry.level;
      else break;
    }
    members[id] = {
      id,
      characterId: catalogCard?.characterId ?? null,
      level,
      rank: scalarInt(card?._rank),
      awakeCount: scalarInt(card?._awakeCount),
      liveSkillLevel: scalarInt(card?._liveSkillLevel),
      performanceSkillLevel: scalarInt(card?._performanceSkillLevel),
    };
  }
  const supports = {};
  let supportEntries = 0;
  for (const card of player._supportCards ?? []) {
    const id = scalarId(card?._masterId ?? card?.masterId ?? card?.id);
    if (id === null) continue;
    if (!Object.hasOwn(supports, id)) {
      if (supportEntries >= MAX_CARD_META_ENTRIES) break;
      supportEntries++;
    }
    const catalogCard = catalog?.supportCardById?.get(id) ?? null;
    supports[id] = {
      id,
      characterIds: catalogCard?.characterIds ?? null,
      rank: scalarInt(card?._rank),
    };
  }
  return { members, supports };
}

export function compactResult(engineResult, meta) {
  const base = {
    status: engineResult.status ?? "unknown",
    engine: {
      name: meta.engineName ?? "ournotes-deck",
      version: meta.engineVersion ?? null,
      commit: meta.commit ?? null,
      source: meta.engineSource ?? OURNOTES_DECK_REPOSITORY,
      wasmSha256: meta.wasmSha256 ?? null,
    },
    dataset: { line: meta.line, region: meta.region, sha256: meta.datasetId },
    attribution: ATTRIBUTION,
    errors: engineResult.errors ?? [],
    missing: engineResult.missing ?? [],
  };
  if (base.status !== "ok" || !engineResult.result) return base;

  const result = engineResult.result;
  const proven = result.optimality?.proven === true;
  const teams = (result.teams ?? []).map((team) => {
    const leader = team.leader ?? {};
    const others = Array.isArray(team.others) ? team.others : [];
    return {
      rank: team.rank,
      // Deterministic searches leave rankCertified unset; a proven Top-K
      // certifies every returned rank, matching the old worker's output.
      rankCertified:
        typeof team.rankCertified === "boolean" ? team.rankCertified : proven,
      power: team.power ?? null,
      score: team.value?.score ?? null,
      payoff: team.value?.payoff?.score ?? null,
      payoffExact: team.value?.payoff?.exact ?? null,
      interval: team.value?.interval ?? null,
      payoffInterval: team.value?.payoff?.interval ?? null,
      bonusPercent: typeof team.bonusPercent === "number" ? team.bonusPercent : null,
      leader: { member: leader.member ?? null, snap: leader.snap ?? null },
      members: [leader.member ?? null, ...others.map((slot) => slot.member ?? null)],
      snaps: [leader.snap ?? null, ...others.map((slot) => slot.snap ?? null)],
      layout: team.layout ?? null,
      song: team.song ?? null,
      aggregate: team.aggregate ?? null,
      orders: team.orders ?? null,
      bestOrder: team.bestOrder ?? null,
      levels: team.levels ?? null,
      eventRewards: team.eventRewards ?? null,
    };
  });

  return {
    ...base,
    result: {
      phase: result.phase ?? null,
      exitReason: result.exitReason ?? null,
      elapsedMs: result.elapsedMs ?? null,
      proven,
      lowerBound: result.optimality?.lowerBound ?? null,
      upperBound: result.optimality?.upperBound ?? null,
      teams,
      coverage: result.coverage ?? null,
      account: { coversAllOwnedCards: result.account?.cards?.coversAllOwnedCards === true },
      goalKind: meta.venue ?? result.goal?.kind ?? null,
      goal: result.goal ?? null,
      metric: result.metric ?? null,
      levels: result.metric?.levels ?? null,
      aggregation: result.aggregation ?? null,
      play: result.goal?.play ?? result.goal?.accuracy ?? result.play ?? null,
      rosterPreset: meta.rosterPreset ?? null,
      cards: meta.cards ?? null,
    },
  };
}
