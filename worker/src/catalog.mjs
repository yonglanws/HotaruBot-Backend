const DIFFICULTIES = ["easy", "normal", "hard", "expert"];

function tableRows(data, name) {
  const table = data.master?.[name];
  if (!table || !Array.isArray(table.columns) || !Array.isArray(table.rows)) return [];
  const columns = table.columns
    .map((column, index) => [column, index])
    .filter(([column]) => typeof column === "string");
  return table.rows
    .filter((row) => Array.isArray(row))
    .map((row) => Object.fromEntries(columns.map(([column, index]) => [column.replace(/^_/, ""), row[index]])));
}

function levelTable(data, name) {
  const byGroup = new Map();
  for (const row of tableRows(data, name)) {
    if (!Number.isInteger(row.group) || !Number.isInteger(row.level) || !Number.isFinite(row.exp)) continue;
    const list = byGroup.get(row.group) ?? [];
    list.push({ level: row.level, exp: row.exp });
    byGroup.set(row.group, list);
  }
  for (const list of byGroup.values()) list.sort((a, b) => a.exp - b.exp || a.level - b.level);
  return byGroup;
}

export function buildCatalog(data) {
  const scoreIds = new Set(
    (data.charts ?? []).map((chart) => chart.scoreId).filter((id) => Number.isInteger(id))
  );
  const events = tableRows(data, "MasterEvent").map((row) => ({
    id: row.id,
    itemId: row.eventItemId ?? null,
    eventType: row.eventType ?? null,
    startAt: row.startAt ?? null,
    endAt: row.endAt ?? null,
    nameTextId: row.nameTextId ?? null,
  }));
  const musics = tableRows(data, "MasterLiveMusic").map((row) => {
    const difficultyIds = {
      easy: row.easyID,
      normal: row.normalID,
      hard: row.hardID,
      expert: row.expertID,
    };
    const difficulties = DIFFICULTIES.filter((difficulty) =>
      scoreIds.has(Number(difficultyIds[difficulty]))
    );
    const missions = [row.gekisouMission1, row.gekisouMission2, row.gekisouMission3];
    const hasLuck = missions.some((mission) => mission === 2)
      ? true
      : missions.every((mission) => mission === 1 || mission === 3)
        ? false
        : null;
    return {
      id: row.id,
      musicType: row.musicType ?? null,
      difficulties,
      scoreIds: difficultyIds,
      hasLuck,
    };
  });
  const challengeMusics = tableRows(data, "MasterChallengeMusic").map((row) => ({
    id: row.id,
    eventId: row.eventId ?? null,
    musicId: row.liveMusicId ?? null,
    musicType: row.musicType ?? null,
    missions: [
      row.gekisouMission1 ?? 0,
      row.gekisouMission2 ?? 0,
      row.gekisouMission3 ?? 0,
    ],
  }));
  const arenaMusics = tableRows(data, "MasterArenaMusic").map((row) => ({
    id: row.id,
    musicId: row.liveMusicId ?? null,
  }));
  const memberCards = tableRows(data, "MasterMemberCard").map((row) => ({
    id: row.id,
    characterId: row.characterID ?? null,
    rarity: row.rarity ?? null,
    cardType: row.cardType ?? null,
    levelGroup: row.memberCardLevelGroup ?? null,
    awakeGroup: row.memberCardAwakeGroup ?? null,
    rankGroup: row.memberCardRankGroup ?? null,
  }));
  const supportCards = tableRows(data, "MasterSupportCard").map((row) => ({
    id: row.id,
    characterIds: row.characterIDs ?? null,
    rarity: row.rarity ?? null,
    cardType: row.cardType ?? null,
    levelGroup: row.supportCardLevelGroup ?? null,
    rankGroup: row.supportCardRankGroup ?? null,
  }));

  const challengeByEvent = new Map();
  for (const music of challengeMusics) {
    if (!Number.isInteger(music.eventId)) continue;
    const list = challengeByEvent.get(music.eventId) ?? [];
    list.push(music);
    challengeByEvent.set(music.eventId, list);
  }

  const memberLevelByGroup = levelTable(data, "MasterMemberCardLevel");
  const supportLevelByGroup = levelTable(data, "MasterSupportCardLevel");

  const memberAwakeMaxByGroup = new Map();
  for (const row of tableRows(data, "MasterMemberCardAwake")) {
    if (!Number.isInteger(row.group) || !Number.isInteger(row.awakeCount)) continue;
    const prev = memberAwakeMaxByGroup.get(row.group) ?? 0;
    if (row.awakeCount > prev) memberAwakeMaxByGroup.set(row.group, row.awakeCount);
  }

  const memberRankMaxByGroup = new Map();
  for (const row of tableRows(data, "MasterMemberCardRank")) {
    if (!Number.isInteger(row.group) || !Number.isInteger(row.rank)) continue;
    const prev = memberRankMaxByGroup.get(row.group) ?? 0;
    if (row.rank > prev) memberRankMaxByGroup.set(row.group, row.rank);
  }

  const memberLevelLimitByRarityAwake = new Map();
  for (const row of tableRows(data, "MasterMemberCardLevelLimit")) {
    if (!Number.isInteger(row.rarity) || !Number.isInteger(row.awakeCount) || !Number.isInteger(row.limitLevel)) continue;
    const key = `${row.rarity}:${row.awakeCount}`;
    const prev = memberLevelLimitByRarityAwake.get(key) ?? 0;
    if (row.limitLevel > prev) memberLevelLimitByRarityAwake.set(key, row.limitLevel);
  }

  const supportRankMaxByGroup = new Map();
  for (const row of tableRows(data, "MasterSupportCardRank")) {
    if (!Number.isInteger(row.group) || !Number.isInteger(row.rank)) continue;
    const prev = supportRankMaxByGroup.get(row.group);
    if (!prev || row.rank > prev.rank) {
      supportRankMaxByGroup.set(row.group, {
        rank: row.rank,
        limitLevel: Number.isInteger(row.limitLevel) ? row.limitLevel : null,
      });
    }
  }

  return {
    events,
    musics,
    challengeMusics,
    arenaMusics,
    memberCards,
    supportCards,
    eventById: new Map(events.map((event) => [event.id, event])),
    musicById: new Map(musics.map((music) => [music.id, music])),
    challengeById: new Map(challengeMusics.map((music) => [music.id, music])),
    challengeByEvent,
    memberCardById: new Map(memberCards.map((card) => [card.id, card])),
    supportCardById: new Map(supportCards.map((card) => [card.id, card])),
    memberLevelByGroup,
    supportLevelByGroup,
    memberAwakeMaxByGroup,
    memberRankMaxByGroup,
    memberLevelLimitByRarityAwake,
    supportRankMaxByGroup,
  };
}

export function summarizeCatalog(catalog) {
  return {
    events: catalog.events,
    musics: catalog.musics.map(({ id, difficulties, scoreIds, hasLuck, musicType }) => ({
      id,
      difficulties,
      scoreIds,
      hasLuck,
      musicType: musicType ?? null,
    })),
    challengeMusics: catalog.challengeMusics,
    arenaMusics: catalog.arenaMusics,
    memberCards: catalog.memberCards,
    supportCards: catalog.supportCards,
  };
}

export { DIFFICULTIES };
