package upstream

import (
	"context"
	"encoding/json"
	"net/http"
)

type SaveLinkStart struct {
	Ticket    string `json:"ticket"`
	Code      string `json:"code"`
	ExpiresIn int    `json:"expiresIn"`
}

type SaveLinkAccount struct {
	SaveServer string `json:"saveServer"`
	AccountID  string `json:"accountID"`
}

type SaveLinkStatus struct {
	State    string            `json:"state"`
	Accounts []SaveLinkAccount `json:"accounts,omitempty"`
}

type SaveOwnerProof struct {
	Verified          bool   `json:"verified"`
	DownloadAccountID string `json:"downloadAccountId"`
	ProofVersion      string `json:"proofVersion"`
	SaveVersion       string `json:"saveVersion"`
	UploadedAt        int64  `json:"uploadedAt"`
}

func (o *OpenPlatform) StartSaveLink(ctx context.Context, clientID, subject string) (SaveLinkStart, error) {
	var result SaveLinkStart
	err := o.postJSON(ctx, "save-links/start", map[string]string{
		"clientID": clientID, "subject": subject,
	}, &result)
	if err != nil {
		return SaveLinkStart{}, err
	}
	if result.Ticket == "" || len(result.Code) != 6 || result.ExpiresIn < 1 || result.ExpiresIn > 300 {
		return SaveLinkStart{}, o.invalidLinkResponse()
	}
	for _, digit := range result.Code {
		if digit < '0' || digit > '9' {
			return SaveLinkStart{}, o.invalidLinkResponse()
		}
	}
	return result, nil
}

func (o *OpenPlatform) SaveLinkStatus(ctx context.Context, clientID, subject, ticket string) (SaveLinkStatus, error) {
	var result SaveLinkStatus
	err := o.postJSON(ctx, "save-links/status", map[string]string{
		"clientID": clientID, "subject": subject, "ticket": ticket,
	}, &result)
	if err != nil {
		return SaveLinkStatus{}, err
	}
	switch result.State {
	case "pending", "expired":
		if len(result.Accounts) > 0 {
			return SaveLinkStatus{}, o.invalidLinkResponse()
		}
	case "approved":
		if len(result.Accounts) == 0 || len(result.Accounts) > 5 {
			return SaveLinkStatus{}, o.invalidLinkResponse()
		}
	default:
		return SaveLinkStatus{}, o.invalidLinkResponse()
	}
	return result, nil
}

func (o *OpenPlatform) VerifySaveOwner(ctx context.Context, clientID, subject, region, profileID string) (SaveOwnerProof, error) {
	var result SaveOwnerProof
	err := o.postJSON(ctx, "saves/verify-owner", map[string]string{
		"clientID": clientID, "subject": subject, "region": region, "profileId": profileID,
	}, &result)
	if err != nil {
		return SaveOwnerProof{}, err
	}
	if result.Verified && (result.DownloadAccountID == "" || result.ProofVersion == "" ||
		!validSaveVersion(result.SaveVersion) || result.UploadedAt < 0) {
		return SaveOwnerProof{}, o.invalidLinkResponse()
	}
	return result, nil
}

func validSaveVersion(value string) bool {
	if value == "" {
		return true
	}
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func (o *OpenPlatform) invalidLinkResponse() error {
	return &Error{Status: http.StatusBadGateway, Code: "invalid_response", Message: "invalid save-link response", Upstream: o.Name()}
}

func (o *OpenPlatform) postJSON(ctx context.Context, path string, body map[string]string, target any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	response, err := o.do(ctx, http.MethodPost, path, nil, "application/json", payload, 32<<10)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(response, target); err != nil {
		return o.invalidLinkResponse()
	}
	return nil
}
