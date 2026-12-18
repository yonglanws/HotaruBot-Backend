// Package ranking implements the standalone ranking history service
// (moenotes-ranking): the event calendar, the gateway sampler, the SQLite
// sample store and the read API. It is a separate process from the cloud API
// and shares only the upstream client and the model helpers.
package ranking

// Event is one row of the ranking event calendar. Times are Unix seconds (UTC).
// HasSamples/LastSampleAt are read-only projections of ranking_sampler_state.
type Event struct {
	Region         string `json:"region"`
	EventID        int64  `json:"eventId"`
	Name           string `json:"name"`
	EventType      int    `json:"eventType"`
	StartAt        int64  `json:"startAt"`
	EndAt          int64  `json:"endAt"`
	DisplayEndAt   int64  `json:"displayEndAt"`
	RankingEnabled bool   `json:"rankingEnabled"`
	Source         string `json:"-"`
	UpdatedAt      int64  `json:"-"`
	HasSamples     bool   `json:"hasSamples"`
	LastSampleAt   int64  `json:"lastSampleAt"`
}

// Sample is one stored tier score. Player names and IDs are never stored.
type Sample struct {
	Region    string
	EventID   int64
	Rank      int
	Score     int64
	SampledAt int64
	Source    string // gateway | heartbeat | manual | final
	Anomaly   string // rounded_point | score_drop | ...
}

// PollLog is one sampling attempt. It is the only source for coverage and gaps.
type PollLog struct {
	Region         string
	EventID        int64
	PolledAt       int64
	IntervalSecond int
	DurationMS     int64
	TiersRequested int
	TiersReturned  int
	Result         string // ok | error
	ErrorCode      string
}

// State is the persisted sampler state for one event.
type State struct {
	Region              string
	EventID             int64
	LastAttemptAt       int64
	LastSuccessAt       int64
	ConsecutiveFailures int
	NextDueAt           int64
	IntervalSecond      int
	IntervalOverride    int
	LastError           string
}

// LineTier is one tier of the current-line response. A missing tier has a null
// score and never borrows a neighbour's points.
type LineTier struct {
	Rank         int    `json:"rank"`
	Score        *int64 `json:"score"`
	PrevScore    *int64 `json:"prevScore"`
	PrevScoreAt  *int64 `json:"prevScoreAt"`
	Delta        *int64 `json:"delta"`
	SpeedPerHour *int64 `json:"speedPerHour"`
	SampledAt    *int64 `json:"sampledAt"`
	Missing      bool   `json:"missing,omitempty"`
}

// LineResponse is GET /v1/events/{region}/{eventID}/line.
type LineResponse struct {
	Region       string     `json:"region"`
	EventID      int64      `json:"eventId"`
	EventName    string     `json:"eventName"`
	WindowKnown  bool       `json:"windowKnown"`
	StartAt      int64      `json:"startAt,omitempty"`
	EndAt        int64      `json:"endAt,omitempty"`
	SampledAt    int64      `json:"sampledAt"`
	Stale        bool       `json:"stale"`
	StaleSeconds int64      `json:"staleSeconds"`
	Tiers        []LineTier `json:"tiers"`
}

// HistoryPoint is one point of a series.
type HistoryPoint struct {
	T     int64 `json:"t"`
	Score int64 `json:"score"`
}

// HistorySeries is one rank's curve.
type HistorySeries struct {
	Rank   int            `json:"rank"`
	Points []HistoryPoint `json:"points"`
}

// Gap is a stretch with no successful poll. It describes sampler downtime, not
// a tier that the upstream omitted.
type Gap struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

// HistoryResponse is GET /v1/events/{region}/{eventID}/history.
type HistoryResponse struct {
	Region        string          `json:"region"`
	EventID       int64           `json:"eventId"`
	Step          string          `json:"step"`
	From          int64           `json:"from"`
	To            int64           `json:"to"`
	Coverage      float64         `json:"coverage"`
	Downsampled   bool            `json:"downsampled"`
	Series        []HistorySeries `json:"series"`
	Gaps          []Gap           `json:"gaps"`
	GapsAvailable bool            `json:"gapsAvailable"`
	GapsTruncated bool            `json:"gapsTruncated"`
}
