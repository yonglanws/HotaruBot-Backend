package model

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// FlexibleInt64 accepts both JSON numbers and decimal strings. The game gateway
// serialises int64 as strings; tests and other callers may send numbers.
type FlexibleInt64 int64

func (f *FlexibleInt64) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		*f = 0
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return fmt.Errorf("invalid int64 string %q: %w", s, err)
		}
		*f = FlexibleInt64(v)
		return nil
	}
	var v int64
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	*f = FlexibleInt64(v)
	return nil
}

func (f FlexibleInt64) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(f), 10)), nil
}

type ProfileCard struct {
	Slot          int      `json:"slot,omitempty"`
	Name          string   `json:"name,omitempty"`
	ThumbnailURLs []string `json:"thumbnailUrls,omitempty"`
	Pages         int      `json:"pages"`
}

type FavoriteMemberCard struct {
	CardID                int64 `json:"cardId,omitempty"`
	Exp                   int64 `json:"exp,omitempty"`
	AwakeCount            int   `json:"awakeCount,omitempty"`
	CardRank              int   `json:"cardRank,omitempty"`
	LiveSkillLevel        int   `json:"liveSkillLevel,omitempty"`
	PerformanceSkillLevel int   `json:"performanceSkillLevel,omitempty"`
}

// Profile is the normalised public profile returned by /v1/profile.
type Profile struct {
	Region             string             `json:"region"`
	ProfileID          string             `json:"profileId"`
	PlayerID           string             `json:"playerId"`
	Name               string             `json:"name"`
	RankExp            int64              `json:"rankExp"`
	LastUpdatedAt      int64              `json:"lastUpdatedAt"`
	ProfileCard        ProfileCard        `json:"profileCard"`
	FavoriteMemberCard FavoriteMemberCard `json:"favoriteMemberCard"`
}

// CanonicalQQPlatform is the stable platform key for QQ senders identified by
// their QQ number. It intentionally ignores which AstrBot adapter instance
// (aiocqhttp / qq_official) delivered the message, matching Haruki's
// "qq" + platform_user_id identity.
const CanonicalQQPlatform = "qq"

// RequestScope is asserted by the authenticated application, not by the save owner verifier.
type RequestScope struct {
	Platform string
	Sender   string
	Region   string
	Audience string
}

func validScopePlatform(platform string) bool {
	if platform == CanonicalQQPlatform {
		return true
	}
	if len(platform) != 32 || !strings.HasPrefix(platform, "bot:") {
		return false
	}
	_, err := hex.DecodeString(platform[4:])
	return err == nil
}

// ValidSenderID checks a chat-platform sender identifier. It rejects values
// that could change the path of a URL built from the sender (dot segments and
// separators) while allowing normal numeric, openid, and hashed IDs.
func ValidSenderID(value string) bool {
	if value == "" || value == "default" || len(value) > 128 || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	if value == "." || value == ".." || strings.ContainsAny(value, "/\\%?#") {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || r == ',' {
			return false
		}
	}
	return true
}

// ValidPlayerID checks an opaque upstream player identifier used as one URL
// path segment. It rejects dot segments, separators, and percent signs so the
// value cannot change the target path on an upstream server or proxy.
func ValidPlayerID(value string) bool {
	if value == "" || len(value) > 128 || value == "." || value == ".." || strings.Contains(value, "..") {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '-' || r == '_' || r == '.' || r == '~') {
			return false
		}
	}
	return true
}

func (s RequestScope) Valid() bool {
	if !validScopePlatform(s.Platform) || !ValidSenderID(s.Sender) {
		return false
	}
	region, ok := NormalizeRegion(s.Region)
	return s.Region == "" || ok && s.Region == region
}

func (s RequestScope) Private() bool {
	return s.Valid() && s.Region != "" && s.Audience == "private"
}

// DeckLookup reports whether a scope may look up deck jobs for its sender.
// Deck jobs are allowed from both private and group chats because they only
// expose the sender's own verified save through the deck result.
func (s RequestScope) DeckLookup() bool {
	return s.Valid() && (s.Audience == "private" || s.Audience == "group")
}

// Deck reports whether a scope may access deck endpoints that also require a
// concrete region. Group scope is limited to these deck paths; importing and
// reading private save summaries still require Private().
func (s RequestScope) Deck() bool {
	return s.DeckLookup() && s.Region != ""
}

