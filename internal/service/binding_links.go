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
	mu   sync.Mutex
	refs int
}

type keyedLocker struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

// lock serializes work for one key and removes idle map entries.
func (k *keyedLocker) lock(key string) func() {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = make(map[string]*keyedLock)
	}
	entry := k.locks[key]
	if entry == nil {
		entry = &keyedLock{}
		k.locks[key] = entry
	}
	entry.refs++
	k.mu.Unlock()
	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			k.mu.Lock()
			entry.refs--
			if entry.refs == 0 {
				delete(k.locks, key)
			}
			k.mu.Unlock()
		})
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
	unlock := s.bindingLinkLocks.lock(scope.Platform + "\x00" + scope.Sender)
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
	flightCtx, cancel := context.WithTimeout(WithRequestScope(context.Background(), scope), 45*time.Second)
	if reqID := requestIDFromContext(ctx); reqID != "" {
		flightCtx = WithRequestID(flightCtx, reqID)
	}
	ch := s.linkGroup.DoChan(digest, func() (any, error) {
		defer cancel()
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
		if err := s.store.FinishBindingLink(flightCtx, scope, digest, results); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return expired, nil
			}
			return expired, err
		}
		return model.BindingLink{State: "completed", Results: results}, nil
	})
	select {
	case <-ctx.Done():
		return expired, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return expired, res.Err
		}
		return res.Val.(model.BindingLink), nil
	}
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
	results := make([]model.BindingLinkResult, 0, len(accounts))
	for _, account := range accounts {
		result, err := s.processApprovedBindingAccount(ctx, scope, digest, provider, account, seen)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

func (s *Service) processApprovedBindingAccount(ctx context.Context, scope model.RequestScope, digest string, provider upstream.SaveLinkProvider, account upstream.SaveLinkAccount, seen map[string]struct{}) (model.BindingLinkResult, error) {
	result := model.BindingLinkResult{Status: "denied"}
	if (account.SaveServer != "intl" && account.SaveServer != "jp") || !bindingAccountPattern.MatchString(account.AccountID) {
		return result, nil
	}
	key := account.SaveServer + "/" + account.AccountID
	if _, duplicate := seen[key]; duplicate {
		return result, nil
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
		return result, nil
	}
	result.Region, result.ProfileID = region, profileID
	clientID := strings.TrimSpace(s.cfg.OpenPlatformClientID)
	linkSubject := model.SaveOwnerSubject{AppID: clientID, Platform: scope.Platform,
		Sender: scope.Sender, Region: region, ProfileID: profileID}
	proof, err := provider.VerifySaveOwner(ctx, clientID,
		s.subjectForBindingLink(scope), region, profileID)
	if err != nil {
		var up *upstream.Error
		if errors.As(err, &up) && (up.Status == http.StatusForbidden || up.Status == http.StatusNotFound) {
			return result, nil
		}
		return model.BindingLinkResult{}, privateDependencyError(err, "binding_link", http.StatusBadGateway)
	}
	if !proof.Verified || proof.DownloadAccountID != account.AccountID ||
		proof.ProofVersion == "" || len(proof.ProofVersion) > 128 ||
		strings.TrimSpace(proof.ProofVersion) != proof.ProofVersion || !validDownloadAccount(proof.DownloadAccountID) ||
		!validSaveVersion(proof.SaveVersion) || proof.UploadedAt < 0 {
		return result, nil
	}

	profile, err := s.Profile(ctx, region, profileID)
	if err != nil {
		if upstream.IsNotFound(err) {
			// Ownership was verified, but there is no public profile to bookmark.
			// Keep this distinct from a rejected authorization so the bot can tell
			// the user the grant itself succeeded.
			result.Status = "profile_not_found"
			return result, nil
		}
		return model.BindingLinkResult{}, privateDependencyError(err, "profile", http.StatusBadGateway)
	}

	bindingScope := scope
	bindingScope.Region = region
	bindingCtx := WithRequestScope(ctx, bindingScope)
	binding, err := s.store.UpsertLinkedBinding(bindingCtx, model.Binding{
		Platform: scope.Platform, PlatformUserID: scope.Sender, Region: region, ProfileID: profileID,
		PlayerID: profile.PlayerID, DisplayName: profile.Name,
	}, s.cfg.MaxBindingsPerRegion, digest)
	if errors.Is(err, store.ErrBindingLimitExceeded) {
		result.Status = "limit"
		return result, nil
	}
	if err != nil {
		return model.BindingLinkResult{}, err
	}
	// A freshly verified proof is minted for the current subject; switch a
	// migrated binding from its legacy proof namespace to the canonical one.
	if err := s.store.SetBindingProofPlatform(ctx, binding.ID, scope.Platform); err != nil {
		return model.BindingLinkResult{}, err
	}
	result.SlotOrder, result.IsPrimary = binding.SlotOrder, binding.IsPrimary
	result.Status = "bound"

	// Import is best-effort after the bookmark exists: an unavailable or
	// temporarily missing export leaves the verified account bound, and the
	// normal query/import path can retry it later.
	raw, err := s.upstream.Save(ctx, account.SaveServer, account.AccountID)
	if err != nil {
		return result, nil
	}
	player, err := extractPlayer(raw)
	if err != nil || saveAccountID(player["_profileId"]) != proof.DownloadAccountID {
		return result, nil
	}
	grant := model.SaveOwnerGrant{Subject: linkSubject, DownloadAccountID: proof.DownloadAccountID,
		ProofVersion: proof.ProofVersion, SaveVersion: proof.SaveVersion, UploadedAt: proof.UploadedAt}
	if err := s.importApprovedSave(bindingCtx, binding, raw, grant); err == nil {
		result.Status = "imported"
	}
	return result, nil
}

func ParseBindingTicket(raw string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	return err == nil && len(decoded) == 32 && bindingTicketPattern.MatchString(raw)
}
