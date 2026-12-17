package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Gateway talks to the self-hosted moenotes-api HTTP gateway.
type Gateway struct {
	*HTTPClient
}

func NewGateway(base, key string, timeoutSeconds int, concurrency int, requestsPerSecond float64) *Gateway {
	return &Gateway{NewHTTPClient("moenotes-api", base, key, timeoutOf(timeoutSeconds), concurrency, requestsPerSecond)}
}

func (g *Gateway) Profile(ctx context.Context, region, profileID string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/profile/"+url.PathEscape(profileID), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) Profiles(ctx context.Context, region string, accountIDs []string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/profiles/"+joinEscaped(accountIDs), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) Favorites(ctx context.Context, region, playerID string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/player/"+url.PathEscape(playerID)+"/favorites", nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) EventRanking(ctx context.Context, region string, eventID int64, ranks []int) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/event/"+strconv.FormatInt(eventID, 10)+"/ranking/"+joinInts(ranks), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) ChallengeRanking(ctx context.Context, region string, challengeMusicID int64) (json.RawMessage, error) {
	path := "/v1/" + region + "/event/challenge/" + strconv.FormatInt(challengeMusicID, 10) + "/ranking"
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) ChallengeTotalRanking(ctx context.Context, region string, eventID int64) (json.RawMessage, error) {
	path := "/v1/" + region + "/event/" + strconv.FormatInt(eventID, 10) + "/challenge-total-ranking"
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) MusicRanking(ctx context.Context, region string, musicID int64) (json.RawMessage, error) {
	path := "/v1/" + region + "/music/" + strconv.FormatInt(musicID, 10) + "/ranking"
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) ArenaRanking(ctx context.Context, region string, seasonID, rankingStart, rankingEnd int64, bandID *int64) (json.RawMessage, error) {
	path := "/v1/" + region + "/arena/" + strconv.FormatInt(seasonID, 10) + "/ranking/" +
		strconv.FormatInt(rankingStart, 10) + "/" + strconv.FormatInt(rankingEnd, 10)
	if bandID != nil {
		path += "/band/" + strconv.FormatInt(*bandID, 10)
	}
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) ArenaDeckTrend(ctx context.Context, region string, seasonID, musicID int64) (json.RawMessage, error) {
	path := "/v1/" + region + "/arena/" + strconv.FormatInt(seasonID, 10) +
		"/music/" + strconv.FormatInt(musicID, 10) + "/deck-trend"
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) EventDeck(ctx context.Context, region string, eventID int64, playerID string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/event/"+strconv.FormatInt(eventID, 10)+"/deck/"+url.PathEscape(playerID), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) Circle(ctx context.Context, region, circleID string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/circle/"+url.PathEscape(circleID), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) CircleSearch(ctx context.Context, region, name string) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/circles/search/"+url.PathEscape(name), nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) GachaRates(ctx context.Context, region string, gachaID int64) (json.RawMessage, error) {
	body, err := g.get(ctx, "/v1/"+region+"/gacha/"+strconv.FormatInt(gachaID, 10)+"/rates", nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) Announcements(ctx context.Context, region, tab string) (json.RawMessage, error) {
	path := "/v1/" + region + "/announcements"
	if tab != "" && strings.ToUpper(tab) != "ALL" {
		path += "/" + url.PathEscape(strings.ToUpper(tab))
	}
	body, err := g.get(ctx, path, nil, "application/json")
	return json.RawMessage(body), err
}

func (g *Gateway) ProfileCard(ctx context.Context, region, profileID string, page int) ([]byte, error) {
	return g.get(ctx, "/v1/"+region+"/profile/"+url.PathEscape(profileID)+"/card/"+strconv.Itoa(page), nil, "image/png")
}

// Save is deliberately absent from the gateway contract. StarMoe Box uploads to
// starmoe-api, and saves are read through the Open Platform.
func (g *Gateway) Save(context.Context, string, string) ([]byte, error) {
	return nil, &Error{Status: http.StatusNotImplemented, Code: "unsupported", Message: "moenotes-api has no save endpoint; use the StarMoe Open Platform", Upstream: g.Name()}
}

func joinInts(values []int) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, strconv.Itoa(v))
	}
	return strings.Join(parts, ",")
}

// joinEscaped escapes each comma-separated path segment independently.
func joinEscaped(values []string) string {
	parts := make([]string, 0, len(values))
	for _, v := range values {
		parts = append(parts, url.PathEscape(v))
	}
	return strings.Join(parts, ",")
}