// Binding maps one chat-platform user to one game profile in one region.
// Multiple bindings may exist per (platform, platformUserId, region); at most
// one per region has IsPrimary=true.
type Binding struct {
	ID             int64     `json:"id"`
	Platform       string    `json:"platform"`
	PlatformUserID string    `json:"platformUserId"`
	Region         string    `json:"region"`
	ProfileID      string    `json:"profileId"`
	PlayerID       string    `json:"playerId,omitempty"`
	DisplayName    string    `json:"displayName,omitempty"`
	SlotOrder      int       `json:"slotOrder"`
	IsPrimary      bool      `json:"isPrimary"`
	CreatedAt      time.Time `json:"createdAt"`
	Generation     int64     `json:"generation"`
	// ProofPlatform is the platform value used to derive the StarMoe owner
	// subject when this binding's save proof was minted. Legacy rows migrated
	// from adapter-hashed namespaces keep their old value so existing proofs
	// remain valid; empty means Platform.
	ProofPlatform string `json:"-"`
}

// DeleteBindingResult reports the outcome of unbinding and any automatic
// primary-slot promotion within the same region.
type DeleteBindingResult struct {
	Deleted           bool  `json:"deleted"`
	PromotedBindingID int64 `json:"promotedBindingId,omitempty"`
}

