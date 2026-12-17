package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hotarubot-backend/ournotes-cloud/internal/model"
	"hotarubot-backend/ournotes-cloud/internal/upstream"
)

type starMoeSaveOwnerVerifier struct {
	clientID string
	key      string
	provider upstream.SaveLinkProvider
}

func bindingSubject(key, clientID, platform, sender string) string {
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = fmt.Fprintf(mac, "%s\x00%s\x00%s", clientID, platform, sender)
	return hex.EncodeToString(mac.Sum(nil))
}

func (v starMoeSaveOwnerVerifier) VerifySaveOwner(ctx context.Context, subject model.SaveOwnerSubject) (model.SaveOwnerGrant, error) {
	if subject.AppID != v.clientID || subject.Platform == "" || subject.Sender == "" {
		return model.SaveOwnerGrant{}, ErrProofRequired
	}
	if err := ctx.Err(); err != nil {
		return model.SaveOwnerGrant{}, err
	}
	proof, err := v.provider.VerifySaveOwner(ctx, subject.AppID,
		bindingSubject(v.key, subject.AppID, subject.Platform, subject.Sender), subject.Region, subject.ProfileID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return model.SaveOwnerGrant{}, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return model.SaveOwnerGrant{}, ctxErr
		}
		var up *upstream.Error
		if errors.As(err, &up) {
			if up.Code == "invalid_api_key" || up.Code == "insufficient_scope" || up.Code == "client_mismatch" {
				return model.SaveOwnerGrant{}, ErrOwnerVerifierUnavailable
			}
			if up.Status == http.StatusTooManyRequests {
				retryAfter := up.RetryAfter
				if retryAfter <= 0 {
					retryAfter = 30 * time.Second
				}
				return model.SaveOwnerGrant{}, &OwnerVerifierRateLimitError{RetryAfter: retryAfter}
			}
			if up.Status == http.StatusForbidden || up.Status == http.StatusNotFound {
				return model.SaveOwnerGrant{}, ErrProofRequired
			}
		}
		return model.SaveOwnerGrant{}, ErrOwnerVerifierUnavailable
	}
	if !proof.Verified || proof.DownloadAccountID == "" || proof.ProofVersion == "" ||
		!validSaveVersion(proof.SaveVersion) || proof.UploadedAt < 0 {
		return model.SaveOwnerGrant{}, ErrProofRequired
	}
	return model.SaveOwnerGrant{
		Subject: subject, DownloadAccountID: proof.DownloadAccountID, ProofVersion: proof.ProofVersion,
		SaveVersion: proof.SaveVersion, UploadedAt: proof.UploadedAt,
	}, nil
}

func (s *Service) saveLinkProvider() (upstream.SaveLinkProvider, error) {
	if strings.ToLower(strings.TrimSpace(s.cfg.OwnerVerifierMode)) != "starmoe" ||
		strings.TrimSpace(s.cfg.OpenPlatformClientID) == "" || strings.TrimSpace(s.cfg.OpenPlatformAppKey) == "" {
		return nil, ErrBindingLinksDisabled
	}
	provider, ok := s.upstream.(upstream.SaveLinkProvider)
	if !ok {
		return nil, ErrBindingLinksDisabled
	}
	return provider, nil
}

func (s *Service) subjectForBindingLink(scope model.RequestScope) string {
	return bindingSubject(strings.TrimSpace(s.cfg.OpenPlatformAppKey), strings.TrimSpace(s.cfg.OpenPlatformClientID), scope.Platform, scope.Sender)
}

var _ SaveOwnerVerifier = starMoeSaveOwnerVerifier{}
