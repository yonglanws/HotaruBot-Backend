package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/store"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

const bindingLinkMaxAccounts = 5
const bindingLinkDefaultCooldown = 30 * time.Second

var ErrBindingLinksDisabled = errors.New("MoeNotes binding links are disabled")

// BindingLinkRateLimitError is returned when a sender starts pairing links
// faster than BindingLinkCooldown. RetryAfter is rounded up to whole seconds.
type BindingLinkRateLimitError struct {
	RetryAfter time.Duration
}

func (e *BindingLinkRateLimitError) Error() string {
	return "binding link request is too frequent"
}

type keyedLock struct {
	refs  int
	token chan struct{}
}

type keyedLocker struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

// lock serializes work for one key and removes idle map entries. It is the
// non-cancellable convenience form for short critical sections.
func (k *keyedLocker) lock(key string) func() {
	unlock, _ := k.lockContext(context.Background(), key)
	return unlock
}

// lockContext serializes work for one key while allowing a waiter to stop
// waiting when its request context is canceled. A canceled waiter never holds
// the key, so it must not run the protected mutation.
func (k *keyedLocker) lockContext(ctx context.Context, key string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*keyedLock)
	}
	entry := k.locks[key]
	if entry == nil {
		entry = &keyedLock{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		k.locks[key] = entry
	}
	entry.refs++
	k.mu.Unlock()
	select {
	case <-entry.token:
		var once sync.Once
		return func() {
			once.Do(func() {
				entry.token <- struct{}{}
				k.mu.Lock()
				entry.refs--
				if entry.refs == 0 {
					delete(k.locks, key)
				}
				k.mu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		k.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
		return nil, ctx.Err()
	}
}

var bindingTicketPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
var bindingAccountPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func bindingLinkDigest(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return fmt.Sprintf("%x", sum[:])
}

func (s *Service) bindingLinkScope(ctx context.Context) (model.RequestScope, error) {
	scope, ok := requestScope(ctx)
	if !ok || !scope.Valid() || scope.Audience != "private" || scope.Region != "" {
		return model.RequestScope{}, ErrProofRequired
	}
	return scope, nil
}

func (s *Service) StartBindingLink(ctx context.Context) (model.BindingInvitation, error) {
	var empty model.BindingInvitation
	scope, err := s.bindingLinkScope(ctx)
	if err != nil {
		return empty, err
	}
	provider, err := s.saveLinkProvider()
	if err != nil {
		return empty, err
	}
	base := strings.TrimRight(strings.TrimSpace(s.cfg.OpenPlatformInvite), "/")
	if base == "" || base == "https://bdon.moe/open-platform" {
		base = "https://bdon.moe/account"
	}
	inviteURL, err := url.Parse(base)
	if err != nil || inviteURL.Scheme != "https" || inviteURL.Host == "" || inviteURL.User != nil ||
		inviteURL.RawQuery != "" || inviteURL.Fragment != "" {
		return empty, fmt.Errorf("invalid binding invite URL")
	}
	clientID := strings.TrimSpace(s.cfg.OpenPlatformClientID)
	subject := s.subjectForBindingLink(scope)

	// Serialize starts per sender so concurrent retries cannot replace a
	// just-created pending ticket. Rejecting must leave the current ticket and
	// completion receipt untouched.
	unlock, err := s.bindingLinkLocks.lockContext(ctx, scope.Platform+"\x00"+scope.Sender)
	if err != nil {
		return empty, err
	}
	defer unlock()
	cooldown := s.cfg.BindingLinkCooldown
	if cooldown <= 0 {
		cooldown = bindingLinkDefaultCooldown
	}
	now := time.Now().UTC()
	lastState, startedAt, err := s.store.BindingLinkLast(ctx, scope)
	if err == nil && lastState == "pending" {
		elapsed := now.Sub(startedAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed < cooldown {
			remaining := cooldown - elapsed
			seconds := int((remaining + time.Second - 1) / time.Second)
			if seconds < 1 {
				seconds = 1
			}
			return empty, &BindingLinkRateLimitError{RetryAfter: time.Duration(seconds) * time.Second}
		}
	} else if err != nil && !errors.Is(err, store.ErrNotFound) {
		return empty, err
	}

	start, err := provider.StartSaveLink(ctx, clientID, subject)
	if err != nil {
		return empty, privateDependencyError(err, "binding_link", http.StatusBadGateway)
	}
	if !ParseBindingTicket(start.Ticket) || len(start.Code) != 6 || start.ExpiresIn < 1 || start.ExpiresIn > 300 {
		return empty, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "save-link service returned an invalid response", Upstream: "starmoe-open-platform"}
	}
	expires := time.Now().Add(time.Duration(start.ExpiresIn) * time.Second)
	if err := s.store.BeginBindingLink(ctx, scope, bindingLinkDigest(start.Ticket), expires); err != nil {
		return empty, err
	}
	query := inviteURL.Query()
	query.Set("invite", clientID)
	inviteURL.RawQuery = query.Encode()
	inviteURL.Fragment = "bind=" + start.Ticket
	return model.BindingInvitation{Invite: inviteURL.String(), Ticket: start.Ticket,
		Code: start.Code, ExpiresIn: start.ExpiresIn}, nil
}

func (s *Service) BindingLinkStatus(ctx context.Context, ticket string) (model.BindingLink, error) {
	expired := model.BindingLink{State: "expired"}
	scope, err := s.bindingLinkScope(ctx)
	if err != nil {
		return expired, err
	}
	if !ParseBindingTicket(ticket) {
		return model.BindingLink{}, &ValidationError{Field: "ticket", Message: "must be a valid binding ticket"}
	}
	digest := bindingLinkDigest(ticket)
	link, err := s.store.BindingLink(ctx, scope, digest)
	if errors.Is(err, store.ErrNotFound) {
		return expired, nil
	}
	if err != nil {
		return expired, err
	}
	if link.State == "completed" {
		return link, nil
	}
	if link.State == "expired" {
		return expired, nil
	}
	provider, err := s.saveLinkProvider()
	if err != nil {
		return expired, err
	}
	reqID := requestIDFromContext(ctx)
	if !s.beginFlight() {
		return expired, context.Canceled
	}
	defer s.flightWG.Done()
	flightKey := digest + "\x00" + scope.Platform + "\x00" + scope.Sender
	val, err := s.linkFlights.do(ctx, s.flightCtx, flightKey, &s.flightWG,
		func(parent context.Context) (any, error) {
			flightCtx, cancel := context.WithTimeout(parent, 90*time.Second)
			defer cancel()
			if reqID != "" {
				flightCtx = WithRequestID(flightCtx, reqID)
			}
			flightCtx = WithRequestScope(flightCtx, scope)
			link, err := s.store.BindingLink(flightCtx, scope, digest)
			if errors.Is(err, store.ErrNotFound) || err == nil && link.State == "expired" {
				return expired, nil
			}
			if err != nil {
				return expired, err
			}
			if link.State == "completed" {
				return link, nil
			}
			status, err := provider.SaveLinkStatus(flightCtx, s.cfg.OpenPlatformClientID, s.subjectForBindingLink(scope), ticket)
			if err != nil {
				return expired, privateDependencyError(err, "binding_link", http.StatusBadGateway)
			}
			switch status.State {
			case "pending":
				return model.BindingLink{State: "pending"}, nil
			case "expired":
				_ = s.store.ExpireBindingLink(flightCtx, scope, digest)
				return expired, nil
			case "approved":
			default:
				return expired, ErrOwnerVerifierUnavailable
			}
			results, err := s.processApprovedBindingLink(flightCtx, scope, digest, status.Accounts)
			if err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return expired, nil
				}
				return expired, err
			}
			return model.BindingLink{State: "completed", Results: results}, nil
		})
	if err != nil {
		return expired, err
	}
	return val.(model.BindingLink), nil
}

func (s *Service) processApprovedBindingLink(ctx context.Context, scope model.RequestScope, digest string, accounts []upstream.SaveLinkAccount) ([]model.BindingLinkResult, error) {
	if len(accounts) == 0 || len(accounts) > bindingLinkMaxAccounts {
		return nil, &upstream.Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "save-link service returned an invalid response", Upstream: "starmoe-open-platform"}
	}
	provider, err := s.saveLinkProvider()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(accounts))
	commits := make([]model.BindingLinkCommit, 0, len(accounts))
	maxPerRegion := s.maxBindingsPerRegion()
	existingProfiles := make(map[string]map[string]bool)
	planned := make(map[string]int)
	allowImport := func(region, profileID string) bool {
		if existingProfiles[region] == nil {
			profiles := make(map[string]bool)
			if rows, err := s.store.ListBindingsByRegion(ctx, scope.Platform, scope.Sender, region); err == nil {
				for _, row := range rows {
					profiles[row.ProfileID] = true
				}
				planned[region] = len(rows)
			} else {
				// Let the transactional commit enforce the limit if the
				// read-only pre-check is unavailable.
				existingProfiles[region] = profiles
				planned[region] = 0
				return true
			}
			existingProfiles[region] = profiles
		}
		if existingProfiles[region][profileID] {
			return true
		}
		if planned[region] >= maxPerRegion {
			return false
		}
		planned[region]++
		return true
	}
	for _, account := range accounts {
		commit, err := s.prepareApprovedBindingAccount(ctx, scope, provider, account, seen, allowImport)
		if err != nil {
			return nil, err
		}
		commits = append(commits, commit)
	}
	// Every side effect (bindings, proof platforms, save snapshots and the
	// completion receipt) commits in one transaction after all verification and
	// downloads succeed. An expired or revoked ticket leaves nothing behind.
	return s.store.CompleteBindingLink(ctx, scope, digest, maxPerRegion, commits)
}

