package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Save exports are gzip JSON capped at 8 MiB by the importer; never read
// more than that from the Open Platform even though other endpoints allow a
// larger generic body limit.
const maxSaveResponseBytes = 8 << 20

// OpenPlatform talks to StarMoe's developer API at
// https://passport.bdon.moe/api/open/v1 (or https://bdon.moe/api/open/v1).
type OpenPlatform struct {
	*HTTPClient
}

func NewOpenPlatform(base, key string, timeoutSeconds int, concurrency int, requestsPerSecond float64) *OpenPlatform {
	return &OpenPlatform{NewHTTPClient("starmoe-open-platform", base, key, timeoutOf(timeoutSeconds), concurrency, requestsPerSecond)}
}

func (o *OpenPlatform) moenotesPath(region string) string {
	return "moenotes/" + region
}

func (o *OpenPlatform) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/profile/"+url.PathEscape(profileID), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/profiles/"+joinEscaped(accountIDs), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/player/"+url.PathEscape(playerID)+"/favorites", nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/event/"+strconv.FormatInt(eventID, 10)+"/ranking/"+joinInts(ranks), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) ChallengeRanking(ctx context.Context, region string, challengeMusicID int64) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/event/challenge/" + strconv.FormatInt(challengeMusicID, 10) + "/ranking"
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) ChallengeTotalRanking(ctx context.Context, region string, eventID int64) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/event/" + strconv.FormatInt(eventID, 10) + "/challenge-total-ranking"
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) MusicRanking(ctx context.Context, region string, musicID int64) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/music/" + strconv.FormatInt(musicID, 10) + "/ranking"
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) ArenaRanking(ctx context.Context, region string, seasonID, rankingStart, rankingEnd int64, bandID *int64) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/arena/" + strconv.FormatInt(seasonID, 10) + "/ranking/" +
		strconv.FormatInt(rankingStart, 10) + "/" + strconv.FormatInt(rankingEnd, 10)
	if bandID != nil {
		path += "/band/" + strconv.FormatInt(*bandID, 10)
	}
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) ArenaDeckTrend(ctx context.Context, region string, seasonID, musicID int64) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/arena/" + strconv.FormatInt(seasonID, 10) +
		"/music/" + strconv.FormatInt(musicID, 10) + "/deck-trend"
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/event/"+strconv.FormatInt(eventID, 10)+"/deck/"+url.PathEscape(playerID), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) Circle(ctx context.Context, region, circleID string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/circle/"+url.PathEscape(circleID), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) CircleSearch(ctx context.Context, region, name string) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/circles/search/"+url.PathEscape(name), nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	body, err := o.get(ctx, o.moenotesPath(region)+"/gacha/"+strconv.FormatInt(gachaID, 10)+"/rates", nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	path := o.moenotesPath(region) + "/announcements"
	if tab != "" && strings.ToUpper(tab) != "ALL" {
		path += "/" + url.PathEscape(strings.ToUpper(tab))
	}
	body, err := o.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (o *OpenPlatform) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	return o.get(ctx, o.moenotesPath(region)+"/profile/"+url.PathEscape(profileID)+"/card/"+strconv.Itoa(page), nil, "image/png")
}

func (o *OpenPlatform) Save(ctx context.Context, saveServer, accountID string) ([]byte, error) {
	return o.do(ctx, http.MethodGet, "saves/"+url.PathEscape(saveServer)+"/"+url.PathEscape(accountID), nil, "application/gzip", nil, maxSaveResponseBytes)
}
