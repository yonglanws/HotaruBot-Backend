package model

// BindingLinkResult is a private receipt, never an authorization to read a save.
type BindingLinkResult struct {
	Region    string `json:"region"`
	ProfileID string `json:"profileId"`
	SlotOrder int    `json:"slotOrder,omitempty"`
	IsPrimary bool   `json:"isPrimary"`
	Status    string `json:"status"`
}

type BindingLink struct {
	State   string              `json:"state"`
	Results []BindingLinkResult `json:"results,omitempty"`
}

type BindingInvitation struct {
	Invite    string `json:"invite"`
	Ticket    string `json:"ticket"`
	Code      string `json:"code"`
	ExpiresIn int    `json:"expiresIn"`
}

// BindingLinkCommit is one account prepared for an atomic binding-link
// completion. Accounts without a Binding (denied/profile_not_found) are
// carried through as receipt rows only.
type BindingLinkCommit struct {
	Result        BindingLinkResult
	Binding       Binding
	ProofPlatform string
	HasImport     bool
	Grant         SaveOwnerGrant
	PlayerBlob    []byte
	Summary       InventorySummary
}
