package types

// ── Credential provisioning types ────────────────────────────────────────────────

// EnrollCredentialRequest enrolls a card. CredentialID is the colon-separated
// hex UID (e.g. "04:A3:2B:1C"); the server hashes it, and callers never
// supply a hash (hazard #1).
type EnrollCredentialRequest struct {
	CardUID             string `json:"card_uid"`
	ExpiresAt           string `json:"expires_at,omitempty"`            // RFC 3339; omit for no hard deadline
	InactivityLimitDays *int   `json:"inactivity_limit_days,omitempty"` // nil = no inactivity policy
}

// CredentialInfo is the JSON representation of a credentials row.
type CredentialInfo struct {
	CredentialID            string `json:"credential_id"`             // the opaque external key; never the card UID or its hash
	State                   string `json:"state"`                     // lifecycle state (store.CredentialState)
	InactiveReason          string `json:"inactive_reason,omitempty"` // hard_expiry or inactivity, while inactive
	StateChangedAt          string `json:"state_changed_at"`
	Enabled                 bool   `json:"enabled"`
	ExpiresAt               string `json:"expires_at,omitempty"`
	InactivityLimitDays     *int   `json:"inactivity_limit_days,omitempty"`
	ActivatedAt             string `json:"activated_at,omitempty"`
	LastAccessAt            string `json:"last_access_at,omitempty"`
	CreatedAt               string `json:"created_at"`
	CreatedByUUID           string `json:"created_by_uuid,omitempty"`
	ArchivedAt              string `json:"archived_at,omitempty"`
	ArchivedByUUID          string `json:"archived_by_uuid,omitempty"`
	RestoredAt              string `json:"restored_at,omitempty"`
	RestoredByUUID          string `json:"restored_by_uuid,omitempty"`
	SponsoredByCredentialID string `json:"sponsored_by_credential_id,omitempty"` // the credential who sponsored this one at a PEU
	EnrolledAtModuleID      string `json:"enrolled_at_module_id,omitempty"`      // the PEU it was sponsored at
}

type ListCredentialsResponse struct {
	OK          bool             `json:"ok"`
	Credentials []CredentialInfo `json:"credentials"`
}

type ListPendingAuthorizationsResponse struct {
	OK          bool             `json:"ok"`
	Credentials []CredentialInfo `json:"credentials"`
}

// ── Door authorization types ─────────────────────────────────────────────────

// GrantAuthorizationRequest grants a credential access to a door. The door comes
// from the route. There is no time restriction: none is enforced, so the
// REST decoder rejects one instead of granting at all hours.
type GrantAuthorizationRequest struct {
	CredentialID string `json:"credential_id"`
	ExpiresAt    string `json:"expires_at,omitempty"` // RFC 3339; omit for no expiry
}

type DoorGrantInfo struct {
	GrantID       int64  `json:"grant_id"`
	CredentialID  string `json:"credential_id"`
	DoorID        string `json:"door_id"`
	GrantedAt     string `json:"granted_at"`
	GrantedByUUID string `json:"granted_by_uuid,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	RevokedAt     string `json:"revoked_at,omitempty"`
	RevokedByUUID string `json:"revoked_by_uuid,omitempty"`
	RevokedReason string `json:"revoked_reason,omitempty"` // account, credential_archived or door_retired
}

type ListDoorGrantsResponse struct {
	OK             bool            `json:"ok"`
	Authorizations []DoorGrantInfo `json:"grants"`
}