// UserPreference stores per-user cross-region settings such as default region.
type UserPreference struct {
	Platform       string    `json:"platform"`
	PlatformUserID string    `json:"platformUserId"`
	DefaultRegion  string    `json:"defaultRegion"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

// SaveOwnerSubject is the exact private target for which the verifier must
// have independent evidence. AppID comes from server configuration.
type SaveOwnerSubject struct {
	AppID     string
	Platform  string
	Sender    string
	Region    string
	ProfileID string
}

type SaveOwnerGrant struct {
	Subject           SaveOwnerSubject
	DownloadAccountID string
	ProofVersion      string
	// SaveVersion is the verifier's current content hash for the save. Empty
	// means the verifier does not report versions (legacy/mock modes).
	SaveVersion string
	// UploadedAt is when the save content last changed (Unix milliseconds).
	UploadedAt int64
}

// SameIdentity compares the authorization-relevant grant fields. UploadedAt is
// diagnostic metadata and must not invalidate an otherwise identical proof.
func (g SaveOwnerGrant) SameIdentity(other SaveOwnerGrant) bool {
	return g.Subject == other.Subject && g.DownloadAccountID == other.DownloadAccountID &&
		g.ProofVersion == other.ProofVersion && g.SaveVersion == other.SaveVersion
}

// SaveSnapshot pins a verified owner and an eligible snapshot, if one exists.
// This is an internal storage selector; only SaveAccess/SaveRevision go on the wire.
type SaveSnapshot struct {
	BindingID  int64
	Generation int64
	Grant      SaveOwnerGrant
	Version    int64
	// SourceVersion is the source_version stored with the selected snapshot.
	SourceVersion string
}

// Same compares the snapshot selector while treating the diagnostic UploadedAt
// field as non-identity metadata.
func (s SaveSnapshot) Same(other SaveSnapshot) bool {
	return s.BindingID == other.BindingID && s.Generation == other.Generation &&
		s.Version == other.Version && s.SourceVersion == other.SourceVersion &&
		s.Grant.SameIdentity(other.Grant)
}

type SaveRevision struct {
	Generation      int64  `json:"generation"`
	SnapshotVersion int64  `json:"snapshotVersion"`
	ProofVersion    string `json:"proofVersion"`
}

func (s SaveSnapshot) Revision() SaveRevision {
	return SaveRevision{s.Generation, s.Version, s.Grant.ProofVersion}
}

type SaveAccess struct {
	BindingID int64  `json:"bindingId"`
	Region    string `json:"region"`
	ProfileID string `json:"profileId"`
	SaveRevision
	// Stale is true when the verifier reports a different save version than
	// the stored snapshot. Callers must refresh before reading stale data.
	Stale bool `json:"stale"`
	// SaveVersion is the verifier's current content hash when reported.
	SaveVersion string `json:"saveVersion,omitempty"`
}

// InventorySummary is the small derived view of a save. The raw player JSON
// is encrypted separately and never returned by the API.
type InventorySummary struct {
	BindingID int64 `json:"bindingId"`
	SaveRevision
	Region           string         `json:"region"`
	ProfileID        string         `json:"profileId"`
	Name             string         `json:"name,omitempty"`
	SaveServer       string         `json:"saveServer"`
	AccountID        string         `json:"accountId"`
	SHA256           string         `json:"sha256"`
	ImportedAt       time.Time      `json:"importedAt"`
	Counts           map[string]int `json:"counts"`
	MemberCardCount  int            `json:"memberCardCount"`
	SupportCardCount int            `json:"supportCardCount"`
	MemberCardIDs    []int64        `json:"memberCardIds,omitempty"`
	SupportCardIDs   []int64        `json:"supportCardIds,omitempty"`
	TopLevelKeys     []string       `json:"topLevelKeys"`
}

type SongProgressEntry struct {
	MusicID    int64  `json:"musicId"`
	Difficulty string `json:"difficulty"`
	Status     int    `json:"status"`
}

type OwnedCardProgress struct {
	MasterID int64 `json:"masterId"`
	Exp      int64 `json:"exp"`
	Awake    int   `json:"awake,omitempty"`
	Rank     int   `json:"rank"`
}

// DeckProgress is one saved deck from the player's own save, used as a
// fallback when the public event-deck API is unavailable. It never contains
// raw save rows beyond the selected card master IDs.
type DeckProgress struct {
	Name               string  `json:"name,omitempty"`
	MemberCardIDs      []int64 `json:"memberCardIds,omitempty"`
	SupportCardIDs     []int64 `json:"supportCardIds,omitempty"`
	LeaderMemberCardID int64   `json:"leaderMemberCardId,omitempty"`
	Source             string  `json:"source,omitempty"`
}

// SaveProgression is the extracted progression summary from an encrypted save,
// used to render player profile cards and song progress without returning raw _player.
type SaveProgression struct {
	BindingID int64 `json:"bindingId"`
	SaveRevision
	Region               string              `json:"region"`
	ProfileID            string              `json:"profileId"`
	AccountID            string              `json:"accountId"`
	SHA256               string              `json:"sha256"`
	ImportedAt           time.Time           `json:"importedAt"`
	CharacterExps        map[string]int64    `json:"characterExps"`
	SongProgress         []SongProgressEntry `json:"songProgress"`
	HighScores           map[string]int64    `json:"highScores"`
	TopHighScoreRatings  map[string]int64    `json:"topHighScoreRatings"`
	SongHighScoreRatings map[string]int64    `json:"songHighScoreRatings"`
	MemberCards          []OwnedCardProgress `json:"memberCards"`
	SupportCards         []OwnedCardProgress `json:"supportCards"`
	ArenaRanks           map[string]int64    `json:"arenaRanks"`
	ArenaLP              map[string]int64    `json:"arenaLp"`
	ArenaPresent         bool                `json:"arenaPresent"`
	MissionStageCounts   map[string]int      `json:"missionStageCounts"`
	Deck                 *DeckProgress       `json:"deck,omitempty"`
}

// DeckJobRef excludes every private result/status field. It is used to locate
// the exact scoped snapshot before the payload can be read.
type DeckJobRef struct {
	BindingID int64
	Region    string
	SaveRevision
}

type DeckJob struct {
	SaveRevision
	ID         string          `json:"id"`
	BindingID  int64           `json:"bindingId"`
	Region     string          `json:"region"`
	EventID    int64           `json:"eventId"`
	SongID     int64           `json:"songId,omitempty"`
	Difficulty string          `json:"difficulty,omitempty"`
	Goal       json.RawMessage `json:"goal,omitempty"`
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

var validRegions = map[string]struct{}{
	"tw": {}, "jp": {}, "en": {}, "kr": {},
}

func ValidRegion(region string) bool {
	_, ok := validRegions[strings.ToLower(strings.TrimSpace(region))]
	return ok
}

// NormalizeRegion lowercases and validates a region.
func NormalizeRegion(region string) (string, bool) {
	r := strings.ToLower(strings.TrimSpace(region))
	return r, ValidRegion(r)
}

// ValidateProfileID checks only the digit shape. Whether the player exists or
// is public is decided by the upstream 404. The value must already be trimmed
// and stripped of any leading '#' by the caller.
func ValidateProfileID(region, value string) bool {
	id := value
	if id == "" || strings.HasPrefix(id, "0") {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	switch region {
	case "tw":
		return len(id) == 11 && id[0] == '2'
	case "en":
		return len(id) == 11 && id[0] == '3'
	case "kr":
		return len(id) == 11 && id[0] == '4'
	case "jp":
		if len(id) > 19 {
			return false
		}
		if len(id) == 19 && id > "9223372036854775807" {
			return false
		}
		return true
	default:
		return false
	}
}

// InferRegion returns the region of a bare 11-digit international profile id.
func InferRegion(value string) (string, bool) {
	id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#"))
	if len(id) != 11 {
		return "", false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return "", false
		}
	}
	switch id[0] {
	case '2':
		return "tw", true
	case '3':
		return "en", true
	case '4':
		return "kr", true
	default:
		return "", false
	}
}

// SaveServer maps a public region to the Open Platform save namespace.
func SaveServer(region string) string {
	if region == "jp" {
		return "jp"
	}
	return "intl"
}