func (s *Service) prepareApprovedBindingAccount(ctx context.Context, scope model.RequestScope, provider upstream.SaveLinkProvider, account upstream.SaveLinkAccount, seen map[string]struct{}, allowImport func(string, string) bool) (model.BindingLinkCommit, error) {
	commit := model.BindingLinkCommit{Result: model.BindingLinkResult{Status: "denied"}}
	if (account.SaveServer != "intl" && account.SaveServer != "jp") || !bindingAccountPattern.MatchString(account.AccountID) {
		return commit, nil
	}
	key := account.SaveServer + "/" + account.AccountID
	if _, duplicate := seen[key]; duplicate {
		return commit, nil
	}
	seen[key] = struct{}{}

	profileID := account.AccountID
	region := ""
	if account.SaveServer == "jp" {
		region = "jp"
	} else if inferred, ok := model.InferRegion(profileID); ok {
		region = inferred
	}
	if region == "" || !model.ValidateProfileID(region, profileID) {
		return commit, nil
	}
	commit.Result.Region, commit.Result.ProfileID = region, profileID
	clientID := strings.TrimSpace(s.cfg.OpenPlatformClientID)
	linkSubject := model.SaveOwnerSubject{AppID: clientID, Platform: scope.Platform,
		Sender: scope.Sender, Region: region, ProfileID: profileID}
	proof, err := provider.VerifySaveOwner(ctx, clientID,
		s.subjectForBindingLink(scope), region, profileID)
	if err != nil {
		if errors.Is(err, ErrProofRequired) {
			return commit, nil
		}
		var up *upstream.Error
		if errors.As(err, &up) {
			switch {
			case up.Code == "insufficient_scope" || up.Code == "client_mismatch" ||
				up.Code == "invalid_api_key" || up.Status == http.StatusUnauthorized:
				return model.BindingLinkCommit{}, ErrOwnerVerifierUnavailable
			case up.Status == http.StatusTooManyRequests:
				retryAfter := up.RetryAfter
				if retryAfter <= 0 {
					retryAfter = 30 * time.Second
				}
				return model.BindingLinkCommit{}, &OwnerVerifierRateLimitError{RetryAfter: retryAfter}
			case up.Status == http.StatusForbidden || up.Status == http.StatusNotFound:
				return commit, nil
			}
		}
		return model.BindingLinkCommit{}, privateDependencyError(err, "binding_link", http.StatusBadGateway)
	}
	if !proof.Verified || proof.DownloadAccountID != account.AccountID ||
		proof.ProofVersion == "" || len(proof.ProofVersion) > 128 ||
		strings.TrimSpace(proof.ProofVersion) != proof.ProofVersion || !validDownloadAccount(proof.DownloadAccountID) ||
		!validSaveVersion(proof.SaveVersion) || proof.UploadedAt < 0 {
		return commit, nil
	}

	profile, err := s.Profile(ctx, region, profileID)
	if err != nil {
		if isUnpublishedProfileError(err) {
			// Ownership was verified, but there is no public profile to bookmark.
			// StarMoe Open Platform maps missing/non-public profiles to 502 with
			// kind upstream_business (moenotes-api business error), not 404.
			// Keep this per-account so sibling accounts still commit atomically.
			commit.Result.Status = "profile_not_found"
			return commit, nil
		}
		return model.BindingLinkCommit{}, privateDependencyError(err, "profile", http.StatusBadGateway)
	}

	commit.Binding = model.Binding{
		Platform: scope.Platform, PlatformUserID: scope.Sender, Region: region, ProfileID: profileID,
		PlayerID: profile.PlayerID, DisplayName: profile.Name,
	}
	commit.ProofPlatform = scope.Platform
	commit.Result.Status = "bound"

	// Skip the save download when this would exceed the region's slot limit;
	// the transactional commit re-checks the limit and returns "limit".
	if !allowImport(region, profileID) {
		return commit, nil
	}

	// Import is best-effort: an unavailable or temporarily missing export
	// leaves the verified account bound, and the normal query/import path can
	// retry it later.
	release, err := s.acquireSaveOp(ctx)
	if err != nil {
		return commit, nil
	}
	defer release()
	raw, err := s.upstream.Save(ctx, account.SaveServer, account.AccountID)
	if err != nil {
		return commit, nil
	}
	player, digest, err := parsePlayer(raw)
	if err != nil || saveAccountID(player["_profileId"]) != proof.DownloadAccountID {
		return commit, nil
	}
	grant := model.SaveOwnerGrant{Subject: linkSubject, DownloadAccountID: proof.DownloadAccountID,
		ProofVersion: proof.ProofVersion, SaveVersion: proof.SaveVersion, UploadedAt: proof.UploadedAt}
	blob, summary, err := s.encryptSave(model.SaveSnapshot{Grant: grant}, player, digest)
	if err != nil {
		return commit, nil
	}
	commit.HasImport = true
	commit.Grant = grant
	commit.PlayerBlob = blob
	commit.Summary = summary
	return commit, nil
}

func ParseBindingTicket(raw string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	return err == nil && len(decoded) == 32 && bindingTicketPattern.MatchString(raw)
}

// isUnpublishedProfileError reports profile lookup failures that mean the
// verified account simply has no public profile card (or it is not published),
// as opposed to transient transport/rate-limit/server failures which must abort
// the pairing batch atomically and remain retryable.
func isUnpublishedProfileError(err error) bool {
	if upstream.IsNotFound(err) {
		return true
	}
	var up *upstream.Error
	if !errors.As(err, &up) {
		return false
	}
	if up.Code == "profile_not_found" {
		return true
	}
	// moenotes-api maps unclassified x-sirius-error-code failures to ErrorKind::Business
	// over HTTP 502 {"error":{"kind":"business"}}; StarMoe Open Platform rewrites the
	// kind to "upstream_business" while preserving 502.
	if up.Status == http.StatusBadGateway && (up.Code == "upstream_business" || up.Code == "business") {
		return true
	}
	return false
}
